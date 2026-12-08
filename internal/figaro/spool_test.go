package figaro_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/uiir"
)

// spoolProvider records the user text the model would see last on every Send.
// Turns block until their context ends when hold is set, and otherwise fail at
// once: these tests care what was asked, not what came back.
type spoolProvider struct {
	hold bool
	mu   sync.Mutex
	asks []string
	sent chan struct{}
}

func newSpoolProvider(hold bool) *spoolProvider {
	return &spoolProvider{hold: hold, sent: make(chan struct{}, 16)}
}

func (p *spoolProvider) Name() string        { return "mock" }
func (p *spoolProvider) Fingerprint() string { return "mock/v0" }
func (p *spoolProvider) SetModel(string)     {}
func (p *spoolProvider) Models(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}

func (p *spoolProvider) Send(ctx context.Context, in provider.SendInput, _ provider.Bus) error {
	var texts []string
	entries := in.FigLog.Read()
	for i := len(entries) - 1; i >= 0; i-- {
		m := entries[i].Payload
		if m.Role != message.RoleInput {
			break
		}
		for _, c := range m.Content {
			texts = append([]string{c.Text}, texts...)
		}
	}
	p.mu.Lock()
	p.asks = append(p.asks, strings.Join(texts, "\n"))
	p.mu.Unlock()
	p.sent <- struct{}{}
	if p.hold {
		<-ctx.Done()
		return ctx.Err()
	}
	return context.Canceled
}

func (p *spoolProvider) await(t *testing.T) string {
	t.Helper()
	select {
	case <-p.sent:
	case <-time.After(10 * time.Second):
		t.Fatal("the provider was never asked")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asks[len(p.asks)-1]
}

// first is the first thing the model was asked: a later ask can carry what an
// earlier turn should have.
func (p *spoolProvider) first(t *testing.T) string {
	t.Helper()
	p.await(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asks[0]
}

func (p *spoolProvider) quiet(t *testing.T, d time.Duration, why string) {
	t.Helper()
	select {
	case <-p.sent:
		p.mu.Lock()
		defer p.mu.Unlock()
		t.Fatalf("%s: asked %q", why, p.asks[len(p.asks)-1])
	case <-time.After(d):
	}
}

func spoolAgent(t *testing.T, be store.Backend, id string, spool *figaro.Spool, p provider.Provider) *figaro.Agent {
	t.Helper()
	a := figaro.NewAgent(figaro.Config{
		Projector: uiir.New(nil),
		ID:        id,
		Provider:  p,
		Backend:   be,
		Spool:     spool,
	})
	a.Redeliver()
	return a
}

func awaitState(t *testing.T, a *figaro.Agent, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for a.Info().State != want {
		if time.Now().After(deadline) {
			t.Fatalf("state %q, want %q", a.Info().State, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func awaitQueued(t *testing.T, a *figaro.Agent, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, q := a.QueuedPrompts(false)
		if len(q) == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d queued, want %d", len(q), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A stop suspends the turn in flight and keeps what is queued; the next agent
// on the same store resumes the turn and delivers the queue, with no prompt.
func TestASuspendedTurnAndItsQueueAreRedeliveredByTheNextAgent(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))

	first := newSpoolProvider(true)
	a1 := spoolAgent(t, be, id, spool, first)
	a1.SubmitPrompt(rpc.QuaRequest{Text: "first"})
	require.Contains(t, first.await(t), "first")
	a1.SubmitPrompt(rpc.QuaRequest{Text: "second"})
	awaitQueued(t, a1, 1)

	a1.Cut()
	awaitState(t, a1, figaro.StateSuspended)
	a1.Kill()
	first.quiet(t, 200*time.Millisecond, "a suspended agent started the queued turn")

	second := newSpoolProvider(false)
	a2 := spoolAgent(t, be, id, spool, second)
	defer a2.Kill()
	ask := second.first(t)
	require.Contains(t, ask, figaro.ResumeNotice)
	require.Contains(t, ask, "second", "the resumed turn ran without the queue, which became a turn of its own")
}

// A prompt accepted while the agent is suspending is spooled, not run and not lost.
func TestAPromptSentWhileSuspendedWaitsForTheNextAgent(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	spool := figaro.NewSpool(filepath.Join(t.TempDir(), "spool"))

	idle := newSpoolProvider(false)
	a1 := spoolAgent(t, be, id, spool, idle)
	a1.Cut()
	a1.SubmitPrompt(rpc.QuaRequest{Text: "late"})
	idle.quiet(t, 200*time.Millisecond, "a suspended agent ran a prompt")
	a1.Kill()

	next := newSpoolProvider(false)
	a2 := spoolAgent(t, be, id, spool, next)
	defer a2.Kill()
	ask := next.await(t)
	require.Contains(t, ask, "late")
	require.NotContains(t, ask, figaro.ResumeNotice, "nothing was cut, so nothing is resumed")
}

// A turn the user hung up is finished business: a restart must not revive it.
func TestAHungUpTurnLeavesNothingToRedeliver(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "spool")
	spool := figaro.NewSpool(dir)

	first := newSpoolProvider(true)
	a1 := spoolAgent(t, be, id, spool, first)
	a1.SubmitPrompt(rpc.QuaRequest{Text: "first"})
	first.await(t)
	a1.Hangup(rpc.QueueKeep)
	awaitState(t, a1, "idle")
	a1.Cut()
	a1.Kill()

	ids, err := spool.Arias()
	require.NoError(t, err)
	require.Empty(t, ids)

	next := newSpoolProvider(false)
	a2 := spoolAgent(t, be, id, spool, next)
	defer a2.Kill()
	next.quiet(t, 300*time.Millisecond, "a hung-up turn was resumed")
}

// The crash case in miniature: a cut left on disk is resumed once. The resume
// itself, cut by another crash, is not resumed a second time.
func TestACutIsResumedOnceAndAResumeCutByACrashIsNot(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "spool")
	spool := figaro.NewSpool(dir)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".json"), []byte(`{"cut":{"turn":1}}`), 0o600))

	resumed := newSpoolProvider(true)
	a1 := spoolAgent(t, be, id, spool, resumed)
	require.Contains(t, resumed.await(t), figaro.ResumeNotice)

	path := filepath.Join(dir, id+".json")
	a1.FlushSpool()
	crashed, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(crashed), `"resumed":true`, "the resume turn must be marked on disk while it runs")
	a1.Kill()
	require.NoError(t, os.WriteFile(path, crashed, 0o600))

	again := newSpoolProvider(false)
	a2 := spoolAgent(t, be, id, spool, again)
	defer a2.Kill()
	again.quiet(t, 300*time.Millisecond, "a resume cut by a crash was resumed again")
	ids, err := spool.Arias()
	require.NoError(t, err)
	require.Empty(t, ids)
}

