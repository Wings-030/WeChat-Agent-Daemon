package mcp

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"wechat-agent-daemon/internal/memory"
)

type Reaction struct{ Emotion, Description, Category string }

func callReaction(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	bad := errors.New("invalid sticker hint")
	for k, v := range args {
		text, ok := v.(string)
		if !ok || k != "emotion" && k != "description" && k != "category" || strings.ContainsAny(text, "\r\n") || utf8.RuneCountInString(text) > 80 || !memory.SafeInput(text) {
			return nil, "invalid_arguments", bad
		}
	}
	hint := Reaction{strings.TrimSpace(strArg(args, "emotion")), strings.TrimSpace(strArg(args, "description")), strings.TrimSpace(strArg(args, "category"))}
	if err := b.Hooks.React(ctx, hint); err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return map[string]string{"status": "queued"}, "", nil
}

func (s *Server) stickerTools(b SessionBinding) []toolDefinition {
	var tools []toolDefinition
	caps := b.Capabilities
	if b.Channel == "native" && caps.SendSticker && b.Hooks.Queue != nil {
		if b.Hooks.React != nil {
			tools = append(tools, defineTool("wechat_react_sticker", map[string]any{
				"emotion": stringProp(), "description": stringProp(), "category": stringProp(),
			}, nil))
		}
		tools = append(tools, defineTool("wechat_send_sticker", map[string]any{
			"source_kind": stringProp(),
			"sticker_id":  stringProp(),
			"pack_id":     stringProp(),
			"prepared_id": stringProp(),
		}, []string{"source_kind"}))
	}
	return tools
}

func (s *Server) callSendSticker(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	sourceKind := strings.ToLower(strings.TrimSpace(strArg(args, "source_kind")))
	switch sourceKind {
	case "saved", "pack", "prepared":
	default:
		return nil, "invalid_arguments", errors.New("source_kind must be saved, pack, or prepared")
	}
	if chatID != b.ChatID || b.Hooks.Queue == nil {
		return nil, "permission_denied", context.Canceled
	}
	err = b.Hooks.Queue(ctx, SendStickerRequest{
		ChatID:     chatID,
		SourceKind: sourceKind,
		StickerID:  strArg(args, "sticker_id"),
		PackID:     strArg(args, "pack_id"),
		PreparedID: strArg(args, "prepared_id"),
	})
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return map[string]string{"status": "queued"}, "", nil
}
