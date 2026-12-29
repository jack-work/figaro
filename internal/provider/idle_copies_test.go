package provider_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

const wire = "wire/v2"

type idleRig struct{ *rowsRig }

func (r idleRig) idles() store.CopiesDropped {
	r.t.Helper()
	r.starts()
	return r.passes(time.Nanosecond)
}

func (r idleRig) starts() {
	r.t.Helper()
	r.restarted()
	r.be.AddTranslatorEncoders(provider.NewOnAppend("responses",
		func(m message.Message, _ form.Snapshot) ([]json.RawMessage, error) {
			raw, err := json.Marshal(textOf(m))
			return []json.RawMessage{raw}, err
		},
		func() string { return wire },
		func(string) provider.Form { return nil },
		func(string) map[string]provider.Form { return nil },
		func(aria string) (arialog.Log[[]json.RawMessage], error) {
			return r.be.OpenTranslator(aria, "responses")
		}))
}

func (r idleRig) passes(idle time.Duration) store.CopiesDropped {
	r.t.Helper()
	got, err := r.be.DropIdleCopies(context.Background(), idle, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r idleRig) row(aria string, role message.Role, text, sent, fingerprint string) {
	r.t.Helper()
	e, err := r.ir(aria).Append(arialog.Entry[message.Message]{Payload: message.Message{
		Role: role, Content: []message.Content{message.TextContent(text)},
	}})
	if err != nil {
		r.t.Fatal(err)
	}
	rows := r.rows(aria)
	if tail, ok := rows.PeekTail(); ok && tail.FigaroLT == e.LT {
		if err := rows.TruncateFrom(tail.LT); err != nil {
			r.t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(sent)
	if _, err := rows.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: e.LT, Payload: []json.RawMessage{raw}, Fingerprint: fingerprint}); err != nil {
		r.t.Fatal(err)
	}
}

func (r idleRig) talks(aria, name, fingerprint string) []string {
	r.t.Helper()
	if _, err := r.asks(aria, fingerprint, -1); err != nil {
		r.t.Fatal(err)
	}
	r.row(aria, message.RoleInput, name+" asks", name+" asks", fingerprint)
	r.row(aria, message.RoleOutput, name+" answers", name+" answers, signed", fingerprint)
	r.row(aria, message.RoleInput, name+" is reminded", name+" is reminded in the old words", fingerprint)
	sent, err := r.asks(aria, fingerprint, -1)
	if err != nil {
		r.t.Fatal(err)
	}
	if !slices.Contains(sent, name+" answers, signed") || !slices.Contains(sent, name+" is reminded in the old words") {
		r.t.Fatalf("the rig sent %q", sent)
	}
	return sent
}

func (r idleRig) wants(aria string, want []string, then ...string) {
	r.t.Helper()
	got, err := r.asks(aria, wire, -1)
	if err != nil {
		r.t.Fatal(err)
	}
	if want := append(slices.Clone(want), then...); !slices.Equal(got, want) {
		r.t.Errorf("sent %q\nwant %q", got, want)
	}
}

func (r idleRig) own(aria string) int {
	r.t.Helper()
	return r.rows(aria).Len()
}

// What a rebuild cannot say again (signed thinking, a reminder in words no
// longer used) must come back after the rows were dropped, and only that is kept.
func TestTheRequestOfAnIdleFigaroIsTheOneItSentBefore(t *testing.T) {
	cases := map[string]func(r idleRig, aria string, sent []string){
		"it is asked": func(r idleRig, aria string, sent []string) {
			if got := r.idles(); got.Channels != 1 || r.own(aria) != 0 {
				r.t.Fatalf("dropped %+v, %d rows left", got, r.own(aria))
			}
			r.wants(aria, sent)
		},
		"its next message lands first": func(r idleRig, aria string, sent []string) {
			r.idles()
			r.says(aria, "again")
			r.wants(aria, sent, "again")
		},
		"it was idle a second time before it was asked": func(r idleRig, aria string, sent []string) {
			r.idles()
			r.says(aria, "again")
			r.idles()
			r.wants(aria, sent, "again")
		},
		"it was asked and is idle again": func(r idleRig, aria string, sent []string) {
			r.idles()
			r.wants(aria, sent)
			r.idles()
			r.wants(aria, sent)
		},
		"the first request was stopped": func(r idleRig, aria string, sent []string) {
			r.idles()
			if _, err := r.asks(aria, wire, 1); err == nil {
				r.t.Fatal("the rebuild was meant to be stopped")
			}
			r.restarted()
			r.wants(aria, sent)
		},
		"a fork born before reads its rows, and is asked": func(r idleRig, aria string, sent []string) {
			fork := r.born(aria, "fork")
			born := r.own(aria)
			forks, parents := r.talks(fork, "f", wire), r.talks(aria, "b", wire)
			r.idles()
			if r.own(aria) != born || r.own(fork) != born {
				r.t.Fatalf("the fork was born with %d rows; %d are left in the parent, %d in the fork", born, r.own(aria), r.own(fork))
			}
			r.wants(fork, forks)
			r.wants(aria, parents)
		},
		"a fork born after it was dropped": func(r idleRig, aria string, sent []string) {
			r.idles()
			fork := r.born(aria, "fork")
			r.says(fork, "f")
			r.wants(aria, sent)
			r.passes(time.Hour)
			got, err := r.asks(fork, wire, -1)
			if err != nil || !slices.Equal(got[:len(sent)], sent) || got[len(got)-1] != "f" {
				r.t.Fatalf("the fork sent %q, its parent sent %q before: %v", got, sent, err)
			}
		},
		"some rows are of an older encoding under a newer tail": func(r idleRig, aria string, sent []string) {
			r.row(aria, message.RoleOutput, "b answers", "b answers, signed", "wire/v1")
			r.row(aria, message.RoleInput, "b asks", "b asks", wire)
			sent, _ = r.asks(aria, wire, -1)
			r.idles()
			r.wants(aria, sent)
		},
		"its parent holds more of the record the fork was born at": func(r idleRig, aria string, sent []string) {
			fork := r.born(aria, "fork")
			if err := r.rows(fork).Clear(); err != nil {
				r.t.Fatal(err)
			}
			r.says(fork, "f")
			sent, err := r.asks(fork, wire, -1)
			if err != nil || slices.Contains(sent, "a answers, signed") {
				r.t.Fatalf("the fork sent %q: %v", sent, err)
			}
			r.idles()
			r.wants(fork, sent)
		},
		"what was kept goes once its rows are back": func(r idleRig, aria string, sent []string) {
			r.idles()
			kept, _ := filepath.Glob(filepath.Join(r.dir, "translations-v2/responses/*/.aside"))
			r.passes(time.Hour)
			still, _ := filepath.Glob(filepath.Join(r.dir, "translations-v2/responses/*/.aside"))
			r.wants(aria, sent)
			r.passes(time.Hour)
			left, _ := filepath.Glob(filepath.Join(r.dir, "translations-v2/responses/*/.aside"))
			if len(kept) != 1 || len(still) != 1 || len(left) != 0 {
				r.t.Fatalf("kept %v, before the rebuild %v, after it %v", kept, still, left)
			}
			r.wants(aria, sent)
		},
		"what was kept does not read": func(r idleRig, aria string, sent []string) {
			r.idles()
			kept, _ := filepath.Glob(filepath.Join(r.dir, "translations-v2/responses/*/.aside"))
			if err := os.WriteFile(kept[0], []byte(`{"lt":`), 0o600); err != nil {
				r.t.Fatal(err)
			}
			r.wants(aria, r.history(aria))
		},
		"it is not idle, or the setting is 0": func(r idleRig, aria string, sent []string) {
			r.starts()
			for _, idle := range []time.Duration{time.Hour, 0} {
				if got := r.passes(idle); got.Seen != 1 || got.Channels != 0 || r.own(aria) != len(sent) {
					r.t.Fatalf("idle %v: dropped %+v, %d of %d rows left", idle, got, r.own(aria), len(sent))
				}
			}
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			r := idleRig{newRowsRig(t)}
			aria := r.born("", "aria")
			run(r, aria, r.talks(aria, "a", wire))
		})
	}
}

