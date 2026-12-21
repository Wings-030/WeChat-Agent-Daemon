package store

import (
	"testing"
)

func TestLearningBatchCountsPrivateRoundsAndGroupMessages(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	add := func(chat, message, body, reply string) {
		t.Helper()
		if err := s.EnqueueSample(ctx, Sample{Window: "w:" + chat, Channel: "native", Account: "a", Chat: chat, Sender: "u", Message: message, Body: body, Reply: reply}); err != nil {
			t.Fatal(err)
		}
	}
	// A private chat counts completed rounds only: one message plus its reply.
	add("alice", "m1", "你好", "你好呀")
	add("alice", "m2", "没回上的消息", "")
	batch, err := s.LearningBatch(ctx, 2, 2, false, 0)
	if err != nil || len(batch) != 0 {
		t.Fatalf("one completed round must not trigger two rounds: %+v %v", batch, err)
	}
	add("alice", "m3", "第二句", "第二句的回复")
	batch, err = s.LearningBatch(ctx, 2, 2, false, 0)
	if err != nil || len(batch) != 2 || batch[0].Message != "m1" || batch[1].Message != "m3" || batch[0].Reply != "你好呀" || batch[1].Reply != "第二句的回复" {
		t.Fatalf("expected the two completed rounds: %+v %v", batch, err)
	}
	for _, r := range batch {
		if err := s.CompleteSample(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	// A group chat counts every valid message as one round.
	add("g@chatroom", "g1", "群聊一", "")
	if batch, err = s.LearningBatch(ctx, 2, 2, false, 0); err != nil || len(batch) != 0 {
		t.Fatalf("one group message must not trigger two: %+v %v", batch, err)
	}
	add("g@chatroom", "g2", "群聊二", "")
	batch, err = s.LearningBatch(ctx, 2, 2, false, 0)
	if err != nil || len(batch) != 2 || batch[0].Message != "g1" || batch[1].Message != "g2" {
		t.Fatalf("expected the two group messages: %+v %v", batch, err)
	}
}
