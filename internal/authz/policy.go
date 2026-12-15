package authz

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/BurntSushi/toml"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/jkauthz"
)

type ResourceKind uint8

const (
	ResourceDaemon ResourceKind = iota
	ResourceAria
	ResourceSandbox
	ResourceTroupe
	ResourceOutfit
	ResourcePool
	ResourceLease
	resourceAnyFigaro
)

var anyFigaro = Resource{Kind: resourceAnyFigaro}

type Resource struct {
	Kind ResourceKind
	ID   string
}

func Aria(id string) Resource { return Resource{Kind: ResourceAria, ID: id} }

func Sandbox(name string) Resource {
	if name == "" {
		name = "local"
	}
	return Resource{Kind: ResourceSandbox, ID: name}
}

func Troupe(name string) Resource { return Resource{Kind: ResourceTroupe, ID: name} }

func Outfit(name string) Resource { return Resource{Kind: ResourceOutfit, ID: name} }

func Pool(name string) Resource { return Resource{Kind: ResourcePool, ID: name} }

func Lease(box string) Resource { return Resource{Kind: ResourceLease, ID: box} }

var Daemon = Resource{}

type Facts interface {
	Owner(aria string) (jkauthz.Principal, bool)
	DescendsFrom(aria, root string) bool
	RoleTarget(role string) string
	SandboxOf(aria string) (string, bool)
}

type selectors struct{ facts Facts }

const (
	selAria    = "aria:"
	selRole    = "role:@"
	selOwner   = "owner:self"
	selLineage = "lineage:"
	selSandbox = "sandbox:"
	selTroupe  = "troupe:"
	selOutfit  = "outfit:"
	selPool    = "pool:"
	selLease   = "lease:self"
	selBoxedIn = "sandboxed:"
	selBoxed   = "sandboxed:self"
	selUnboxed = "unboxed"
	selSelf    = "self"

	selParent   = "parent"
	selChildren = "children"
	selBelow    = "below:"
)

const formIDHexLen = 32

func isFormIDHex(s string) bool {
	return (len(s) == rpc.OldIDLen || len(s) == formIDHexLen) && rpc.IsHexID(s)
}

func (selectors) Validate(sel string) error {
	if sel == selOwner || sel == selBoxed || sel == selUnboxed || sel == selLease {
		return nil
	}
	if strings.HasPrefix(sel, selBoxedIn) {
		return fmt.Errorf("%s names a box, which only a grant the daemon computes may do; a policy says %s", sel, selBoxed)
	}
	for _, prefix := range []string{selAria, selRole, selLineage, selSandbox, selTroupe, selOutfit, selPool} {
		if rest, ok := strings.CutPrefix(sel, prefix); ok {
			if rest == "" {
				return fmt.Errorf("%s names nothing", prefix)
			}
			if prefix == selRole && !isFormIDHex(rest) {
				return fmt.Errorf("%s names no form: a role selector takes the role form's id, @ and %d or %d hex as figaro form ls shows it, not a role name", sel, rpc.OldIDLen, formIDHexLen)
			}
			if strings.Contains(rest, jkauthz.Any) {
				return fmt.Errorf("%s matches no %s: a selector takes no wildcard, and %s alone is every resource", sel, strings.TrimSuffix(prefix, ":"), jkauthz.Any)
			}
			return nil
		}
	}
	return fmt.Errorf("want aria:<id>, role:@<form id>, owner:self, lineage:<id>, sandbox:<name>, sandbox:self, sandboxed:self, unboxed, troupe:<name>, outfit:<name>, pool:<name> or lease:self")
}