// Rows of an encoding that is no longer spoken are cleared by the next send:
// nothing of them is worth a byte.
func TestRowsOfADeadEncodingAreDroppedWhole(t *testing.T) {
	r := idleRig{newRowsRig(t)}
	aria := r.born("", "aria")
	r.talks(aria, "a", "wire/v1")
	if got := r.idles(); got.Channels != 1 || got.Aside != 0 {
		t.Fatalf("dropped %+v", got)
	}
	r.wants(aria, r.history(aria))
}

// The provider refuses the thinking that came back: it is left out, and it
// must not come back a second time.
func TestRefusedThinkingIsNotTakenFromWhatWasKept(t *testing.T) {
	for _, who := range []string{"the figaro", "a fork born since"} {
		t.Run(who, func(t *testing.T) {
			r := idleRig{newRowsRig(t)}
			aria := r.born("", "aria")
			r.talks(aria, "a", wire)
			r.idles()
			if who != "the figaro" {
				aria = r.born(aria, "fork")
				r.says(aria, "f")
			}
			refuses(r, aria)
		})
	}
}

func refuses(r idleRig, aria string) {
	r.t.Helper()
	var sent [][]string
	err := provider.SendWhole(context.Background(), aria, r.memory(aria), deafBus{}, func(ctx context.Context, _ provider.Bus) error {
		seq, err := provider.RequestRows(r.config(ctx, aria, wire, nil))
		if err != nil {
			return err
		}
		raws, _ := provider.CollectRows(seq)
		var texts []string
		for _, raw := range raws {
			var text string
			_ = json.Unmarshal(raw, &text)
			texts = append(texts, text)
		}
		sent = append(sent, texts)
		if slices.Contains(texts, "a answers, signed") {
			return &provider.ThinkingRefused{Err: errors.New("bound to a different conversation")}
		}
		return nil
	})
	if err != nil || len(sent) != 2 {
		r.t.Fatalf("%d requests %q: %v", len(sent), sent, err)
	}
	r.restarted()
	r.wants(aria, r.history(aria))
}
