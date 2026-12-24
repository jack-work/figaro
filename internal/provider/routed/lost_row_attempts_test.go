package routed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
)

type losesWhenTold struct {
	*arialog.MemLog[[]json.RawMessage]
	lose *atomic.Bool
}

func (l losesWhenTold) ScanRange(from, to uint64, yield func(arialog.Entry[[]json.RawMessage]) bool) {
	l.MemLog.ScanRange(from, to, func(e arialog.Entry[[]json.RawMessage]) bool {
		return e.LT == 2 && l.lose.CompareAndSwap(true, false) || yield(e)
	})
}

func threeRecords(t *testing.T) *arialog.MemLog[message.Message] {
	t.Helper()
	log := arialog.NewMemLog[message.Message]()
	for i, text := range []string{"one", "two", "three"} {
		role := message.RoleInput
		if i == 1 {
			role = message.RoleOutput
		}
		if _, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{
			Role: role, Content: []message.Content{message.TextContent(text)},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	return log
}

type losesAlways struct {
	*arialog.MemLog[[]json.RawMessage]
}

func (l losesAlways) ScanRange(from, to uint64, yield func(arialog.Entry[[]json.RawMessage]) bool) {
	l.MemLog.ScanRange(from, to, func(e arialog.Entry[[]json.RawMessage]) bool { return e.LT == 2 || yield(e) })
}

// A lost row says nothing about the route: the catalog is not asked for
// another one, though it would name one by now.
func TestALostRowIsNoReasonForAnotherRoute(t *testing.T) {
	var listed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			_, err := io.ReadAll(r.Body)
			if err == nil {
				t.Errorf("a whole request went out to %s", r.URL.Path)
			}
			if r.URL.Path != "/v1/messages" {
				t.Errorf("a request went out on another route, to %s", r.URL.Path)
			}
			return
		}
		endpoint := "/v1/messages"
		if listed.Add(1) > 1 {
			endpoint = "/chat/completions"
		}
		fmt.Fprintf(w, `{"data":[{"id":"m","supported_endpoints":[%q]}]}`, endpoint)
	}))
	defer srv.Close()
	p := gatewayAt(t, "lostroute", "preset = \"gateway\"\nbase_url = \""+srv.URL+"/v1\"\n")
	rows := losesAlways{MemLog: arialog.NewMemLog[[]json.RawMessage]()}
	p.translators = func(string, string) (arialog.Log[[]json.RawMessage], error) { return rows, nil }
	p.SetModel("m")
	if got, err := p.route(context.Background(), "m"); err != nil || got != Messages {
		t.Fatalf("the first route is %q, %v; want %q", got, err, Messages)
	}
	p.now = func() time.Time { return time.Now().Add(2 * catalogRecheck) }

	err := p.Send(context.Background(), provider.SendInput{AriaID: "aria", FigLog: threeRecords(t), MaxTokens: 64}, &nullBus{})
	var lost *provider.RowsLostError
	if !errors.As(err, &lost) {
		t.Errorf("the turn ends with %v, want the lost row", err)
	}
	if n := listed.Load(); n != 1 {
		t.Errorf("the catalog was listed %d times, want only the first", n)
	}
}

// The most one turn asks: three attempts, each with one whole request that is
// refused for its token and one that breaks off at the lost row. No route is
// tried after a lost row.
func TestALostRowIsAskedForThreeTimesAtMost(t *testing.T) {
	var lose atomic.Bool
	var whole, broken atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			broken.Add(1)
			return
		}
		whole.Add(1)
		lose.Store(true)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	log := threeRecords(t)
	rows := losesWhenTold{MemLog: arialog.NewMemLog[[]json.RawMessage](), lose: &lose}
	p := gatewayAt(t, "lostrow", "preset = \"gateway\"\nbase_url = \""+srv.URL+"/v1\"\n[routing]\ncatalog = \"off\"\ndefault = \"messages\"\n")
	var token atomic.Int32
	p.resolver = ownerResolver{
		resolve:    func() (string, error) { return fmt.Sprintf("t%d", token.Load()), nil },
		invalidate: func(string) error { token.Add(1); return nil },
	}
	p.translators = func(string, string) (arialog.Log[[]json.RawMessage], error) { return rows, nil }
	p.SetModel("m")

	err := p.Send(context.Background(), provider.SendInput{AriaID: "aria", FigLog: log, MaxTokens: 64}, &nullBus{})
	var lost *provider.RowsLostError
	if !errors.As(err, &lost) {
		t.Fatalf("the turn ends with %v, want the lost row", err)
	}
	if w, b := whole.Load(), broken.Load(); w != 3 || b > 3 {
		t.Errorf("%d whole requests and %d broken ones, want 3 and at most 3", w, b)
	}
}
