package mcp

import (
	"context"
	"errors"
	"strings"

	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
)

func (s *Server) memoryTools() []toolDefinition {
	var tools []toolDefinition
	if s.memory != nil {
		tools = append(tools,
			defineTool("memory_search", map[string]any{
				"query":        stringProp(),
				"history_only": map[string]any{"type": "boolean"},
				"limit":        map[string]any{"type": "integer", "minimum": 1, "maximum": 20},
				"scopes":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, []string{"query"}),
			defineTool("memory_save", map[string]any{
				"content":        stringProp(),
				"derived_from":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 8, "uniqueItems": true},
				"conflicts_with": stringProp(),
				"replaces":       stringProp(),
				"scope":          stringProp(),
				"category":       stringProp(),
				"importance":     map[string]any{"type": "number", "minimum": 0, "maximum": 1},
			}, []string{"content"}),
			defineTool("memory_forget", map[string]any{
				"memory_id": stringProp(),
			}, []string{"memory_id"}),
		)
	}

	return tools
}

func (s *Server) callMemorySearch(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	query := strings.TrimSpace(strArg(args, "query"))
	if query == "" {
		return nil, "invalid_arguments", errors.New("query is required")
	}
	access := memoryAccessForBinding(b, true)
	history, _ := args["history_only"].(bool)
	res, err := s.memory.Search(ctx, access, memory.SearchRequest{
		HistoryOnly: history,
		Query:       query,
		Scopes:      strSliceArg(args, "scopes"),
		Limit:       intArg(args, "limit", 5),
	})
	if err != nil {
		return nil, "memory_error", err
	}
	return res, "", nil
}

func (s *Server) callMemorySave(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	content := strings.TrimSpace(strArg(args, "content"))
	if content == "" {
		return nil, "invalid_arguments", errors.New("content is required")
	}
	if raw, ok := args["derived_from"]; ok {
		items, valid := raw.([]any)
		parents := strSliceArg(args, "derived_from")
		_, replace := args["replaces"]
		_, conflict := args["conflicts_with"]
		if !valid || len(items) != len(parents) || b.Audience == nil || replace || conflict {
			return nil, "scope_forbidden", memory.ErrScopeForbidden
		}
		saved, err := s.memory.Derive(ctx, *b.Audience, content, parents)
		if err != nil {
			return nil, "scope_forbidden", err
		}
		return saved, "", nil
	}
	if _, ok := args["conflicts_with"]; ok {
		_, alsoReplacing := args["replaces"]
		if b.Audience == nil || alsoReplacing {
			return nil, "scope_forbidden", memory.ErrScopeForbidden
		}
		id := strArg(args, "conflicts_with")
		if err := s.memory.FlagConflict(ctx, *b.Audience, id, content); err != nil {
			return nil, "scope_forbidden", err
		}
		return map[string]any{"pending_confirmation": true, "memory_id": id}, "", nil
	}
	if _, ok := args["replaces"]; ok {
		if b.Audience == nil || strings.TrimSpace(b.Audience.Text) != prompt.CorrectionPrefix+content {
			return nil, "scope_forbidden", memory.ErrScopeForbidden
		}
		saved, err := s.memory.Correct(ctx, *b.Audience, strArg(args, "replaces"), content)
		if err != nil {
			return nil, "scope_forbidden", err
		}
		return saved, "", nil
	}
	if b.Audience != nil {
		saved, err := s.memory.Remember(ctx, *b.Audience, content)
		if errors.Is(err, memory.ErrPendingConfirmation) {
			return map[string]any{"pending_confirmation": true, "memory_id": saved.ID}, "", nil
		}
		if err != nil {
			return nil, "scope_forbidden", err
		}
		return saved, "", nil
	}
	scope := strings.TrimSpace(strArg(args, "scope"))
	if scope == "" {
		if b.Admin {
			scope = memory.ScopeOwner
		} else {
			scope = memory.ChatScope(b.ChatID)
		}
	}
	access := memoryAccessForBinding(b, false)
	saved, err := s.memory.Save(ctx, access, memory.SaveRequest{
		Scope:      scope,
		Category:   strArg(args, "category"),
		Content:    content,
		Importance: floatArg(args, "importance", 0.5),
		Source:     b.Channel + ":" + b.ChatID,
		Actor:      b.SenderID,
	})
	if err != nil {
		if errors.Is(err, memory.ErrScopeForbidden) {
			return nil, "scope_forbidden", err
		}
		if errors.Is(err, memory.ErrInvalidScope) {
			return nil, "invalid_arguments", err
		}
		return nil, "memory_error", err
	}
	return saved, "", nil
}

func (s *Server) callMemoryForget(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	memID := strings.TrimSpace(strArg(args, "memory_id"))
	if memID == "" {
		return nil, "invalid_arguments", errors.New("memory_id is required")
	}
	if b.Audience == nil || b.Audience.Source == "" || strings.TrimSpace(b.Audience.Text) != prompt.ForgetPrefix+memID {
		return nil, "scope_forbidden", memory.ErrScopeForbidden
	}
	access := memoryAccessForBinding(b, false)
	if err := s.memory.Delete(ctx, access, memID, b.Audience.Person); err != nil {
		if errors.Is(err, memory.ErrScopeForbidden) {
			return nil, "scope_forbidden", err
		}
		if errors.Is(err, memory.ErrNotFound) {
			return nil, "not_found", err
		}
		return nil, "memory_error", err
	}
	return map[string]any{"deleted": true, "memoryId": memID}, "", nil
}

func memoryAccessForBinding(b SessionBinding, allowAdminAll bool) memory.AccessContext {
	if b.Audience != nil {
		return b.Audience.Access()
	}
	if b.Admin {
		return memory.OwnerAccess(b.ChatID)
	}
	return memory.ChatAccess(b.ChatID)
}
