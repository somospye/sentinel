package automod

import (
	"sync"
	"testing"
)

func TestCaseIsolationAndPersistence(t *testing.T) {
	dir := t.TempDir()
	s := NewCaseStore(dir)
	c := Case{ID: "123", GuildID: "456", UserID: "789", Reason: "scam", Status: "pending"}
	if err := s.create(c); err != nil {
		t.Fatal(err)
	}
	c2, err := NewCaseStore(dir).Get("456", "123")
	if err != nil || c2.UserID != "789" {
		t.Fatalf("reopen: %+v %v", c2, err)
	}
	if _, err = s.Get("457", "123"); err == nil {
		t.Fatal("cross-guild lookup succeeded")
	}
	list, err := s.List("456", "789", true)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
}
func TestCaseClaimOnlyOnce(t *testing.T) {
	s := NewCaseStore(t.TempDir())
	if err := s.create(Case{ID: "1", GuildID: "2", UserID: "3", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for n := 0; n < 20; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.transition("2", "1", "pending", "executing", "4", "claimed") == nil {
				mu.Lock()
				success++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if success != 1 {
		t.Fatalf("claims: %d", success)
	}
	if err := NewCaseStore(s.dir).transition("2", "1", "pending", "executing", "4", ""); err == nil {
		t.Fatal("claim repeated after restart")
	}
}
func TestInvalidGuildID(t *testing.T) {
	s := NewCaseStore(t.TempDir())
	if _, err := s.List("../escape", "", false); err == nil {
		t.Fatal("accepted invalid guild")
	}
}
