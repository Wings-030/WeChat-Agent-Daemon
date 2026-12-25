package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wechat-agent-daemon/internal/runtime"
)

// CommandFactory constructs an *exec.Cmd for launching the ACP stdio subprocess.
// Overridable in tests to spawn a fake ACP helper binary.
type CommandFactory func(ctx context.Context, binary string, args []string, cwd string) *exec.Cmd

// PermissionCallback decides whether a server-requested tool execution is permitted.
type PermissionCallback func(ctx context.Context, params PermissionParams) bool

// UpdateCallback receives parsed streaming session/update notifications.
type UpdateCallback func(update SessionUpdate)

type rpcWireMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcWireError   `json:"error,omitempty"`
}

type rpcWireError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcWireError) Error() string {
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

// PermissionParams mirrors ACP session/request_permission params.
type PermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  PermissionToolCall `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// PermissionToolCall describes the tool awaiting permission approval.
type PermissionToolCall struct {
	Title      string         `json:"title,omitempty"`
	ToolCallID string         `json:"toolCallId"`
	Name       string         `json:"name"`
	Args       map[string]any `json:"args,omitempty"`
	Status     string         `json:"status,omitempty"`
	Kind       string         `json:"kind,omitempty"`
}

// PermissionOption describes an allow/reject choice offered by ACP.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// SessionUpdate carries a single streaming session/update payload.
type SessionUpdate struct {
	ToolName  string // Original name only. A display title can contain arguments.
	SessionID string
	Type      string
	Text      string
	Tool      *runtime.ToolCallSummary
	Usage     *runtime.UsageInfo
}

type acpPromptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
}

type ringBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newRingBuffer(max int) *ringBuffer {
	return &ringBuffer{max: max}
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	if len(r.buf) > r.max {
		r.buf = append([]byte(nil), r.buf[len(r.buf)-r.max:]...)
	}
	return len(p), nil
}

func (r *ringBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.TrimSpace(string(r.buf))
}

type acpClient struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stderrBuf *ringBuffer
	logger    *slog.Logger

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu sync.Mutex
	pending   map[string]chan rpcWireMessage

	updateMu sync.RWMutex
	onUpdate UpdateCallback

	permFn PermissionCallback

	waitDone chan struct{}
	waitErr  error
	closed   atomic.Bool
}

func startACPClient(
	ctx context.Context,
	factory CommandFactory,
	binary string,
	args []string,
	cwd string,
	permFn PermissionCallback,
	logger *slog.Logger,
) (*acpClient, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if factory == nil {
		factory = func(_ context.Context, bin string, a []string, dir string) *exec.Cmd {
			c := exec.Command(bin, a...)
			c.Dir = dir
			return c
		}
	}

	// Do not bind cmd lifetime to a single-turn context; Close() owns teardown.
	cmd := factory(context.Background(), binary, args, cwd)
	if cmd.Dir == "" && cwd != "" {
		cmd.Dir = cwd
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("agy acp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("agy acp: stdout pipe: %w", err)
	}
	stderrBuf := newRingBuffer(16 << 10)
	cmd.Stderr = stderrBuf
	cmd.WaitDelay = time.Second

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("agy acp: start %q: %w", binary, err)
	}

	c := &acpClient{
		cmd:       cmd,
		stdin:     stdin,
		stderrBuf: stderrBuf,
		logger:    logger,
		pending:   make(map[string]chan rpcWireMessage),
		permFn:    permFn,
		waitDone:  make(chan struct{}),
	}

	go func() {
		c.waitErr = cmd.Wait()
		close(c.waitDone)
		c.failAllPending()
	}()

	go c.readLoop(stdout)

	if err := c.Initialize(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func (c *acpClient) IsAlive() bool {
	if c.closed.Load() {
		return false
	}
	select {
	case <-c.waitDone:
		return false
	default:
		return true
	}
}

func (c *acpClient) Close() error {
	if c.closed.Swap(true) {
		<-c.waitDone
		return c.waitErr
	}

	_ = c.stdin.Close()

	select {
	case <-c.waitDone:
		return c.waitErr
	case <-time.After(1 * time.Second):
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		<-c.waitDone
		return c.waitErr
	}
}

func (c *acpClient) Initialize(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo": map[string]any{
			"name":    "wxagd",
			"version": "0.1.0",
		},
	}
	var res json.RawMessage
	return c.call(ctx, "initialize", params, &res)
}

func (c *acpClient) SessionNew(ctx context.Context, cwd string, mcpServers []runtime.MCPServerSpec, systemPromptAppend string) (string, error) {
	params := map[string]any{
		"cwd":        cwd,
		"mcpServers": encodeMCPServers(mcpServers),
	}
	if strings.TrimSpace(systemPromptAppend) != "" {
		params["_meta"] = map[string]any{
			"antigravity": map[string]any{
				"systemPrompt": map[string]any{
					"append": systemPromptAppend,
				},
			},
		}
	}

	var result struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call(ctx, "session/new", params, &result); err != nil {
		return "", err
	}
	if strings.TrimSpace(result.SessionID) == "" {
		return "", fmt.Errorf("agy acp: session/new returned empty sessionId")
	}
	return result.SessionID, nil
}

func (c *acpClient) SessionLoad(ctx context.Context, sessionID, cwd string, mcpServers []runtime.MCPServerSpec) error {
	params := map[string]any{
		"sessionId":  sessionID,
		"cwd":        cwd,
		"mcpServers": encodeMCPServers(mcpServers),
	}
	var res json.RawMessage
	return c.call(ctx, "session/load", params, &res)
}

func (c *acpClient) SessionSetModel(ctx context.Context, sessionID, modelID string) error {
	params := map[string]any{
		"sessionId": sessionID,
		"modelId":   modelID,
	}
	var res json.RawMessage
	return c.call(ctx, "session/set_model", params, &res)
}

func (c *acpClient) SessionPrompt(ctx context.Context, sessionID, text string, images []runtime.ImageInput, audio []runtime.AudioInput, onUpdate UpdateCallback) (string, runtime.UsageInfo, error) {
	blocks := make([]acpPromptBlock, 0, 1+len(images)+len(audio))
	if text != "" {
		blocks = append(blocks, acpPromptBlock{
			Type: "text",
			Text: text,
		})
	}
	for _, img := range images {
		mime := strings.TrimSpace(img.MimeType)
		if mime == "" {
			mime = "image/png"
		}
		blocks = append(blocks, acpPromptBlock{
			Type:     "image",
			MimeType: mime,
			Data:     base64.StdEncoding.EncodeToString(img.Data),
		})
	}
	for _, aud := range audio {
		mime := strings.TrimSpace(aud.MimeType)
		if mime == "" {
			mime = "audio/wav"
		}
		blocks = append(blocks, acpPromptBlock{
			Type:     "audio",
			MimeType: mime,
			Data:     base64.StdEncoding.EncodeToString(aud.Data),
		})
	}

	// On cancellation a stream update can still be in flight. Serialize it
	// with the final snapshot, including tool counters observed by the caller.
	var snapshots sync.Mutex
	var finished bool
	var latestUsage runtime.UsageInfo
	c.setUpdateHandler(func(u SessionUpdate) {
		snapshots.Lock()
		defer snapshots.Unlock()
		if finished {
			return
		}
		if u.SessionID != "" && u.SessionID != sessionID {
			return
		}
		if u.Usage != nil {
			latestUsage = *u.Usage
		}
		if onUpdate != nil {
			onUpdate(u)
		}
	})
	defer c.setUpdateHandler(nil)

	params := map[string]any{
		"sessionId": sessionID,
		"prompt":    blocks,
	}
	var result struct {
		StopReason string             `json:"stopReason"`
		Usage      *runtime.UsageInfo `json:"usage,omitempty"`
	}
	err := c.call(ctx, "session/prompt", params, &result)
	snapshots.Lock()
	defer snapshots.Unlock()
	finished = true
	if err != nil {
		return "", latestUsage, err
	}
	if result.Usage != nil {
		latestUsage = *result.Usage
	}
	return result.StopReason, latestUsage, nil
}

func (c *acpClient) SessionCancel(ctx context.Context, sessionID string) error {
	params := map[string]any{"sessionId": sessionID}
	var res json.RawMessage
	return c.call(ctx, "session/cancel", params, &res)
}

func (c *acpClient) SessionClose(ctx context.Context, sessionID string) error {
	params := map[string]any{"sessionId": sessionID}
	var res json.RawMessage
	return c.call(ctx, "session/close", params, &res)
}

func (c *acpClient) setUpdateHandler(fn UpdateCallback) {
	c.updateMu.Lock()
	c.onUpdate = fn
	c.updateMu.Unlock()
}

func (c *acpClient) call(ctx context.Context, method string, params any, out any) error {
	if !c.IsAlive() {
		return fmt.Errorf("%w: %s", runtime.ErrProcessExited, c.stderrBuf.String())
	}

	idNum := c.nextID.Add(1)
	idKey := strconv.FormatInt(idNum, 10)
	rawID := json.RawMessage(idKey)

	rawParams, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("agy acp: marshal %s params: %w", method, err)
	}

	ch := make(chan rpcWireMessage, 1)
	c.pendingMu.Lock()
	if !c.IsAlive() {
		c.pendingMu.Unlock()
		return fmt.Errorf("%w: %s", runtime.ErrProcessExited, c.stderrBuf.String())
	}
	c.pending[idKey] = ch
	c.pendingMu.Unlock()

	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, idKey)
		c.pendingMu.Unlock()
	}()

	if err := ctx.Err(); err != nil {
		return err
	}
	// The OS pipe can block before the RPC response select is reached.
	stop := context.AfterFunc(ctx, func() { _ = c.cmd.Process.Kill(); _ = c.stdin.Close() })
	err = c.writeMessage(rpcWireMessage{
		JSONRPC: "2.0", ID: rawID,
		Method: method,
		Params: rawParams,
	})
	stop()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return fmt.Errorf("%w: %s", runtime.ErrProcessExited, c.stderrBuf.String())
		}
		if resp.Error != nil {
			return classifyRPCError(resp.Error)
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("agy acp: decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *acpClient) writeMessage(msg rpcWireMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return runtime.ErrProcessExited
	}
	_, err = c.stdin.Write(data)
	if err != nil {
		return fmt.Errorf("%w: write stdin: %v", runtime.ErrProcessExited, err)
	}
	return nil
}

func (c *acpClient) readLoop(stdout io.Reader) {
	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			c.handleLine(trimmed)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !c.closed.Load() {
				c.logger.Warn("agy acp stdout read ended", "error", err)
			}
			return
		}
	}
}

func (c *acpClient) handleLine(line []byte) {
	var msg rpcWireMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		c.logger.Warn("agy acp received malformed json line", "error", err)
		return
	}

	// Server-initiated request (has both method and id)
	if msg.Method != "" && len(msg.ID) > 0 && string(msg.ID) != "null" {
		if msg.Method == "session/request_permission" {
			go c.handlePermissionRequest(msg.ID, msg.Params)
			return
		}
		_ = c.writeMessage(rpcWireMessage{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Error:   &rpcWireError{Code: -32601, Message: fmt.Sprintf("unsupported client method %q", msg.Method)},
		})
		return
	}

	// Server notification
	if msg.Method != "" {
		if msg.Method == "session/update" {
			c.dispatchSessionUpdate(msg.Params)
		}
		return
	}

	// Response to a client request
	if len(msg.ID) > 0 && string(msg.ID) != "null" {
		idKey := normalizeIDKey(msg.ID)
		c.pendingMu.Lock()
		ch, ok := c.pending[idKey]
		if ok {
			delete(c.pending, idKey)
		}
		c.pendingMu.Unlock()
		if ok {
			ch <- msg
			close(ch)
		}
	}
}

func (c *acpClient) handlePermissionRequest(rawID json.RawMessage, rawParams json.RawMessage) {
	var params PermissionParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		c.logger.Warn("invalid ACP permission request")
		_ = c.writeMessage(rpcWireMessage{
			JSONRPC: "2.0",
			ID:      rawID,
			Error:   &rpcWireError{Code: -32602, Message: "invalid permission request params"},
		})
		return
	}

	allowed := false
	if c.permFn != nil {
		allowed = c.permFn(context.Background(), params)
	}

	outcome := map[string]string{"outcome": "cancelled"}
	if id := pickPermissionOption(params.Options, allowed); id != "" {
		outcome = map[string]string{"outcome": "selected", "optionId": id}
	}
	resBytes, _ := json.Marshal(map[string]any{"outcome": outcome})
	if err := c.writeMessage(rpcWireMessage{JSONRPC: "2.0", ID: rawID, Result: resBytes}); err != nil {
		c.logger.Warn("ACP permission response write failed")
	}
}

func (c *acpClient) dispatchSessionUpdate(rawParams json.RawMessage) {
	c.updateMu.RLock()
	fn := c.onUpdate
	c.updateMu.RUnlock()
	if fn == nil {
		return
	}

	var envelope struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content,omitempty"`
			ToolCallID string             `json:"toolCallId,omitempty"`
			Name       string             `json:"name,omitempty"`
			Title      string             `json:"title,omitempty"`
			Kind       string             `json:"kind,omitempty"`
			Status     string             `json:"status,omitempty"`
			Usage      *runtime.UsageInfo `json:"usage,omitempty"`
			Meta       *struct {
				Antigravity *struct {
					TurnUsage *runtime.UsageInfo `json:"turnUsage,omitempty"`
				} `json:"antigravity,omitempty"`
			} `json:"_meta,omitempty"`
		} `json:"update"`
	}
	if err := json.Unmarshal(rawParams, &envelope); err != nil {
		return
	}

	u := SessionUpdate{
		SessionID: envelope.SessionID,
		Type:      envelope.Update.SessionUpdate,
	}
	if envelope.Update.Content != nil && envelope.Update.Content.Type == "text" {
		u.Text = envelope.Update.Content.Text
	}
	if envelope.Update.ToolCallID != "" || envelope.Update.Name != "" || envelope.Update.Title != "" {
		u.ToolName = envelope.Update.Name
		name := envelope.Update.Name
		if name == "" {
			name = envelope.Update.Title
		}
		u.Tool = &runtime.ToolCallSummary{
			ID:     envelope.Update.ToolCallID,
			Name:   name,
			Kind:   envelope.Update.Kind,
			Status: envelope.Update.Status,
		}
	}
	if envelope.Update.Meta != nil && envelope.Update.Meta.Antigravity != nil && envelope.Update.Meta.Antigravity.TurnUsage != nil {
		u.Usage = envelope.Update.Meta.Antigravity.TurnUsage
	} else if envelope.Update.Usage != nil {
		u.Usage = envelope.Update.Usage
	}

	fn(u)
}

