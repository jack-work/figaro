// Package sdk is figaro's client: it speaks the api/ contract over a
// transport and knows nothing of the daemon's internals.
package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/jack-work/figaro/api/aria"
	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/jkrpc"
)

// Angelus is a typed JSON-RPC client for the angelus supervisor.
type Angelus struct {
	cli *jkrpc.Client
	// caller is the aria this process belongs to, captured at dial time so one
	// connection cannot change identity mid-stream. Empty for a human CLI.
	caller string
	// ref is the asserted caller reference: attribution only, never a credential.
	ref *rpc.CallerRef
}

// call is the single point every request passes through, so the caller
// identity cannot be forgotten on a new method.
func (c *Angelus) call(ctx context.Context, method string, params, result any) error {
	raw, err := rpc.WithCaller(params, c.caller, c.ref)
	if err != nil {
		return err
	}
	return decoded(method, c.cli.Call(ctx, method, raw, result))
}

func DialAngelus(ep transport.Endpoint) (*Angelus, error) {
	conn, err := transport.Dial(ep)
	if err != nil {
		return nil, err
	}
	cli := jkrpc.NewClient(conn, nil)
	helloFirst(cli)
	if ep.Bearer != nil {
		go keepPresented(cli, ep.Bearer)
	}
	return &Angelus{cli: cli, caller: rpc.CallerFromEnv(), ref: rpc.CallerRefFromEnv()}, nil
}

func callerCwd() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	return dir
}

// Hello reports who the daemon takes this connection to be.
func (c *Angelus) Hello(ctx context.Context) (*rpc.HelloResponse, error) {
	var resp rpc.HelloResponse
	err := c.call(ctx, rpc.MethodHello, rpc.HelloRequest{Version: rpc.ProtocolVersion}, &resp)
	return &resp, err
}

// Status reports the daemon's uptime, population and build.
func (c *Angelus) Status(ctx context.Context) (*rpc.StatusResponse, error) {
	var resp rpc.StatusResponse
	err := c.call(ctx, rpc.MethodStatus, rpc.StatusRequest{SkipMem: true}, &resp)
	return &resp, err
}

func (c *Angelus) MemStatus(ctx context.Context) (*rpc.StatusResponse, error) {
	var resp rpc.StatusResponse
	err := c.call(ctx, rpc.MethodStatus, rpc.StatusRequest{}, &resp)
	return &resp, err
}

// MemCollect forces a garbage collection in the daemon and reports the
// footprint after it. Stops the world; never poll it.
func (c *Angelus) MemCollect(ctx context.Context) (*rpc.StatusResponse, error) {
	var resp rpc.StatusResponse
	err := c.call(ctx, rpc.MethodMemCollect, struct{}{}, &resp)
	return &resp, err
}

func (c *Angelus) ArmPprof(ctx context.Context, on bool) (string, error) {
	var resp rpc.PprofArmResponse
	err := c.call(ctx, rpc.MethodPprofArm, rpc.PprofArmRequest{Arm: on}, &resp)
	return resp.Socket, err
}

func (c *Angelus) Residents(ctx context.Context) (*rpc.ResidentsResponse, error) {
	var resp rpc.ResidentsResponse
	err := c.call(ctx, rpc.MethodResidents, nil, &resp)
	return &resp, err
}

func (c *Angelus) Admission(ctx context.Context) (*rpc.AdmissionResponse, error) {
	var resp rpc.AdmissionResponse
	err := c.call(ctx, rpc.MethodAdmission, nil, &resp)
	return &resp, err
}

// ProviderLedger reads the daemon's recent and in-flight provider round-trips.
func (c *Angelus) ProviderLedger(ctx context.Context, aria string, limit int) (*rpc.ProviderLedgerResponse, error) {
	var resp rpc.ProviderLedgerResponse
	err := c.call(ctx, rpc.MethodProviderLedger, rpc.ProviderLedgerRequest{Aria: aria, Limit: limit}, &resp)
	return &resp, err
}

