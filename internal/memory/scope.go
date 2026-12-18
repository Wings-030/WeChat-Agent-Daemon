package memory

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

const (
	// ScopeGlobal holds public stable facts visible across all chats.
	ScopeGlobal = "global"
	// ScopeAdminPrivate holds sensitive facts visible only in admin private DMs.
	ScopeAdminPrivate = "admin_private"
	// ScopeChatPrefix prefixes chat-isolated scopes ("chat:<chatID>").
	ScopeChatPrefix = "chat:"
)

var (
	// ErrInvalidScope indicates a malformed memory scope string.
	ErrInvalidScope = errors.New("memory: invalid scope")
	// ErrScopeForbidden indicates an access attempt outside the caller's scope boundary.
	ErrScopeForbidden = errors.New("memory: scope access forbidden")
	// ErrNotFound indicates a requested memory entry does not exist.
	ErrNotFound = errors.New("memory: record not found")
)

// ChatScope returns the canonical scope identifier for a single WeChat chat.
func ChatScope(chatID string) string {
	return ScopeChatPrefix + strings.TrimSpace(chatID)
}

// ValidateScope verifies that scope is "global", "admin_private", or "chat:<id>".
func ValidateScope(scope string) error {
	switch scope {
	case ScopeGlobal, ScopeAdminPrivate:
		return nil
	default:
		if !strings.HasPrefix(scope, ScopeChatPrefix) {
			return fmt.Errorf("%w: %q", ErrInvalidScope, scope)
		}
		chatID := strings.TrimPrefix(scope, ScopeChatPrefix)
		if chatID == "" {
			return fmt.Errorf("%w: empty chat id", ErrInvalidScope)
		}
		for _, r := range chatID {
			if unicode.IsSpace(r) {
				return fmt.Errorf("%w: chat id must not contain whitespace", ErrInvalidScope)
			}
		}
		return nil
	}
}

// AccessContext enforces Go-level scope isolation on memory reads and writes.
type AccessContext struct {
	window      string
	person      string
	local       bool
	allScopes   bool
	admin       bool
	readScopes  map[string]struct{}
	writeScopes map[string]struct{}
}

// PublicChatAccess builds an AccessContext for a chat_public session.
// It may read global + chat:<chatID>, and may only write/delete chat:<chatID>.
func PublicChatAccess(chatID string) AccessContext {
	read := map[string]struct{}{
		ScopeGlobal: {},
	}
	write := map[string]struct{}{}
	if cs := ChatScope(chatID); ValidateScope(cs) == nil {
		read[cs] = struct{}{}
		write[cs] = struct{}{}
	}
	return AccessContext{
		readScopes:  read,
		writeScopes: write,
	}
}

// AdminPrivateAccess builds an AccessContext for an admin_private DM session.
func AdminPrivateAccess(chatID string) AccessContext {
	read := map[string]struct{}{
		ScopeGlobal:       {},
		ScopeAdminPrivate: {},
	}
	write := map[string]struct{}{
		ScopeGlobal:       {},
		ScopeAdminPrivate: {},
	}
	if cs := ChatScope(chatID); ValidateScope(cs) == nil {
		read[cs] = struct{}{}
		write[cs] = struct{}{}
	}
	return AccessContext{
		admin:       true,
		readScopes:  read,
		writeScopes: write,
	}
}

// AdminAllAccess builds an unrestricted AccessContext for WebUI or offline migration.
func AdminAllAccess() AccessContext {
	return AccessContext{
		allScopes: true,
		admin:     true,
	}
}

// IsAdmin reports whether the context carries administrator privileges.
func (a AccessContext) IsAdmin() bool {
	return a.admin
}

// CanRead reports whether scope is readable under this AccessContext.
func (a AccessContext) CanRead(scope string) bool {
	if ValidateScope(scope) != nil {
		return false
	}
	if a.allScopes {
		return true
	}
	_, ok := a.readScopes[scope]
	return ok
}

// CanWrite reports whether scope may be created or deleted under this AccessContext.
func (a AccessContext) CanWrite(scope string) bool {
	if ValidateScope(scope) != nil {
		return false
	}
	if a.allScopes {
		return true
	}
	_, ok := a.writeScopes[scope]
	return ok
}

// AllowedReadScopes returns the sorted list of scopes that may be queried,
// intersecting requested scopes with the context's readable scope set.
// When a.allScopes is true and requested is empty, (nil, true) is returned to
// indicate all scopes are allowed without an explicit IN filter.
func (a AccessContext) AllowedReadScopes(requested []string) (scopes []string, unrestricted bool) {
	if a.allScopes && len(requested) == 0 {
		return nil, true
	}

	if len(requested) == 0 {
		out := make([]string, 0, len(a.readScopes))
		for s := range a.readScopes {
			out = append(out, s)
		}
		sort.Strings(out)
		return out, false
	}

	seen := make(map[string]struct{}, len(requested))
	out := make([]string, 0, len(requested))
	for _, s := range requested {
		if !a.CanRead(s) {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out, false
}
