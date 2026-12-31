package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

func refuseFreshFork(req rpc.ForkRequest) error {
	if !req.Fresh {
		return nil
	}
	if req.Seat == "" {
		return errors.New("fork: a fresh successor is the seat's: name the role it takes")
	}
	if req.AtTurn > 0 || req.AtLT > 0 {
		return errors.New("fork: a fresh successor keeps no turns; give no turn or LT")
	}
	return nil
}

func (h *handlers) freshBirth(holder string, board form.Snapshot, dress form.Patch) (form.Patch, error) {
	keys, err := h.carriedToSuccessor(holder, board)
	if err != nil {
		return form.Patch{}, fmt.Errorf("fork: %w", err)
	}
	route, drops := routeOf(board)
	for k, v := range route {
		keys[k] = v
	}
	copied(board, keys, append([]string{"mantra"}, lifetimeSpanKeys...)...)
	return form.Merge(form.Build(form.Snapshot{}, keys, drops), dress), nil
}

func (h *handlers) bearFresh(ctx context.Context, holder string, board form.Snapshot, outfits []string, birth form.Patch) (string, error) {
	cwd := ""
	if v := board.Lookup("system.cwd"); v != nil {
		cwd = *v
	}
	cwd = h.birthCwd(cwd)
	if len(outfits) == 0 {
		if worn := h.bornUnder(holder); worn != "" {
			id, _, err := h.angelus.Backend.ForkWith(worn, 0, childBirthPatch(birth, cwd), mintedBy(ctx), bootStamp(cwd))
			return id, err
		}
	}
	named := len(outfits) > 0
	loaded, _ := h.settings()
	name := loaded.Config.DefaultOutfit
	var stump form.Patch
	var err error
	if named {
		name = strings.Join(outfits, ",")
		stump, err = h.dress(outfits, nil)
	} else {
		stump, err = h.dressDefault()
	}
	if err != nil {
		return "", err
	}
	parent, err := h.birthParent(h.angelus.Backend, stump, name, named)
	if err != nil {
		return "", err
	}
	id, _, err := h.angelus.Backend.ForkWith(parent, 0, childBirthPatch(birth, cwd), mintedBy(ctx), bootStamp(cwd))
	return id, err
}

func (h *handlers) seatLifetimeBoard(seat string) (form.Snapshot, error) {
	meta, err := h.angelus.Backend.Meta(seat)
	if err != nil {
		return form.Snapshot{}, fmt.Errorf("fork: seat %s: %w", seat, err)
	}
	if meta == nil || !meta.MintedAtRoot {
		return form.Snapshot{}, nil
	}
	snap, err := h.angelus.Backend.FormState(seat)
	if err != nil {
		return form.Snapshot{}, fmt.Errorf("fork: seat %s: %w", seat, err)
	}
	return snap, nil
}

func withSeatLifetime(dress form.Patch, holder, seat form.Snapshot) form.Patch {
	ttl, ok := holder.Get(store.SystemTTLKey)
	if !ok {
		ttl = json.RawMessage(`"0"`)
	}
	if own, ok := seat.Get(store.SystemTTLKey); ok && seatLifetimeWins(own, ttl) {
		ttl = own
	}
	set := map[string]json.RawMessage{store.SystemTTLKey: ttl}
	var drop []string
	for _, key := range []string{store.SystemKeepaliveKey, store.SystemTTLMaxKey} {
		if span, ok := holder.Get(key); ok {
			set[key] = span
		} else {
			drop = append(drop, key)
		}
	}
	return form.Merge(dress, form.Build(form.Snapshot{}, set, drop))
}

func seatLifetimeWins(seat, holder json.RawMessage) bool {
	s, err := store.ParseTTL(lifetimeText(seat))
	if err != nil {
		return false
	}
	if s <= 0 {
		return false
	}
	h, err := store.ParseTTL(lifetimeText(holder))
	return err == nil && (h <= 0 || s < h)
}

func (h *handlers) bornUnder(id string) string {
	for id != "" {
		node, ok := h.angelus.Backend.NodeLink(id)
		if !ok {
			return ""
		}
		if node.Kind == store.KindNull {
			return ""
		}
		if node.Kind != store.KindConversation {
			return node.ID
		}
		id = node.Parent
	}
	return ""
}
