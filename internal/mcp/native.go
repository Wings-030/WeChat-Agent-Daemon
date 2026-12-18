package mcp

import (
	"context"
	"errors"
	"strings"
)

type NativeRequest struct {
	Tool, Chat, Pack, Path, Job string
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
	if b.Capabilities.SendSticker {
		tools = append(tools,
			toolDefinition{"wechat_list_stickers", "List Saved stickers or the contents of an added official pack.", objectSchema(map[string]any{"pack_id": stringProp("Optional added pack ID")}, nil)},
			toolDefinition{"wechat_list_sticker_packs", "List added official sticker packs.", objectSchema(map[string]any{}, nil)},
			toolDefinition{"wechat_prepare_sticker", "Prepare an image or GIF, or check a returned preparation ID. Supply exactly one field. Send only after success.", objectSchema(map[string]any{"path": stringProp("Sandbox image path"), "job_id": stringProp("Preparation job ID")}, nil)})
	}
	if b.Capabilities.SendText {
		tools = append(tools, sendTools(b)...)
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
			path, err := s.images.ValidateFileForSend(b.Profile, b.MediaSandboxDir, strArg(args, "path"))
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
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return result, "", nil
}
func safeID(id string) bool {
	return len(id) > 0 && len(id) <= 512 && id != "." && id != ".." && !strings.ContainsAny(id, "/\\?#\r\n\x00")
}
