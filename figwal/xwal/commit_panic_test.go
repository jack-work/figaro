package xwal

import (
	"errors"
	"sync/atomic"
	"testing"
)

// A commit of a birth that panicked, with a turn above it that recovers, was
// never declared over: whoever waited for it, and every later commit of that
// birth, a fork of the figaro among them, waited for ever.
func TestACommitThatPanicsIsOverForEverybodyWhoWaits(t *testing.T) {
	steps := map[string]string{"before its rename": "commit", "after its rename": "committed"}
	waiters := map[string]func(s *Store, child string) error{
		"a second commit of the birth": func(s *Store, child string) error { return s.CommitBirth(child) },
		"the sweep of all births":      func(s *Store, _ string) error { return s.Trunks.syncPendingBirths() },
		"a fork of the figaro": func(s *Store, child string) error {
			_, err := s.ForkTail(child)
			return err
		},
	}
	for at, step := range steps {
		for who, waits := range waiters {
			t.Run(at+", "+who+" waits", func(t *testing.T) { commitPanics(t, step, waits) })
		}
	}
}

func commitPanics(t *testing.T, step string, waits func(s *Store, child string) error) {
	s := tickedStore(t, t.TempDir())
	child, err := s.ForkTail(seededParent(t, s), CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	writeRecords(t, s, child)
	node, err := s.Trunks.headKey(child)
	if err != nil {
		t.Fatal(err)
	}

	entered, goOn := make(chan struct{}), make(chan struct{})
	var reached atomic.Int32
	s.Trunks.testBirthStep = func(now string) {
		if now == step && reached.Add(1) == 1 {
			close(entered)
			<-goOn
			panic("the commit")
		}
	}
	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_ = s.CommitBirth(child)
	}()
	inTime(t, "the commit reaches its step", entered)
	s.Trunks.commits.mu.Lock()
	attempt := s.Trunks.commits.nodes[node].attempt
	s.Trunks.commits.mu.Unlock()
	second := make(chan error, 1)
	go func() { second <- waits(s, child) }()
	close(goOn)

	if got := inTime(t, "the panic reaches the committer", panicked); got != "the commit" {
		t.Errorf("the committer recovered %v, want its own panic", got)
	}
	inTime(t, "the attempt is declared over", attempt.done)
	if !errors.Is(attempt.err, errCommitPanicked) {
		t.Errorf("those who waited were told %v, want %v", attempt.err, errCommitPanicked)
	}
	if err := inTime(t, "whoever waited gets on", second); err != nil && !errors.Is(err, errCommitPanicked) {
		t.Errorf("whoever waited: %v", err)
	} else if err != nil && !s.Trunks.commits.pending(node) {
		t.Error("the birth was dropped although nobody committed it")
	}

	type birth struct {
		id  string
		err error
	}
	forked := make(chan birth, 1)
	go func() {
		id, err := s.ForkTail(child)
		forked <- birth{id, err}
	}()
	if b := inTime(t, "a fork of the figaro", forked); b.err != nil {
		t.Errorf("a fork of the figaro: %v", b.err)
	}
	if !present(markerIn(s, child)) {
		t.Error("the fork went ahead of its parent: the marker is not in place")
	}
	if s.Trunks.commits.pending(node) {
		t.Error("the birth is still written down as uncommitted")
	}
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	if err := inTime(t, "the store closes", closed); err != nil {
		t.Errorf("closing the store: %v", err)
	}
}
