package store

import (
	"slices"
	"time"
)

type TopologyFeed struct {
	Born     func(id, parent string)
	Liveness func(id string, live bool)
	Limits   func(id string)
	Grants   func(ids []string)
}

func (b *XwalBackend) Feed(f TopologyFeed) { b.feed.Store(&f) }

func (b *XwalBackend) EveryNode() []NodeView { return b.store.Nodes() }

func (b *XwalBackend) born(id string) {
	f := b.feed.Load()
	if f == nil || f.Born == nil {
		return
	}
	parent := rootID
	if t, ok := b.store.trunks.InfoLight(id); ok {
		switch {
		case t.Parent != "":
			parent = t.Parent
		case t.Stump != "":
			parent = t.Stump
		}
	}
	f.Born(id, parent)
}

func (b *XwalBackend) livenessChanged(id string, meta *AriaMeta) {
	if f := b.feed.Load(); f != nil && f.Liveness != nil {
		f.Liveness(id, meta.CountsAt(time.Now().UnixMilli()))
	}
}

func (b *XwalBackend) roleLifeChanged(id string) {
	b.rolesMu.Lock()
	target := b.roles.byForm[id]
	b.rolesMu.Unlock()
	b.grantsChanged(target)
}

func (b *XwalBackend) grantsChanged(ids ...string) {
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == "" })
	if len(ids) == 0 {
		return
	}
	if f := b.feed.Load(); f != nil && f.Grants != nil {
		f.Grants(ids)
	}
}

func (b *XwalBackend) limitsChanged(id string) {
	if f := b.feed.Load(); f != nil && f.Limits != nil {
		f.Limits(id)
	}
}
