package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/figwal/disk"
)

var ErrParentNotDurable = errors.New("the parent's last writes are not durable yet; retry the fork")

var ErrParentUnreadable = errors.New("the parent's form cannot be read")

var ErrBoundWithoutAParent = errors.New("a fork bounded by its parent's board needs a live parent to bound it by")

var residentAuthorityPaths = []string{"system", form.SandboxBoundKey, form.SandboxUnreapedKey}

type authorityLift func(inherited uint64) (message.Patch, error)

type birthWrite func(inherited uint64, patch message.Patch) (message.Patch, error)

func (b *XwalBackend) writtenAtBirth(parent string, lift authorityLift, bound func(form.Snapshot) (message.Patch, error)) BirthOption {
	if lift == nil && bound == nil {
		return nil
	}
	return func(s *birthSpec) {
		s.lift = func(inherited uint64, patch message.Patch) (message.Patch, error) {
			birth := patch
			if lift != nil {
				lifted, err := lift(inherited)
				if err != nil {
					return message.Patch{}, err
				}
				patch = form.Merge(lifted, patch)
			}
			if bound == nil {
				return patch, nil
			}
			was, err := b.FormStateAt(parent, inherited)
			if trimmedAway(err) {
				live, lerr := b.FormState(parent)
				if lerr != nil {
					return message.Patch{}, fmt.Errorf("%w: %w", ErrParentUnreadable, lerr)
				}
				return models.StampRoute(live, form.Merge(residentAuthority(form.Snapshot{}, false, live), birth)), nil
			}
			if err != nil {
				return message.Patch{}, fmt.Errorf("%w: the inherited form: %w", ErrParentUnreadable, err)
			}
			held, err := bound(was.Apply(patch))
			if err != nil {
				return message.Patch{}, err
			}
			return models.StampRoute(was, form.Merge(patch, held)), nil
		}
	}
}

func trimmedAway(err error) bool {
	return errors.Is(err, ErrBelowFloor) || errors.Is(err, disk.ErrCompacted)
}

func residentAuthority(was form.Snapshot, exact bool, now form.Snapshot) message.Patch {
	var out message.Patch
	for _, path := range residentAuthorityPaths {
		before, had := was.Get(path)
		after, has := now.Get(path)
		if exact && had == has && (!has || form.NewValue(before).Equal(form.NewValue(after))) {
			continue
		}
		out = form.Merge(out, replaceAt(strings.Split(path, "."), before, had, after, has))
	}
	return out
}

func replaceAt(path []string, before json.RawMessage, had bool, after json.RawMessage, has bool) message.Patch {
	leaf := path[len(path)-1]
	var was form.Value
	if had {
		was = form.NewValue(before)
	}
	o := &form.ObjectPatch{}
	if has {
		o.Update = map[string]form.Patch{leaf: {Scalar: &form.ScalarPatch{Before: was, After: form.NewValue(after)}}}
	} else {
		o.Delete = map[string]form.Value{leaf: was}
	}
	p := form.Patch{Object: o}
	for i := len(path) - 2; i >= 0; i-- {
		p = form.Patch{Object: &form.ObjectPatch{Update: map[string]form.Patch{path[i]: p}}}
	}
	return p
}

func (b *XwalBackend) authorityAtFork(parent string, atMainLT uint64, warm *formState) (authorityLift, error) {
	if warm == nil {
		if b.store.awaitParentSyncs(parent) != nil && b.store.formUnsynced(parent) {
			return nil, ErrParentNotDurable
		}
		return nil, nil
	}
	target, now := warm.version, warm.snap
	if atMainLT > 0 && !b.store.atOrPastMainTail(parent, atMainLT) {
		cut, err := b.store.formIndexAt(parent, atMainLT)
		if err != nil {
			return nil, fmt.Errorf("%w: the cut: %w", ErrParentUnreadable, err)
		}
		cutState, err := b.FormStateAt(parent, cut)
		switch {
		case trimmedAway(err):
			cut = target
		case err != nil:
			return nil, fmt.Errorf("%w: the cut: %w", ErrParentUnreadable, err)
		default:
			now = cutState
		}
		target = cut
	}
	return func(inherited uint64) (message.Patch, error) {
		if inherited >= target {
			return message.Patch{}, nil
		}
		was, err := b.FormStateAt(parent, inherited)
		return residentAuthority(was, err == nil, now), nil
	}, nil
}

func (s *XwalStore) formIndexAt(aria string, atMainLT uint64) (uint64, error) {
	x, err := s.trunks.Head(aria)
	if err != nil {
		return 0, err
	}
	defer x.Close()
	return x.ChannelIndexAt(chanForm, atMainLT)
}

func (s *XwalStore) atOrPastMainTail(aria string, atMainLT uint64) bool {
	x, err := s.trunks.Head(aria)
	if err != nil {
		return false
	}
	defer x.Close()
	return atMainLT >= mainTailOf(x)
}

func (s *XwalStore) formUnsynced(aria string) bool {
	for _, cs := range s.syncs.of(aria) {
		if cs.key.channel != chanForm {
			continue
		}
		cs.mu.Lock()
		behind := max(cs.want, cs.failed) > cs.done
		cs.mu.Unlock()
		if behind {
			return true
		}
	}
	return false
}
