package mcp

import (
	"context"
	"errors"
	"strings"
)

// AdminTurn is granted only by the inbound pipeline. Writes are bound to the
// owner's message before the model runs. No client-supplied action or target.
type AdminTurn struct {
	Write string
	Valid func() bool
	Call  func(context.Context, string, string, string) (any, error)
}

func adminTools(b SessionBinding) []toolDefinition {
	a := b.Hooks.Admin
	if a == nil || !b.Admin || !a.Valid() {
		return nil
	}
	var list []toolDefinition
	for _, name := range []string{"wechat_contacts", "wechat_friend_requests"} {
		list = append(list, defineTool(name, map[string]any{"search": stringProp(), "cursor": stringProp()}, nil))
	}
	list = append(list, defineTool("wechat_discover_contact", map[string]any{"query": stringProp()}, []string{"query"}))
	if a.Write != "" {
		list = append(list, defineTool(a.Write, map[string]any{}, nil))
	}
	return list
}

func callAdmin(ctx context.Context, b SessionBinding, name string, args map[string]any) (any, string, error) {
	a := b.Hooks.Admin
	if a == nil || !a.Valid() {
		return nil, "permission_denied", context.Canceled
	}
	search, cursor := strArg(args, "search"), strArg(args, "cursor")
	switch name {
	case "wechat_contacts", "wechat_friend_requests":
	case "wechat_discover_contact":
		search = strings.TrimSpace(strArg(args, "query"))
		if search == "" {
			return nil, "invalid_arguments", errors.New("missing query")
		}
	default:
		if name != a.Write || len(args) != 0 {
			return nil, "permission_denied", context.Canceled
		}
	}
	if len([]rune(search)) > 256 || len(cursor) > 8192 {
		return nil, "invalid_arguments", errors.New("invalid filter")
	}
	out, err := a.Call(ctx, name, search, cursor)
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return out, "", nil
}
