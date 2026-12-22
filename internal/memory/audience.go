package memory

import (
	"context"
	"regexp"
	"strings"
)

type Audience struct {
	Pair                         OwnerPair `json:"-"`
	Person, Window, Source, Text string
	Group, Admin                 bool
}

func Window(channel, account, chat string) string { return key(channel, account, chat) }
func (a Audience) scope(level int) string {
	switch level {
	case 0:
		return ScopeGlobal
	case 2:
		return ChatScope(key("group", a.Window))
	case 4:
		if a.Admin {
			return ChatScope(key("admin", a.Person))
		}
	}
	return ChatScope(key("person", a.Person, string(rune('0'+level))))
}

type linkedScope struct {
	person string
	level  int
}

func (a Audience) Access() AccessContext {
	access := AccessContext{window: a.Window, person: a.Person, admin: a.Admin, local: true, readScopes: map[string]struct{}{ScopeGlobal: {}}, writeScopes: map[string]struct{}{}}
	if a.Person == "" || a.Window == "" {
		return access
	}
	for _, level := range []int{1, 2, 3, 4} {
		if a.Group && level > 2 || !a.Group && level == 2 {
			continue
		}
		scope := a.scope(level)
		access.readScopes[scope] = struct{}{}
		if !a.Group || level == 2 {
			access.writeScopes[scope] = struct{}{}
		}
	}
	if a.Person == a.Pair.Shared && (a.Group || a.Admin) {
		for _, id := range a.Pair.endpoints {
			if id == "" {
				continue
			}
			old := Audience{Person: id, Admin: true}
			for _, level := range []int{1, 3, 4} {
				if a.Group && level != 1 {
					continue
				}
				if access.linked == nil {
					access.linked = make(map[string]linkedScope)
				}
				sc := old.scope(level)
				access.readScopes[sc] = struct{}{}
				access.linked[sc] = linkedScope{id, level}
			}
		}
	}
	return access
}

var credential = regexp.MustCompile("(?i)(密码|口令|密钥|验证码|bearer +|sk-[a-z0-9_-]{8}|(password|api.?key|token|secret) *[:=：])")
var confidential = regexp.MustCompile("保密|别告诉|不要告诉|不能说|不许说|秘密|私密|收入|工资|住址|病历|失恋|辞职|身份证|手机号|[0-9]{7}")

func SafeInput(text string) bool { return !credential.MatchString(text) }

// Only explicitly shareable, bounded preference statements can leave a DM.
var social = regexp.MustCompile("^(我)?(喜欢|爱喝|不喜欢|偏好)[一-龥a-zA-Z ]{1,16}$")

func (a Audience) Level(content string) (int, error) {
	if a.Person == "" || a.Window == "" || !SafeInput(content+a.Text) {
		return 0, ErrScopeForbidden
	}
	if confidential.MatchString(content + a.Text) {
		if a.Group {
			return 0, ErrScopeForbidden
		}
		return 4, nil
	}
	if social.MatchString(content) && strings.Contains(a.Text, content) && strings.Contains(a.Text, "可以公开") {
		return 1, nil
	}
	if a.Group {
		return 2, nil
	}
	if a.Admin {
		return 4, nil
	}
	return 3, nil
}
func (s *Store) Remember(ctx context.Context, a Audience, content string) (Memory, error) {
	return s.Record(ctx, a, content, "person", "", 1)
}

type Evidence struct {
	Audience
	Level                             int
	Kind, Other, Previous, SourceText string
	Confidence                        float64
	Pinned                            bool
	Expires                           int64
	Parents                           []string
}

// Record preserves attribution even for claims about other people. A relationship
// does not grant either participant access to the speaker's private notes.
func (s *Store) Record(ctx context.Context, a Audience, content, kind, other string, confidence float64) (Memory, error) {
	switch kind {
	case "relationship":
		if other == "" || other == a.Person {
			return Memory{}, ErrScopeForbidden
		}
	case "event", "group", "person", "self", "admin":
	default:
		return Memory{}, ErrScopeForbidden
	}
	if confidence < 0 || confidence > 1 {
		return Memory{}, ErrScopeForbidden
	}
	level, err := a.Level(content)
	if err != nil {
		return Memory{}, err
	}
	if kind == "admin" && !a.Admin || kind == "group" && !a.Group {
		return Memory{}, ErrScopeForbidden
	}
	if kind != "person" && level == 1 {
		return Memory{}, ErrScopeForbidden
	}
	access := a.Access()
	if level == 1 {
		access.writeScopes[a.scope(level)] = struct{}{}
	}
	ev := &Evidence{Audience: a, Level: level, Kind: kind, Other: other, Confidence: confidence, Pinned: strings.Contains(a.Text, "永久记住")}
	return s.Save(ctx, access, SaveRequest{Scope: a.scope(level), Content: content, Actor: a.Person, Category: kind, Evidence: ev})
}

