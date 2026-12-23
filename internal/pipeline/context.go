package pipeline

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func (e *Engine) scopedInput(ctx context.Context, a memory.Audience, query string, preview bool) runtime.PromptInput {
	in := runtime.PromptInput{AdminProfile: e.adminProfileContext(ctx, a.Admin && !a.Group)}
	if e.memory != nil {
		if resp, err := e.memory.Search(ctx, a.Access(), memory.SearchRequest{Preview: preview, Query: query, Limit: 5}); err == nil {
			in.MemoryItems, in.MemoryContext = memoryBudget(resp.Hits, 1600)
		}
	}
	return in
}

// composeInput keeps the operator's task separate from the destination's history.
func (e *Engine) composeInput(ctx context.Context, cfg *config.Config, a memory.Audience, account string, req ProactiveRequest) (runtime.PromptInput, error) {
	in := e.scopedInput(ctx, a, req.Prompt, req.preview)
	p := cfg.Pipeline
	batch := DebouncedBatch{TurnPermissions: runtime.TurnPermissions{Channel: req.Channel}, AccountID: account, IsGroup: a.Group, admins: cfg.Admins}
	var logs []store.ChatLog
	if e.store != nil && req.scheduled == nil && p.GroupContextLimit > 0 {
		since := time.Time{}
		if a.Group {
			since = time.Now().Add(-time.Duration(p.GroupContextMinutes) * time.Minute)
		}
		var err error
		logs, err = e.store.TargetHistory(ctx, req.Channel, account, req.ChatID, since, p.GroupContextLimit)
		if err != nil {
			return in, err
		}
	}
	task := prompt.Task(req.Prompt)
	if req.scheduled != nil {
		task = prompt.Join(cfg.Prompts.Scheduled, prompt.Text("scheduled")) + "\n" + prompt.Scheduled(req.Prompt)
	} else if req.Mode != "draft" {
		task = prompt.Join(prompt.Text("proactive"), cfg.Prompts.Proactive) + "\n" + task
	}
	attachHistory(&in, batch, nil, logs, p, task)
	in.RecoverText = recoveryText(batch, nil, logs, p, task)
	return in, nil
}

func memoryBudget(hits []memory.SearchHit, left int) ([]runtime.MemoryItem, string) {
	var items []runtime.MemoryItem
	var lines []string
	seen := map[string]bool{}
	for _, h := range hits {
		m := h.Memory
		key := strings.Join(strings.Fields(m.Content), " ")
		line := memory.FormatContextBlock([]memory.SearchHit{h})
		cost := utf8.RuneCountInString(line) + 1
		if key == "" || seen[key] || cost > left {
			continue
		}
		seen[key] = true
		left -= cost
		items = append(items, runtime.MemoryItem{Version: fmt.Sprintf("%s/%d", m.ID, m.UpdatedAt.UnixNano()), Line: line})
		lines = append(lines, line)
	}
	return items, strings.Join(lines, "\n")
}

// Automatic reply bubbles have no message ID and are already in the live
// session. Manual and tool sends carry a channel ID or a synthetic ID.
func replayOutgoing(l store.ChatLog) bool { return l.Direction == "outgoing" && l.MessageID != "" }

// Keep the current trigger even if another turn already included it as background.
func attachHistory(in *runtime.PromptInput, b DebouncedBatch, lines []string, logs []store.ChatLog, p config.PipelineConfig, task string) {
	in.HistoryAfter = func(after int64) (string, int64) {
		next := after
		var delta []store.ChatLog
		for _, l := range logs {
			if l.ID <= after {
				continue
			}
			next = max(next, l.ID)
			if after > 0 && l.Direction == "outgoing" && !replayOutgoing(l) {
				continue
			}
			delta = append(delta, l)
		}
		if len(b.Items) > 0 && b.IsGroup {
			return groupTimeline(b, lines, delta, p), next
		}
		if len(delta) == 0 {
			return task, next
		}
		return prompt.Join(groupTimeline(DebouncedBatch{TurnPermissions: runtime.TurnPermissions{Channel: b.Channel}, admins: b.admins, IsGroup: b.IsGroup}, nil, delta, p), task), next
	}
	in.Text, _ = in.HistoryAfter(0)
}

