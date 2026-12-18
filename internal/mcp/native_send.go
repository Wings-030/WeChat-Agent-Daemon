package mcp

import (
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"wechat-agent-daemon/internal/runtime"
)

type NativeMedia struct{ Kind, Path string }

func sendTools(b SessionBinding) []toolDefinition {
	var defs []toolDefinition
	add := func(name, desc string, props map[string]any, required ...string) {
		defs = append(defs, toolDefinition{"wechat_" + name, desc, objectSchema(props, required)})
	}
	if b.Capabilities.SendFile {
		add("send_video", "Send a local video to this chat.", map[string]any{"path": stringProp("Video path")}, "path")
		add("send_media_batch", "Send an ordered image/video album to this chat.", map[string]any{"paths": map[string]any{"type": "array", "items": stringProp("Local path"), "minItems": 2, "maxItems": 99}}, "paths")
	}
	add("send_share", "Share a web link in this chat.", map[string]any{"title": stringProp("Title"), "url": stringProp("HTTP(S) link"), "description": stringProp("Short description")}, "title", "url")
	add("pat", "Pat a participant in this chat.", map[string]any{"user_id": stringProp("Participant ID")}, "user_id")
	add("send_contact_card", "Share a contact card. Public sessions can share only the current speaker's card.", map[string]any{"contact_id": stringProp("Contact ID")}, "contact_id")
	if strings.HasSuffix(b.ChatID, "@chatroom") {
		add("group_note", "Start or join a group note. Use either title or join_message_id.", map[string]any{"text": stringProp("One line entry"), "title": stringProp("New note title"), "join_message_id": stringProp("Group note message ID")}, "text")
	}
	return defs
}
func (s *Server) buildSend(b SessionBinding, r *NativeRequest, args map[string]any) error {
	bad := errors.New("invalid send arguments")
	if _, ok := args["chat_id"]; ok {
		return bad
	}
	get := func(k string) string { return strings.TrimSpace(strArg(args, k)) }
	body := map[string]string{"threadId": b.ChatID}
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
		if !safeID(id) || (!strings.HasSuffix(b.ChatID, "@chatroom") && id != b.ChatID) {
			return bad
		}
		body["kind"] = "pat"
		body["userId"] = id
	case "wechat_send_contact_card":
		id := get("contact_id")
		if !safeID(id) || b.Profile != runtime.ProfileAdminPrivate && id != b.SenderID {
			return bad
		}
		body["kind"] = "contact_card"
		body["contactId"] = id
	case "wechat_group_note":
		title, join, text := get("title"), get("join_message_id"), get("text")
		if !strings.HasSuffix(b.ChatID, "@chatroom") || text == "" || strings.ContainsAny(text, "\r\n") || (title == "") == (join == "") {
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
			path, err := s.images.ValidateFileForSend(b.Profile, b.MediaSandboxDir, p)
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
