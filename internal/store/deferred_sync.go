package store

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jack-work/figaro/figwal/xwal"
)

var (
	syncWaitBudget   = 250 * time.Millisecond
	syncSlowWarn     = time.Second
	abandonSyncBound = 2 * time.Second
)

type syncKey struct{ aria, channel string }

type channelSyncer struct {
	key  syncKey
	sync func(uint64) error

	mu      sync.Mutex
	want    uint64
	done    uint64
	failed  uint64
	running bool
	waiters []syncWaiter
	idle    chan struct{}
}

type syncWaiter struct {
	idx uint64
	ch  chan error
}

type syncers struct {
	mu sync.Mutex
	by map[syncKey]*channelSyncer

	before func(aria string)
}

func (s *syncers) get(key syncKey, sync func(uint64) error) *channelSyncer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.by == nil {
		s.by = map[syncKey]*channelSyncer{}
	}
	cs, ok := s.by[key]
	if !ok {
		cs = &channelSyncer{key: key, sync: sync}
		s.by[key] = cs
	}
	return cs
}

func (s *syncers) all() []*channelSyncer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*channelSyncer, 0, len(s.by))
	for _, cs := range s.by {
		out = append(out, cs)
	}
	return out
}

func (s *syncers) of(aria string) []*channelSyncer {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*channelSyncer
	for key, cs := range s.by {
		if key.aria == aria {
			out = append(out, cs)
		}
	}
	return out
}

func (s *syncers) forget(aria string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.by {
		if key.aria == aria {
			delete(s.by, key)
		}
	}
}

func (s *syncers) flush() {
	for _, cs := range s.all() {
		cs.flush()
	}
}

func (cs *channelSyncer) through(idx uint64, budget time.Duration) error {
	if err := cs.reach(idx, budget); !errors.Is(err, errSyncPending) {
		return err
	}
	return nil
}

func (cs *channelSyncer) reach(idx uint64, budget time.Duration) error {
	ch := make(chan error, 1)
	cs.mu.Lock()
	if idx <= cs.done {
		cs.mu.Unlock()
		return nil
	}
	if idx > cs.want {
		cs.want = idx
	}
	cs.waiters = append(cs.waiters, syncWaiter{idx: idx, ch: ch})
	if !cs.running {
		cs.running = true
		cs.idle = make(chan struct{})
		go cs.run()
	}
	cs.mu.Unlock()
	t := time.NewTimer(budget)
	defer t.Stop()
	select {
	case err := <-ch:
		return err
	case <-t.C:
		return errSyncPending
	}
}

func (cs *channelSyncer) run() {
	for {
		cs.mu.Lock()
		if cs.want <= cs.done {
			cs.running = false
			close(cs.idle)
			cs.mu.Unlock()
			return
		}
		target := cs.want
		cs.mu.Unlock()

		started := time.Now()
		err := cs.sync(target)
		if took := time.Since(started); took >= syncSlowWarn {
			slog.Warn("wal sync slow", "aria", cs.key.aria, "channel", cs.key.channel, "ms", took.Milliseconds())
		}
		if err != nil {
			slog.Error("wal sync failed; records past the last durable index are lost if the machine stops now",
				"aria", cs.key.aria, "channel", cs.key.channel, "through", target, "err", err)
		}

		cs.mu.Lock()
		if err == nil && target > cs.done {
			cs.done = target
		}
		if err == nil && target >= cs.failed {
			cs.failed = 0
		}
		if err != nil {
			cs.want = cs.done
			cs.failed = max(cs.failed, target)
		}
		kept := cs.waiters[:0]
		for _, w := range cs.waiters {
			switch {
			case err != nil:
				w.ch <- err
			case w.idx <= cs.done:
				w.ch <- nil
			default:
				kept = append(kept, w)
			}
		}
		cs.waiters = kept
		cs.mu.Unlock()
	}
}

func (s *syncers) flushWithin(bound time.Duration) bool {
	deadline := time.Now().Add(bound)
	for _, cs := range s.all() {
		if !cs.flushBy(deadline) {
			return false
		}
	}
	return true
}

func (cs *channelSyncer) flushBy(deadline time.Time) bool {
	cs.mu.Lock()
	if !cs.running {
		cs.mu.Unlock()
		return true
	}
	idle := cs.idle
	cs.mu.Unlock()
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-idle:
		return true
	case <-t.C:
		return false
	}
}

func (cs *channelSyncer) flush() {
	cs.mu.Lock()
	if !cs.running {
		cs.mu.Unlock()
		return
	}
	idle := cs.idle
	cs.mu.Unlock()
	<-idle
}

func (s *XwalStore) syncChannel(aria, channel string, idx uint64) error {
	if err := s.trunks.WriteChannelThrough(aria, channel, idx); err != nil {
		return err
	}
	cs := s.syncs.get(syncKey{aria: aria, channel: channel}, func(through uint64) error {
		if s.syncs.before != nil {
			s.syncs.before(aria)
		}
		if gone, err := s.trunks.Vanished(aria); gone || err != nil {
			return err
		}
		return s.trunks.SyncChannelThrough(aria, channel, through)
	})
	return cs.through(idx, syncWaitBudget)
}

var errSyncPending = errors.New("not durable within the budget")

func (s *XwalStore) awaitParentSyncs(aria string) error {
	deadline := time.Now().Add(syncWaitBudget)
	type asked struct {
		cs  *channelSyncer
		idx uint64
	}
	var all []asked
	for _, cs := range s.syncs.of(aria) {
		cs.mu.Lock()
		want, failed := cs.want, cs.failed
		cs.mu.Unlock()
		if failed > want {
			last, err := s.lastIndexOf(aria, cs.key.channel)
			if err != nil {
				return fmt.Errorf("%s after a failed sync: %w", cs.key.channel, err)
			}
			want = max(want, min(failed, last))
		}
		all = append(all, asked{cs, want})
	}
	var errs []error
	for _, a := range all {
		left := time.Until(deadline)
		if left <= 0 {
			left = 0
		}
		if err := a.cs.reach(a.idx, left); err != nil {
			errs = append(errs, fmt.Errorf("%s through %d: %w", a.cs.key.channel, a.idx, err))
		}
	}
	return errors.Join(errs...)
}

func (s *XwalStore) lastIndexOf(aria, channel string) (uint64, error) {
	x, err := s.openNode(aria)
	if err != nil {
		return 0, err
	}
	defer x.Close()
	if !slices.ContainsFunc(x.Channels(), func(ch xwal.ChannelInfo) bool { return ch.Name == channel }) {
		return 0, fmt.Errorf("%s has no channel %q to read", aria, channel)
	}
	_, last, err := x.ChannelBounds(channel)
	return last, err
}

func (s *XwalStore) settleParent(aria string) {
	if err := s.awaitParentSyncs(aria); err != nil {
		slog.Warn("fork: the parent's records past its durable tail are left out of the fork", "parent", aria, "err", err)
	}
}

func (s *XwalStore) FlushSyncs() { s.syncs.flush() }
