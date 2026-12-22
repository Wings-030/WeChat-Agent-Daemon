package mcp

import (
	"context"
	"errors"
	"strings"
	"time"

	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/memory"
)

type voiceGateway interface {
	SendVoice(context.Context, string, string, []byte, func() bool) (SendResult, error)
}

func (s *Server) callSendVoice(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	text := strings.TrimSpace(strArg(args, "text"))
	chat, targetErr := s.privateTarget(b, args)
	for k := range args {
		if k != "text" && k != "chat_id" {
			return nil, "invalid_arguments", errors.New("invalid voice argument")
		}
	}
	if targetErr != nil || text == "" || len(text) > 8192 || b.ChatID == "" {
		return nil, "invalid_arguments", errors.New("invalid voice request")
	}
	if !memory.SafeInput(text) {
		return nil, "credential_denied", errors.New("sensitive input")
	}
	cfg := s.config()
	c := cfg.Peripherals.TTS
	valid := func() bool {
		return ctx.Err() == nil && c.Enabled && s.config() == cfg && (b.Valid == nil || b.Valid())
	}
	denied := func() (any, string, error) { return nil, "permission_denied", errors.New("inactive voice binding") }
	fallback := func(reason string) (any, string, error) {
		if !valid() {
			return denied()
		}
		res, err := s.sendTurnText(ctx, b, SendTextRequest{ChatID: chat, Text: text})
		if err == nil {
			err = res.Check()
		}
		if err != nil {
			return nil, mapGatewayErrCode(err), err
		}
		return map[string]any{"delivery": "text", "reason": reason, "result": res}, "", nil
	}
	if !valid() {
		return denied()
	}
	sender, ok := s.gateway.(voiceGateway)
	if !ok {
		return fallback("unsupported")
	}
	speech := media.SpeechText(text, c.MaxChars)
	if speech == "" {
		return fallback("not_speakable")
	}
	if !memory.SafeInput(speech) {
		return denied()
	}
	window := memory.Window(b.Channel, cfg.Channels.Native.AccountID, chat)
	allowed, err := s.state.ReserveVoice(ctx, window, time.Now(), c.Cooldown.Std(), c.DailyLimit)
	if err != nil || !allowed {
		return fallback("quota")
	}
	if !valid() {
		return denied()
	}
	audio, err := media.Synthesize(ctx, c, speech)
	if err != nil {
		return fallback("synthesis_failed")
	}
	if !valid() {
		return denied()
	}
	res, err := sender.SendVoice(ctx, b.Channel, chat, audio, valid)
	if res.Status == "failed" || res.Status == "cancelled" {
		return fallback("send_failed")
	}
	if err = b.checkDelivery(chat, "voice", text, res, err); err != nil {
		return nil, "send_unconfirmed", err
	}
	return res, "", nil
}
