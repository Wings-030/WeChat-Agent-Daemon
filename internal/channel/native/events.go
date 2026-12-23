package native

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/store"
)

func (a *Adapter) eventLoop(ctx context.Context, handler channel.EventHandler, done chan struct{}) {
	defer close(done)

	// Reuse an existing upstream login without triggering another connection.
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	account, err := a.Account(probe)
	cancel()
	if err != nil || !account.Authenticated || account.Connection != "online" {
		if err := a.Connect(ctx); err != nil {
			a.logger.Warn("native startup connect returned non-fatal error", "error", err)
		}
	}

	for {
		if err := channel.ReplayPending(ctx, a.store, channelName, a.cfg.AccountID, handler); err != nil {
			a.logger.Error("recover native inbox", "error", err)
			if !sleepCtx(ctx, time.Second) {
				return
			}
			continue
		}
		break
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			a.setStatus(false, false, "stopped")
			return
		}

		cursor, readErr := a.loadCursor(ctx)
		if readErr != nil {
			a.logger.Error("read native cursor", "error", readErr)
			if !sleepCtx(ctx, backoff) {
				return
			}
			continue
		}
		if cursor == "" {
			cursor, readErr = a.resetCursorToNewest(ctx)
			if readErr != nil {
				a.setStatus(false, isAuthErr(readErr), readErr.Error())
				a.logger.Warn("native event boundary failed; retrying", "backoff", backoff, "error", readErr)
				if !sleepCtx(ctx, backoff) {
					return
				}
				backoff = minDuration(backoff*2, 30*time.Second)
				continue
			}
			backoff = time.Second
		}
		nextCursor, catchErr := a.catchUpEvents(ctx, cursor, handler)
		if catchErr != nil {
			if isCursorExpired(catchErr) {
				a.logger.Warn("native event cursor expired during catch-up; moving to newest event")
				if _, err := a.resetCursorToNewest(ctx); err != nil {
					a.logger.Error("reset native cursor", "error", err)
					if !sleepCtx(ctx, backoff) {
						return
					}
					backoff = minDuration(backoff*2, 30*time.Second)
				}
				continue
			}
			a.setStatus(false, isAuthErr(catchErr), catchErr.Error())
			a.logger.Warn("native catch-up failed; retrying", "backoff", backoff, "error", catchErr)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = minDuration(backoff*2, 30*time.Second)
			continue
		}
		cursor = nextCursor

		streamErr := a.consumeSSE(ctx, cursor, handler)
		if ctx.Err() != nil {
			a.setStatus(false, false, "stopped")
			return
		}
		if isCursorExpired(streamErr) {
			a.logger.Warn("native event cursor expired on SSE; moving to newest event")
			if _, err := a.resetCursorToNewest(ctx); err != nil {
				a.logger.Error("reset native cursor", "error", err)
				if !sleepCtx(ctx, backoff) {
					return
				}
				backoff = minDuration(backoff*2, 30*time.Second)
			}
			backoff = time.Second
			continue
		}
		if streamErr != nil {
			a.setStatus(false, isAuthErr(streamErr), streamErr.Error())
			a.logger.Warn("native SSE disconnected; reconnecting", "backoff", backoff, "error", streamErr)
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = minDuration(backoff*2, 30*time.Second)
	}
}