func (m selectors) Match(sel string, s jkauthz.Subject, r Resource) bool {
	switch r.Kind {
	case ResourceSandbox:
		name, ok := strings.CutPrefix(sel, selSandbox)
		if ok && name == selSelf {
			box, isBox := BoxOf(s.Principal)
			return isBox && box == r.ID
		}
		return ok && name == r.ID
	case ResourceTroupe:
		name, ok := strings.CutPrefix(sel, selTroupe)
		return ok && name == r.ID
	case ResourceOutfit:
		name, ok := strings.CutPrefix(sel, selOutfit)
		return ok && name == r.ID
	case ResourcePool:
		name, ok := strings.CutPrefix(sel, selPool)
		return ok && name == r.ID
	case ResourceLease:
		box, isBox := BoxOf(s.Principal)
		return sel == selLease && isBox && box == r.ID
	}
	if r.Kind == resourceAnyFigaro {
		return namesFigaros(sel)
	}
	if r.Kind != ResourceAria {
		return false
	}
	switch {
	case sel == selBoxed:
		box, ok := BoxOf(s.Principal)
		if !ok || m.facts == nil {
			return false
		}
		held, read := m.facts.SandboxOf(r.ID)
		return read && held == box
	case sel == selUnboxed:
		if m.facts == nil {
			return false
		}
		held, read := m.facts.SandboxOf(r.ID)
		return read && (held == "" || held == "local")
	case sel == selOwner:
		if m.facts == nil {
			return false
		}
		owner, ok := m.facts.Owner(r.ID)
		return ok && owner == s.Principal
	case strings.HasPrefix(sel, selAria):
		return sel[len(selAria):] == r.ID
	case strings.HasPrefix(sel, selRole):
		return m.facts != nil && m.facts.RoleTarget(sel[len("role:"):]) == r.ID
	case strings.HasPrefix(sel, selLineage):
		root := sel[len(selLineage):]
		return root == r.ID || (m.facts != nil && m.facts.DescendsFrom(r.ID, root))
	case strings.HasPrefix(sel, selBelow):
		root := sel[len(selBelow):]
		return root != r.ID && m.facts != nil && m.facts.DescendsFrom(r.ID, root)
	case strings.HasPrefix(sel, selBoxedIn):
		box := sel[len(selBoxedIn):]
		if box == "" || m.facts == nil {
			return false
		}
		held, read := m.facts.SandboxOf(r.ID)
		return read && held == box
	}
	return false
}

func Schema(facts Facts) jkauthz.Schema[Resource] {
	verbs := make([]string, 0, len(rpc.Verbs()))
	for _, v := range rpc.Verbs() {
		verbs = append(verbs, string(v))
	}
	return jkauthz.Schema[Resource]{Verbs: verbs, Selectors: selectors{facts: facts}}
}

func DefaultPolicy(owner jkauthz.Principal, boxes []string) string {
	text := fmt.Sprintf(`
[roles.owner]
permissions = ["*:*"]

[[bind]]
role = "owner"
principals = [%q]
`, owner.String())
	if len(boxes) == 0 {
		return text
	}
	var names []string
	for _, b := range boxes {
		names = append(names, fmt.Sprintf("%q", BoxPrincipal(b).String()))
	}
	return text + fmt.Sprintf(`
[roles.box]
permissions = [
  "create:*",
  "mint:*",
  "use:sandbox:self",
  "read:sandboxed:self", "listen:sandboxed:self", "send:sandboxed:self",
  "fork:sandboxed:self", "set:sandboxed:self", "kill:sandboxed:self",
  "adopt:sandboxed:self",
  "cast:sandboxed:self", "succeed:sandboxed:self",
]

[[bind]]
role = "box"
principals = [%s]
`, strings.Join(names, ", "))
}

type Policies struct {
	mu      sync.Mutex
	store   *jkauthz.Store[Resource]
	owner   jkauthz.Principal
	path    string
	scopes  []string
	troupe  atomic.Pointer[troupeLayer]
	schema  jkauthz.Schema[Resource]
	boxes   []string
	pool    atomic.Bool
	parsed  parsedGrants
	retired []string

	figaroCeiling atomic.Pointer[jkauthz.Grants]
	claimRequired atomic.Pointer[[]string]
	leases        atomic.Pointer[Leases]
	enforce       enforcement
	generation    atomic.Uint64
}

func (p *Policies) Generation() uint64 { return p.generation.Load() }