func (c *acpClient) failAllPending() {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	for k, ch := range c.pending {
		close(ch)
		delete(c.pending, k)
	}
}

func normalizeIDKey(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return "s:" + s
	}
	return trimmed
}

func pickPermissionOption(opts []PermissionOption, allowed bool) string {
	// A persistent choice could outlive the sender in a shared group session.
	kind := "reject_once"
	if allowed {
		kind = "allow_once"
	}
	for _, o := range opts {
		if o.Kind == kind && o.OptionID != "" {
			return o.OptionID
		}
	}
	return ""
}

func encodeMCPServers(servers []runtime.MCPServerSpec) []map[string]any {
	out := make([]map[string]any, 0, len(servers))
	for _, s := range servers {
		headers := make([]map[string]string, 0, len(s.Headers))
		for k, v := range s.Headers {
			headers = append(headers, map[string]string{"name": k, "value": v})
		}
		out = append(out, map[string]any{
			"name":    s.Name,
			"type":    "http",
			"url":     s.URL,
			"headers": headers,
		})
	}
	return out
}

func classifyRPCError(err *rpcWireError) error {
	lower := strings.ToLower(err.Message)
	// Some ACP servers also use the generic -32000 code for capacity errors.
	// Do not propagate raw upstream error text into logs or API responses.
	if strings.Contains(lower, "quota") || strings.Contains(lower, "resource_exhausted") || strings.Contains(lower, "resource exhausted") {
		return runtime.ErrQuotaExceeded
	}
	if err.Code == 429 || strings.Contains(lower, "rate limit") || strings.Contains(lower, "rate_limit") || strings.Contains(lower, "too many requests") || strings.Contains(lower, "http 429") || strings.HasPrefix(lower, "429") {
		return fmt.Errorf("%w: %w", runtime.ErrQuotaExceeded, errRateLimit)
	}
	if err.Code == -32000 || strings.Contains(lower, "authentication required") || strings.Contains(lower, "not authenticated") {
		return fmt.Errorf("%w: %s", runtime.ErrAuthRequired, err.Message)
	}
	return err
}
