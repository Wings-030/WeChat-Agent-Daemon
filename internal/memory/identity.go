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

// PreparePairChange invalidates contexts without rewriting the owner of old facts.
func (s *Store) PreparePairChange(ctx context.Context, v [4]string, link bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, i := range []Identity{{"native", v[0], v[1]}, {"weixinoc", v[2], v[3]}} {
		if i.ID() == "" {
			return ErrScopeForbidden
		}
		rows, err := tx.QueryContext(ctx, "SELECT DISTINCT chat FROM identities WHERE channel=? AND account=? AND user=?", i.Channel, i.Account, i.User)
		if err != nil {
			return err
		}
		var chats []string
		seen := false
		for rows.Next() {
			var chat string
			if err = rows.Scan(&chat); err != nil {
				rows.Close()
				return err
			}
			chats = append(chats, chat)
			seen = seen || chat == i.User
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if link && !seen {
			return ErrScopeForbidden
		}
		if !seen {
			chats = append(chats, i.User)
		}
		for _, chat := range chats {
			if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO pending_reset VALUES(?,hex(randomblob(16)))", Window(i.Channel, i.Account, chat)); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
