package store

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestUpdatesAreSerializedAcrossHandles(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(dir)
			if err != nil {
				t.Error(err)
				return
			}
			for j := 0; j < 10; j++ {
				if err := s.Update(func(st *State, _ time.Time) error { st.NextID("x"); return nil }); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	s, _ := Open(dir)
	var id string
	s.Update(func(st *State, _ time.Time) error { id = st.NextID("x"); return nil })
	if id != "x_000081" {
		t.Fatalf("lost updates: next id %s", id)
	}
}

func TestFailedUpdateLeavesStateUnchanged(t *testing.T) {
	s, _ := Open(t.TempDir())
	s.Update(func(st *State, now time.Time) error { st.Emit(now, "a", "first", "e", ""); return nil })
	boom := errors.New("boom")
	err := s.Update(func(st *State, now time.Time) error { st.Emit(now, "a", "second", "e", ""); return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	s.View(func(st *State, _ time.Time) error {
		if len(st.Events) != 1 {
			t.Fatalf("%d events, want 1", len(st.Events))
		}
		return nil
	})
	if _, err := os.Stat(filepath.Join(s.Dir, "state.lock")); !os.IsNotExist(err) {
		t.Fatal("lock file left behind")
	}
}

func TestClockAdvance(t *testing.T) {
	s, _ := Open(t.TempDir())
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return base })
	s.Advance(90 * time.Second)
	if got := s.Now(); !got.Equal(base.Add(90 * time.Second)) {
		t.Fatalf("now %v", got)
	}
}
