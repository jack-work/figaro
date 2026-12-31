package figaro

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
)

const ResumeNotice = "continue: the daemon restarted mid-turn. The last tool result may be lost, " +
	"so check the current state before running a tool again."

var ErrStopping = errors.New(rpc.DaemonStopping + ": send again once it is back")

const resumeSender = message.ResumeSender

const spoolSlowWarn = time.Second

const StateSuspended = "suspended"

type Spool struct {
	dir  string
	hold func(data []byte)

	held sync.Mutex
}

func NewSpool(dir string) *Spool {
	if dir == "" {
		return nil
	}
	return &Spool{dir: dir}
}

type spoolFile struct {
	Queued []spooledPrompt `json:"queued,omitempty"`
	Cut    *cutTurn        `json:"cut,omitempty"`
	Held   []heldQua       `json:"held,omitempty"`
}

type heldQua struct {
	Params    json.RawMessage `json:"params"`
	Principal string          `json:"principal,omitempty"`
	Key       string          `json:"key"`
	At        int64           `json:"at"`
	Seat      int             `json:"seat,omitempty"`
}

type spooledPrompt struct {
	Text     string            `json:"text,omitempty"`
	Images   []message.Content `json:"images,omitempty"`
	Form     *rpc.FormInput    `json:"form,omitempty"`
	Segments []spooledSegment  `json:"segments,omitempty"`
	At       int64             `json:"at,omitempty"`
	Resume   bool              `json:"resume,omitempty"`
	Keys     []string          `json:"keys,omitempty"`
	Entry    bool              `json:"entry,omitempty"`
	Seat     int               `json:"seat,omitempty"`
}

type spooledSegment struct {
	Sender    string `json:"sender,omitempty"`
	Principal string `json:"principal,omitempty"`
	Text      string `json:"text,omitempty"`
	Notice    bool   `json:"notice,omitempty"`
	Handoff   bool   `json:"handoff,omitempty"`
	Delivery  string `json:"delivery,omitempty"`
	HandsFree bool   `json:"hands_free,omitempty"`
}

type cutTurn struct {
	Turn      uint64 `json:"turn"`
	Resumed   bool   `json:"resumed,omitempty"`
	Suspended bool   `json:"suspended,omitempty"`
}

func (c *cutTurn) owesResume() bool {
	return c != nil && (c.Suspended || !c.Resumed)
}

func (s *Spool) path(ariaID string) string {
	return filepath.Join(s.dir, ariaID+".json")
}

