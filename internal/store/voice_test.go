package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestVoiceQuota(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "wxagd.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 23, 59, 30, 0, time.UTC)
	check := func(window string, d time.Duration, want bool) {
		t.Helper()
		ok, err := s.ReserveVoice(ctx, window, now.Add(d), time.Minute, 2)
		if err != nil || ok != want {
			t.Fatalf("%s %s: %v %v", window, d, ok, err)
		}
	}
	check("a", 0, true)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check("a", time.Second, false)
	check("b", time.Second, true)
	check("c", time.Second, false)
	check("a", 30*time.Second, false)
	check("c", 30*time.Second, true)
	check("a", time.Minute, true)
}
func TestConcurrentVoiceQuota(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	result := make(chan bool, 12)
	now := time.Now()
	for range 12 {
		go func() {
			ok, err := s.ReserveVoice(ctx, "window", now, 0, 3)
			if err != nil {
				t.Error(err)
			}
			result <- ok
		}()
	}
	n := 0
	for range 12 {
		if <-result {
			n++
		}
	}
	if n != 3 {
		t.Fatal(n)
	}
}
