package store

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/xwal"
)

// A view of a figaro that is never closed keeps its head borrowed, and every
// cut of its rows gives up after a few seconds until the daemon restarts. A
// read of its records that panicked left one, with a turn above it that
// recovers, and so did an aborted import of a figaro that lives here.
func TestAFigarosRowsCanBeCleared(t *testing.T) {
	for _, row := range []struct {
		after string
		do    func(t *testing.T, home *XwalBackend, id string, second *xwal.Graft)
	}{
		{"after a read of its records panicked", func(t *testing.T, home *XwalBackend, id string, _ *xwal.Graft) {
			h, err := home.handle(id)
			if err != nil {
				t.Fatal(err)
			}
			panicked := make(chan any, 1)
			go func() {
				defer func() { panicked <- recover() }()
				_ = h.ir.inner.(*xwalLog[message.Message]).openOnce(func(*xwal.XWAL) error { panic("the read") })
			}()
			if got := inTime(t, "the panic reaches the reader", panicked); got != "the read" {
				t.Errorf("the reader recovered %v, want its own panic", got)
			}
		}},
		{"after a second import of it was aborted", func(t *testing.T, home *XwalBackend, id string, second *xwal.Graft) {
			if err := home.AbortImport(second); err != nil {
				t.Fatal(err)
			}
			if m, err := home.Meta(id); err != nil || m == nil || m.Mantra != "moving" {
				t.Errorf("the abort took the meta of a figaro that lives here: %+v, %v", m, err)
			}
		}},
	} {
		t.Run(row.after, func(t *testing.T) {
			src, home := moveBackend(t), moveBackend(t)
			outfit, err := src.CreateOutfit("o", message.Patch{})
			if err != nil {
				t.Fatal(err)
			}
			id, err := src.CreateConversation(outfit)
			if err != nil {
				t.Fatal(err)
			}
			talk(t, src, id, 1, "alpha")
			if err := src.UpdateMeta(id, func(m *AriaMeta) { m.Mantra = "moving" }); err != nil {
				t.Fatal(err)
			}
			out, err := src.ExportComponent(id, "feedf00d")
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			digest, err := out.Digest()
			if err != nil {
				t.Fatal(err)
			}
			var imports []*xwal.Graft
			for _, token := range []string{"feedf00d", "beefcafe"} {
				g, err := home.BeginImport(token, out.Component)
				if err != nil {
					t.Fatal(err)
				}
				shipOutbound(t, out, g)
				imports = append(imports, g)
			}
			if err := home.CommitImport(imports[0], digest, out.Metas); err != nil {
				t.Fatal(err)
			}
			row.do(t, home, id, imports[1])

			tr, err := home.OpenTranslator(id, "anthropic")
			if err != nil {
				t.Fatal(err)
			}
			cleared := make(chan error, 1)
			go func() { cleared <- tr.Clear() }()
			if err := inTime(t, "its rows are cleared", cleared); err != nil {
				t.Errorf("clearing its rows: %v", err)
			}
		})
	}
}

// Two imports of one figaro can be staged at once. The second to commit wrote
// its metas first and was refused after, and the figaro that lives here had
// the wrong minter, lifetime and counts from then on. An import that landed
// and is repeated must not put back what the sender knew either.
func TestAnImportThatIsRefusedLeavesTheMetaOfTheFigaroThatLivesHere(t *testing.T) {
	src, home := moveBackend(t), moveBackend(t)
	outfit, err := src.CreateOutfit("o", message.Patch{})
	if err != nil {
		t.Fatal(err)
	}
	id, err := src.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	talk(t, src, id, 1, "alpha")
	if err := src.UpdateMeta(id, func(m *AriaMeta) { m.Mantra, m.TTLMS = "moving", 3600000 }); err != nil {
		t.Fatal(err)
	}
	out, err := src.ExportComponent(id, "feedf00d")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	digest, err := out.Digest()
	if err != nil {
		t.Fatal(err)
	}
	var imports []*xwal.Graft
	for _, token := range []string{"feedf00d", "beefcafe"} {
		g, err := home.BeginImport(token, out.Component)
		if err != nil {
			t.Fatal(err)
		}
		shipOutbound(t, out, g)
		imports = append(imports, g)
	}
	if err := home.CommitImport(imports[0], digest, out.Metas); err != nil {
		t.Fatal(err)
	}
	if err := imports[0].Admitted(); err != nil {
		t.Errorf("the import that landed can not be repeated: %v", err)
	}
	if err := home.UpdateMeta(id, func(m *AriaMeta) { m.Mantra = "at home" }); err != nil {
		t.Fatal(err)
	}
	if err := home.CommitImport(imports[0], digest, out.Metas); err != nil {
		t.Errorf("the import that landed, repeated: %v", err)
	}
	other := map[string]json.RawMessage{id: json.RawMessage(`{"mantra":"somebody else's"}`)}
	if err := home.CommitImport(imports[1], digest, other); !errors.Is(err, xwal.ErrTrunkExists) {
		t.Errorf("the second import: %v, want %v", err, xwal.ErrTrunkExists)
	}
	if m, err := home.Meta(id); err != nil || m == nil || m.Mantra != "at home" || m.TTLMS != 3600000 {
		t.Errorf("the meta of the figaro that lives here is now %+v, %v", m, err)
	}
	if raw, err := os.ReadFile(home.metaPath(id)); err != nil || !strings.Contains(string(raw), `"at home"`) {
		t.Errorf("on disk it is %s, %v", raw, err)
	}
}
