package form

import "strings"

func (p Patch) Within(keys []string) (Patch, bool) {
	if len(keys) == 0 {
		return p, !p.IsIdentity()
	}
	pats := make([][]string, 0, len(keys))
	for _, k := range keys {
		if k == "" {
			return p, !p.IsIdentity()
		}
		pats = append(pats, strings.Split(k, "."))
	}
	var b withinBuilder
	b.patch(p, nil, pats)
	if b.root == nil {
		return Patch{}, false
	}
	return Patch{Object: b.root}, true
}

type withinStep struct {
	key   string
	fresh bool
}

type withinBuilder struct{ root *ObjectPatch }

func advance(pats [][]string, member string) (next [][]string, whole bool) {
	segs := strings.Split(member, ".")
	for _, pat := range pats {
		n := min(len(pat), len(segs))
		ok := true
		for i := 0; i < n; i++ {
			if !segmentMatch(pat[i], segs[i]) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if len(pat) <= len(segs) {
			return nil, true
		}
		next = append(next, pat[len(segs):])
	}
	return next, false
}

func (b *withinBuilder) patch(p Patch, at []withinStep, pats [][]string) {
	switch {
	case p.Object != nil:
		o := p.Object
		for k, c := range o.Update {
			next, whole := advance(pats, k)
			path := step(at, k, o.New[k])
			switch {
			case whole:
				b.place(path, func(op *ObjectPatch, leaf string) {
					setPatch(&op.Update, leaf, c)
					if o.New[k] {
						setBool(&op.New, leaf)
					}
				})
			case len(next) > 0:
				b.patch(c, path, next)
			}
		}
		for k, v := range o.Set {
			b.value(v, step(at, k, true), pats, k, false)
		}
		for k, v := range o.Delete {
			b.value(v, step(at, k, false), pats, k, true)
		}
	case p.Scalar != nil:
		b.scalar(p.Scalar.Before, p.Scalar.After, at, pats)
	}
}

func (b *withinBuilder) value(v Value, path []withinStep, pats [][]string, member string, deleted bool) {
	next, whole := advance(pats, member)
	if whole {
		b.place(path, func(op *ObjectPatch, leaf string) {
			if deleted {
				setValue(&op.Delete, leaf, v)
			} else {
				setValue(&op.Set, leaf, v)
			}
		})
		return
	}
	if len(next) == 0 {
		return
	}
	obj, ok := asObject(v)
	if !ok {
		return
	}
	for k, child := range obj {
		b.value(child, step(path, k, !deleted), next, k, deleted)
	}
}

func (b *withinBuilder) scalar(before, after Value, at []withinStep, pats [][]string) {
	bo, _ := asObject(before)
	ao, _ := asObject(after)
	seen := map[string]bool{}
	for _, m := range []map[string]Value{bo, ao} {
		for k := range m {
			if seen[k] {
				continue
			}
			seen[k] = true
			next, whole := advance(pats, k)
			if !whole && len(next) == 0 {
				continue
			}
			bv, inB := bo[k]
			av, inA := ao[k]
			switch {
			case inB && inA && whole:
				if !bv.Equal(av) {
					b.place(step(at, k, false), func(op *ObjectPatch, leaf string) {
						setPatch(&op.Update, leaf, Patch{Scalar: &ScalarPatch{Before: bv, After: av}})
					})
				}
			case inB && inA:
				b.scalar(bv, av, step(at, k, false), next)
			case inA:
				b.value(av, step(at, k, true), pats, k, false)
			default:
				b.value(bv, step(at, k, false), pats, k, true)
			}
		}
	}
}

func (b *withinBuilder) place(path []withinStep, put func(*ObjectPatch, string)) {
	if b.root == nil {
		b.root = &ObjectPatch{}
	}
	op := b.root
	for _, s := range path[:len(path)-1] {
		c, ok := op.Update[s.key]
		if !ok || c.Object == nil {
			c = Patch{Object: &ObjectPatch{}}
			setPatch(&op.Update, s.key, c)
		}
		if s.fresh {
			setBool(&op.New, s.key)
		}
		op = c.Object
	}
	put(op, path[len(path)-1].key)
}

func step(at []withinStep, k string, fresh bool) []withinStep {
	out := make([]withinStep, len(at)+1)
	copy(out, at)
	out[len(at)] = withinStep{key: k, fresh: fresh}
	return out
}

func setPatch(m *map[string]Patch, k string, p Patch) {
	if *m == nil {
		*m = map[string]Patch{}
	}
	(*m)[k] = p
}

func setValue(m *map[string]Value, k string, v Value) {
	if *m == nil {
		*m = map[string]Value{}
	}
	(*m)[k] = v
}

func setBool(m *map[string]bool, k string) {
	if *m == nil {
		*m = map[string]bool{}
	}
	(*m)[k] = true
}