type troupeLayer struct {
	name   string
	as     jkauthz.Subject
	policy *jkauthz.Policy[Resource]
	err    error
}

func NewPolicies(owner jkauthz.Principal, facts Facts) *Policies {
	schema := Schema(facts)
	return &Policies{store: jkauthz.NewStore(schema), owner: owner, schema: schema}
}

func (p *Policies) SetIssuerScopes(scopes []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.generation.Add(1)
	p.scopes = scopes
}

func (p *Policies) SetPoolDaemon(pool bool) {
	p.pool.Store(pool)
	p.generation.Add(1)
}

func (p *Policies) SetBoxes(names []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.generation.Add(1)
	p.boxes = names
}

func (p *Policies) Reload(path string) error {
	p.mu.Lock()
	boxes := p.boxes
	p.mu.Unlock()
	pp, err := p.Prepare(path, boxes)
	if err != nil {
		p.mu.Lock()
		p.path = path
		p.mu.Unlock()
		return err
	}
	p.Commit(pp)
	return nil
}

type PreparedPolicy struct {
	path    string
	boxes   []string
	data    []byte
	pol     *jkauthz.Policy[Resource]
	ceiling ceilingTable
}

func (p *Policies) Prepare(path string, boxes []string) (*PreparedPolicy, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if path == "" && p.pool.Load() {
		return nil, errors.New("policy: a daemon that leases workers names its policy file and never takes the default policy")
	}
	data := []byte(DefaultPolicy(p.owner, boxes))
	if path != "" {
		var err error
		if data, err = os.ReadFile(path); err != nil {
			return nil, fmt.Errorf("policy %s: %w", path, err)
		}
	}
	pp, err := p.compile(data)
	if err != nil {
		if path == "" {
			return nil, err
		}
		return nil, fmt.Errorf("policy %s: %w", path, err)
	}
	pp.path, pp.boxes = path, slices.Clone(boxes)
	return pp, nil
}

func (p *Policies) Commit(pp *PreparedPolicy) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.path = pp.path
	p.boxes = pp.boxes
	p.install(pp)
	if pp.path == "" {
		return
	}
	warnRetiredNames("policy", pp.path, p.retired)
	for _, name := range WildcardsAcrossIssuers(pp.data) {
		slog.Warn("authz: policy binds "+name+", which matches that kind from every issuer, troupe issuer and api key", "policy", pp.path)
	}
	for _, name := range UnscopedNames(pp.data) {
		slog.Warn("authz: policy names "+name+", which no issuer or edge produces: their principals and groups carry the issuer's scope", "policy", pp.path, "write", ScopedSpelling(name, p.scopes))
	}
}

func (p *Policies) load(data []byte) error {
	pp, err := p.compile(data)
	if err != nil {
		return err
	}
	p.install(pp)
	return nil
}

func (p *Policies) install(pp *PreparedPolicy) {
	p.store.Set(pp.pol)
	p.figaroCeiling.Store(pp.ceiling.set)
	p.generation.Add(1)
	p.retired = append(pp.pol.RetiredNames(), pp.ceiling.retired...)
}

func (p *Policies) compile(data []byte) (*PreparedPolicy, error) {
	if err := refuseFences(data); err != nil {
		return nil, err
	}
	rest, ceiling, err := splitCeiling(data)
	if err != nil {
		return nil, err
	}
	pol, err := jkauthz.Compile(rest, p.schema)
	if err != nil {
		return nil, err
	}
	if err := checkAnonymousBinds(rest); err != nil {
		return nil, err
	}
	if p.pool.Load() {
		if err := refuseWhatAPoolPolicyCannotBind(data, p.scopes); err != nil {
			return nil, err
		}
	}
	return &PreparedPolicy{data: data, pol: pol, ceiling: ceiling}, nil
}

func bound(pol *jkauthz.Policy[Resource], s jkauthz.Subject) bool {
	return pol != nil && pol.Binds(s)
}