// Create starts a new figaro; the patch is folded on top of the default outfit.
func (c *Angelus) Create(ctx context.Context, outfits []string, patch *rpc.FormPatch) (*rpc.CreateResponse, error) {
	var resp rpc.CreateResponse
	err := c.call(ctx, rpc.MethodCreate, rpc.CreateRequest{Outfits: outfits, Patch: patch, Cwd: callerCwd()}, &resp)
	return &resp, err
}

func (c *Angelus) FormApply(ctx context.Context, req rpc.FormApplyRequest) (*rpc.FormApplyResponse, error) {
	var resp rpc.FormApplyResponse
	err := c.call(ctx, rpc.MethodFormApply, req, &resp)
	return &resp, err
}

// FormCreate mints an unbound form. Parent "" spawns under the null root; a form id
// duplicates that form. The response's endpoint is live before the call returns.
func (c *Angelus) FormCreate(ctx context.Context, parent string, outfits []string, patch *rpc.FormPatch) (*rpc.FormCreateResponse, error) {
	var resp rpc.FormCreateResponse
	err := c.call(ctx, rpc.MethodFormCreate, rpc.FormCreateRequest{Parent: parent, Outfits: outfits, Patch: patch}, &resp)
	return &resp, err
}

// FormBind births a dormant figaro from a form (or "null").
func (c *Angelus) FormBind(ctx context.Context, parent string, outfits []string, patch *rpc.FormPatch) (*rpc.FormBindResponse, error) {
	var resp rpc.FormBindResponse
	err := c.call(ctx, rpc.MethodFormBind, rpc.FormBindRequest{Parent: parent, Outfits: outfits, Patch: patch, Cwd: callerCwd()}, &resp)
	return &resp, err
}

// OutfitReload flags the default form for recomputation on the next new.
func (c *Angelus) OutfitReload(ctx context.Context) (*rpc.OutfitReloadResponse, error) {
	var resp rpc.OutfitReloadResponse
	err := c.call(ctx, rpc.MethodOutfitReload, struct{}{}, &resp)
	return &resp, err
}

func (c *Angelus) Outfits(ctx context.Context, spec string) (*rpc.OutfitsResponse, error) {
	var resp rpc.OutfitsResponse
	err := c.call(ctx, rpc.MethodOutfits, rpc.OutfitsRequest{Spec: spec}, &resp)
	return &resp, err
}

func (c *Angelus) OutfitForm(ctx context.Context, spec string) (form.Snapshot, error) {
	var resp rpc.OutfitsResponse
	if err := c.call(ctx, rpc.MethodOutfits, rpc.OutfitsRequest{Spec: spec, Fold: true}, &resp); err != nil {
		return form.Snapshot{}, err
	}
	if resp.Form == nil {
		return form.Snapshot{}, nil
	}
	return *resp.Form, nil
}

// Configure patches the server's config.
func (c *Angelus) Configure(ctx context.Context, req rpc.ConfigureRequest) (*rpc.ConfigureResponse, error) {
	var resp rpc.ConfigureResponse
	err := c.call(ctx, rpc.MethodConfigure, req, &resp)
	return &resp, err
}

// GC collects outfit versions nothing is using; DryRun reports without removing.
func (c *Angelus) GC(ctx context.Context, dryRun bool) (*rpc.GCResponse, error) {
	var resp rpc.GCResponse
	err := c.call(ctx, rpc.MethodGC, rpc.GCRequest{DryRun: dryRun}, &resp)
	return &resp, err
}

