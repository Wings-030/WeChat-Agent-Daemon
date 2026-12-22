package mcp

import (
	"errors"
	"net/url"
	"path/filepath"
	"strings"
)

type NativeMedia struct{ Kind, Path string }

func sendTools(b SessionBinding) []toolDefinition {
	var defs []toolDefinition
	add := func(name string, props map[string]any, required ...string) {
		defs = append(defs, defineTool("wechat_"+name, b.targetProps(props), required))
	}
	if b.Capabilities.SendFile {
		add("send_video", map[string]any{"path": stringProp()}, "path")
		add("send_media_batch", map[string]any{"paths": map[string]any{"type": "array", "items": stringProp(), "minItems": 2, "maxItems": 99}}, "paths")
	}
	add("send_share", map[string]any{"title": stringProp(), "url": stringProp(), "description": stringProp()}, "title", "url")
	add("pat", map[string]any{"user_id": stringProp()}, "user_id")
	add("send_contact_card", map[string]any{"contact_id": stringProp()}, "contact_id")
	if b.IsNativeAdmin() || strings.HasSuffix(b.ChatID, "@chatroom") {
		add("group_note", map[string]any{"text": stringProp(), "title": stringProp(), "join_message_id": stringProp()}, "text")
	}
	return defs
}
func (s *Server) buildSend(b SessionBinding, r *NativeRequest, args map[string]any) error {
	bad := errors.New("invalid send arguments")
	chat, err := s.nativeTarget(b, args)
	if err != nil {
		return err
	}
	r.Chat = chat
	get := func(k string) string { return strings.TrimSpace(strArg(args, k)) }
	body := map[string]string{"threadId": chat}
	switch r.Tool {
	case "wechat_send_share":
		u, err := url.Parse(get("url"))
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || get("title") == "" {
			return bad
		}
		body["kind"] = "share"
		body["url"] = u.String()
		body["title"] = get("title")
		if d := get("description"); d != "" {
			body["description"] = d
		}
	case "wechat_pat":
		id := get("user_id")
		if !safeID(id) || strings.HasSuffix(id, "@chatroom") || (!strings.HasSuffix(chat, "@chatroom") && id != chat) {
			return bad
		}
		body["kind"] = "pat"
		body["userId"] = id
	case "wechat_send_contact_card":
		id := get("contact_id")
		if !safeID(id) || !b.Admin && id != b.SenderID {
			return bad
		}
		body["kind"] = "contact_card"
		body["contactId"] = id
	case "wechat_group_note":
		title, join, text := get("title"), get("join_message_id"), get("text")
		if !strings.HasSuffix(chat, "@chatroom") || text == "" || strings.ContainsAny(text, "\r\n") || (title == "") == (join == "") {
			return bad
		}
		body["kind"] = "group_note"
		body["text"] = text
		if title != "" {
			body["title"] = title
		} else {
			if !safeID(join) {
				return bad
			}
			body["joinMessageId"] = join
		}
	case "wechat_send_video", "wechat_send_media_batch":
		if s.images == nil {
			return bad
		}
		paths := []string{get("path")}
		if r.Tool == "wechat_send_media_batch" {
			raw, _ := args["paths"].([]any)
			paths = strSliceArg(args, "paths")
			if len(paths) < 2 || len(paths) > 99 || len(paths) != len(raw) {
				return bad
			}
		}
		for _, p := range paths {
			path, err := s.images.ValidateFileForSend(b.Admin, b.MediaSandboxDir, p)
			if err != nil {
				return err
			}
			kind := "video"
			switch strings.ToLower(filepath.Ext(path)) {
			case ".mp4", ".mov", ".m4v", ".webm":
			case ".jpg", ".jpeg", ".png", ".gif", ".webp":
				if len(paths) == 1 {
					return bad
				}
				kind = "image"
			default:
				return bad
			}
			r.Media = append(r.Media, NativeMedia{Kind: kind, Path: path})
		}
	default:
		return bad
	}
	r.Body = body
	return nil
}
