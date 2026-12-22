package mcp

import (
	"context"
	"errors"
	"os"
	"strings"
)

func (s *Server) sendTools(b SessionBinding) []toolDefinition {
	var tools []toolDefinition
	caps := b.Capabilities
	if caps.SendText {
		tools = append(tools, defineTool("wechat_send_text", map[string]any{
			"text":             stringProp(),
			"chat_id":          stringProp(),
			"quote_message_id": stringProp(),
			"mention_user_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		}, []string{"text"}))
	}
	if caps.SendText && caps.SendVoice && s.config != nil && s.state != nil && s.config().Peripherals.TTS.Enabled {
		tools = append(tools, defineTool("wechat_send_voice", b.targetProps(map[string]any{"text": stringProp()}), []string{"text"}))
	}
	if caps.SendImage {
		tools = append(tools, defineTool("wechat_send_image", map[string]any{
			"path":    stringProp(),
			"chat_id": stringProp(),
			"caption": stringProp(),
		}, []string{"path"}))
	}
	if caps.SendFile {
		tools = append(tools, defineTool("wechat_send_file", map[string]any{
			"path":     stringProp(),
			"chat_id":  stringProp(),
			"filename": stringProp(),
		}, []string{"path"}))
	}
	return tools
}

// checkDelivery counts only actual sends to the turn's recipient. A queued
// sticker, a suppressed sentinel or a send to another chat is not a reply.
func (b SessionBinding) checkDelivery(chat, kind, body string, res SendResult, err error) error {
	if err == nil {
		err = res.Check()
	}
	if err == nil && res.Status != "skipped" && b.Hooks.OnSent != nil {
		b.Hooks.OnSent(chat, kind, body, res)
	}
	// A pat is optional. Report its error to the caller without cancelling independent text.
	if kind == "pat" && err != nil {
		return err
	}
	if chat == b.ChatID && b.Hooks.OnDelivery != nil && res.Status != "skipped" {
		b.Hooks.OnDelivery(err)
	}
	return err
}

func (s *Server) sendTurnText(ctx context.Context, b SessionBinding, req SendTextRequest) (SendResult, error) {
	if isSkipSentinel(req.Text) {
		return SendResult{Status: "skipped"}, nil
	}
	if b.Hooks.SendText != nil {
		return b.Hooks.SendText(ctx, req)
	}
	res, err := s.gateway.SendText(ctx, b.Channel, req)
	return res, b.checkDelivery(req.ChatID, "text", req.Text, res, err)
}

func isSkipSentinel(s string) bool {
	u := strings.ToUpper(strings.TrimSpace(s))
	return u == "[SKIP]" || u == "SKIP"
}

func (s *Server) callSendText(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	text := strArg(args, "text")
	if strings.TrimSpace(text) == "" {
		return nil, "invalid_arguments", errors.New("text must not be empty")
	}
	quote := strings.TrimSpace(strArg(args, "quote_message_id"))
	if b.Hooks.Text == nil && quote != "" && !b.Admin {
		msg, err := s.gateway.GetMessage(ctx, b.Channel, chatID, quote)
		if err != nil || msg.ChatID != chatID || msg.MessageID != quote {
			return nil, "permission_denied", errors.New("message unavailable")
		}
	}
	res, err := s.sendTurnText(ctx, b, SendTextRequest{
		ChatID:         chatID,
		Text:           text,
		QuoteMessageID: quote,
		MentionUserIDs: strSliceArg(args, "mention_user_ids"),
	})
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return res, "", nil
}

func (s *Server) callSendImage(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	if s.images == nil {
		return nil, "bridge_unavailable", errors.New("image bridge is not configured")
	}
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	dir := ""
	if b.OutputDir != nil {
		dir = b.OutputDir()
	}
	resolved, fromAllowlist, err := s.images.validateImage(b.Admin, b.ChatID, b.MediaSandboxDir, dir, strArg(args, "path"))
	if err != nil {
		return nil, mapBridgeErrCode(err), err
	}

	var original os.FileInfo
	if fromAllowlist {
		original, err = os.Lstat(resolved)
		if err != nil || !original.Mode().IsRegular() || original.ModTime().Before(b.StartedAt) {
			return nil, "permission_denied", errors.New("image not produced during this turn")
		}
	}
	res, sendErr := s.gateway.SendImage(ctx, b.Channel, SendImageRequest{
		ChatID:  chatID,
		Path:    resolved,
		Caption: strArg(args, "caption"),
	})
	if err := b.checkDelivery(chatID, "image", "", res, sendErr); err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	if original != nil {
		if current, statErr := os.Lstat(resolved); statErr != nil || !os.SameFile(original, current) || !current.ModTime().Equal(original.ModTime()) {
			return res, "", nil
		}
	}
	if cleanErr := s.images.CleanupIfTemp(resolved, fromAllowlist); cleanErr != nil {
		s.logger.Warn("failed to clean up temporary generated image", "path", resolved, "error", cleanErr)
	}
	return res, "", nil
}

func (s *Server) callSendFile(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	if s.images == nil {
		return nil, "bridge_unavailable", errors.New("media bridge is not configured")
	}
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	resolved, err := s.images.ValidateFileForSend(b.Admin, b.MediaSandboxDir, strArg(args, "path"))
	if err != nil {
		return nil, mapBridgeErrCode(err), err
	}
	res, sendErr := s.gateway.SendFile(ctx, b.Channel, SendFileRequest{
		ChatID:   chatID,
		Path:     resolved,
		Filename: strArg(args, "filename"),
	})
	if err := b.checkDelivery(chatID, "file", "", res, sendErr); err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return res, "", nil
}
