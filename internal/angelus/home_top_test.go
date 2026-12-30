package angelus

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/hierarchy"
)

func TestASandboxedFigaroThatFitsNowhereGoesHomeToTheTop(t *testing.T) {
	for _, row := range []struct {
		name string
		act  func(hs *Handlers, d, y string) error
	}{
		{"a kill takes the history between", func(hs *Handlers, _, y string) error {
			raw, _ := json.Marshal(rpc.KillRequest{FigaroID: y, Now: true})
			_, err := hs.Map[rpc.MethodKill](inProcess(context.Background()), raw)
			return err
		}},
		{"its parent leaves for another host", func(hs *Handlers, d, _ string) error {
			_, err := hs.h.angelus.topology().Under(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Depart, Node: d}, func(hierarchy.Plan) error { return nil })
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			hs, b, outfit := fanoutHandlers(t)
			born := func(parent string) string {
				t.Helper()
				if parent == "" {
					id, err := b.CreateConversation(outfit)
					if err != nil {
						t.Fatal(err)
					}
					return id
				}
				_, id, err := b.Fork(parent)
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			top, d, q := born(""), born(""), born("")
			y := born(top)
			z := born(y)
			if _, err := b.ApplyFormPrivileged(z, form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.sandbox": json.RawMessage(`"judge"`)}, nil)); err != nil {
				t.Fatal(err)
			}
			eng := b.HierarchyEngine()
			if err := eng.WriteDrawn(map[string]string{z: d, y: q}, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := row.act(hs, d, y); err != nil {
				t.Fatal(err)
			}
			if up, _ := eng.Drawn(z); up != outfit {
				t.Fatalf("the sandboxed figaro is drawn under %q, want at the top, under its outfit %s", up, outfit)
			}
		})
	}
}