func namesFigaros(sel string) bool {
	switch {
	case sel == selBoxed, sel == selUnboxed, sel == selOwner:
		return true
	}
	return strings.HasPrefix(sel, selAria) || strings.HasPrefix(sel, selRole) || strings.HasPrefix(sel, selLineage) || strings.HasPrefix(sel, selBoxedIn)
}

func (p *Policies) NamesFigaros(s jkauthz.Subject, verbs ...rpc.Verb) bool {
	if len(verbs) == 0 {
		verbs = rpc.Verbs()
	}
	return slices.ContainsFunc(verbs, func(v rpc.Verb) bool { return p.Allow(s, v, anyFigaro).Allowed })
}

func (p *Policies) HoldsRole(s jkauthz.Subject) bool {
	if _, leased := p.leasedBox(s.Principal); leased {
		return false
	}
	local := p.store.Policy()
	if bound(local, s) {
		return true
	}
	t := p.troupe.Load()
	return t != nil && bound(t.policy, s) && bound(local, t.as)
}

func IssuerScopes(cfg config.AuthzConfig) []string {
	var out []string
	add := func(url string) {
		if scope, err := IssuerScope(url); err == nil && !slices.Contains(out, scope) {
			out = append(out, scope)
		}
	}
	add(cfg.Upstream.Issuer)
	for _, is := range cfg.Issuers {
		add(is.Issuer)
	}
	return out
}

type bindNames struct {
	Principals []string `toml:"principals"`
	Groups     []string `toml:"groups"`
}

func binds(policy []byte) []bindNames {
	var doc struct {
		Bind []bindNames `toml:"bind"`
	}
	if _, err := toml.Decode(string(policy), &doc); err != nil {
		return nil
	}
	return doc.Bind
}

func WildcardsAcrossIssuers(policy []byte) []string {
	var out []string
	for _, b := range binds(policy) {
		for _, name := range b.Principals {
			if pr, err := jkauthz.ParsePrincipal(name); err == nil && acrossIssuers(pr) {
				out = append(out, name)
			}
		}
	}
	return out
}

func acrossIssuers(p jkauthz.Principal) bool {
	if p.Node != "" || p.ID != jkauthz.Any {
		return false
	}
	return p.Kind == jkauthz.KindUser || p.Kind == KindService || p.Kind == jkauthz.KindSandbox
}

func UnscopedNames(policy []byte) []string {
	var out []string
	for _, b := range binds(policy) {
		for _, name := range b.Principals {
			pr, err := jkauthz.ParsePrincipal(name)
			if err == nil && pr.Kind == jkauthz.KindUser && pr.Node == "" && pr.ID != jkauthz.Any && !strings.Contains(pr.ID, "@") && !isUID(pr.ID) {
				out = append(out, name)
			}
		}
		for _, g := range b.Groups {
			if !strings.Contains(g, "@") {
				out = append(out, "group "+g)
			}
		}
	}
	return out
}

func isUID(id string) bool {
	_, err := strconv.ParseUint(id, 10, 32)
	return err == nil
}

func ScopedSpelling(name string, scopes []string) string {
	scope := "<issuer host>"
	switch len(scopes) {
	case 0:
	case 1:
		scope = scopes[0]
	default:
		scope = "{" + strings.Join(scopes, ",") + "}"
	}
	if g, ok := strings.CutPrefix(name, "group "); ok {
		return "group " + g + "@" + scope
	}
	return name + "@" + scope
}

func (p *Policies) Path() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.path
}

type Verdict struct {
	jkauthz.Decision
	undelegated string
	narrowed    string
	unreadable  bool
	computed    string
}

func (v Verdict) Narrowed() bool { return v.narrowed != "" }

func (v Verdict) Unreadable() bool { return v.unreadable }

func (v Verdict) Reason() string {
	if v.narrowed != "" {
		return v.narrowed
	}
	if v.computed != "" {
		return v.computed
	}
	if v.undelegated != "" {
		return fmt.Sprintf("%s; troupe %s grants it, but this node does not delegate it to the troupe", v.Decision.Reason(), v.undelegated)
	}
	return v.Decision.Reason()
}