// Follow the original chain for edits, disputes and same-origin summaries.
// Save still checks the exact owner and scope transactionally. Never redirect
// independent new facts to an endpoint, or grant group access to private facts.
func (s *Store) chainAudience(ctx context.Context, a Audience, id string) (Audience, error) {
	if a.Group || !a.Admin || a.Pair.Shared == "" || a.Person != a.Pair.Shared {
		return a, nil
	}
	var scope, person string
	err := s.db.QueryRowContext(ctx, `SELECT m.scope,e.person FROM memories m JOIN evidence_primary e ON e.memory_id=m.id WHERE m.id=?`, id).Scan(&scope, &person)
	if err != nil {
		return a, ErrScopeForbidden
	}
	if old, ok := a.Access().linked[scope]; ok && old.person == person {
		a.Person = old.person
		a.Admin = old.level != 3
		a.Pair = OwnerPair{}
	}
	return a, nil
}

// Derive accepts only sources with the same speaker and disclosure boundary.
func (s *Store) Derive(ctx context.Context, a Audience, content string, parents []string) (Memory, error) {
	if len(parents) == 0 || len(parents) > 8 || a.Source == "" {
		return Memory{}, ErrScopeForbidden
	}
	actor := a.Person
	a, err := s.chainAudience(ctx, a, parents[0])
	if err != nil {
		return Memory{}, err
	}
	level, err := a.Level(content)
	if err != nil || level == 1 {
		return Memory{}, ErrScopeForbidden
	}
	ev := &Evidence{Audience: a, Level: level, Kind: "summary", Confidence: 0.7, Parents: parents}
	return s.Save(ctx, a.Access(), SaveRequest{Scope: a.scope(level), Category: ev.Kind, Content: content, Actor: actor, Evidence: ev})
}

// Correct replaces only a current fact from the same speaker and audience.
// The caller supplies a confirmed statement, never an inferred replacement.
func (s *Store) Correct(ctx context.Context, a Audience, id, content string) (Memory, error) {
	actor := a.Person
	a, err := s.chainAudience(ctx, a, id)
	if err != nil {
		return Memory{}, err
	}
	level, err := a.Level(content)
	if err != nil || a.Source == "" || id == "" || strings.TrimSpace(content) == "" {
		return Memory{}, ErrScopeForbidden
	}
	ev := &Evidence{Audience: a, Level: level, Previous: id, Confidence: 1, Pinned: strings.Contains(a.Text, "永久记住")}
	return s.Save(ctx, a.Access(), SaveRequest{Scope: a.scope(level), Content: content, Actor: actor, Evidence: ev})
}

// Fact is a memory proposed by the background classifier. The classifier only
// suggests wording, kind, importance and confidence; the Go host still decides
// the privacy level, the audience and whether each source is legitimate.
type Fact struct {
	Kind, Content, Other   string
	Importance, Confidence float64
}

// FactSource is one original message backing a Fact. Text keeps the verbatim
// original so a stored fact can always be traced back to what was said.
type FactSource struct {
	MessageID, Text, Person string
}

// RecordFact stores a proposed fact together with its original messages. Every
// source becomes one evidence row carrying the verbatim text.
func (s *Store) RecordFact(ctx context.Context, a Audience, fact Fact, sources []FactSource) (Memory, error) {
	switch fact.Kind {
	case "person", "event", "relationship", "group", "self":
	case "admin":
		if !a.Admin {
			return Memory{}, ErrScopeForbidden
		}
	default:
		return Memory{}, ErrScopeForbidden
	}
	if fact.Kind == "group" && !a.Group {
		return Memory{}, ErrScopeForbidden
	}
	if fact.Kind == "relationship" && (fact.Other == "" || fact.Other == a.Person) {
		return Memory{}, ErrScopeForbidden
	}
	content := strings.TrimSpace(fact.Content)
	if content == "" || len(content) > 1000 || !SafeInput(content) {
		return Memory{}, ErrScopeForbidden
	}
	if len(sources) == 0 || len(sources) > 16 {
		return Memory{}, ErrScopeForbidden
	}
	texts := make([]string, 0, len(sources))
	for _, src := range sources {
		if src.MessageID == "" || src.Text == "" || len(src.Text) > 4096 || !SafeInput(src.Text) {
			return Memory{}, ErrScopeForbidden
		}
		texts = append(texts, src.Text)
	}
	a.Text = strings.Join(texts, "\n")
	level, err := a.Level(content)
	if err != nil {
		return Memory{}, err
	}
	if fact.Kind != "person" && level == 1 {
		return Memory{}, ErrScopeForbidden
	}
	confidence := fact.Confidence
	if confidence <= 0 || confidence > 1 {
		confidence = 0.7
	}
	pinned := strings.Contains(a.Text, "永久记住")
	evs := make([]Evidence, 0, len(sources))
	for _, src := range sources {
		person := src.Person
		if person == "" {
			person = a.Person
		}
		evs = append(evs, Evidence{
			Audience:   Audience{Person: person, Window: a.Window, Source: src.MessageID, Text: src.Text, Group: a.Group, Admin: a.Admin},
			Level:      level,
			Kind:       fact.Kind,
			Other:      fact.Other,
			Confidence: confidence,
			Pinned:     pinned,
			SourceText: src.Text,
		})
	}
	access := a.Access()
	if level == 1 {
		access.writeScopes[a.scope(level)] = struct{}{}
	}
	return s.Save(ctx, access, SaveRequest{
		Scope:        a.scope(level),
		Category:     fact.Kind,
		Content:      content,
		Importance:   fact.Importance,
		Actor:        a.Person,
		EvidenceList: evs,
	})
}
