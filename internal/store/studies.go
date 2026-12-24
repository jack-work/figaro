package store

import (
	"github.com/jack-work/figaro/internal/progress"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

const StudiesKey = form.StudiesKey

const legacyLibrettoPrefix = "@libretto::"

func legacyLibrettoSource(id string) (string, bool) {
	rest, ok := strings.CutPrefix(id, legacyLibrettoPrefix)
	return rest, ok && rest != ""
}

func isReservedStump(id string) bool {
	if id == topologyStump || isReservedForm(id) {
		return true
	}
	_, legacy := legacyLibrettoSource(id)
	return legacy
}

type declarations struct {
	want       map[string][]string
	unreadable []string
	unfinished []string
	stopped    error
}

func (b *XwalBackend) studiersBySource() (want map[string][]string, unreadable []string) {
	d := b.scanDeclarations()
	return d.want, d.unreadable
}

func (b *XwalBackend) scanDeclarations() declarations {
	if hook := b.scanningDeclarations; hook != nil {
		hook()
	}
	d := declarations{want: map[string][]string{}}
	seals := sealsFound{unread: map[string]error{}}
	for _, n := range b.store.Nodes() {
		if n.ID == rootID || isReservedStump(n.ID) || b.Buried(n.ID) {
			continue
		}
		progress.Bump(1)
		snap, err := b.peekFormState(n.ID)
		if err != nil {
			if !FormGone(err) {
				d.unreadable = append(d.unreadable, n.ID)
				seals.unread[n.ID] = err
			}
			if d.stopped == nil && IsTheWholeStores(err) {
				d.stopped = err
			}
			continue
		}
		if sealedToDelete(snap) {
			seals.sealed = append(seals.sealed, n.ID)
		}
		declared, err := form.ReadStudies(snap)
		if err != nil {
			d.unreadable = append(d.unreadable, n.ID)
			d.unfinished = append(d.unfinished, n.ID)
			continue
		}
		for _, formID := range declared {
			src := strings.TrimPrefix(formID, "@")
			d.want[src] = append(d.want[src], n.ID)
		}
	}
	b.sealedAtScan.Store(&seals)
	if hook := b.declarationsScanned; hook != nil {
		hook()
	}
	return d
}

func (b *XwalBackend) peekFormState(id string) (form.Snapshot, error) {
	if isReservedForm(id) || b.IsHusk(id) {
		return b.FormState(id)
	}
	b.mu.Lock()
	f := b.forms[id]
	b.mu.Unlock()
	if f != nil {
		return f.Read().Snapshot, nil
	}
	if b.closed.Load() {
		return form.Snapshot{}, ErrClosed
	}
	if err := b.refuseUnreadableChannel(id, chanForm); err != nil {
		return form.Snapshot{}, err
	}
	opened, err := OpenForm(&xwalFormLog{backend: b, ariaID: id})
	if err != nil {
		return form.Snapshot{}, err
	}
	defer opened.Close()
	return opened.Read().Snapshot, nil
}
