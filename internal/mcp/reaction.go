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
