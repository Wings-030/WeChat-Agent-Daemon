package memory

import (
	"errors"
	"testing"
)

func TestRecordFactStoresRefinedContentWithOriginalEvidence(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "alice", Window: Window("native", "acc", "alice"), Source: "m1", Text: "我上周搬到杭州了", Group: false}
	fact := Fact{Kind: "person", Content: "Master 最近搬到杭州，新工作在做游戏", Importance: 0.6, Confidence: 0.8}
	m, err := s.RecordFact(ctx, a, fact, []FactSource{
		{MessageID: "m1", Text: "我上周搬到杭州了", Person: "alice"},
		{MessageID: "m2", Text: "对了 新工作做游戏的", Person: "alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.Content != fact.Content || m.Category != "person" {
		t.Fatalf("refined content must be stored as-is: %+v", m)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT source_id, source_text, person, level FROM evidence WHERE memory_id=? ORDER BY rowid", m.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id, text, person string
		var level int
		if err = rows.Scan(&id, &text, &person, &level); err != nil {
			t.Fatal(err)
		}
		got = append(got, id+"|"+text+"|"+person)
		if level != 3 {
			t.Fatalf("plain DM facts should be level 3, got %d", level)
		}
	}
	if len(got) != 2 || got[0] != "m1|我上周搬到杭州了|alice" || got[1] != "m2|对了 新工作做游戏的|alice" {
		t.Fatalf("original texts must be kept as evidence: %v", got)
	}
}

func TestRecordFactRejectsCredentialsAndUnknownKinds(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "alice", Window: Window("native", "acc", "alice"), Source: "m1", Group: false}
	src := []FactSource{{MessageID: "m1", Text: "普通聊天", Person: "alice"}}
	if _, err = s.RecordFact(ctx, a, Fact{Kind: "person", Content: "Master 的密码是 abc"}, src); !errors.Is(err, ErrScopeForbidden) {
		t.Fatalf("credential content must be rejected, got %v", err)
	}
	if _, err = s.RecordFact(ctx, a, Fact{Kind: "rumor", Content: "随便写点"}, src); !errors.Is(err, ErrScopeForbidden) {
		t.Fatalf("unknown kind must be rejected, got %v", err)
	}
	if _, err = s.RecordFact(ctx, a, Fact{Kind: "person", Content: "没有来源"}, nil); !errors.Is(err, ErrScopeForbidden) {
		t.Fatalf("a fact without sources must be rejected, got %v", err)
	}
}

func TestRecordFactKeepsConfidentialOriginalPrivate(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "alice", Window: Window("native", "acc", "alice"), Source: "m1", Group: false}
	m, err := s.RecordFact(ctx, a, Fact{Kind: "event", Content: "Master 提了辞职"}, []FactSource{{MessageID: "m1", Text: "我打算辞职了 别告诉别人", Person: "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	var level int
	if err = s.db.QueryRowContext(ctx, "SELECT level FROM evidence WHERE memory_id=?", m.ID).Scan(&level); err != nil {
		t.Fatal(err)
	}
	if level != 4 {
		t.Fatalf("confidential original must raise the fact to level 4, got %d", level)
	}
	// A group audience can never store that confidential original.
	group := Audience{Person: "alice", Window: Window("native", "acc", "g@chatroom"), Source: "m1", Group: true}
	if _, err = s.RecordFact(ctx, group, Fact{Kind: "group", Content: "Master 提了辞职"}, []FactSource{{MessageID: "m1", Text: "我打算辞职了 别告诉别人", Person: "alice"}}); !errors.Is(err, ErrScopeForbidden) {
		t.Fatalf("group facts must not leak confidential originals, got %v", err)
	}
}
