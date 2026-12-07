package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type schedAria struct {
	id     string
	conv   bool
	ir     []string
	trans  []string
	form   map[string]string
	seq    uint64
	target string
	forked bool
}

type schedOracle struct {
	t     *testing.T
	root  string
	seg   int
	be    *XwalBackend
	live  []*schedAria
	dead  map[string]bool
	trace []string
}

var schedKeys = []string{"k0", "k1", "k2", "n.a", "n.b"}
var schedValues = []string{`1`, `"s"`, `true`, `22`, `"t u"`}

func (o *schedOracle) fail(format string, args ...any) {
	o.t.Helper()
	o.t.Fatalf("%s\nschedule:\n  %s", fmt.Sprintf(format, args...), strings.Join(o.trace, "\n  "))
}

func (o *schedOracle) step(format string, args ...any) {
	o.trace = append(o.trace, fmt.Sprintf(format, args...))
}

func irLine(e arialog.Entry[message.Message]) string {
	text := ""
	if len(e.Payload.Content) > 0 {
		text = e.Payload.Content[0].Text
	}
	return fmt.Sprintf("%d:%s:%s", e.LT, e.Payload.Role, text)
}

func transLine(e arialog.Entry[[]json.RawMessage]) string {
	rows := make([]string, len(e.Payload))
	for i, r := range e.Payload {
		rows[i] = string(r)
	}
	return fmt.Sprintf("%d@%d:%s", e.LT, e.FigaroLT, strings.Join(rows, ","))
}

func (o *schedOracle) observeIR(id string) []string {
	o.t.Helper()
	lg, err := o.be.OpenFigIR(id)
	if err != nil {
		o.fail("open IR of %s: %v", id, err)
	}
	var out []string
	for _, e := range lg.Read() {
		out = append(out, irLine(e))
	}
	return out
}

func (o *schedOracle) observeTrans(id string) []string {
	o.t.Helper()
	lg, err := o.be.OpenTranslator(id, "anthropic")
	if err != nil {
		o.fail("open translator of %s: %v", id, err)
	}
	var out []string
	for _, e := range lg.Read() {
		out = append(out, transLine(e))
	}
	return out
}

func (o *schedOracle) observeForm(id string) map[string]string {
	o.t.Helper()
	snap, err := o.be.FormState(id)
	if err != nil {
		o.fail("form of %s: %v", id, err)
	}
	out := map[string]string{}
	for _, k := range schedKeys {
		if raw, ok := snap.Get(k); ok {
			out[k] = string(raw)
		}
	}
	return out
}

func (o *schedOracle) check(when string) {
	o.t.Helper()
	for _, a := range o.live {
		if !a.conv {
			got, err := o.be.roleTargetOnDisk(a.id)
			if err != nil || got != a.target {
				o.fail("%s: role target of %s is %q (%v), want %q", when, a.id, got, err, a.target)
			}
		}
		if got := o.observeForm(a.id); !maps.Equal(got, a.form) {
			o.fail("%s: form of %s\n got %v\nwant %v", when, a.id, got, a.form)
		}
		if got, err := o.be.FormLastSeq(a.id, "p", "c"); err != nil || got != a.seq {
			o.fail("%s: last seq of %s is %d (%v), want %d", when, a.id, got, err, a.seq)
		}
		if !a.conv {
			continue
		}
		if got := o.observeIR(a.id); !slices.Equal(got, a.ir) {
			o.fail("%s: IR of %s\n got %v\nwant %v", when, a.id, got, a.ir)
		}
		if got := o.observeTrans(a.id); !slices.Equal(got, a.trans) {
			o.fail("%s: translations of %s\n got %v\nwant %v", when, a.id, got, a.trans)
		}
	}
	for id := range o.dead {
		if _, ok := o.be.Node(id); ok {
			o.fail("%s: removed %s is still a node", when, id)
		}
	}
}

func (o *schedOracle) pickLive(s *byteStream, conv bool) *schedAria {
	var pool []*schedAria
	for _, a := range o.live {
		if !conv || a.conv {
			pool = append(pool, a)
		}
	}
	if len(pool) == 0 {
		return nil
	}
	return pool[s.pick(len(pool))]
}

