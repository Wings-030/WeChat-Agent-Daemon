package native

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"wechat-agent-daemon/internal/store"
)

type Scope uint8

const (
	Read Scope = 1 << iota
	Send
	Media
	Admin
)

// Authority is supplied by the host, never decoded from a client request.
type Authority struct {
	Account, Actor, Entry string
	Allowed               Scope
	Valid                 func() bool
}

type ManagementRequest struct {
	Action, Account, RequestID, ID, Version, Search, Cursor, Direction, Message string
	Data                                                                        json.RawMessage
	Image                                                                       []byte `json:"-"`
}

type ManagementResult struct {
	Data      json.RawMessage        `json:"data,omitempty"`
	Operation *store.NativeOperation `json:"operation,omitempty"`
	Image     []byte                 `json:"-"`
}

type endpoint struct {
	method, path      string
	scope             Scope
	async, key, image bool
}

var endpoints = map[string]endpoint{
	"stickers":         {"GET", "custom-stickers", Media, false, false, false},
	"sticker_preview":  {"GET", "custom-stickers/{id}", Media, false, false, true},
	"sticker_download": {"POST", "sticker-downloads", Media, true, true, false},
	"sticker_sync":     {"POST", "sticker-syncs", Send, true, true, false},
	"sticker_add":      {"POST", "custom-stickers", Read | Media | Send, true, true, false},
	"sticker_move":     {"PATCH", "custom-stickers/{id}", Send, true, true, false},
	"sticker_delete":   {"DELETE", "custom-stickers/{id}", Send, true, true, false},
	"contacts":         {"GET", "contacts", Read, false, false, false},
	"contact":          {"GET", "contacts/{id}", Read, false, false, false},
	"refresh_contact":  {"POST", "contacts/{id}/refresh", Read, true, false, false},
	"avatar":           {"GET", "avatars/{id}", Media, false, false, true},
	"refresh_avatar":   {"POST", "avatars/{id}/refresh", Read | Media, true, false, false},
	"update_contact":   {"PATCH", "contacts/{id}", Admin, true, false, false},
	"delete_contact":   {"DELETE", "contacts/{id}", Admin, true, false, false},
	"labels":           {"GET", "contact-labels", Read, false, false, false},
	"refresh_labels":   {"POST", "contact-labels/refresh", Read, true, false, false},
	"create_label":     {"POST", "contact-labels", Admin, true, false, false},
	"rename_label":     {"PATCH", "contact-labels/{id}", Admin, true, false, false},
	"delete_label":     {"DELETE", "contact-labels/{id}", Admin, true, false, false},
	"requests":         {"GET", "contact-requests", Read, false, false, false},
	"request":          {"GET", "contact-requests/{id}", Read, false, false, false},
	"discover":         {"POST", "search/contacts", Read, false, false, false},
	"apply":            {"POST", "contact-requests", Read | Admin, true, true, false},
	"accept":           {"POST", "contact-requests/{id}/accept", Read | Admin, true, true, false},
	"delete_request":   {"DELETE", "contact-requests/{id}", Admin, true, false, false},
	"profile":          {"GET", "profile?refresh=true", Read, false, false, false},
	"update_profile":   {"PATCH", "profile", Admin, false, false, false},
	"own_avatar":       {"GET", "profile/avatar", Media, false, false, true},
	"own_cover":        {"GET", "profile/cover", Media, false, false, true},
	"upload_avatar":    {"PUT", "profile/avatar", Admin, false, false, false},
	"upload_cover":     {"PUT", "profile/cover", Admin, false, false, false},
	"qr":               {"GET", "profile/qr-code", Admin, false, false, true},
	"forward":          {"POST", "forwards", Read | Send, true, true, false},
	"reset_qr":         {"POST", "profile/qr-code/reset", Admin, false, false, true},
}

var invalid = errors.New("invalid native operation")
var denied = errors.New("native operation denied")
var unconfirmed = errors.New("native result unknown")
var requestID = regexp.MustCompile(`^[a-zA-Z0-9_-]{12,128}$`)

