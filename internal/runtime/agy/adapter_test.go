package agy

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

// TestHelperACPServer runs as an isolated child subprocess speaking ACP JSON-RPC
// 2.0 over stdin/stdout when WXAGD_FAKE_ACP=1.
func TestHelperACPServer(t *testing.T) {
	if os.Getenv("WXAGD_FAKE_ACP") != "1" {
		return
	}

	mode := os.Getenv("WXAGD_FAKE_ACP_MODE")
	argsLog := os.Getenv("WXAGD_FAKE_ACP_ARGS_LOG")
	if argsLog != "" {
		_ = os.WriteFile(argsLog, []byte(strings.Join(os.Args[1:], "\n")), 0o600)
	}

	reader := bufio.NewReaderSize(os.Stdin, 64*1024)
	var writeMu sync.Mutex
	send := func(v any) {
		b, _ := json.Marshal(v)
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		writeMu.Unlock()
	}

	turnCount := 0
	currentSID := "fake-sid-1"
	loaded := false
	var model string
	var modelSets int

	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}

		var msg rpcWireMessage
		if err := json.Unmarshal([]byte(trimmed), &msg); err != nil {
			continue
		}

		switch msg.Method {
		case "initialize":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"loadSession": true,
					},
				},
			})

			if mode == "blocked_stdin" {
				time.Sleep(20 * time.Second)
			}
		case "session/new":
			if mode == "auth_required" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"error":   map[string]any{"code": -32000, "message": "Authentication required"},
				})
				continue
			}
			turnCount = 0
			currentSID = fmt.Sprintf("fake-sid-%d", time.Now().UnixNano())
			if mode == "stable_sid" {
				currentSID = "stable-sid-1"
			}
			var p struct {
				Meta map[string]any `json:"_meta"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if mode == "sticker" {
				meta := fmt.Sprint(p.Meta["antigravity"])
				for _, part := range []string{"custom-analysis", "JSON object", "开心, 亲密, 悲伤, 生气, 惊讶, 搞怪, 日常, 其他"} {
					if strings.Count(meta, part) != 1 {
						t.Fatalf("missing or repeated %q in %s", part, meta)
					}
				}
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"sessionId": currentSID,
				},
			})

		case "session/load":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if mode == "fail_load" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"error":   map[string]any{"code": -32002, "message": "session file missing"},
				})
				continue
			}
			currentSID = p.SessionID
			loaded = true
			model = "cli-default"
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"sessionId": currentSID},
			})

		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			model = p.ModelID
			modelSets++
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{},
			})

		case "session/prompt":
			if mode == "usage_export" {
				p := filepath.Join(os.Getenv("WXAGD_TEST_BRAIN"), currentSID, transcriptName)
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					os.Exit(4)
				}
				f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					os.Exit(5)
				}
				fmt.Fprintf(f, `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":%d,"input_tokens":10,"output_tokens":5,"cache_read_tokens":0}`+"\n", turnCount)
				f.Close()
			}
			if mode == "quota" {
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32000, "message": "quota exhausted: private upstream detail"}})
				continue
			}
			if mode == "hang_prompt" {
				// Sleep longer than test turn timeout to verify cancellation & kill.
				time.Sleep(10 * time.Second)
				continue
			}
			turnCount++
			var p struct {
				SessionID string           `json:"sessionId"`
				Prompt    []acpPromptBlock `json:"prompt"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			promptText := ""
			if len(p.Prompt) > 0 {
				promptText = p.Prompt[0].Text
			}

			if mode == "cancel_second" && turnCount == 2 {
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"stopReason": "cancelled"}})
				continue
			}
			if mode == "draft_empty" || mode == "draft_cancel" {
				if mode == "draft_cancel" {
					send(map[string]any{"jsonrpc": "2.0", "id": "1", "method": "session/request_permission", "params": map[string]any{"sessionId": p.SessionID, "toolCall": map[string]any{"name": "run_command", "kind": "execute", "args": map[string]any{"input": "private-prompt"}}, "options": []map[string]string{{"optionId": "deny", "kind": "reject_once"}}}})
					b, _ := reader.ReadBytes('\n')
					if !strings.Contains(string(b), "deny") {
						os.Exit(3)
					}
				}
				stop := "end_turn"
				if mode == "draft_cancel" {
					stop = "cancelled"
				}
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"stopReason": stop}})
				continue
			}
			if mode == "permission_check" || mode == "group_permissions" {
				calls := []PermissionToolCall{
					{Name: "run_command", Kind: "execute", Args: map[string]any{"CommandLine": "id"}},
					{Name: "search_web", Kind: "fetch", Args: map[string]any{"query": "weather"}},
				}
				if mode == "group_permissions" {
					calls = append(calls,
						PermissionToolCall{Name: "call_mcp_tool", Kind: "execute", Args: map[string]any{"ServerName": "wxagd", "ToolName": "wechat_send_text"}},
						PermissionToolCall{Name: "mcp__wxagd__wechat_list_chats", Kind: "execute"},
					)
				}
				var results []string
				for i, call := range calls {
					call.ToolCallID = fmt.Sprintf("call_%d", i+1)
					id := fmt.Sprint(i + 1)
					send(map[string]any{
						"jsonrpc": "2.0", "id": id, "method": "session/request_permission",
						"params": PermissionParams{SessionID: p.SessionID, ToolCall: call, Options: []PermissionOption{
							{OptionID: "allow-always", Kind: "allow_always"},
							{OptionID: "deny-always", Kind: "reject_always"},
							{OptionID: "allow-once", Name: "Allow", Kind: "allow_once"},
							{OptionID: "deny-once", Name: "Deny", Kind: "reject_once"},
						}},
					})
					line, _ := reader.ReadBytes('\n')
					var resp rpcWireMessage
					if json.Unmarshal(line, &resp) != nil || string(resp.ID) != fmt.Sprintf("%q", id) {
						t.Fatal("bad permission response ID")
					}
					results = append(results, string(resp.Result))
				}
				reply := strings.Join(results, ";")
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": reply},
						},
					},
				})
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
				continue
			}

			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_thought_chunk",
						"content":       map[string]any{"type": "text", "text": "thinking"},
					},
				},
			})
			reply := fmt.Sprintf("sid=%s turn=%d loaded=%v model=%s sets=%d text=%s", p.SessionID, turnCount, loaded, model, modelSets, promptText)
			if mode == "sticker" && promptText == "Analyze this sticker." && len(p.Prompt) == 2 && p.Prompt[1].Type == "image" {
				b, _ := json.Marshal(map[string]string{"Description": p.Prompt[1].MimeType + ":" + p.Prompt[1].Data})
				reply = string(b)
			}
			if len(p.Prompt) == 2 && p.Prompt[1].Type == "audio" {
				reply = fmt.Sprintf("audio=%s:%s", p.Prompt[1].MimeType, p.Prompt[1].Data)
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": reply},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":  10,
						"outputTokens": 5,
						"totalTokens":  15,
					},
				},
			})

		case "session/cancel":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{},
			})

		case "session/close":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{},
			})
		}
	}
}

func fakeCommandFactory(mode, argsLog string) CommandFactory {
	return func(ctx context.Context, _ string, args []string, cwd string) *exec.Cmd {
		cmdArgs := append([]string{"-test.run=TestHelperACPServer", "--"}, args...)
		cmd := exec.CommandContext(ctx, os.Args[0], cmdArgs...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(),
			"WXAGD_FAKE_ACP=1",
			"WXAGD_FAKE_ACP_MODE="+mode,
			"WXAGD_FAKE_ACP_ARGS_LOG="+argsLog,
		)
		return cmd
	}
}

func newTestConfig(dir string) *config.Config {
	cfg := config.Default()
	cfg.Daemon.DataDir = dir
	cfg.ApplyDefaults()
	cfg.Runtime.TurnTimeout = config.Duration(5 * time.Second)
	cfg.Runtime.IdleProcessTTL = 0
	cfg.Runtime.Agy.GeminiDir = filepath.Join(dir, "admin-gemini")
	cfg.Runtime.Agy.CWD = dir
	return cfg
}

func TestParseSticker(t *testing.T) {
	for _, raw := range []string{
		"{\"description\":\"smile\",\"tags\":\"a, b\"}",
		"```json\r\n{\"Description\":\"smile\",\"Tags\":[\"a\",\"b\"],\"Disabled\":true}\r\n```",
	} {
		item, err := parseSticker(raw)
		if err != nil || item.Description != "smile" || item.Tags != "a, b" || item.Disabled {
			t.Fatal(item, err)
		}
	}
	for _, raw := range []string{"{}", "{\"Description\":\" \"}", "{\"Description\":\"x\"} trailing", "{\"Description\":\"x\",\"Tags\":42}"} {
		if _, err := parseSticker(raw); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestStickerOriginalBytes(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	cfg.Prompts.StickerAnalysis = "custom-analysis"
	a := NewAdapter(Options{Config: func() *config.Config { return cfg }, CommandFactory: fakeCommandFactory("sticker", "")})
	defer a.Close()
	for mime, raw := range map[string]string{"image/gif": "GIF89a-original", "image/png": "\x89PNG\r\n\x1a\n-original"} {
		item, err := a.DescribeSticker(t.Context(), "", []byte(raw))
		if err != nil || item.Description != mime+":"+base64.StdEncoding.EncodeToString([]byte(raw)) {
			t.Fatal(mime, item.Description, err)
		}
	}
}

func TestAgySendsAudioPromptBlock(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	a := NewAdapter(Options{Config: func() *config.Config { return cfg }, CommandFactory: fakeCommandFactory("stable_sid", "")})
	defer a.Close()

	spec := runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "voice-user", Admin: true},
		ChatID:          "voice-chat",
		SystemPrompt:    "persona",
	}
	audio := []byte("RIFFfakewav")
	res, err := a.RunTurn(t.Context(), spec, runtime.PromptInput{
		Text:  "[Voice（2秒）]",
		Audio: []runtime.AudioInput{{MimeType: "audio/wav", Data: audio}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "audio=audio/wav:" + base64.StdEncoding.EncodeToString(audio)
	if !strings.Contains(res.Text, want) {
		t.Fatalf("expected audio prompt block %q, got %q", want, res.Text)
	}
}

func TestAgyPromptHashSkipsUnchangedReload(t *testing.T) {
	ctx := context.Background()
	cfg := newTestConfig(t.TempDir())
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	newAdapter := func() *Adapter {
		return NewAdapter(Options{
			Config:         func() *config.Config { return cfg },
			Store:          st,
			Policy:         runtime.NewPolicyEngine(cfg.Security, st),
			Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
			CommandFactory: fakeCommandFactory("stable_sid", ""),
		})
	}
	spec := runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "u", Admin: false},
		ChatID:          "hashchat",
		SystemPrompt:    "persona",
	}

	a1 := newAdapter()
	if _, err := a1.RunTurn(ctx, spec, runtime.PromptInput{Text: "one"}, nil); err != nil {
		t.Fatal(err)
	}
	_ = a1.Close()

	a2 := newAdapter()
	res, err := a2.RunTurn(ctx, spec, runtime.PromptInput{Text: "two"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Text, "[System update]") || strings.Contains(res.Text, "persona") ||
		!strings.Contains(res.Text, "loaded=true") || !strings.Contains(res.Text, "text=two") {
		t.Fatalf("unchanged prompt should not be re-injected on load: %+v", res)
	}

	spec.SystemPrompt = "fresh persona"
	res, err = a2.RunTurn(ctx, spec, runtime.PromptInput{Text: "three"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "[System update]") || !strings.Contains(res.Text, "fresh persona") {
		t.Fatalf("changed prompt must be injected once: %+v", res)
	}
	_ = a2.Close()

	a3 := newAdapter()
	res, err = a3.RunTurn(ctx, spec, runtime.PromptInput{Text: "four"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Text, "[System update]") || strings.Contains(res.Text, "fresh persona") ||
		!strings.Contains(res.Text, "loaded=true") || !strings.Contains(res.Text, "text=four") {
		t.Fatalf("persisted prompt hash should skip injection after reload: %+v", res)
	}
	_ = a3.Close()
	cs, err := st.GetChatSession(ctx, "native", "hashchat")
	if err != nil || cs.PromptHash != promptDigest("fresh persona") {
		t.Fatalf("unexpected persisted prompt hash: %+v err=%v", cs, err)
	}

	// A session saved before the prompt_hash migration has an empty hash and
	// receives the full prompt once; the new hash is then persisted.
	if err := st.UpsertChatSession(ctx, store.ChatSession{
		Channel: "native", ChatID: "oldchat", Engine: "agy",
		AgentSessionID: "stable-sid-1",
	}); err != nil {
		t.Fatal(err)
	}
	oldSpec := spec
	oldSpec.ChatID = "oldchat"
	a4 := newAdapter()
	res, err = a4.RunTurn(ctx, oldSpec, runtime.PromptInput{Text: "old"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "[System update]") || !strings.Contains(res.Text, "fresh persona") {
		t.Fatalf("pre-migration session must receive prompt once: %+v", res)
	}
	_ = a4.Close()
	if cs, err := st.GetChatSession(ctx, "native", "oldchat"); err != nil || cs.PromptHash != promptDigest("fresh persona") {
		t.Fatalf("expected migrated session hash to persist, got %+v err=%v", cs, err)
	}
}

func TestEphemeralTurnsPreserveChatSession(t *testing.T) {
	ctx := t.Context()
	cfg := newTestConfig(t.TempDir())
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	capture := &usageCapture{}
	t.Setenv("WXAGD_TEST_BRAIN", filepath.Join(cfg.Runtime.Agy.GeminiDir, cfg.Runtime.Agy.AppDataDir, "brain"))
	a := NewAdapter(Options{Usage: capture, Config: func() *config.Config { return cfg }, Store: st, CommandFactory: fakeCommandFactory("usage_export", "")})
	defer a.Close()
	chat := runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "friend"}
	run := func(spec runtime.SessionSpec) runtime.TurnResult {
		t.Helper()
		res, err := a.RunTurn(ctx, spec, runtime.PromptInput{Text: "hello"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := run(chat)
	task := chat
	task.Ephemeral = true
	task.Purpose = "scheduled"
	var output string
	task.SetOutputDir = func(dir string) {
		output = dir
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{first.SessionID: true}
	for range 2 {
		res := run(task)
		if seen[res.SessionID] || !strings.Contains(res.Text, "turn=1 loaded=false") {
			t.Fatalf("expected a fresh session: %+v", res)
		}
		seen[res.SessionID] = true
		record := capture.rows[len(capture.rows)-1]
		if len(record.Steps) != 1 || record.Quality != "matched" || record.Session != res.SessionID || record.Total == nil || *record.Total != 15 {
			t.Fatalf("usage before cleanup: %+v", record)
		}
		if _, err := os.Stat(output); filepath.Base(output) != res.SessionID || !os.IsNotExist(err) {
			t.Fatalf("temporary output not cleaned: %q, %v", output, err)
		}
		if cs, err := st.GetChatSession(ctx, chat.Channel, chat.ChatID); err != nil || cs.AgentSessionID != first.SessionID {
			t.Fatalf("chat mapping changed: %+v, %v", cs, err)
		}
	}
	cancelled := task
	cancelled.Purpose = "test-cancel"
	cancelled.SetOutputDir = func(dir string) {
		task.SetOutputDir(dir)
		if err := a.CancelTurn(ctx, chat.Channel, chat.ChatID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.RunTurn(ctx, cancelled, runtime.PromptInput{Text: "cancel"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected temporary turn cancellation, got %v", err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("cancelled output not cleaned: %v", err)
	}
	if res := run(chat); res.SessionID != first.SessionID || !strings.Contains(res.Text, "turn=2 loaded=false") {
		t.Fatalf("warm chat interrupted: %+v", res)
	}
	for _, row := range a.Monitor().Usage {
		if row.Purpose == "scheduled" && row.Calls == 2 && row.Reused == 0 {
			return
		}
	}
	t.Fatalf("unexpected usage: %+v", a.Monitor().Usage)
}

func TestAgyCLIArgsIsolationReuseLoadAndReset(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	cfg.Runtime.Agy.DefaultModel = "helium-low"

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	argsLog := filepath.Join(dir, "args.log")
	adapter := NewAdapter(Options{
		Config:         func() *config.Config { return cfg },
		Store:          st,
		Policy:         runtime.NewPolicyEngine(cfg.Security, st),
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		CommandFactory: fakeCommandFactory("stable_sid", argsLog),
	})
	defer adapter.Close()

	// 1. A public first turn uses the shared CLI flags and live permission callback.
	spec := runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "friend1", Admin: false},
		ChatID:          "friend1",
		SystemPrompt:    "persona",
	}
	var previousKeys []string
	releases := 0
	spec.BindMCP = func(previous string) (string, runtime.MCPServerSpec, func(), error) {
		previousKeys = append(previousKeys, previous)
		return "test-key", runtime.MCPServerSpec{Name: "wxagd", URL: "http://127.0.0.1/mcp/test-key"}, func() { releases++ }, nil
	}
	res1, err := adapter.RunTurn(ctx, spec, runtime.PromptInput{Text: "hello"}, nil)
	if err != nil {
		t.Fatalf("RunTurn #1 failed: %v", err)
	}
	if !strings.Contains(res1.Text, "turn=1") || res1.SessionID != "stable-sid-1" {
		t.Fatalf("unexpected Turn #1 result: %+v", res1)
	}

	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	argsStr := string(rawArgs)
	if !strings.Contains(argsStr, "--app-data-dir\nantigravity-cli") ||
		!strings.Contains(argsStr, "--include-default-customizations=true") ||
		!strings.Contains(argsStr, "--gemini-dir") {
		t.Fatalf("unexpected agy CLI args:\n%s", argsStr)
	}

	// 2. Second turn reuses warm process & session (turn=2).
	spec.SystemPrompt = "updated persona"
	res2, err := adapter.RunTurn(ctx, spec, runtime.PromptInput{Text: "again"}, nil)
	if err != nil {
		t.Fatalf("RunTurn #2 failed: %v", err)
	}
	if !strings.Contains(res2.Text, "model=helium-low sets=1") || !strings.Contains(res2.Text, spec.SystemPrompt) || !strings.Contains(res2.Text, "turn=2") || res2.SessionID != res1.SessionID {
		t.Fatalf("expected warm session reuse, got %+v", res2)
	}

	// 3. Simulate process restart / idle eviction -> new Adapter recovers via session/load.
	_ = adapter.Close()
	adapter2 := NewAdapter(Options{
		Config:         func() *config.Config { return cfg },
		Store:          st,
		Policy:         runtime.NewPolicyEngine(cfg.Security, st),
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		CommandFactory: fakeCommandFactory("stable_sid", ""),
	})
	defer adapter2.Close()

	res3, err := adapter2.RunTurn(ctx, spec, runtime.PromptInput{Text: "resumed"}, nil)
	if err != nil {
		t.Fatalf("RunTurn #3 (session/load) failed: %v", err)
	}
	if len(previousKeys) != 3 || previousKeys[0] != "" || previousKeys[1] != "test-key" || previousKeys[2] != "" || releases != 3 {
		t.Fatalf("incorrect MCP lifecycle: %v, releases=%d", previousKeys, releases)
	}
	if strings.Contains(res3.Text, spec.SystemPrompt) || strings.Contains(res3.Text, "[System update]") ||
		!strings.Contains(res3.Text, "text=resumed") || !strings.Contains(res3.Text, "loaded=true") || res3.SessionID != "stable-sid-1" {
		t.Fatalf("expected session/load recovery, got %+v", res3)
	}
	if !strings.Contains(res3.Text, "model=helium-low sets=1") {
		t.Fatalf("expected configured model before first resumed prompt, got %q", res3.Text)
	}
	if cs, err := st.GetChatSession(ctx, "native", "friend1"); err != nil || cs.PromptHash != promptDigest(spec.SystemPrompt) {
		t.Fatalf("expected persisted prompt hash, got %+v err=%v", cs, err)
	}

	// 4. Create fake session cache files and verify ResetSession deletes them & DB row.
	baseCache := filepath.Join(cfg.Runtime.Agy.GeminiDir, cfg.Runtime.Agy.AppDataDir)
	convFile := filepath.Join(baseCache, "conversations", "stable-sid-1.db")
	brainDir := filepath.Join(baseCache, "brain", "stable-sid-1")
	_ = os.MkdirAll(filepath.Dir(convFile), 0o750)
	_ = os.MkdirAll(brainDir, 0o750)
	_ = os.WriteFile(convFile, []byte("db"), 0o600)
	_ = os.WriteFile(filepath.Join(brainDir, "note.md"), []byte("brain"), 0o600)

	if err := adapter2.ResetSession(ctx, "native", "friend1"); err != nil {
		t.Fatalf("ResetSession failed: %v", err)
	}
	if _, err := st.GetChatSession(ctx, "native", "friend1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected chat session deleted from store, got err=%v", err)
	}
	if _, err := os.Stat(convFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected conversations db cleaned up, err=%v", err)
	}
	if _, err := os.Stat(brainDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected brain dir cleaned up, err=%v", err)
	}
}

func TestAgyPermissionStringIDAndPolicyAudit(t *testing.T) {
	for _, allow := range []bool{false, true} {
		if id := pickPermissionOption([]PermissionOption{{Kind: "allow_always", OptionID: "a"}, {Kind: "reject_always", OptionID: "b"}}, allow); id != "" {
			t.Fatal("persistent permission selected", id)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	cfg := newTestConfig(dir)

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	argsLog := filepath.Join(dir, "admin-args.log")
	adapter := NewAdapter(Options{
		Config:         func() *config.Config { return cfg },
		Store:          st,
		Policy:         runtime.NewPolicyEngine(cfg.Security, st),
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		CommandFactory: fakeCommandFactory("permission_check", argsLog),
	})
	defer adapter.Close()

	res, err := adapter.RunTurn(ctx, runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "friend1", Admin: false},
		ChatID:          "friend1",
	}, runtime.PromptInput{Text: "check"}, nil)
	if err != nil {
		t.Fatalf("RunTurn permission_check failed: %v", err)
	}
	if !strings.Contains(res.Text, `"optionId":"deny-once"`) || !strings.Contains(res.Text, `"optionId":"allow-once"`) {
		t.Fatalf("expected run_command denied and search_web allowed, got %q", res.Text)
	}

	denied, _ := st.ListAuditLogs(ctx, 10, "denied")
	allowed, _ := st.ListAuditLogs(ctx, 10, "allowed")
	if len(denied) != 1 || denied[0].ToolName != "run_command" {
		t.Fatalf("expected denied audit for run_command, got %+v", denied)
	}
	if len(allowed) != 1 || allowed[0].ToolName != "search_web" {
		t.Fatalf("expected allowed audit for search_web, got %+v", allowed)
	}

	// Also verify the administrator turn launches with default customizations.
	if _, err := adapter.RunTurn(ctx, runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "admin", Admin: true},
		ChatID:          "adminDM",
	}, runtime.PromptInput{Text: "admin"}, nil); err != nil {
		t.Fatalf("admin RunTurn failed: %v", err)
	}
	rawAdminArgs, _ := os.ReadFile(argsLog)
	if !strings.Contains(string(rawAdminArgs), "--include-default-customizations=true") ||
		strings.Contains(string(rawAdminArgs), "--dangerously-skip-permissions") {
		t.Fatalf("unexpected admin CLI args:\n%s", string(rawAdminArgs))
	}
}

func TestAgyColdStartFallbackTimeoutAndAuthRequired(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := newTestConfig(dir)

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Seed existing broken session + chat log history for cold-start recovery.
	_ = st.UpsertChatSession(ctx, store.ChatSession{
		Channel: "native", ChatID: "chatR", Engine: "agy",
		AgentSessionID: "broken-sid",
	})
	_, _ = st.AppendChatLog(ctx, store.ChatLog{
		Channel: "native", ChatID: "chatR", SenderID: "u1", SenderName: "Bob",
		Direction: "incoming", Content: "earlier question",
	})

	adapterFailLoad := NewAdapter(Options{
		Config:         func() *config.Config { return cfg },
		Store:          st,
		Policy:         runtime.NewPolicyEngine(cfg.Security, st),
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		CommandFactory: fakeCommandFactory("fail_load", ""),
	})
	defer adapterFailLoad.Close()

	res, err := adapterFailLoad.RunTurn(ctx, runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "u1", Admin: false},
		ChatID:          "chatR",
	}, runtime.PromptInput{Text: "follow up", RecoverText: func(logs []store.ChatLog) string { return runtime.FormatColdStartHistory(logs) + "\nmerged follow up" }}, nil)
	if err != nil {
		t.Fatalf("expected cold-start fallback to succeed, got %v", err)
	}
	if strings.Count(res.Text, "Bob: earlier question") != 1 || !strings.Contains(res.Text, "merged follow up") {
		t.Fatalf("expected cold-start history injected on session/load failure, got %q", res.Text)
	}

	// Timeout cancellation kills hung process cleanly without hanging.
	cfgTimeout := newTestConfig(dir)
	cfgTimeout.Runtime.TurnTimeout = config.Duration(250 * time.Millisecond)
	adapterHang := NewAdapter(Options{
		Config:         func() *config.Config { return cfgTimeout },
		Store:          st,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		CommandFactory: fakeCommandFactory("hang_prompt", ""),
	})
	defer adapterHang.Close()

	start := time.Now()
	_, err = adapterHang.RunTurn(ctx, runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "u1", Admin: false},
		ChatID:          "chatHang",
	}, runtime.PromptInput{Text: "hang"}, nil)
	if !errors.Is(err, runtime.ErrTurnTimeout) {
		t.Fatalf("expected ErrTurnTimeout, got %v", err)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("timeout teardown took too long: %v", time.Since(start))
	}

	// -32000 Authentication required maps to runtime.ErrAuthRequired.
	adapterAuth := NewAdapter(Options{
		Config:         func() *config.Config { return cfg },
		Store:          st,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		CommandFactory: fakeCommandFactory("auth_required", ""),
	})
	defer adapterAuth.Close()

	_, err = adapterAuth.RunTurn(ctx, runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "u1", Admin: false},
		ChatID:          "chatAuth",
	}, runtime.PromptInput{Text: "hi"}, nil)
	if !errors.Is(err, runtime.ErrAuthRequired) {
		t.Fatalf("expected ErrAuthRequired, got %v", err)
	}
}