func (o *schedOracle) adopt(id string, conv bool) *schedAria {
	a := &schedAria{id: id, conv: conv, form: o.observeForm(id)}
	if !conv {
		if snap, err := o.be.FormState(id); err == nil {
			if v := snap.Lookup(targetAriaKey); v != nil {
				a.target = *v
			}
		}
	}
	seq, err := o.be.FormLastSeq(id, "p", "c")
	if err != nil {
		o.fail("last seq of %s: %v", id, err)
	}
	a.seq = seq
	if conv {
		a.ir = o.observeIR(id)
		a.trans = o.observeTrans(id)
	}
	o.live = append(o.live, a)
	return a
}

func schedPatch(s *byteStream, model map[string]string) (form.Patch, map[string]string) {
	next := maps.Clone(model)
	set := map[string]json.RawMessage{}
	var remove []string
	k := schedKeys[s.pick(len(schedKeys))]
	if s.pick(4) == 0 {
		remove = append(remove, k)
		delete(next, k)
	} else {
		v := schedValues[s.pick(len(schedValues))]
		set[k] = json.RawMessage(v)
		next[k] = v
	}
	return form.Build(form.Snapshot{}, set, remove), next
}

func lastLT(lines []string) uint64 {
	if len(lines) == 0 {
		return 0
	}
	var lt uint64
	fmt.Sscanf(lines[len(lines)-1], "%d", &lt)
	return lt
}

func figLTOf(line string) uint64 {
	var lt, fig uint64
	fmt.Sscanf(line, "%d@%d", &lt, &fig)
	return fig
}

func (o *schedOracle) reopen(abandon bool) {
	o.t.Helper()
	var err error
	if abandon {
		err = o.be.Abandon()
	} else {
		err = o.be.Close()
	}
	if err != nil {
		o.fail("close: %v", err)
	}
	if o.be, err = NewXwalBackend(o.root, o.seg); err != nil {
		o.fail("reopen: %v", err)
	}
}