func safeID(id string) bool {
	return id != "" && len(id) <= 512 && id != "." && id != ".." && !strings.ContainsAny(id, "/\\?#\r\n\x00") && strings.TrimSpace(id) == id
}
func (a *Adapter) root() string { return "/v1/accounts/" + url.PathEscape(a.cfg.AccountID) + "/" }

func (a *Adapter) Manage(ctx context.Context, auth Authority, q ManagementRequest) (out ManagementResult, err error) {
	ep, ok := endpoints[q.Action]
	if a.store == nil {
		return out, denied
	}
	audit := store.AuditLog{Channel: "native", SenderID: auth.Actor, Profile: auth.Entry, ToolName: "native.invalid", Decision: "denied", Reason: "denied"}
	if ok {
		audit.ToolName = "native." + q.Action
	}
	if safeID(q.ID) {
		audit.ChatID = q.ID
	}
	audit.ArgsSummary = a.cfg.AccountID
	defer func() {
		if out.Operation != nil {
			audit.Reason = out.Operation.State
		}
		if err == nil {
			audit.Decision = "allowed"
			if out.Operation == nil {
				audit.Reason = "ok"
			}
		} else if errors.Is(err, unconfirmed) {
			audit.Reason = "unknown"
		}
		_, _ = a.store.RecordAudit(context.WithoutCancel(ctx), audit)
	}()
	if !a.cfg.Enabled || !safeID(auth.Account) || auth.Account != a.cfg.AccountID || q.Account != auth.Account || auth.Actor == "" || auth.Valid == nil || !auth.Valid() {
		return out, denied
	}
	if auth.Entry != "webui" && !(auth.Entry == "analysis" && q.Action == "sticker_preview") && !(auth.Entry == "frequency" && q.Action == "sticker_add") {
		if auth.Entry != "mcp" {
			return out, denied
		}
		switch q.Action {
		case "contacts", "contact", "requests", "request", "discover", "apply", "accept", "forward":
		default:
			return out, denied
		}
	}
	if q.Action == "operations" && auth.Allowed&Admin != 0 {
		audit.ToolName = "native.operations"
		list, e := a.store.RecentNativeOperations(ctx, auth.Account)
		if e != nil {
			return out, e
		}
		out.Data, err = json.Marshal(list)
		return out, err
	}
	if q.Action == "poll" && auth.Allowed&Admin != 0 {
		audit.ToolName = "native.poll"
		op, e := a.store.NativeOperation(ctx, auth.Account, q.RequestID)
		if e != nil {
			return out, invalid
		}
		return a.pollManagement(ctx, op)
	}
	if !ok || auth.Allowed&ep.scope != ep.scope {
		return out, denied
	}
	if strings.Contains(ep.path, "{id}") {
		if !safeID(q.ID) {
			return out, invalid
		}
		ep.path = strings.Replace(ep.path, "{id}", url.PathEscape(q.ID), 1)
	}
	var op store.NativeOperation
	if ep.async {
		if !requestID.MatchString(q.RequestID) {
			return out, invalid
		}
		encoded, e := json.Marshal(q)
		if e != nil {
			return out, invalid
		}
		op = store.NativeOperation{Account: auth.Account, Action: q.Action, RequestID: q.RequestID, Digest: fmt.Sprintf("%x", sha256.Sum256(encoded))}
		if old, e := a.store.NativeOperation(ctx, auth.Account, q.RequestID); e == nil {
			if old.Digest != op.Digest {
				return out, invalid
			}
			return a.pollManagement(ctx, old)
		}
	}
	body, e := a.prepareManagement(ctx, &ep, q, auth)
	if e != nil {
		return out, e
	}
	if auth.Allowed&ep.scope != ep.scope || !auth.Valid() {
		return out, denied
	}
	var data []byte
	mime := "application/json"
	if ep.method == "PUT" {
		data = q.Image
		if len(data) == 0 || len(data) > 10<<20 {
			return out, invalid
		}
		mime = http.DetectContentType(data)
		switch mime {
		case "image/jpeg", "image/png", "image/gif", "image/webp":
		default:
			return out, invalid
		}
	} else if body != nil {
		data, e = json.Marshal(body)
		if e != nil {
			return out, invalid
		}
	}
	req, e := a.newAuthedRequest(ctx, ep.method, a.root()+ep.path, bytes.NewReader(data))
	if e != nil {
		return out, invalid
	}
	req.GetBody = nil
	if len(data) > 0 {
		req.Header.Set("Content-Type", mime)
	}
	if q.Action == "sticker_move" || q.Action == "sticker_delete" {
		req.Header.Set("If-Match", `"`+q.Version+`"`)
	}
	if ep.key {
		req.Header.Set("Idempotency-Key", op.RequestID)
	}
	if ep.async {
		var fresh bool
		op, fresh, e = a.store.ReserveNativeOperation(ctx, op)
		if e != nil {
			return out, invalid
		}
		if !fresh {
			return a.pollManagement(ctx, op)
		}
		out.Operation = &op
	}
	if ctx.Err() != nil || !auth.Valid() {
		return out, denied
	}
	if q.Action == "sticker_sync" {
		// Sync first, then fetch every pending original in the background so
		// previews and sticker sends work as soon as the button finishes.
		op.State = "running"
		if saved, e := a.store.UpdateNativeOperation(context.WithoutCancel(ctx), op); e == nil {
			op = saved
			out.Operation = &op
		}
		go a.runStickerSync(context.WithoutCancel(ctx), op)
		return out, nil
	}
	resp, e := a.httpClient.Do(req)
	if e != nil {
		return out, unconfirmed
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		if resp.StatusCode/100 != 4 || resp.StatusCode == 408 {
			return out, unconfirmed
		}
		if ep.async {
			op.State = "failed"
			op, _ = a.store.UpdateNativeOperation(context.WithoutCancel(ctx), op)
		}
		if resp.StatusCode == 409 || resp.StatusCode == 412 {
			return out, errors.New("version conflict")
		}
		return out, errors.New("native request rejected")
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, (12<<20)+1))
	if e != nil || len(raw) > 12<<20 {
		return out, unconfirmed
	}
	if ep.image {
		if !strings.HasPrefix(http.DetectContentType(raw), "image/") {
			return out, unconfirmed
		}
		out.Image = raw
	} else if ep.async {
		return a.saveOutcome(ctx, op, raw)
	} else if json.Valid(raw) {
		out.Data = raw
	} else {
		return out, unconfirmed
	}
	return out, nil
}