func (p *Policies) Allow(s jkauthz.Subject, verb rpc.Verb, r Resource) Verdict {
	d := p.allowOn(s, verb, r)
	if d.Allowed {
		return d
	}
	m, _ := p.schema.Selectors.(selectors)
	if holder := m.holderSentThrough(verb, r); holder != "" {
		if h := p.allowOn(s, verb, Aria(holder)); h.Allowed {
			return h
		}
	}
	if d.computed == "" && d.narrowed == "" && p.HoldsRole(s) && !p.allowOn(s, rpc.VerbRead, Daemon).Allowed {
		return Verdict{computed: fmt.Sprintf("%s may not %s on %s", s.Principal, verb, r)}
	}
	return d
}

func (m selectors) holderSentThrough(verb rpc.Verb, r Resource) string {
	if verb != rpc.VerbSend || r.Kind != ResourceAria || !strings.HasPrefix(r.ID, "@") || m.facts == nil {
		return ""
	}
	return m.facts.RoleTarget(r.ID)
}

func (p *Policies) allowOn(s jkauthz.Subject, verb rpc.Verb, r Resource) Verdict {
	if via, ok := DelegatedVia(s); ok && !delegable(verb, r) {
		return Verdict{computed: delegateRefusal(via, ActedFor(s), verb, r)}
	} else if ok {
		if d := p.Allow(jkauthz.Subject{Principal: via}, verb, r); !d.Allowed {
			return Verdict{computed: fmt.Sprintf("%s acts for %s, and %s itself may not %s on %s: a delegated call holds the user's grants only where the service holds them too", via, ActedFor(s), via, verb, r)}
		}
	}
	if IsProvisioner(s.Principal) {
		return p.allowProvisioner(s, verb, r)
	}
	if box, ok := p.leasedBox(s.Principal); ok {
		return p.allowLeased(s, box, verb, r)
	}
	local := p.store.Allow(s, string(verb), r)
	if local.Allowed {
		return Verdict{Decision: local}
	}
	t := p.troupe.Load()
	if t == nil || t.policy == nil || LocalOnly(verb, r) {
		return Verdict{Decision: local}
	}
	if !t.policy.Allow(s, string(verb), r).Allowed {
		return Verdict{Decision: local}
	}
	ceiling := p.store.Allow(t.as, string(verb), r)
	if !ceiling.Allowed {
		return Verdict{Decision: local, undelegated: t.name}
	}
	return Verdict{Decision: ceiling}
}

func LocalOnly(verb rpc.Verb, r Resource) bool {
	if verb == rpc.VerbLease || verb == rpc.VerbSay {
		return true
	}
	switch r.Kind {
	case ResourcePool, ResourceLease:
		return true
	case ResourceSandbox:
		return r.ID == "local"
	case ResourceTroupe:
		return verb == rpc.VerbAdmin
	}
	return false
}

const (
	KindTroupe    jkauthz.Kind = "troupe"
	KindService   jkauthz.Kind = "service"
	KindAnonymous jkauthz.Kind = "anonymous"
)

const AnonymousID = "public"

func AnonymousPrincipal() jkauthz.Principal {
	return jkauthz.Principal{Kind: KindAnonymous, ID: AnonymousID}
}

func IsAnonymous(p jkauthz.Principal) bool { return p.Kind == KindAnonymous }

var errAnonymousKind = errors.New("authz: anonymous is the kind an upstream endpoint seats a caller with no Remote-User as; no issuer, key, uid or edge user may be one")

func refuseReservedKind(p jkauthz.Principal) error {
	switch p.Kind {
	case KindTroupe:
		return errTroupeKind
	case KindAnonymous:
		return errAnonymousKind
	}
	return nil
}

var anonymousVerbs = []string{string(rpc.VerbRead), string(rpc.VerbListen), string(rpc.VerbList)}