func (o *schedOracle) run(s *byteStream) {
	o.t.Helper()
	for ops := 0; ops < 40; ops++ {
		c, ok := s.next()
		if !ok {
			return
		}
		switch c % 15 {
		case 0:
			if len(o.live) >= 8 {
				continue
			}
			outfit, err := o.be.CreateOutfit("fuzz", message.Patch{})
			if err != nil {
				o.fail("create outfit: %v", err)
			}
			id, err := o.be.CreateConversation(outfit)
			if err != nil {
				o.fail("create conversation: %v", err)
			}
			o.step("conv %s", id)
			o.adopt(id, true)
		case 1:
			if len(o.live) >= 8 {
				continue
			}
			parent := ""
			want := map[string]string{}
			if p := o.pickLive(s, false); p != nil && !p.conv && s.pick(2) == 0 {
				parent, want = p.id, p.form
			}
			birth, next := schedPatch(s, want)
			id, _, err := o.be.CreateForm(parent, birth)
			if err != nil {
				o.fail("create form under %q: %v", parent, err)
			}
			o.step("form %s under %q", id, parent)
			a := o.adopt(id, false)
			if !maps.Equal(a.form, next) {
				o.fail("form %s born under %q\n got %v\nwant %v", id, parent, a.form, next)
			}
		case 2, 3:
			a := o.pickLive(s, false)
			if a == nil {
				continue
			}
			p, next := schedPatch(s, a.form)
			if _, err := o.be.ApplyForm(a.id, p); err != nil {
				o.fail("patch %s: %v", a.id, err)
			}
			o.step("patch %s -> %v", a.id, next)
			a.form = next
		case 4, 5:
			a := o.pickLive(s, true)
			if a == nil {
				continue
			}
			lg, err := o.be.OpenFigIR(a.id)
			if err != nil {
				o.fail("open IR %s: %v", a.id, err)
			}
			text := fmt.Sprintf("m%d", ops)
			e, err := lg.Append(arialog.Entry[message.Message]{Payload: message.Message{
				Role: message.RoleInput, Content: []message.Content{message.TextContent(text)},
			}})
			if err != nil {
				o.fail("IR append %s: %v", a.id, err)
			}
			if want := lastLT(a.ir) + 1; e.LT != want {
				o.fail("IR append %s landed at %d, want %d", a.id, e.LT, want)
			}
			o.step("ir %s %s at %d", a.id, text, e.LT)
			a.ir = append(a.ir, irLine(e))
		case 6:
			a := o.pickLive(s, true)
			if a == nil {
				continue
			}
			lg, err := o.be.OpenTranslator(a.id, "anthropic")
			if err != nil {
				o.fail("open translator %s: %v", a.id, err)
			}
			row := json.RawMessage(fmt.Sprintf(`{"r":%d}`, ops))
			e, err := lg.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: lastLT(a.ir), Payload: []json.RawMessage{row}})
			if err != nil {
				o.fail("translator append %s: %v", a.id, err)
			}
			if want := lastLT(a.trans) + 1; e.LT != want {
				o.fail("translator append %s landed at %d, want %d", a.id, e.LT, want)
			}
			o.step("trans %s at %d@%d", a.id, e.LT, e.FigaroLT)
			a.trans = append(a.trans, transLine(e))
		case 7:
			a := o.pickLive(s, true)
			if a == nil || len(a.trans) == 0 || a.forked {
				continue
			}
			i := s.pick(len(a.trans))
			lt := lastLT(a.trans[:i+1])
			lg, err := o.be.OpenTranslator(a.id, "anthropic")
			if err != nil {
				o.fail("open translator %s: %v", a.id, err)
			}
			err = lg.TruncateFrom(lt)
			o.step("cut %s translations from %d: %v", a.id, lt, err)
			if errors.Is(err, arialog.ErrBelowForkBase) {
				continue
			}
			if err != nil {
				o.fail("cut %s translations from %d: %v", a.id, lt, err)
			}
			a.trans = a.trans[:i]
		case 8, 9:
			a := o.pickLive(s, true)
			if a == nil || len(o.live) >= 8 {
				continue
			}
			at := uint64(0)
			if c%15 == 9 && len(a.ir) > 0 {
				at = lastLT(a.ir[:s.pick(len(a.ir))+1])
			}
			freshAt := false
			if at > 0 {
				owner, err := o.be.store.OwnerOf(a.id, at)
				if err != nil {
					o.fail("owner of %s at %d: %v", a.id, at, err)
				}
				freshAt = owner.IsRoot || owner.Stump != ""
			}
			var cont, alt string
			var err error
			if at == 0 {
				cont, alt, err = o.be.Fork(a.id)
			} else {
				cont, alt, err = o.be.ForkAt(a.id, at)
			}
			if err != nil {
				o.fail("fork %s at %d: %v", a.id, at, err)
			}
			o.step("fork %s at %d -> cont %s alt %s", a.id, at, cont, alt)
			if cont != a.id {
				o.fail("fork of %s continued as %s", a.id, cont)
			}
			a.forked = true
			child := o.adopt(alt, true)
			wantIR, wantTrans := a.ir, a.trans
			if at > 0 {
				wantIR = nil
				for _, l := range a.ir {
					if lastLT([]string{l}) <= at {
						wantIR = append(wantIR, l)
					}
				}
				wantTrans = nil
				if !freshAt {
					for _, l := range a.trans {
						if figLTOf(l) <= at {
							wantTrans = append(wantTrans, l)
						}
					}
				}
			}
			if len(child.ir) < len(wantIR) || !slices.Equal(child.ir[:len(wantIR)], wantIR) {
				o.fail("fork %s at %d: child IR\n got %v\nwant prefix %v", a.id, at, child.ir, wantIR)
			}
			if !slices.Equal(child.trans, wantTrans) {
				o.fail("fork %s at %d: child translations\n got %v\nwant %v", a.id, at, child.trans, wantTrans)
			}
		case 10:
			a := o.pickLive(s, false)
			if a == nil {
				continue
			}
			set := o.be.DeleteSet(a.id)
			if err := o.be.Remove(a.id, true); err != nil {
				o.fail("remove %s: %v", a.id, err)
			}
			o.step("remove %s took %v", a.id, set)
			gone := map[string]bool{a.id: true}
			for _, id := range set {
				gone[id] = true
			}
			o.live = slices.DeleteFunc(o.live, func(x *schedAria) bool { return gone[x.id] })
			for id := range gone {
				o.dead[id] = true
			}
		case 12:
			a := o.pickLive(s, false)
			if a == nil {
				continue
			}
			p, next := schedPatch(s, a.form)
			if maps.Equal(next, a.form) {
				if _, err := o.be.ApplyFormWrite(a.id, FormWrite{Patch: p}); err != nil {
					o.fail("unsequenced no-op write to %s: %v", a.id, err)
				}
				o.step("write %s unsequenced no-op", a.id)
				continue
			}
			a.seq++
			v, err := o.be.ApplyFormWrite(a.id, FormWrite{Patch: p, Origin: Origin{Principal: "p", Client: "c", Seq: a.seq}})
			if err != nil {
				o.fail("seq %d write to %s: %v", a.seq, a.id, err)
			}
			if v.Duplicate {
				o.fail("seq %d write to %s was taken for a retry", a.seq, a.id)
			}
			o.step("write %s seq %d -> %v", a.id, a.seq, next)
			a.form = next
		case 13:
			a := o.pickLive(s, false)
			if a == nil || a.seq == 0 {
				continue
			}
			p, _ := schedPatch(s, a.form)
			v, err := o.be.ApplyFormWrite(a.id, FormWrite{Patch: p, Origin: Origin{Principal: "p", Client: "c", Seq: a.seq}})
			o.step("retry %s seq %d: %+v %v", a.id, a.seq, v, err)
			if err != nil {
				o.fail("retry of seq %d to %s: %v", a.seq, a.id, err)
			}
			if !v.Duplicate {
				o.fail("retry of seq %d to %s was applied again", a.seq, a.id)
			}
		case 14:
			a := o.pickLive(s, false)
			if a == nil || a.conv {
				continue
			}
			target := []string{"", "t1", "t2"}[s.pick(3)]
			var p form.Patch
			if target == "" {
				p = form.Build(form.Snapshot{}, map[string]json.RawMessage{}, []string{targetAriaKey})
			} else {
				p = form.Build(form.Snapshot{}, map[string]json.RawMessage{targetAriaKey: json.RawMessage(`"` + target + `"`)}, nil)
			}
			_, err := o.be.ApplyForm(a.id, p)
			o.step("target %s -> %q: %v", a.id, target, err)
			if err != nil {
				continue
			}
			a.target = target
		case 11:
			abandon := s.pick(2) == 0
			o.step("reopen abandon=%v", abandon)
			o.reopen(abandon)
		}
		o.check("after op")
	}
}