func (a *Adapter) saveOutcome(ctx context.Context, op store.NativeOperation, raw []byte) (ManagementResult, error) {
	out := ManagementResult{Operation: &op}
	var result struct{ ID, AccountID, State string }
	if json.Unmarshal(raw, &result) != nil || !safeID(result.ID) || result.AccountID != op.Account || op.UpstreamID != "" && op.UpstreamID != result.ID {
		return out, unconfirmed
	}
	op.UpstreamID = result.ID
	switch result.State {
	case "queued", "pending", "running", "available", "accepted", "succeeded", "failed", "needs_review", "partial", "unsupported", "expired", "cancelled":
		op.State = result.State
	default:
		op.State = "unknown"
	}
	saved, e := a.store.UpdateNativeOperation(context.WithoutCancel(ctx), op)
	if e != nil {
		return out, unconfirmed
	}
	return ManagementResult{Operation: &saved}, nil
}

func (a *Adapter) pollManagement(ctx context.Context, op store.NativeOperation) (ManagementResult, error) {
	out := ManagementResult{Operation: &op}
	if op.Action == "sticker_sync" {
		// The background task owns the state; only expire stuck operations.
		if (op.State == "queued" || op.State == "pending" || op.State == "running") && time.Since(time.UnixMilli(op.CreatedMS)) > stickerSyncTimeout {
			op.State = "failed"
			if saved, e := a.store.UpdateNativeOperation(ctx, op); e == nil {
				op = saved
			}
		}
		return ManagementResult{Operation: &op}, nil
	}
	switch op.State {
	case "unknown", "queued", "pending", "running", "needs_review":
	default:
		return out, nil
	}
	var path string
	if op.UpstreamID != "" {
		path = "account-operations/"
		if strings.HasPrefix(op.Action, "sticker_") {
			path = "media-jobs/"
		}
		path += url.PathEscape(op.UpstreamID)
	} else {
		switch op.Action {
		case "forward":
			path = "forwards"
		case "apply", "accept":
			path = "contact-mutations"
		default:
			return out, unconfirmed
		}
		path += "/by-idempotency-key?key=" + url.QueryEscape(op.RequestID)
	}
	raw, e := a.doJSON(ctx, "GET", a.root()+path, nil, "")
	if e != nil {
		return out, unconfirmed
	}
	return a.saveOutcome(ctx, op, raw)
}