func checkAnonymousBinds(policy []byte) error {
	var doc struct {
		Roles map[string]struct {
			Permissions []string `toml:"permissions"`
			Grants      []string `toml:"grants"`
		} `toml:"roles"`
		Bind []struct {
			Role       string   `toml:"role"`
			Principals []string `toml:"principals"`
		} `toml:"bind"`
	}
	if _, err := toml.Decode(string(policy), &doc); err != nil {
		return err
	}
	for _, b := range doc.Bind {
		for _, name := range b.Principals {
			pr, err := jkauthz.ParsePrincipal(name)
			if err != nil || !IsAnonymous(pr) {
				continue
			}
			if pr.Node != "" || (pr.ID != AnonymousID && pr.ID != jkauthz.Any) {
				return fmt.Errorf("bind %s: the anonymous kind has one principal, %s", name, AnonymousPrincipal())
			}
			r := doc.Roles[b.Role]
			for _, text := range append(r.Permissions, r.Grants...) {
				if why := anonymousGrantRefusal(text); why != "" {
					return fmt.Errorf("role %s is bound to %s and permits %s: %s", b.Role, name, text, why)
				}
			}
		}
	}
	return nil
}

func anonymousGrantRefusal(text string) string {
	g, err := jkauthz.ParseGrant(text)
	if err != nil {
		return err.Error()
	}
	if !slices.Contains(anonymousVerbs, g.Verb) {
		return "an anonymous caller may hold only read, listen and list"
	}
	rest, ok := strings.CutPrefix(g.Object, selAria)
	if !ok || rest == "" || strings.ContainsAny(rest, "#"+jkauthz.Any) {
		return "an anonymous caller may hold grants only on aria:<id>, which names one node; a role's grant follows whatever aria the role targets"
	}
	return ""
}

func TroupePrincipal(name string) jkauthz.Principal {
	return jkauthz.Principal{Kind: KindTroupe, ID: name}
}

type PreparedTroupe struct{ layer *troupeLayer }

func (p *Policies) PrepareTroupe(name string, body []byte) (*PreparedTroupe, error) {
	if name == "" {
		return &PreparedTroupe{}, nil
	}
	layer := &troupeLayer{name: name, as: jkauthz.Subject{Principal: TroupePrincipal(name)}}
	if body != nil {
		pol, err := CompileTroupePolicy(body, name, p.schema)
		if err != nil {
			return nil, err
		}
		layer.policy = pol
	}
	return &PreparedTroupe{layer: layer}, nil
}

func (p *Policies) CommitTroupe(t *PreparedTroupe) {
	if t.layer != nil && t.layer.policy != nil {
		warnRetiredNames("troupe policy", t.layer.name, t.layer.policy.RetiredNames())
	}
	p.troupe.Store(t.layer)
	p.generation.Add(1)
}

func (p *Policies) SetTroupe(name string, body []byte) error {
	prepared, err := p.PrepareTroupe(name, body)
	if err != nil {
		p.troupe.Store(&troupeLayer{name: name, as: jkauthz.Subject{Principal: TroupePrincipal(name)}, err: err})
		p.generation.Add(1)
		return err
	}
	p.CommitTroupe(prepared)
	return nil
}

func (p *Policies) TroupeLoadError() error {
	if t := p.troupe.Load(); t != nil {
		return t.err
	}
	return nil
}

func (p *Policies) readsTroupe(s jkauthz.Subject, verb rpc.Verb) bool {
	if p.Allow(s, verb, Daemon).Allowed {
		return true
	}
	name := p.TroupeName()
	return name != "" && p.Allow(s, verb, Troupe(name)).Allowed
}

func (p *Policies) TroupeName() string {
	if t := p.troupe.Load(); t != nil {
		return t.name
	}
	return ""
}

func (r Resource) String() string {
	switch r.Kind {
	case ResourceAria:
		return "aria:" + r.ID
	case ResourceSandbox:
		return "sandbox:" + r.ID
	case ResourceTroupe:
		return "troupe:" + r.ID
	case ResourceOutfit:
		return "outfit:" + r.ID
	case ResourcePool:
		return "pool:" + r.ID
	case ResourceLease:
		return "lease:" + r.ID
	case resourceAnyFigaro:
		return "any figaro"
	}
	return "the daemon"
}
