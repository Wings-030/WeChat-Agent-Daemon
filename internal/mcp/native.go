package mcp

import (
	"context"
	"errors"
	"strings"
)

type NativeRequest struct {
	Tool, Chat, Pack, Path, Job string
	ID, Query                   string
	Body                        map[string]string
	Media                       []NativeMedia
	Valid                       func() bool
}
type NativeGateway interface {
	NativeAction(context.Context, NativeRequest) (any, error)
}

func nativeTools(b SessionBinding) []toolDefinition {
	var tools []toolDefinition
	if b.Channel != "native" {
		return nil
	}
	if b.Capabilities.SendSticker && b.Hooks.Queue != nil {
		tools = append(tools,
			defineTool("wechat_list_stickers", map[string]any{"pack_id": stringProp()}, nil),
			defineTool("wechat_list_sticker_packs", map[string]any{}, nil),
			defineTool("wechat_prepare_sticker", map[string]any{"path": stringProp(), "job_id": stringProp()}, nil))
	}
	if b.Capabilities.SendText {
		tools = append(tools, sendTools(b)...)
	}
	if b.Capabilities.ReadMessages {
		admin := b.Admin
		add := func(name, key string) {
			props := map[string]any{}
			var required []string
			if admin && key != "contact_id" {
				props["chat_id"] = stringProp()
			}
			if key != "" {
				props[key] = stringProp()
				required = []string{key}
			}
			tools = append(tools, defineTool("wechat_"+name, props, required))
		}
		add("search_messages", "query")
		add("get_chat", "")
		add("download_media", "message_id")
		if b.Capabilities.SendText {
			add("recall_message", "message_id")
		}
		if admin {
			add("get_contact", "contact_id")
		}
		if admin || strings.HasSuffix(b.ChatID, "@chatroom") {
			add("get_group", "")
			add("group_members", "")
		}
	}
	return tools
}

func (s *Server) callNative(ctx context.Context, b SessionBinding, name string, args map[string]any) (any, string, error) {
	gw, ok := s.gateway.(NativeGateway)
	if !ok || b.Channel != "native" || b.ChatID == "" {
		return nil, "permission_denied", errors.New("native unavailable")
	}
	req := NativeRequest{Tool: name, Chat: b.ChatID, Valid: func() bool { return ctx.Err() == nil && (b.Valid == nil || b.Valid()) }}
	invalid := func() (any, string, error) { return nil, "invalid_arguments", errors.New("invalid native arguments") }
	switch name {
	case "wechat_search_messages", "wechat_get_contact", "wechat_get_group", "wechat_group_members", "wechat_recall_message", "wechat_download_media", "wechat_get_chat":
		chat, code, err := s.resolveTargetChatID(b, args)
		if err != nil {
			return nil, code, err
		}
		if !safeID(chat) {
			return invalid()
		}
		req.Chat = chat
		switch name {
		case "wechat_get_contact":
			req.ID = strArg(args, "contact_id")
			if !safeID(req.ID) {
				return invalid()
			}
		case "wechat_group_members", "wechat_get_group":
			if !strings.HasSuffix(chat, "@chatroom") {
				return invalid()
			}
		case "wechat_recall_message", "wechat_download_media":
			req.ID = strArg(args, "message_id")
			if !safeID(req.ID) {
				return invalid()
			}
		case "wechat_search_messages":
			req.Query = strings.TrimSpace(strArg(args, "query"))
			if req.Query == "" || len([]rune(req.Query)) > 256 {
				return invalid()
			}
		}
	case "wechat_list_sticker_packs":
	case "wechat_list_stickers":
		req.Pack = strArg(args, "pack_id")
		if !safeID(req.Pack) && req.Pack != "" {
			return invalid()
		}
	case "wechat_prepare_sticker":
		if len(args) != 1 {
			return invalid()
		}
		req.Job = strArg(args, "job_id")
		if req.Job != "" {
			if !safeID(req.Job) {
				return invalid()
			}
		} else {
			if s.images == nil {
				return invalid()
			}
			path, err := s.images.ValidateFileForSend(b.Admin, b.MediaSandboxDir, strArg(args, "path"))
			if err != nil {
				return nil, mapBridgeErrCode(err), err
			}
			req.Path = path
		}
	default:
		if err := s.buildSend(b, &req, args); err != nil {
			return nil, "invalid_arguments", err
		}
	}
	if !req.Valid() {
		return nil, "permission_denied", context.Canceled
	}
	result, err := gw.NativeAction(ctx, req)
	if sent, ok := result.(SendResult); ok {
		err = b.checkDelivery(req.Chat, strings.TrimPrefix(strings.TrimPrefix(name, "wechat_"), "send_"), "", sent, err)
	}
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	switch rows := result.(type) {
	case []MessageSummary:
		for i := range rows {
			s.labelMessage(b, &rows[i])
		}
	case []DirectoryEntry:
		type member struct {
			DirectoryEntry
			ParticipantRole
		}
		members := make([]member, len(rows))
		for i, row := range rows {
			members[i] = member{row, s.participant(b, row.ID)}
		}
		result = members
	}
	return result, "", nil
}
func safeID(id string) bool {
	return len(id) > 0 && len(id) <= 512 && id != "." && id != ".." && !strings.ContainsAny(id, "/\\?#\r\n\x00")
}
