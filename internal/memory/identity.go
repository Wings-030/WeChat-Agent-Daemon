package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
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

// OwnerPair is computed from the currently verified endpoints, never from aliases.
type OwnerPair struct {
	Shared    string
	endpoints [2]string
}

func Pair(native, oc Identity) OwnerPair {
	n, o := native.ID(), oc.ID()
	if native.Channel != "native" || oc.Channel != "weixinoc" || n == "" || o == "" {
		return OwnerPair{}
	}
	return OwnerPair{Shared: key("owner", n, o), endpoints: [2]string{n, o}}
}

func (p OwnerPair) Resolve(id string) string {
	if id != "" && (id == p.endpoints[0] || id == p.endpoints[1]) {
		return p.Shared
	}
	return id
}

func (i Identity) Person(native, oc Identity) string { return Pair(native, oc).Resolve(i.ID()) }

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

// Use the Native DM nickname first, then other direct aliases and group names.
// Project only the verified pair. Stored attribution is never rewritten here.
func (p OwnerPair) aliases(ctx context.Context, tx *sql.Tx) (map[string][]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT person,alias,channel,account,user FROM identities
 WHERE person<>'' AND alias<>'' AND alias<>user
 ORDER BY (chat=user) DESC,(channel='native') DESC,seen DESC,alias`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var person, alias string
		var i Identity
		if err := rows.Scan(&person, &alias, &i.Channel, &i.Account, &i.User); err != nil {
			return nil, err
		}
		id := i.ID()
		for _, k := range []string{p.Resolve(person), p.Resolve(id)} {
			if k != "" && !slices.Contains(out[k], alias) {
				out[k] = append(out[k], alias)
			}
		}
	}
	return out, rows.Err()
}