func TestBlockedACPWriteHonorsDeadline(t *testing.T) {
	client, err := startACPClient(t.Context(), fakeCommandFactory("blocked_stdin", ""), "agy", nil, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = client.call(ctx, "session/prompt", strings.Repeat("x", 2<<20), nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("blocked write: %v (%s)", err, time.Since(start))
	}
}

func TestGroupPermissionChangesWithoutChangingSession(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	cfg.Admins.NativeIDs = []string{"owner"}
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := NewAdapter(Options{Config: func() *config.Config { return cfg }, Store: db, Policy: runtime.NewPolicyEngine(cfg.Security, db), CommandFactory: fakeCommandFactory("group_permissions", "")})
	defer a.Close()
	server := mcp.NewServer(mcp.ServerOptions{})
	var sid string
	var process *managedProc
	for _, sender := range []string{"friend", "owner", "other", "friend"} {
		spec := runtime.SessionSpec{
			TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: sender, Admin: runtime.IsAdmin(cfg.Admins, "native", sender, true)},
			ChatID:          "room@chatroom",
			Valid:           func() bool { return true },
		}
		spec.BindMCP = server.BindTurn(mcp.SessionBinding{
			TurnPermissions: spec.TurnPermissions, ChatID: spec.ChatID, Valid: spec.Valid,
			Capabilities: mcp.Capabilities{SendText: sender != "other", ListChats: true},
		})
		result, err := a.RunTurn(t.Context(), spec, runtime.PromptInput{Text: "check"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		results := strings.Split(result.Text, ";")
		want := []bool{spec.Admin, true, sender != "other", spec.Admin}
		if len(results) != len(want) {
			t.Fatal(sender, result.Text)
		}
		for i, allow := range want {
			if strings.Contains(results[i], "allow-once") != allow || strings.Contains(results[i], "deny-once") == allow {
				t.Fatal(sender, i, results[i])
			}
		}
		stored, err := db.GetChatSession(t.Context(), spec.Channel, spec.ChatID)
		if err != nil {
			t.Fatal(stored, err)
		}
		mp := a.processes[chatKey(spec.Channel, spec.ChatID)]
		if sid == "" {
			sid = result.SessionID
			process = mp
		}
		if sid == "" || result.SessionID != sid || stored.AgentSessionID != sid || mp != process || mp.active.Load() != nil || len(a.processes) != 1 {
			t.Fatal("group session was replaced or retained authority")
		}
	}
}

func TestDraftIncidents(t *testing.T) {
	for _, mode := range []string{"draft_cancel", "draft_empty"} {
		t.Run(mode, func(t *testing.T) {
			cfg := newTestConfig(t.TempDir())
			db, err := store.Open(t.Context(), ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			a := NewAdapter(Options{Config: func() *config.Config { return cfg }, Store: db, CommandFactory: fakeCommandFactory(mode, "")})
			defer a.Close()
			spec := runtime.SessionSpec{
				TurnPermissions: runtime.TurnPermissions{DraftOnly: true},
				ModelID:         "test",
				TraceID:         "trial",
				Valid:           func() bool { return true },
				BindMCP: func(string) (string, runtime.MCPServerSpec, func(), error) {
					return "", runtime.MCPServerSpec{}, func() {}, nil
				},
			}
			_, err = a.Draft(t.Context(), spec, "private-prompt")
			if err == nil || a.Monitor().Failures != 1 {
				t.Fatalf("draft result: %v", err)
			}
			rows, err := db.Incidents(t.Context(), 0, "draft", "test", "")
			if err != nil || len(rows) == 0 || rows[0].Trace != "trial" || strings.Contains(fmt.Sprint(rows), "private-prompt") {
				t.Fatalf("%+v %v", rows, err)
			}
			if mode == "draft_cancel" {
				if len(rows) != 2 || rows[0].Stop != "cancelled" || rows[1].Tool != "run_command" || rows[1].Reason != "draft_not_allowed" || rows[1].Trace != rows[0].Trace {
					t.Fatal(rows)
				}
			} else if rows[0].Reason != "empty_response" {
				t.Fatal(rows)
			}
		})
	}
}

func TestTitleDoesNotAuthorizeDraft(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := Adapter{store: db}
	p := PermissionParams{ToolCall: PermissionToolCall{Title: "mcp__wxagd__wechat_group_history"}}
	if a.denied("draft", "m", "trace", p, "tool_name_missing") {
		t.Fatal("display title granted access")
	}
	rows, err := db.Incidents(t.Context(), 0, "draft", "", "")
	if err != nil || len(rows) != 1 || rows[0].Reason != "tool_name_missing_title_only" || rows[0].Tool != "wechat_group_history" {
		t.Fatal(err, rows)
	}
}