type diskProbeProvider struct {
	*spoolProvider
	path string
	disk chan string
}

func (p *diskProbeProvider) Send(ctx context.Context, in provider.SendInput, bus provider.Bus) error {
	data, _ := os.ReadFile(p.path)
	select {
	case p.disk <- string(data):
	default:
	}
	return p.spoolProvider.Send(ctx, in, bus)
}

// A resume must be on disk before the provider can see it: a crash in the
// window between the request and a queued write would resume the turn again.
func TestAResumeIsOnDiskBeforeTheProviderSeesIt(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "spool")
	spool := figaro.NewSpool(dir)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, id+".json")
	require.NoError(t, os.WriteFile(path, []byte(`{"cut":{"turn":1}}`), 0o600))

	gate := make(chan struct{})
	figaro.HoldSpoolWrites(spool, gate)
	probe := &diskProbeProvider{spoolProvider: newSpoolProvider(true), path: path, disk: make(chan string, 1)}
	a := spoolAgent(t, be, id, spool, probe)
	defer a.Kill()
	time.AfterFunc(2*time.Second, func() { close(gate) })

	select {
	case disk := <-probe.disk:
		require.Contains(t, disk, `"resumed":true`, "the provider was asked while the disk still said the turn was not resumed")
	case <-time.After(10 * time.Second):
		t.Fatal("the provider was never asked")
	}
}

func stalledResume(t *testing.T) (*diskProbeProvider, *figaro.Agent, <-chan struct{}) {
	t.Helper()
	be, id := backedConv(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "spool")
	spool := figaro.NewSpool(dir)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, id+".json")
	require.NoError(t, os.WriteFile(path, []byte(`{"cut":{"turn":1}}`), 0o600))
	gate, entered := make(chan struct{}), make(chan struct{}, 1)
	figaro.HoldResumeMarkWrite(spool, gate, entered)
	probe := &diskProbeProvider{spoolProvider: newSpoolProvider(true), path: path, disk: make(chan string, 1)}
	a := spoolAgent(t, be, id, spool, probe)
	t.Cleanup(func() {
		close(gate)
		a.Kill()
	})
	return probe, a, entered
}

