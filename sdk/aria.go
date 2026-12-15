package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/api/aria"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/jkrpc"
)

// NotifyHandler receives server-pushed notifications in wire order.
type NotifyHandler func(method string, params json.RawMessage)

type Addr struct {
	Endpoint transport.Endpoint
	ID       string
}

type Aria struct {
	cli    *jkrpc.Client
	id     atomic.Pointer[string]
	lapsed atomic.Bool
	// caller is presented on this hop independently of the angelus hop.
	caller string
	// ref is the asserted caller reference: attribution only, never a credential.
	ref *rpc.CallerRef
}

func (c *Aria) call(ctx context.Context, method string, params, result any) error {
	raw, err := rpc.WithCaller(params, c.caller, c.ref)
	if err != nil {
		return err
	}
	if raw, err = rpc.WithAria(raw, c.ID()); err != nil {
		return err
	}
	return decoded(method, c.cli.Call(ctx, method, raw, result))
}

func DialAria(a Addr, onNotify NotifyHandler) (*Aria, error) {
	return DialAriaWith(a, onNotify, nil)
}

// DialAriaWith is DialAria with connection middleware; nil tap is DialAria exactly.
func DialAriaWith(a Addr, onNotify NotifyHandler, tap transport.Tap) (*Aria, error) {
	if err := rpc.ValidateAriaRef(a.ID); err != nil {
		return nil, err
	}
	conn, err := transport.DialWith(a.Endpoint, tap)
	if err != nil {
		return nil, err
	}
	c := &Aria{caller: rpc.CallerFromEnv(), ref: rpc.CallerRefFromEnv()}
	c.id.Store(&a.ID)
	ready := make(chan struct{})
	c.cli = jkrpc.NewClient(conn, func(method string, params json.RawMessage) {
		if onNotify != nil {
			onNotify(method, params)
		}
		if method == rpc.MethodEndpointLapsed {
			c.lapsed.Store(true)
		}
		if method == rpc.MethodAriaClosed && rpc.AriaOf(params) == c.ID() {
			go func() {
				<-ready
				c.cli.Close()
			}()
		}
	})
	close(ready)
	helloFirst(c.cli)
	if a.Endpoint.Bearer != nil {
		go keepPresented(c.cli, a.Endpoint.Bearer)
	}
	if onNotify != nil {
		ctx, cancel := context.WithTimeout(context.Background(), followTimeout)
		defer cancel()
		var followed rpc.FollowResponse
		if err := c.call(ctx, rpc.MethodFollow, nil, &followed); err != nil {
			c.cli.Close()
			return nil, fmt.Errorf("follow %s: %w", a.ID, err)
		}
		if followed.FigaroID != "" {
			c.id.Store(&followed.FigaroID)
		}
	}
	return c, nil
}

const followTimeout = 10 * time.Second

func (c *Aria) ID() string { return *c.id.Load() }

func (c *Aria) Lapsed() bool { return c.lapsed.Load() }

// Qua sends a prompt and returns the newest materialized turn id at accept
// time. A prompt accepted while a turn is active becomes steering; one
// accepted while idle opens a new turn.
func (c *Aria) Qua(ctx context.Context, text string, cb *rpc.FormInput) (int, bool, error) {
	return c.QuaWith(ctx, rpc.QuaRequest{Text: text, Form: cb})
}

func (c *Aria) QuaWith(ctx context.Context, req rpc.QuaRequest) (int, bool, error) {
	resp, err := c.QuaAnswer(ctx, req)
	return resp.Cursor, resp.Active, err
}

func (c *Aria) QuaAnswer(ctx context.Context, req rpc.QuaRequest) (rpc.QuaResponse, error) {
	var resp rpc.QuaResponse
	err := c.call(ctx, rpc.MethodQua, req, &resp)
	return resp, err
}

// Read pulls one aria.Page forward from a coordinate. A zero anchor is the head.
func (c *Aria) Read(ctx context.Context, at aria.Anchor, budget int) (aria.Page, error) {
	var r aria.Page
	err := c.call(ctx, rpc.MethodRead, rpc.ReadRequest{At: at, Limit: budget}, &r)
	return r, err
}

// ReadBefore pages backward from a coordinate, excluding it. A zero anchor is
// the live tail; the anchor's Node matters.
func (c *Aria) ReadBefore(ctx context.Context, at aria.Anchor, budget int) (aria.Page, error) {
	return c.ReadBeforeFloor(ctx, at, aria.Anchor{}, budget)
}

// ReadBeforeFloor is ReadBefore stopped from below: no part below floor
// (inclusive), More.Before instead.
func (c *Aria) ReadBeforeFloor(ctx context.Context, at, floor aria.Anchor, budget int) (aria.Page, error) {
	var r aria.Page
	req := rpc.ReadRequest{At: at, Backward: true, Limit: budget, Floor: floor}
	err := c.call(ctx, rpc.MethodRead, req, &r)
	return r, err
}

// metricsProbe is past the last turn any aria can hold, so a forward read
// from it carries metrics and nothing else.
var metricsProbe = aria.Anchor{Turn: ^uint64(0)}

// Metrics asks for the status-bar figures alone; a budget is bytes, not messages.
func (c *Aria) Metrics(ctx context.Context) (*aria.Metrics, error) {
	var r aria.Page
	req := rpc.ReadRequest{At: metricsProbe, Limit: 1}
	if err := c.call(ctx, rpc.MethodRead, req, &r); err != nil {
		return nil, err
	}
	return r.Metrics, nil
}

