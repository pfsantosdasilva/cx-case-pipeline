//go:build integration

package dynamo

import (
	"context"
	"testing"
	"time"
)

func TestSessionsLifecycle(t *testing.T) {
	db := client(t)
	table := tempTable(t, db)
	s := NewSessions(db, table)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)

	if ok, err := s.Exists(ctx, "test-session", now); err != nil || ok {
		t.Fatalf("unknown: ok=%v err=%v", ok, err)
	}
	if err := s.Put(ctx, "test-session", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Exists(ctx, "test-session", now); err != nil || !ok {
		t.Fatalf("stored: ok=%v err=%v", ok, err)
	}
	if ok, _ := s.Exists(ctx, "test-session", now.Add(2*time.Hour)); ok {
		t.Fatal("expired session still valid")
	}
	if err := s.Delete(ctx, "test-session"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "test-session"); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if ok, _ := s.Exists(ctx, "test-session", now); ok {
		t.Fatal("deleted session still valid")
	}
}