type logSink struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logSink) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func captureLog(t *testing.T) *logSink {
	t.Helper()
	sink := &logSink{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(sink, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return sink
}

func awaitLog(t *testing.T, sink *logSink, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(sink.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the log never said %q: %s", want, sink.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func awaitResumeWait(t *testing.T, a *figaro.Agent, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the resume mark was never written")
	}
	deadline := time.Now().Add(10 * time.Second)
	for !figaro.ResumeWaiting(a) {
		if time.Now().After(deadline) {
			t.Fatal("the turn never entered the resume wait")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAStalledDiskDelaysAResumeOnlyByTheBound(t *testing.T) {
	defer figaro.SetSpoolLandBound(400 * time.Millisecond)()
	sink := captureLog(t)
	probe, a, entered := stalledResume(t)
	awaitResumeWait(t, a, entered)
	started := time.Now()
	select {
	case disk := <-probe.disk:
		require.GreaterOrEqual(t, time.Since(started), 300*time.Millisecond, "the provider was asked before the bound ran out")
		require.NotContains(t, disk, `"resumed":true`)
		awaitLog(t, sink, "a crash now resumes this turn again")
	case <-time.After(10 * time.Second):
		t.Fatal("the bound did not release the turn")
	}
}

func TestAStopDuringTheResumeWaitEndsTheTurnWithoutAskingTheProvider(t *testing.T) {
	for name, stop := range map[string]func(*figaro.Agent){
		"interrupt": func(a *figaro.Agent) { a.Interrupt() },
		"cut":       func(a *figaro.Agent) { a.Cut() },
		"drain":     func(a *figaro.Agent) { a.Drain() },
	} {
		t.Run(name, func(t *testing.T) {
			sink := captureLog(t)
			probe, a, entered := stalledResume(t)
			awaitResumeWait(t, a, entered)
			stopped := time.Now()
			stop(a)
			deadline := time.Now().Add(3 * time.Second)
			for a.Info().State != "idle" && a.Info().State != figaro.StateSuspended {
				if time.Now().After(deadline) {
					t.Fatalf("the turn still waited on the stalled disk %v after the stop", time.Since(stopped))
				}
				time.Sleep(10 * time.Millisecond)
			}
			select {
			case disk := <-probe.disk:
				t.Fatalf("the provider was asked after the stop: %s", disk)
			default:
			}
			awaitLog(t, sink, "resume mark wait ended by a stop or kill")
		})
	}
}

// BenchmarkPromptToProvider is the spool's price on the qua path: a prompt
// submitted, carried to the provider, and the turn settled, with and without
// a spool under it.
func BenchmarkPromptToProvider(b *testing.B) {
	for _, spooled := range []bool{false, true} {
		name := "spool=off"
		if spooled {
			name = "spool=on"
		}
		b.Run(name, func(b *testing.B) {
			be, id := store.NewTestAria(b, "d", message.Patch{})
			var spool *figaro.Spool
			if spooled {
				spool = figaro.NewSpool(filepath.Join(b.TempDir(), "spool"))
			}
			p := newSpoolProvider(false)
			p.sent = make(chan struct{}, 1)
			a := figaro.NewAgent(figaro.Config{Projector: uiir.New(nil), ID: id, Provider: p, Backend: be, Spool: spool})
			a.Redeliver()
			defer a.Kill()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				a.SubmitPrompt(rpc.QuaRequest{Text: "x"})
				<-p.sent
				for a.Info().State != "idle" {
					time.Sleep(20 * time.Microsecond)
				}
			}
		})
	}
}

// A crash between writing a spool temp file and renaming it leaves prompt text
// on disk under a dot name nothing reads; the boot sweep removes it, and a
// spool dir left with a loose mode is tightened.
func TestPrepareSweepsTempFilesAndTightensTheDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".abc.123"), []byte(`{"queued":[{"text":"secret"}]}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "abc.json"), []byte(`{"queued":[{"text":"kept"}]}`), 0o600))

	spool := figaro.NewSpool(dir)
	require.NoError(t, spool.Prepare())

	_, err := os.Stat(filepath.Join(dir, ".abc.123"))
	require.True(t, os.IsNotExist(err), "the orphaned temp file survived")
	ids, err := spool.Arias()
	require.NoError(t, err)
	require.Equal(t, []string{"abc"}, ids)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

// stubbornProvider never returns, cancelled or not: a turn that will not die.
type stubbornProvider struct {
	started chan struct{}
	release chan struct{}
}

func (p *stubbornProvider) Name() string        { return "mock" }
func (p *stubbornProvider) Fingerprint() string { return "mock/v0" }
func (p *stubbornProvider) SetModel(string)     {}
func (p *stubbornProvider) Models(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}
func (p *stubbornProvider) Send(context.Context, provider.SendInput, provider.Bus) error {
	close(p.started)
	<-p.release
	return context.Canceled
}

// The brake must be on disk when Halt returns: a turn that ignores its
// cancellation can outlive every grace and die with the process, and the next
// start must not resume what the user stopped on purpose.
func TestAHaltIsDurableBeforeTheTurnItHaltsHasEnded(t *testing.T) {
	be, id := backedConv(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "spool")
	spool := figaro.NewSpool(dir)

	stubborn := &stubbornProvider{started: make(chan struct{}), release: make(chan struct{})}
	a1 := spoolAgent(t, be, id, spool, stubborn)
	t.Cleanup(func() {
		close(stubborn.release)
		a1.Kill()
	})
	a1.SubmitPrompt(rpc.QuaRequest{Text: "runaway"})
	<-stubborn.started
	a1.FlushSpool()
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	require.NoError(t, err)
	require.Contains(t, string(data), `"cut"`, "a running turn is marked on disk")

	a1.Halt()
	require.Equal(t, "active", a1.Info().State, "the turn is still running: the provider ignores the cancel")
	_, err = os.Stat(filepath.Join(dir, id+".json"))
	require.True(t, os.IsNotExist(err), "the cut mark outlived the halt")

	next := newSpoolProvider(false)
	a2 := spoolAgent(t, be, id, spool, next)
	defer a2.Kill()
	next.quiet(t, 300*time.Millisecond, "a halted turn was resumed")
}