// One sequential schedule of births, forks, patches, appends, cuts, removals
// and reopens, checked after every step against a model that predicts every
// aria's form keys, IR and translations.
func FuzzStoreSchedule(f *testing.F) {
	f.Add([]byte{0, 4, 4, 2, 0, 6, 4, 6, 8, 0, 4, 11, 0})
	f.Add([]byte{0, 4, 4, 4, 6, 6, 6, 9, 0, 1, 7, 0, 0, 11, 1})
	f.Add([]byte{1, 0, 0, 0, 1, 1, 0, 0, 1, 2, 2, 1, 1, 0, 10, 0, 11, 0})
	f.Add([]byte{0, 2, 0, 0, 0, 2, 0, 1, 1, 2, 0, 2, 0, 3, 3, 2, 0, 4, 2, 11, 1, 2, 0, 0, 1})
	f.Add([]byte{0, 4, 4, 4, 9, 0, 1, 4, 1, 10, 0, 11, 0})
	f.Fuzz(func(t *testing.T, script []byte) {
		if len(script) > 160 {
			return
		}
		ev, secs, marks := CheckpointDefaultsForTest()
		SetCheckpointDefaults(3, 0, 2)
		defer SetCheckpointDefaults(ev, secs, marks)
		root := t.TempDir()
		be, err := NewXwalBackend(root, 512)
		if err != nil {
			t.Fatal(err)
		}
		o := &schedOracle{t: t, root: root, seg: 512, be: be, dead: map[string]bool{}}
		defer func() { o.be.Close() }()
		o.run(&byteStream{b: script})
		o.reopen(false)
		o.check("final reopen")
		t.Logf("schedule:\n  %s", strings.Join(o.trace, "\n  "))
	})
}