func (a *Adapter) prepareManagement(ctx context.Context, ep *endpoint, q ManagementRequest, auth Authority) (any, error) {
	switch q.Action {
	case "sticker_move", "sticker_delete", "sticker_download", "sticker_preview", "sticker_sync", "sticker_add":
		return a.savedRequest(ctx, ep, q)
	case "forward":
		return a.prepareForward(ctx, ep, q, auth)
	case "contacts", "requests":
		query := url.Values{"limit": {"100"}}
		if q.Cursor != "" {
			query.Set("cursor", q.Cursor)
		}
		if q.Search != "" {
			query.Set("search", q.Search)
		}
		if q.Action == "requests" && q.Direction != "" {
			if q.Direction != "incoming" && q.Direction != "outgoing" {
				return nil, invalid
			}
			query.Set("direction", q.Direction)
		}
		ep.path += "?" + query.Encode()
	case "discover", "apply":
		if strings.TrimSpace(q.Search) == "" {
			return nil, invalid
		}
		body := map[string]string{"query": q.Search}
		if q.Action == "discover" {
			return body, nil
		}
		if strings.TrimSpace(q.Message) == "" {
			return nil, invalid
		}
		// Never accept a reference supplied by a client or another account.
		raw, e := a.doJSON(ctx, "POST", a.root()+"search/contacts", body, "")
		var found struct {
			RecipientRef string
			ExpiresAt    int64
		}
		if e != nil || json.Unmarshal(raw, &found) != nil || found.RecipientRef == "" || found.ExpiresAt <= time.Now().Unix() {
			return nil, invalid
		}
		return map[string]string{"recipientRef": found.RecipientRef, "message": q.Message}, nil
	case "accept", "delete_request":
		if q.Version == "" {
			return nil, invalid
		}
		if q.Action == "accept" {
			raw, e := a.doJSON(ctx, "GET", a.root()+"contact-requests/"+url.PathEscape(q.ID), nil, "")
			var item struct {
				ID, Version, Direction string
				Actionable             bool
			}
			if e != nil || json.Unmarshal(raw, &item) != nil || item.ID != q.ID || item.Version != q.Version || item.Direction != "incoming" || !item.Actionable {
				return nil, invalid
			}
		}
		return map[string]string{"expectedVersion": q.Version}, nil
	case "create_label", "rename_label":
		if strings.TrimSpace(q.Message) == "" {
			return nil, invalid
		}
		return map[string]string{"name": q.Message}, nil
	case "update_contact", "update_profile":
		var values map[string]json.RawMessage
		if json.Unmarshal(q.Data, &values) != nil || len(values) == 0 {
			return nil, invalid
		}
		for field, v := range values {
			if q.Action == "update_profile" {
				switch field {
				case "nickname", "signature", "region", "gender", "patSuffix":
				default:
					return nil, invalid
				}
			} else {
				if len(values) != 1 || q.Version == "" {
					return nil, invalid
				}
				switch field {
				case "remark", "blocked", "starred", "labelIds":
				case "privacy":
					var p struct{ ChatsOnly, HideMyPosts, HideTheirPosts *bool }
					if json.Unmarshal(v, &p) != nil || p.ChatsOnly == nil || p.HideMyPosts == nil || p.HideTheirPosts == nil {
						return nil, invalid
					}
				default:
					return nil, invalid
				}
			}
		}
		if q.Action == "update_contact" {
			values["expectedVersion"], _ = json.Marshal(q.Version)
		}
		return values, nil
	}
	return nil, nil
}