func (c *Angelus) GCPlan(ctx context.Context, sel rpc.GCSelector) (*rpc.GCPlanResponse, error) {
	var resp rpc.GCPlanResponse
	if err := c.call(ctx, rpc.MethodGCPlan, rpc.GCPlanRequest{Selector: sel}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) GCApply(ctx context.Context, run string) (*rpc.GCApplyResponse, error) {
	var resp rpc.GCApplyResponse
	if err := c.call(ctx, rpc.MethodGCApply, rpc.GCApplyRequest{Run: run}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) GCUndo(ctx context.Context, run string) (*rpc.GCUndoResponse, error) {
	var resp rpc.GCUndoResponse
	if err := c.call(ctx, rpc.MethodGCUndo, rpc.GCUndoRequest{Run: run}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Fork branches a conversation. Zero forks at the head; atTurn replaces that
// turn, atLT forks at that logical time exactly. They are distinct wire fields.
func (c *Angelus) Fork(ctx context.Context, figaroID string, atTurn, atLT uint64, outfits []string, patch *rpc.FormPatch) (*rpc.ForkResponse, error) {
	return c.ForkWith(ctx, rpc.ForkRequest{FigaroID: figaroID, AtTurn: atTurn, AtLT: atLT, Outfits: outfits, Patch: patch})
}

func (c *Angelus) ForkWith(ctx context.Context, req rpc.ForkRequest) (*rpc.ForkResponse, error) {
	var resp rpc.ForkResponse
	err := c.call(ctx, rpc.MethodFork, req, &resp)
	return &resp, err
}

func (c *Angelus) Normalize(ctx context.Context, dryRun bool) (*rpc.NormalizeResponse, error) {
	var resp rpc.NormalizeResponse
	err := c.cli.Call(ctx, rpc.MethodNormalize, rpc.NormalizeRequest{DryRun: dryRun}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// Promote climbs a trunk up `levels` levels, stopping at the outfit version or root it was born under; <= 0 means one.
func (c *Angelus) Promote(ctx context.Context, figaroID string, levels int) (*rpc.PromoteResponse, error) {
	var resp rpc.PromoteResponse
	err := c.call(ctx, rpc.MethodPromote, rpc.PromoteRequest{FigaroID: figaroID, Levels: levels}, &resp)
	return &resp, err
}

func (c *Angelus) Seat(ctx context.Context, predecessor, successor string) (*rpc.SeatResponse, error) {
	var resp rpc.SeatResponse
	err := c.call(ctx, rpc.MethodSeat, rpc.SeatRequest{FigaroID: predecessor, Successor: successor}, &resp)
	return &resp, err
}

func (c *Angelus) Demote(ctx context.Context, figaroID, prefer string) (*rpc.DemoteResponse, error) {
	var resp rpc.DemoteResponse
	err := c.call(ctx, rpc.MethodDemote, rpc.DemoteRequest{FigaroID: figaroID, Prefer: prefer}, &resp)
	return &resp, err
}

func (c *Angelus) Place(ctx context.Context, figaroID, under string) (*rpc.PlaceResponse, error) {
	var resp rpc.PlaceResponse
	err := c.call(ctx, rpc.MethodPlace, rpc.PlaceRequest{FigaroID: figaroID, Under: under}, &resp)
	return &resp, err
}

func (c *Angelus) Parked(ctx context.Context, parent string) (*rpc.ParkedResponse, error) {
	var resp rpc.ParkedResponse
	err := c.call(ctx, rpc.MethodParked, rpc.ParkedRequest{FigaroID: parent}, &resp)
	return &resp, err
}

func (c *Angelus) Accept(ctx context.Context, parent, id string) error {
	return c.call(ctx, rpc.MethodAccept, rpc.ConsentRequest{FigaroID: parent, ID: id}, &rpc.ConsentResponse{})
}

func (c *Angelus) Refuse(ctx context.Context, parent, id string) error {
	return c.call(ctx, rpc.MethodRefuse, rpc.ConsentRequest{FigaroID: parent, ID: id}, &rpc.ConsentResponse{})
}

func (c *Angelus) Import(ctx context.Context, req rpc.ImportRequest) (*rpc.ImportResponse, error) {
	var resp rpc.ImportResponse
	err := c.call(ctx, rpc.MethodImport, req, &resp)
	return &resp, err
}

func (c *Angelus) Kill(ctx context.Context, req rpc.KillRequest) (*rpc.KillResponse, error) {
	var resp rpc.KillResponse
	if err := c.call(ctx, rpc.MethodKill, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) Move(ctx context.Context, figaroID, to string) (*rpc.MoveResponse, error) {
	var resp rpc.MoveResponse
	if err := c.call(ctx, rpc.MethodMove, rpc.MoveRequest{FigaroID: figaroID, To: to}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) List(ctx context.Context) (*rpc.ListResponse, error) {
	var resp rpc.ListResponse
	if err := c.call(ctx, rpc.MethodList, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) ListWith(ctx context.Context, req rpc.ListRequest) (*rpc.ListResponse, error) {
	var resp rpc.ListResponse
	if err := c.call(ctx, rpc.MethodList, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) Form(ctx context.Context, figaroID string) (*rpc.FormResponse, error) {
	var resp rpc.FormResponse
	if err := c.call(ctx, rpc.MethodForm, rpc.AriaIDRequest{FigaroID: figaroID}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) FormQuiet(ctx context.Context, figaroID string) (*rpc.FormResponse, error) {
	var resp rpc.FormResponse
	req := struct {
		rpc.AriaIDRequest
		rpc.FormRequest
	}{rpc.AriaIDRequest{FigaroID: figaroID}, rpc.FormRequest{Quiet: true}}
	if err := c.call(ctx, rpc.MethodForm, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListIDs returns the aria list with only ids populated.
func (c *Angelus) ListIDs(ctx context.Context) (*rpc.ListResponse, error) {
	var resp rpc.ListResponse
	if err := c.call(ctx, rpc.MethodList, rpc.ListRequest{IDsOnly: true}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListGlobal includes the ceremonial anchors (null genesis trunk, versioned
// outfits), each with Kind/Parent set.
func (c *Angelus) ListGlobal(ctx context.Context) (*rpc.ListResponse, error) {
	var resp rpc.ListResponse
	if err := c.call(ctx, rpc.MethodList, rpc.ListRequest{Global: true}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) ModelsWant(ctx context.Context, provider, model string) error {
	return c.call(ctx, rpc.MethodModelsWant, rpc.ModelsWantRequest{Provider: provider, Model: model}, nil)
}

// Attach restores a dormant aria without binding a pid.
func (c *Angelus) ModelsRefresh(ctx context.Context, wait bool, providers ...string) (*rpc.ModelsRefreshResponse, error) {
	var resp rpc.ModelsRefreshResponse
	if err := c.call(ctx, rpc.MethodModelsRefresh, rpc.ModelsRefreshRequest{Providers: providers, Wait: wait}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) Attach(ctx context.Context, figaroID string) (*rpc.AttachResponse, error) {
	var resp rpc.AttachResponse
	if err := c.call(ctx, rpc.MethodAttach, rpc.AttachRequest{FigaroID: figaroID}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) Bind(ctx context.Context, pid int, figaroID string, atMainLT uint64) error {
	return c.call(ctx, rpc.MethodBind, rpc.BindRequest{PID: pid, FigaroID: figaroID, AtMainLT: atMainLT}, nil)
}

func (c *Angelus) Resolve(ctx context.Context, pid int) (*rpc.ResolveResponse, error) {
	var resp rpc.ResolveResponse
	if err := c.call(ctx, rpc.MethodResolve, rpc.ResolveRequest{PID: pid}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) Hop(ctx context.Context, pid, steps int) (*rpc.HopResponse, error) {
	var resp rpc.HopResponse
	if err := c.call(ctx, rpc.MethodHop, rpc.HopRequest{PID: pid, Steps: steps}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) Unbind(ctx context.Context, pid int) error {
	return c.call(ctx, rpc.MethodUnbind, rpc.UnbindRequest{PID: pid}, nil)
}

func (c *Angelus) SaveBindings(ctx context.Context) (*rpc.SaveBindingsResponse, error) {
	var resp rpc.SaveBindingsResponse
	if err := c.call(ctx, rpc.MethodSaveBindings, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) HaltAndStop(ctx context.Context) (*rpc.HaltAndStopResponse, error) {
	var resp rpc.HaltAndStopResponse
	if err := c.call(ctx, rpc.MethodHaltAndStop, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Read fetches one window of an aria's composed history.
func (c *Angelus) Read(ctx context.Context, req rpc.ReadRequest) (aria.Page, error) {
	var page aria.Page
	if err := c.call(ctx, rpc.MethodRead, req, &page); err != nil {
		return aria.Page{}, err
	}
	return page, nil
}

// IR fetches one page of IR entries. The angelus caps a page regardless of
// limit and reports where the rest starts in NextFrom.
func (c *Angelus) IR(ctx context.Context, figaroID string, from uint64, limit int) (*rpc.IRResponse, error) {
	return c.IRBefore(ctx, figaroID, from, 0, limit)
}

// IRAll reads every IR entry from LT `from` to the end, paging past the cap.
func (c *Angelus) IRAll(ctx context.Context, figaroID string, from uint64) (*rpc.IRResponse, error) {
	out := &rpc.IRResponse{}
	for {
		page, err := c.IR(ctx, figaroID, from, 0)
		if err != nil {
			return nil, err
		}
		out.Entries = append(out.Entries, page.Entries...)
		out.Total = page.Total
		if page.NextFrom == 0 || len(page.Entries) == 0 {
			return out, nil
		}
		if page.NextFrom <= from {
			return nil, fmt.Errorf("aria.read: next_from %d did not advance past %d", page.NextFrom, from)
		}
		from = page.NextFrom
	}
}

func (c *Angelus) IRBefore(ctx context.Context, figaroID string, from, before uint64, limit int) (*rpc.IRResponse, error) {
	var resp rpc.IRResponse
	err := c.call(ctx, rpc.MethodIR, rpc.IRRequest{
		FigaroID: figaroID, From: from, Before: before, Limit: limit,
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) TroupeMembers(ctx context.Context) (*rpc.TroupeMembersResponse, error) {
	var resp rpc.TroupeMembersResponse
	err := c.call(ctx, rpc.MethodTroupeMembers, struct{}{}, &resp)
	return &resp, err
}

func (c *Angelus) TroupeIdentity(ctx context.Context, troupe string) (*rpc.TroupeIdentityResponse, error) {
	var resp rpc.TroupeIdentityResponse
	err := c.call(ctx, rpc.MethodTroupeIdentity, rpc.TroupeIdentityRequest{Troupe: troupe}, &resp)
	return &resp, err
}

func (c *Angelus) TroupeSign(ctx context.Context, req rpc.TroupeSignRequest) (*rpc.TroupeSignResponse, error) {
	var resp rpc.TroupeSignResponse
	err := c.call(ctx, rpc.MethodTroupeSign, req, &resp)
	return &resp, err
}

func (c *Angelus) TroupeLeave(ctx context.Context, troupe string) (*rpc.TroupeLeaveResponse, error) {
	var resp rpc.TroupeLeaveResponse
	err := c.call(ctx, rpc.MethodTroupeLeave, rpc.TroupeLeaveRequest{Troupe: troupe}, &resp)
	return &resp, err
}

func (c *Angelus) TroupeEntries(ctx context.Context, req rpc.TroupeEntriesRequest) (*rpc.TroupeEntriesResponse, error) {
	var resp rpc.TroupeEntriesResponse
	err := c.call(ctx, rpc.MethodTroupeEntries, req, &resp)
	return &resp, err
}

func (c *Angelus) Close() error {
	return c.cli.Close()
}

// Lineage asks where two arias part company. Against may be empty, which asks
// only for the chain.
func (c *Angelus) Lineage(ctx context.Context, id, against string) (*rpc.LineageResponse, error) {
	var out rpc.LineageResponse
	req := rpc.LineageRequest{FigaroID: id, Against: against}
	if err := c.cli.Call(ctx, rpc.MethodLineage, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Angelus) FormLog(ctx context.Context, req rpc.FormLogRequest) (*rpc.FormLogResponse, error) {
	var out rpc.FormLogResponse
	if err := c.cli.Call(ctx, rpc.MethodFormLog, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Angelus) Decide(ctx context.Context, req rpc.DecideRequest) (*rpc.DecideResponse, error) {
	var resp rpc.DecideResponse
	if err := c.call(ctx, rpc.MethodDecide, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) TroupePolicy(ctx context.Context, troupe string) (*rpc.TroupePolicyResponse, error) {
	var resp rpc.TroupePolicyResponse
	err := c.call(ctx, rpc.MethodTroupePolicy, rpc.TroupePolicyRequest{Troupe: troupe}, &resp)
	return &resp, err
}

func (c *Angelus) TroupePolicySet(ctx context.Context, troupe, body string) (*rpc.TroupePolicySetResponse, error) {
	var resp rpc.TroupePolicySetResponse
	err := c.call(ctx, rpc.MethodTroupePolicySet, rpc.TroupePolicySetRequest{Troupe: troupe, Body: body}, &resp)
	return &resp, err
}

func (c *Angelus) TroupeAPIKeyMint(ctx context.Context, req rpc.TroupeAPIKeyMintRequest) (*rpc.TroupeAPIKeyMintResponse, error) {
	var resp rpc.TroupeAPIKeyMintResponse
	err := c.call(ctx, rpc.MethodTroupeAPIKeyMint, req, &resp)
	return &resp, err
}

func (c *Angelus) TroupeAPIKeyRevoke(ctx context.Context, troupe, id string) (*rpc.TroupeAPIKeyRevokeResponse, error) {
	var resp rpc.TroupeAPIKeyRevokeResponse
	err := c.call(ctx, rpc.MethodTroupeAPIKeyRevoke, rpc.TroupeAPIKeyRevokeRequest{Troupe: troupe, ID: id}, &resp)
	return &resp, err
}

func (c *Angelus) TroupeAPIKeyList(ctx context.Context, troupe string) (*rpc.TroupeAPIKeyListResponse, error) {
	var resp rpc.TroupeAPIKeyListResponse
	err := c.call(ctx, rpc.MethodTroupeAPIKeyList, rpc.TroupeAPIKeyListRequest{Troupe: troupe}, &resp)
	return &resp, err
}

func (c *Angelus) ReapedRestore(ctx context.Context, req rpc.ReapedRestoreRequest) (*rpc.ReapedRestoreResponse, error) {
	var resp rpc.ReapedRestoreResponse
	if err := c.call(ctx, rpc.MethodReapedRestore, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Angelus) ActOn(ctx context.Context, method string, params json.RawMessage, figaroID string) (json.RawMessage, error) {
	withID, err := rpc.WithAria(params, figaroID)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	if err := c.call(ctx, method, withID, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Angelus) QuarantineList(ctx context.Context) (*rpc.QuarantineListResponse, error) {
	var resp rpc.QuarantineListResponse
	err := c.call(ctx, rpc.MethodQuarantineList, struct{}{}, &resp)
	return &resp, err
}

func (c *Angelus) QuarantineRelease(ctx context.Context, req rpc.QuarantineReleaseRequest) (*rpc.QuarantineReleaseResponse, error) {
	var resp rpc.QuarantineReleaseResponse
	err := c.call(ctx, rpc.MethodQuarantineRelease, req, &resp)
	return &resp, err
}

func (c *Angelus) Scopes(ctx context.Context, id string) (*rpc.ScopesResponse, error) {
	var out rpc.ScopesResponse
	if err := c.cli.Call(ctx, rpc.MethodScopes, rpc.ScopesRequest{FigaroID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Angelus) Grants(ctx context.Context, id string) (*rpc.GrantsResponse, error) {
	var out rpc.GrantsResponse
	if err := c.cli.Call(ctx, rpc.MethodGrants, rpc.GrantsRequest{FigaroID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Angelus) Reroute(ctx context.Context, req rpc.RerouteRequest) (*rpc.SetResponse, error) {
	var resp rpc.SetResponse
	err := c.call(ctx, rpc.MethodReroute, req, &resp)
	return &resp, err
}

func helloFirst(cli *jkrpc.Client) {
	sent, unwaited := context.WithCancel(context.Background())
	unwaited()
	_ = cli.Call(sent, rpc.MethodHello, rpc.HelloRequest{Version: rpc.ProtocolVersion}, nil)
}