func (c *Aria) Context(ctx context.Context) (*rpc.ContextResponse, error) {
	var resp rpc.ContextResponse
	if err := c.call(ctx, rpc.MethodContext, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Interrupt aborts the current turn, keeping the queue; queued messages
// coalesce into one.
func (c *Aria) Interrupt(ctx context.Context) error {
	return c.call(ctx, rpc.MethodInterrupt, rpc.InterruptRequest{}, nil)
}

// Hangup is Interrupt with an explicit queue disposition; the queue comes back
// verbatim, one entry per message as typed.
func (c *Aria) Hangup(ctx context.Context, disposition rpc.QueueDisposition) (*rpc.InterruptResponse, error) {
	var resp rpc.InterruptResponse
	req := rpc.InterruptRequest{Queue: disposition}
	if err := c.call(ctx, rpc.MethodInterrupt, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Set applies a form patch directly, with no LLM round-trip.
func (c *Aria) Set(ctx context.Context, patch rpc.FormPatch, ifVersion uint64) (*rpc.SetResponse, error) {
	return c.SetDressed(ctx, nil, patch, ifVersion)
}

// SetDressed is Set with outfit names folded into keys under the patch's own.
func (c *Aria) SetDressed(ctx context.Context, outfits []string, patch rpc.FormPatch, ifVersion uint64) (*rpc.SetResponse, error) {
	return c.setWith(ctx, rpc.SetRequest{Outfits: outfits, Patch: patch, IfVersion: ifVersion})
}

// SetAsserting refuses a removal of a key that is not there.
func (c *Aria) SetAsserting(ctx context.Context, patch rpc.FormPatch, ifVersion uint64) (*rpc.SetResponse, error) {
	return c.setWith(ctx, rpc.SetRequest{Patch: patch, IfVersion: ifVersion, Assert: true})
}

func (c *Aria) SetWith(ctx context.Context, req rpc.SetRequest) (*rpc.SetResponse, error) {
	return c.setWith(ctx, req)
}

func (c *Aria) FormFor(ctx context.Context, client string) (*rpc.FormResponse, error) {
	var resp rpc.FormResponse
	if err := c.call(ctx, rpc.MethodForm, rpc.FormRequest{Client: client}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Aria) FormResume(ctx context.Context, client string, since, incarnation uint64) (*rpc.FormResponse, error) {
	var resp rpc.FormResponse
	req := rpc.FormRequest{Client: client, Since: since, Incarnation: incarnation}
	if err := c.call(ctx, rpc.MethodForm, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Aria) setWith(ctx context.Context, req rpc.SetRequest) (*rpc.SetResponse, error) {
	var resp rpc.SetResponse
	if err := c.call(ctx, rpc.MethodSet, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Form returns the host's own form snapshot.
func (c *Aria) Form(ctx context.Context) (*rpc.FormResponse, error) {
	return c.FormOf(ctx, "")
}

func (c *Aria) FormSince(ctx context.Context, since uint64) (*rpc.FormResponse, error) {
	var resp rpc.FormResponse
	if err := c.call(ctx, rpc.MethodForm, rpc.FormRequest{Since: since}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// FormOf returns one named form: "" and "state" are the host's own; "queue"
// and "runtime" are its intrinsic forms.
func (c *Aria) FormOf(ctx context.Context, intrinsic string) (*rpc.FormResponse, error) {
	var resp rpc.FormResponse
	var params any
	if intrinsic != "" {
		params = rpc.FormRequest{Intrinsic: intrinsic}
	}
	if err := c.call(ctx, rpc.MethodForm, params, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Queued returns the queued messages for display, pure form carriers omitted.
// Epoch names the generation the ids belong to.
func (c *Aria) Queued(ctx context.Context) (*rpc.QueuedResponse, error) {
	var resp rpc.QueuedResponse
	if err := c.call(ctx, rpc.MethodQueued, rpc.QueuedRequest{}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// QueuedAll is every queued message, carriers included.
func (c *Aria) QueuedAll(ctx context.Context) (*rpc.QueuedResponse, error) {
	var resp rpc.QueuedResponse
	req := rpc.QueuedRequest{IncludeCarriers: true}
	if err := c.call(ctx, rpc.MethodQueued, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Aria) Close() error {
	return c.cli.Close()
}

// Done is closed when the connection dies.
func (c *Aria) Done() <-chan struct{} {
	return c.cli.Done()
}

// DeleteQueued drops queued messages. The error is transport only; per-id
// outcomes are in the results.
func (c *Aria) DeleteQueued(ctx context.Context, req rpc.QueueDeleteRequest) (*rpc.QueueDeleteResponse, error) {
	var resp rpc.QueueDeleteResponse
	if err := c.call(ctx, rpc.MethodQueueDelete, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// UpdateQueued rewrites one queued message's text; error is transport only.
func (c *Aria) UpdateQueued(ctx context.Context, req rpc.QueueUpdateRequest) (*rpc.QueueUpdateResponse, error) {
	var resp rpc.QueueUpdateResponse
	if err := c.call(ctx, rpc.MethodQueueUpdate, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Study subscribes the aria to an unbound form or another figaro ("" lists); Drop unsubscribes;
// Cast runs one casting call.
func (c *Aria) Study(ctx context.Context, formID string, keys ...string) (*rpc.StudyResponse, error) {
	var resp rpc.StudyResponse
	if err := c.call(ctx, rpc.MethodStudy, rpc.StudyRequest{FormID: formID, Keys: keys}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Aria) Drop(ctx context.Context, formID string) (*rpc.StudyResponse, error) {
	var resp rpc.StudyResponse
	if err := c.call(ctx, rpc.MethodDrop, rpc.StudyRequest{FormID: formID}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Aria) Cast(ctx context.Context, req rpc.CastRequest) (*rpc.CastResponse, error) {
	var resp rpc.CastResponse
	if err := c.call(ctx, rpc.MethodCast, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