// resetCursorToNewest starts a fresh consumer at the end of the upstream event
// log. Upstream rejects the default after=0 once older events have been dropped,
// so a missing or expired cursor must not be replayed from zero.
func (a *Adapter) resetCursorToNewest(ctx context.Context) (string, error) {
	path := fmt.Sprintf("/v1/accounts/%s/events?newest=true&limit=1", url.PathEscape(a.cfg.AccountID))
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return "", err
	}
	var page struct {
		Items      []nativeEvent `json:"items"`
		NextCursor string        `json:"nextCursor"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return "", fmt.Errorf("native: decode event boundary: %w", err)
	}
	cursor := page.NextCursor
	if cursor == "" && len(page.Items) > 0 {
		cursor = page.Items[len(page.Items)-1].Cursor
	}
	if cursor == "" {
		cursor = "0"
	}
	if err := a.saveCursor(ctx, cursor); err != nil {
		return "", err
	}
	a.ackCursorBestEffort(ctx, cursor)
	return cursor, nil
}

func (a *Adapter) catchUpEvents(ctx context.Context, cursor string, handler channel.EventHandler) (string, error) {
	for {
		q := url.Values{}
		if cursor != "" {
			q.Set("after", cursor)
		}
		q.Set("limit", "200")
		path := fmt.Sprintf("/v1/accounts/%s/events?%s", url.PathEscape(a.cfg.AccountID), q.Encode())
		raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return cursor, err
		}
		var page struct {
			Items      []nativeEvent `json:"items"`
			NextCursor string        `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return cursor, fmt.Errorf("native: decode events page: %w", err)
		}
		a.setStatus(true, false, "connected")
		for _, ev := range page.Items {
			if err := a.handleNativeEvent(ctx, ev, handler); err != nil {
				return cursor, err
			}
			if ev.Cursor != "" {
				cursor = ev.Cursor
				a.ackCursorBestEffort(ctx, cursor)
			}
		}
		if page.NextCursor != "" && page.NextCursor != cursor {
			cursor = page.NextCursor
			if err := a.saveCursor(ctx, cursor); err != nil {
				return cursor, err
			}
			a.ackCursorBestEffort(ctx, cursor)
		}
		if len(page.Items) < 200 {
			return cursor, nil
		}
	}
}

func (a *Adapter) consumeSSE(ctx context.Context, cursor string, handler channel.EventHandler) error {
	path := fmt.Sprintf("/v1/accounts/%s/events/stream", url.PathEscape(a.cfg.AccountID))
	if cursor != "" {
		path += "?after=" + url.QueryEscape(cursor)
	}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := a.newAuthedRequest(reqCtx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if cursor != "" {
		req.Header.Set("Last-Event-ID", cursor)
	}

	resp, err := a.sseClient.Do(req)
	if err != nil {
		return fmt.Errorf("native: sse connect: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusGone {
		return &mcp.GatewayError{Code: "event_cursor_expired", Message: "SSE cursor expired (410)", Retryable: true}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseNativeError(resp.StatusCode, resp.Body)
	}

	a.setStatus(true, false, "streaming")

	idleTimeout := a.cfg.SSEIdleTimeout.Std()
	if idleTimeout <= 0 {
		idleTimeout = 45 * time.Second
	}

	var (
		idleTimer = time.AfterFunc(idleTimeout, func() {
			cancel()
		})
		reader    = bufio.NewReaderSize(resp.Body, 64*1024)
		eventName string
		eventID   string
		dataLines []string
	)
	defer idleTimer.Stop()

	flush := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			eventID = ""
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		curName := eventName
		curID := eventID
		eventName = ""
		eventID = ""
		dataLines = dataLines[:0]

		if curName == "error" {
			var errObj struct {
				Code   string `json:"code"`
				Reason string `json:"reason"`
				Error  *struct {
					Code   string `json:"code"`
					Reason string `json:"reason"`
				} `json:"error"`
			}
			_ = json.Unmarshal([]byte(payload), &errObj)
			code := errObj.Code
			reason := errObj.Reason
			if errObj.Error != nil {
				code = errObj.Error.Code
				reason = errObj.Error.Reason
			}
			if code == "" {
				code = "sse_error"
			}
			return &mcp.GatewayError{Code: code, Message: reason, Retryable: true}
		}

		var ev nativeEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return fmt.Errorf("native SSE malformed event payload: %w", err)
		}
		if ev.Cursor == "" {
			ev.Cursor = curID
		}
		if err := a.handleNativeEvent(ctx, ev, handler); err != nil {
			return err
		}
		if ev.Cursor != "" {
			a.ackCursorBestEffort(ctx, ev.Cursor)
		}
		return nil
	}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			idleTimer.Reset(idleTimeout)
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case trimmed == "":
				if flushErr := flush(); flushErr != nil {
					return flushErr
				}
			case strings.HasPrefix(trimmed, ":"):
				// SSE comment heartbeat; timer already reset.
			case strings.HasPrefix(trimmed, "event:"):
				eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "id:"):
				eventID = strings.TrimSpace(strings.TrimPrefix(trimmed, "id:"))
			case strings.HasPrefix(trimmed, "data:"):
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if reqCtx.Err() != nil {
				return fmt.Errorf("native: sse idle timeout (%s)", idleTimeout)
			}
			if errors.Is(err, io.EOF) {
				if flushErr := flush(); flushErr != nil {
					return flushErr
				}
				return io.EOF
			}
			return fmt.Errorf("native: sse read: %w", err)
		}
	}
}

