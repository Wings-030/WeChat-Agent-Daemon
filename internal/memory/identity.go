package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type Identity struct{ Channel, Account, User string }

func key(parts ...string) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func (i Identity) ID() string {
	if i.Channel == "" || i.Account == "" || strings.TrimSpace(i.User) == "" || strings.HasSuffix(i.User, "@chatroom") {
		return ""
	}
	return key(i.Channel, i.Account, i.User)
}

// Pair only explicitly verified endpoints. Rebinding either endpoint changes the pair.
func (i Identity) Person(native, oc Identity) string {
	id := i.ID()
	if native.ID() != "" && oc.ID() != "" && (id == native.ID() || id == oc.ID()) {
		return key("owner", native.ID(), oc.ID())
	}
	return id
}

func (s *Store) Observe(ctx context.Context, i Identity, person, chat, alias string) error {
	if i.ID() == "" || person == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO identities VALUES(?,?,?,?,?,?,?)
ON CONFLICT(channel,account,user,chat,alias) DO UPDATE SET person=excluded.person,seen=excluded.seen`, i.Channel, i.Account, i.User, chat, alias, person, time.Now().UnixMilli())
	return err
}