func (s *Spool) read(ariaID string) ([]byte, spoolFile, error) {
	data, err := os.ReadFile(s.path(ariaID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, spoolFile{}, nil
	}
	if err != nil {
		return nil, spoolFile{}, err
	}
	var f spoolFile
	if err := json.Unmarshal(data, &f); err != nil {
		return data, spoolFile{}, fmt.Errorf("spool %s: %w", ariaID, err)
	}
	return data, f, nil
}

func (s *Spool) write(ariaID string, data []byte) error {
	if s.hold != nil {
		s.hold(data)
	}
	if data == nil {
		return s.Remove(ariaID)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, "."+ariaID+".*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), s.path(ariaID))
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}

func (s *Spool) Prepare() error {
	if s == nil {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(s.dir, 0o700); err != nil {
		return err
	}
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			if err := os.Remove(filepath.Join(s.dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Spool) Remove(ariaID string) error {
	if s == nil {
		return nil
	}
	err := os.Remove(s.path(ariaID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Spool) Holds(ariaID string) bool {
	if s == nil {
		return false
	}
	_, err := os.Stat(s.path(ariaID))
	return !errors.Is(err, fs.ErrNotExist)
}

func (s *Spool) Arias() ([]string, error) {
	if s == nil {
		return nil, nil
	}
	ents, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(name, ".json"))
	}
	return ids, nil
}

func spooled(e event) spooledPrompt {
	p := spooledPrompt{Text: e.text, Images: e.images, Form: e.form, At: e.at, Resume: e.resume, Keys: e.keys, Entry: e.entry}
	for _, s := range e.segments {
		p.Segments = append(p.Segments, spooledSegment{Sender: s.sender, Principal: s.principal, Text: s.text, Notice: s.notice, Handoff: s.handoff, Delivery: s.delivery, HandsFree: s.handsFree})
	}
	return p
}

func (p spooledPrompt) event() event {
	e := event{typ: eventUserPrompt, text: p.Text, images: p.Images, form: p.Form, at: p.At, resume: p.Resume, keys: p.Keys, entry: p.Entry}
	for _, s := range p.Segments {
		e.segments = append(e.segments, promptSegment{sender: s.Sender, principal: s.Principal, text: s.Text, notice: s.Notice, handoff: s.Handoff, delivery: s.Delivery, handsFree: s.HandsFree})
	}
	return e
}

func acceptKey() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (f spoolFile) oldest() (int64, bool) {
	var at []int64
	for _, p := range f.Queued {
		at = append(at, p.At)
	}
	for _, h := range f.Held {
		at = append(at, h.At)
	}
	if len(at) == 0 {
		return 0, false
	}
	return slices.Min(at), true
}

func (f spoolFile) nextSeat() int {
	last := 0
	for _, p := range f.Queued {
		last = max(last, p.Seat)
	}
	for _, h := range f.Held {
		last = max(last, h.Seat)
	}
	return last + 1
}

type seatedEvent struct {
	event
	seat int
}

func inTheOrderTaken(x, y seatedEvent) int {
	return cmp.Or(cmp.Compare(x.at, y.at), cmp.Compare(x.seat, y.seat))
}

func (a *Agent) acceptedSince(f spoolFile) map[string]bool {
	oldest, ok := f.oldest()
	if !ok {
		return nil
	}
	landed := map[string]bool{}
	before := ^uint64(0)
	for {
		page, _ := a.figLog.ReadPage(0, before, 64)
		if len(page) == 0 {
			return landed
		}
		for i := len(page) - 1; i >= 0; i-- {
			m := page[i].Payload
			if m.Timestamp != 0 && m.Timestamp < oldest {
				return landed
			}
			for _, k := range m.Accepted {
				landed[k] = true
			}
		}
		if page[0].LT == 0 {
			return landed
		}
		before = page[0].LT
	}
}

func resumeEvent() event {
	return event{
		typ:      eventUserPrompt,
		text:     ResumeNotice,
		resume:   true,
		segments: []promptSegment{{sender: resumeSender, text: ResumeNotice}},
	}
}

func (a *Agent) Redeliver() {
	if a.spool == nil {
		return
	}
	a.spoolMu.Lock()
	data, f, err := a.spool.read(a.id)
	if err != nil {
		slog.Error("spool unreadable; its prompts are not redelivered", "aria", a.id, "err", err)
	}
	a.spoolLast = data
	a.spoolArmed = true
	a.spoolMu.Unlock()

	var events []event
	switch {
	case a.isLog():
	case f.Cut.owesResume():
		events = append(events, resumeEvent())
	case f.Cut != nil:
		slog.Warn("a resumed turn was cut again by a crash; not resuming it twice", "aria", a.id, "turn", f.Cut.Turn)
	}
	landed := a.acceptedSince(f)
	var waiting []seatedEvent
	for _, p := range f.Queued {
		if len(p.Keys) > 0 && landed[p.Keys[0]] {
			continue
		}
		waiting = append(waiting, seatedEvent{p.event(), p.Seat})
	}
	var byID map[string]LogAppend
	for _, h := range f.Held {
		if strings.HasPrefix(h.Key, quaIDPrefix) && byID == nil {
			byID = a.quasLanded()
		}
		if _, repeated := byID[h.Key]; repeated || landed[h.Key] {
			continue
		}
		evt, err := a.heldEvent(h)
		if err != nil {
			slog.Error("a prompt taken while the daemon drained cannot be delivered", "aria", a.id, "err", err)
			continue
		}
		waiting = append(waiting, seatedEvent{evt, h.Seat})
	}
	slices.SortStableFunc(waiting, inTheOrderTaken)
	for _, w := range waiting {
		events = append(events, w.event)
	}
	if len(events) > 0 {
		slog.Info("redelivering after restart", "aria", a.id,
			"queued", len(f.Queued), "held", len(f.Held), "resume", f.Cut.owesResume())
	}
	a.inbox.SendAll(events)
	a.persistSpool()
}

func (a *Agent) heldEvent(h heldQua) (event, error) {
	var req rpc.QuaRequest
	if err := json.Unmarshal(h.Params, &req); err != nil {
		return event{}, err
	}
	if req.Form != nil {
		req.Form.IfVersion = 0
	}
	evt, err := a.quaEvent(context.Background(), req, rpc.SenderFrom(h.Params, a.dukeTitle), h.Principal, h.Key)
	if err != nil {
		return event{}, err
	}
	evt.at = h.At
	return evt, nil
}

func (a *Agent) persistSpool() {
	if a.spool == nil {
		return
	}
	a.spoolMu.Lock()
	defer a.spoolMu.Unlock()
	if !a.spoolArmed {
		return
	}
	f := spoolFile{Cut: a.cut}
	held := map[string]bool{}
	for _, e := range a.inbox.Unanswered() {
		f.Queued = append(f.Queued, spooled(e))
		if len(e.keys) > 0 {
			held[e.keys[0]] = true
		}
	}
	var waiting []event
	for key, e := range a.admitting {
		if !held[key] {
			waiting = append(waiting, e)
		}
	}
	slices.SortFunc(waiting, func(x, y event) int { return cmp.Compare(x.at, y.at) })
	for _, e := range waiting {
		f.Queued = append(f.Queued, spooled(e))
	}
	var data []byte
	if len(f.Queued) > 0 || f.Cut != nil {
		var err error
		if data, err = json.Marshal(f); err != nil {
			slog.Error("spool encode", "aria", a.id, "err", err)
			return
		}
	}
	if !a.spoolStale && bytes.Equal(data, a.spoolLast) {
		return
	}
	a.spoolLast, a.spoolStale = data, false
	a.queueSpoolWrite(data)
}

func (a *Agent) queueSpoolWrite(data []byte) {
	a.spoolWMu.Lock()
	a.spoolPending, a.spoolDirty = data, true
	if a.spoolWriting {
		a.spoolWMu.Unlock()
		return
	}
	a.spoolWriting = true
	a.spoolIdle = make(chan struct{})
	a.spoolWMu.Unlock()
	go a.drainSpool()
}

func (a *Agent) drainSpool() {
	for {
		a.spoolWMu.Lock()
		if !a.spoolDirty {
			a.spoolWriting = false
			close(a.spoolIdle)
			a.spoolWMu.Unlock()
			return
		}
		data := a.spoolPending
		a.spoolPending, a.spoolDirty = nil, false
		a.spoolWMu.Unlock()

		started := time.Now()
		err := a.spool.write(a.id, data)
		if took := time.Since(started); took >= spoolSlowWarn {
			slog.Warn("spool write slow", "aria", a.id, "ms", took.Milliseconds())
		}
		if err != nil {
			slog.Error("spool write; a restart now loses this aria's queue", "aria", a.id, "err", err)
			a.spoolMu.Lock()
			a.spoolStale = true
			a.spoolMu.Unlock()
		}
	}
}

var errNotSaved = errors.New("not saved yet: the disk is slow, send again")

var spoolLandBound = 5 * time.Second

func (a *Agent) admit(ctx context.Context, evt event) error {
	if a.spool == nil || len(evt.keys) == 0 {
		if !a.inbox.Send(evt) {
			return ErrStopping
		}
		return nil
	}
	key := evt.keys[0]
	evt.at = time.Now().UnixMilli()
	a.spoolMu.Lock()
	if a.admitting == nil {
		a.admitting = map[string]event{}
	}
	a.admitting[key] = evt
	a.spoolMu.Unlock()
	a.persistSpool()
	landCtx, stop := context.WithTimeout(ctx, spoolLandBound)
	err := a.landSpool(landCtx)
	stop()
	if err != nil {
		a.spoolMu.Lock()
		delete(a.admitting, key)
		a.spoolMu.Unlock()
		a.persistSpool()
		return err
	}
	sent := a.inbox.Send(evt)
	a.spoolMu.Lock()
	delete(a.admitting, key)
	a.spoolMu.Unlock()
	if !sent {
		return ErrStopping
	}
	return nil
}

func (a *Agent) landSpool(ctx context.Context) error {
	a.spoolWMu.Lock()
	idle := a.spoolIdle
	writing := a.spoolWriting
	a.spoolWMu.Unlock()
	if writing {
		select {
		case <-idle:
		case <-ctx.Done():
			return errNotSaved
		}
	}
	a.spoolMu.Lock()
	stale := a.spoolStale
	a.spoolMu.Unlock()
	if stale {
		return errNotSaved
	}
	return nil
}

func (a *Agent) landResumeMark(ctx context.Context) {
	waitCtx, endWait := context.WithCancel(ctx)
	a.mu.Lock()
	a.resumeWait = endWait
	ended := a.drained || a.interrupted
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.resumeWait = nil
		a.mu.Unlock()
		endWait()
	}()
	if ended {
		return
	}
	landCtx, stop := context.WithTimeout(waitCtx, spoolLandBound)
	defer stop()
	if err := a.landSpool(landCtx); err != nil {
		if waitCtx.Err() != nil {
			slog.Info("resume mark wait ended by a stop or kill", "aria", a.id)
			return
		}
		slog.Warn("resume mark not on disk before the provider request; a crash now resumes this turn again", "aria", a.id, "err", err)
	}
}

func (a *Agent) FlushSpool() {
	a.spoolWMu.Lock()
	if !a.spoolWriting {
		a.spoolWMu.Unlock()
		return
	}
	idle := a.spoolIdle
	a.spoolWMu.Unlock()
	<-idle
}

func (a *Agent) markCut(turn uint64, resumed bool) {
	a.spoolMu.Lock()
	if !a.halted.Load() {
		a.cut = &cutTurn{Turn: turn, Resumed: resumed}
	}
	a.spoolMu.Unlock()
}

func (a *Agent) settleCut(reason string) {
	a.mu.RLock()
	hungUp := a.hungUp
	finishedWhileDraining := a.drained && reason != "interrupted"
	a.mu.RUnlock()
	a.spoolMu.Lock()
	if a.cut != nil && a.suspended.Load() && !hungUp && !a.halted.Load() && !finishedWhileDraining {
		a.cut.Suspended = true
	} else {
		a.cut = nil
	}
	a.spoolMu.Unlock()
	a.persistSpool()
}

type HeldSeat struct {
	spool *Spool
	id    string
}

func (s *Spool) Seat(ariaID string) HeldSeat {
	return HeldSeat{spool: s, id: ariaID}
}

func (s HeldSeat) ID() string { return s.id }

func (s HeldSeat) HoldQua(params json.RawMessage, principal string) error {
	var req rpc.QuaRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return err
	}
	if req.Exact {
		if _, err := trimExact(req); err != nil {
			return err
		}
	}
	key, err := quaKey(req, principal)
	if err != nil {
		return err
	}
	return s.add(func(f *spoolFile) {
		if slices.Contains(f.keys(), key) {
			return
		}
		f.Held = append(f.Held, heldQua{Params: params, Principal: principal, Key: key, At: time.Now().UnixMilli(), Seat: f.nextSeat()})
	})
}

func (s HeldSeat) SubmitFailureNotice(from, text string) error {
	return s.queue(failureNoticeEvent(from, text))
}

func (s HeldSeat) SubmitDelivery(principal, delivery, text string) error {
	return s.queue(deliveryEvent(principal, delivery, text))
}

func (s HeldSeat) SubmitSuccessionPrompt(from, text string, handoff bool) error {
	return s.queue(successionEvent(from, text, handoff))
}

func (s HeldSeat) UnansweredDeliveries() []string {
	if s.spool == nil {
		return nil
	}
	_, f, err := s.spool.read(s.id)
	if err != nil {
		slog.Error("spool unreadable; its deliveries are not counted", "aria", s.id, "err", err)
	}
	var out []string
	for _, p := range f.Queued {
		for _, seg := range p.Segments {
			if seg.Delivery != "" {
				out = append(out, seg.Delivery)
			}
		}
	}
	return out
}

func (s HeldSeat) queue(e event) error {
	e.keys = []string{acceptKey()}
	e.at = time.Now().UnixMilli()
	return s.add(func(f *spoolFile) {
		p := spooled(e)
		p.Seat = f.nextSeat()
		f.Queued = append(f.Queued, p)
	})
}

func (s HeldSeat) add(change func(*spoolFile)) error {
	if s.spool == nil {
		return ErrStopping
	}
	s.spool.held.Lock()
	defer s.spool.held.Unlock()
	_, f, err := s.spool.read(s.id)
	if err != nil {
		return err
	}
	change(&f)
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return s.spool.write(s.id, data)
}