type nativeEvent struct {
	ID      string          `json:"id"`
	Cursor  string          `json:"cursor"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
	Data    json.RawMessage `json:"data"`
}

func (e nativeEvent) body() json.RawMessage {
	if len(e.Payload) > 0 {
		return e.Payload
	}
	return e.Data
}

func (a *Adapter) handleNativeEvent(ctx context.Context, ev nativeEvent, handler channel.EventHandler) error {
	commit := func(events ...channel.InboundEvent) error {
		cur := store.ChannelCursor{Channel: channelName, AccountID: a.cfg.AccountID, Cursor: ev.Cursor}
		return channel.Receive(ctx, a.store, cur, events, nil, a.cfg.EventWindow.Std(), handler)
	}
	switch ev.Kind {
	case "message.committed":
		var p struct {
			Direction string `json:"direction"`
			MessageID string `json:"messageId"`
			ThreadID  string `json:"threadId"`
		}
		if err := json.Unmarshal(ev.body(), &p); err != nil || p.MessageID == "" {
			return fmt.Errorf("native: invalid committed event at cursor %s", ev.Cursor)
		}
		msg, err := a.fetchMessage(ctx, p.MessageID)
		if err != nil {
			return fmt.Errorf("native: fetch committed message %s: %w", p.MessageID, err)
		}
		if msg.ID == "" {
			msg.ID = p.MessageID
		}
		if msg.ThreadID == "" {
			msg.ThreadID = p.ThreadID
		}
		if msg.ID != p.MessageID || msg.ThreadID == "" || (p.ThreadID != "" && p.ThreadID != msg.ThreadID) {
			return fmt.Errorf("native: inconsistent message ownership")
		}
		inEv := a.convertMessage(ctx, ev, msg, p.Direction)
		if msg.Recall != nil {
			inEv.Type = channel.EventRecalled
			inEv.Text = ""
		}
		return commit(inEv)

	case "message.recalled":
		var p struct {
			MessageID string `json:"messageId"`
			ServerID  string `json:"serverId"`
			ThreadID  string `json:"threadId"`
		}
		if err := json.Unmarshal(ev.body(), &p); err != nil {
			return err
		}
		return commit(channel.InboundEvent{
			Type:      channel.EventRecalled,
			Channel:   channelName,
			AccountID: a.cfg.AccountID,
			EventID:   ev.Cursor,
			MessageID: p.MessageID, ServerID: p.ServerID,
			ChatID:     p.ThreadID,
			IsGroup:    strings.HasSuffix(p.ThreadID, "@chatroom"),
			OccurredAt: time.Now().UTC(),
		})

	case "account.connection":
		var p struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(ev.body(), &p); err != nil {
			return err
		}
		switch p.State {
		case "renewed", "connected":
			a.setStatus(true, false, p.State)
		case "auth_required":
			a.setStatus(false, true, p.State)
		default:
			a.setStatus(false, false, p.State)
		}
		return commit(channel.InboundEvent{
			Type:            channel.EventConnection,
			Channel:         channelName,
			AccountID:       a.cfg.AccountID,
			EventID:         ev.Cursor,
			ConnectionState: p.State,
			OccurredAt:      time.Now().UTC(),
		})
	}
	return commit()
}

func (a *Adapter) convertMessage(ctx context.Context, ev nativeEvent, m nativeMessage, eventDirection string) channel.InboundEvent {
	dir := m.Direction
	if dir == "" {
		dir = eventDirection
	}
	eventKey := m.ID
	if eventKey == "" {
		eventKey = ev.Cursor
	}
	kind := m.kind()

	out := channel.InboundEvent{
		Type:      channel.EventMessage,
		Channel:   channelName,
		AccountID: a.cfg.AccountID,
		EventID:   eventKey,
		MessageID: m.ID, ServerID: m.ServerID,
		ChatID:     m.ThreadID,
		IsGroup:    strings.HasSuffix(m.ThreadID, "@chatroom"),
		SenderID:   m.SenderID,
		SenderName: m.SenderName,
		IsFromSelf: strings.EqualFold(dir, "outgoing"),
		Kind:       kind,
		Text:       m.resolvedText(),
		OccurredAt: m.resolvedTime(),
	}

	if m.Mentions != nil {
		if m.Mentions.Self != nil {
			out.MentionsSelf = *m.Mentions.Self
		}
		if m.Mentions.All != nil {
			out.MentionsAll = *m.Mentions.All
		}
	}

	if kind == channel.KindPat {
		sender := m.patSender()
		// In a DM the verified sender must also be the conversation peer.
		if !out.IsGroup && sender != out.ChatID {
			sender = ""
		}
		out.MentionsSelf = sender != "" && m.Summary.TargetsSelf && !out.IsFromSelf && sender != m.Summary.PattedID
		out.MentionsAll = false
		if sender != "" {
			out.SenderID = sender
		}
		if out.IsGroup && out.MentionsSelf {
			out.Text = fmt.Sprintf(prompt.Text("pat_event"), sender)
		} else if out.IsGroup || (out.MentionsSelf && strings.TrimSpace(out.Text) == "") {
			out.Text = strings.TrimSpace(fmt.Sprintf(prompt.Text("pat_context"), out.Text))
		}
	}

	if m.Quote != nil {
		q := &channel.QuoteInfo{
			MessageID:  m.Quote.MessageID,
			SenderID:   m.Quote.SenderID,
			SenderName: m.Quote.SenderName,
			Recalled:   strings.EqualFold(m.Quote.State, "recalled"),
		}
		if q.MessageID == "" {
			q.MessageID = m.Quote.ServerID
		}
		if !q.Recalled {
			q.Text = m.Quote.EmbeddedText
		}
		out.Quote = q
	}

	if !out.IsFromSelf && a.sandbox != nil && (out.Quote != nil || kind == channel.KindImage || kind == channel.KindVoice || kind == channel.KindFile) {
		pending := pendingMedia{Duration: m.DurationSec}
		if m.Quote != nil && !out.Quote.Recalled {
			pending.EmbeddedImage = m.Quote.EmbeddedImage
			pending.IsImage = m.Quote.Type == 3
			if m.Quote.MessageID == "" {
				pending.ServerID = m.Quote.ServerID
			}
		}
		out.PendingMedia, _ = json.Marshal(pending)
		if !a.deferMedia {
			a.ResolveMedia(ctx, &out)
		}
	}
	return out
}

func (a *Adapter) loadCursor(ctx context.Context) (string, error) {
	if a.store == nil {
		return "", nil
	}
	cur, err := a.store.GetCursor(ctx, channelName, a.cfg.AccountID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	return cur.Cursor, err
}

func (a *Adapter) saveCursor(ctx context.Context, cursor string) error {
	if a.store == nil {
		return nil
	}
	return a.store.SaveCursor(ctx, store.ChannelCursor{Channel: channelName, AccountID: a.cfg.AccountID, Cursor: cursor})
}

func (a *Adapter) ackCursorBestEffort(ctx context.Context, cursor string) {
	if a.store == nil || cursor == "" || strings.TrimSpace(a.cfg.ConsumerID) == "" {
		return
	}
	path := fmt.Sprintf("/v1/accounts/%s/consumers/%s/ack",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(a.cfg.ConsumerID))
	if _, err := a.doJSON(ctx, http.MethodPost, path, map[string]any{"cursor": cursor}, ""); err != nil {
		a.logger.Warn("native cursor acknowledgement failed", "error", err)
	}
}

func isCursorExpired(err error) bool {
	var gwErr *mcp.GatewayError
	return errors.As(err, &gwErr) && gwErr.Code == "event_cursor_expired"
}