func (e *Engine) chatSystem(cfg *config.Config, ch string, admin, group bool) string {
	var voice, media bool
	if e.channels != nil {
		caps := e.channels.Capabilities(ch)
		voice = caps.SendVoice && caps.SendText && cfg.Peripherals.TTS.Enabled
		media = caps.SendImage || caps.SendFile
	}
	system := prompt.System(prompt.Join(cfg.Persona.SystemPrompt, cfg.Prompts.Style), admin, voice, media)
	if group {
		system = prompt.Join(system, prompt.Text("group"))
	}
	return system
}

func draftSystem(cfg *config.Config) string {
	p := cfg.Prompts
	return prompt.Join(cfg.Persona.SystemPrompt, p.Style, prompt.Text("memory"), prompt.Text("proactive"), p.Proactive, p.Draft, prompt.Text("draft"))
}

// adminProfileContext returns the administrator's long-term profile only for
// administrator turns. It travels with the user message so profile updates do
// not change the stable system prompt hash.
func (e *Engine) adminProfileContext(ctx context.Context, admin bool) string {
	if e.memory == nil || !admin {
		return ""
	}
	prof, err := e.memory.GetProfile(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(prof.Content)
}

func assembleBatchInput(batch DebouncedBatch) ([]string, []runtime.ImageInput, []runtime.AudioInput) {
	lines := make([]string, len(batch.Items))
	var images []runtime.ImageInput
	var audio []runtime.AudioInput

	for i, it := range batch.Items {
		var parts []string
		if it.Kind == channel.KindSticker {
			parts = append(parts, prompt.Sticker)
		}
		if q := it.Quote; q != nil && !q.Recalled && q.ImagePath != "" {
			if data, err := os.ReadFile(q.ImagePath); err == nil && len(data) > 0 {
				images = append(images, runtime.ImageInput{MimeType: http.DetectContentType(data), Data: data})
				parts = append(parts, prompt.QuotedImage)
			} else {
				parts = append(parts, prompt.QuotedImageUnavailable)
			}
		}
		if it.Quote != nil && !it.Quote.Recalled && strings.TrimSpace(it.Quote.Text) != "" {
			qSender := strings.TrimSpace(it.Quote.SenderName)
			if qSender == "" {
				qSender = it.Quote.SenderID
			}
			if batch.IsGroup && runtime.IsAdmin(batch.admins, batch.Channel, it.Quote.SenderID, true) {
				qSender = prompt.AdminMarker + qSender
			}
			parts = append(parts, prompt.Quote(qSender, it.Quote.Text))
		}
		if txt := strings.TrimSpace(it.Text); txt != "" {
			parts = append(parts, txt)
		}
		for _, att := range it.Attachments {
			if att.Kind == channel.KindImage {
				if att.LocalPath != "" {
					if data, err := os.ReadFile(att.LocalPath); err == nil && len(data) > 0 {
						images = append(images, runtime.ImageInput{
							MimeType: att.MimeType,
							Data:     data,
						})
						parts = append(parts, prompt.Image(att.LocalPath))
					}
				} else if att.DownloadErr != "" {
					parts = append(parts, prompt.ImageUnavailable)
				}
			} else if att.Kind == channel.KindFile {
				if att.LocalPath != "" {
					parts = append(parts, prompt.File(att.LocalPath))
				} else {
					parts = append(parts, prompt.FileUnavailable)
				}
			} else if att.Kind == channel.KindVoice {
				switch {
				case att.LocalPath == "":
					parts = append(parts, prompt.VoiceUnavailable)
				default:
					data, err := os.ReadFile(att.LocalPath)
					if err != nil || len(data) == 0 {
						parts = append(parts, prompt.VoiceUnreadable)
					} else if contentType := audioContentType(att.MimeType, data); contentType == "" {
						parts = append(parts, prompt.VoiceUnsupported)
					} else {
						audio = append(audio, runtime.AudioInput{MimeType: contentType, Data: data})
					}
				}
			}
		}
		lines[i] = strings.Join(parts, " ")
	}
	return lines, images, audio
}

func audioContentType(declared string, data []byte) string {
	if t := strings.TrimSpace(declared); strings.HasPrefix(strings.ToLower(t), "audio/") {
		return t
	}
	if t := http.DetectContentType(data); strings.HasPrefix(strings.ToLower(t), "audio/") {
		return t
	}
	return ""
}
