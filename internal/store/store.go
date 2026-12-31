// Package store defines the per-aria multi-column log: canonical IR
// Stream plus per-provider translator Streams.
package store

import (
	"encoding/json"
	"errors"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/hierarchy"
)

var ErrNoTrunkCapability = errors.New("this figaro has no trunk capability")

// ErrWouldOrphan: the directory holds a prefix a surviving aria still reads its history through.
var ErrWouldOrphan = errors.New("delete would orphan a surviving aria")

// ErrHasBranches is checked before anything is written: the boundary repair a delete performs cannot be taken back.
var ErrHasBranches = hierarchy.ErrHasBranches

var ErrNoDetachCarry = errors.New("store: no detach carry is wired")

var ErrDeleteSetChanged = errors.New("the nodes a delete takes changed since it was decided")

// VersionedPatch carries a patch's durable version: its index in the (unkeyed) form channel.
type VersionedPatch struct {
	Version uint64
	Patch   message.Patch
}

type AriaMeta struct {
	MessageCount     int    `json:"message_count,omitempty"`
	TurnCount        int    `json:"turn_count,omitempty"`
	Kind             string `json:"kind,omitempty"`
	TokensIn         int    `json:"tokens_in,omitempty"`
	TokensOut        int    `json:"tokens_out,omitempty"`
	CacheReadTokens  int    `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int    `json:"cache_write_tokens,omitempty"`
	LastFigaroLT     uint64 `json:"last_figaro_lt,omitempty"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	Mantra           string `json:"mantra,omitempty"`
	Cwd              string `json:"cwd,omitempty"`
	OutfitName       string `json:"outfit_name,omitempty"`
	OutfitVersion    string `json:"outfit_version,omitempty"`
	ContextTokens    int    `json:"context_tokens,omitempty"`
	ContextExact     bool   `json:"context_exact,omitempty"`
	CreatedAtMS      int64  `json:"created_at_ms,omitempty"`
	// TTLMS mirrors the bound form's system.ttl so the sweep finds what is due without opening a node.
	TTLMS         int64  `json:"ttl_ms,omitempty"`
	KeepaliveMS   *int64 `json:"keepalive_ms,omitempty"`
	TTLMaxMS      int64  `json:"ttl_max_ms,omitempty"`
	RetiredAtMS   int64  `json:"retired_at_ms,omitempty"`
	RetiredReason string `json:"retired_reason,omitempty"`
	LastAccessMS  int64  `json:"last_access_ms,omitempty"`
	ReapedAtMS    int64  `json:"reaped_at_ms,omitempty"`
	ReapedRoot    string `json:"reaped_root,omitempty"`
	ReapedUntilMS int64  `json:"reaped_until_ms,omitempty"`
	ReapedBy      string `json:"reaped_by,omitempty"`
	ReapIfEmpty   bool   `json:"reap_if_empty,omitempty"`
	Unreaped      string `json:"unreaped,omitempty"`
	// MetaVersion below CurrentMetaVersion is upgraded by healIdentity on the next read.
	MetaVersion int `json:"meta_version,omitempty"`

	Refold bool `json:"refold,omitempty"`

	MintedBy       string `json:"minted_by,omitempty"`
	MintedAtRoot   bool   `json:"minted_at_root,omitempty"`
	TombstonedAtMS int64  `json:"tombstoned_at_ms,omitempty"`
	Husk           bool   `json:"husk,omitempty"`

	FanoutQuota *int `json:"fanout_quota,omitempty"`
	OwnerMade   bool `json:"owner_made,omitempty"`

	SuccessionOf string `json:"succession_of,omitempty"`
}

type Lifetime struct {
	TTLMS         int64
	KeepaliveMS   *int64
	TTLMaxMS      int64
	RetiredAtMS   int64
	RetiredReason string
	LastAccessMS  int64
	ReapedAtMS    int64
	ReapedRoot    string
	ReapedUntilMS int64
	ReapedBy      string
	ReapIfEmpty   bool
	FanoutQuota   *int
	OwnerMade     bool
	SuccessionOf  string
	Kind          string
}

func (m *AriaMeta) CountsAt(nowMS int64) bool {
	return m.TombstonedAtMS == 0 && m.RetiredAtMS == 0 && m.ReapedAtMS == 0 && !(m.TTLMS > 0 && m.CreatedAtMS+m.TTLMS <= nowMS)
}

func (m AriaMeta) AfterPatch(id string, patch form.Patch, nowMS int64) AriaMeta {
	if c, ok := lifetimeOf(id, patch); ok {
		c.applyTo(&m, nowMS)
	}
	return m
}

func (m *AriaMeta) Lifetime() Lifetime {
	return Lifetime{TTLMS: m.TTLMS, TTLMaxMS: m.TTLMaxMS, KeepaliveMS: m.KeepaliveMS, RetiredAtMS: m.RetiredAtMS, RetiredReason: m.RetiredReason,
		LastAccessMS: m.LastAccessMS, ReapedAtMS: m.ReapedAtMS, ReapedRoot: m.ReapedRoot,
		ReapedUntilMS: m.ReapedUntilMS, ReapedBy: m.ReapedBy, ReapIfEmpty: m.ReapIfEmpty,
		FanoutQuota: m.FanoutQuota, OwnerMade: m.OwnerMade, SuccessionOf: m.SuccessionOf, Kind: m.Kind}
}

func (m *AriaMeta) SetLifetime(l Lifetime) {
	m.TTLMaxMS = l.TTLMaxMS
	m.TTLMS, m.KeepaliveMS, m.RetiredAtMS, m.LastAccessMS = l.TTLMS, l.KeepaliveMS, l.RetiredAtMS, l.LastAccessMS
	m.ReapedAtMS, m.ReapedRoot, m.ReapedUntilMS, m.ReapedBy = l.ReapedAtMS, l.ReapedRoot, l.ReapedUntilMS, l.ReapedBy
	m.ReapIfEmpty, m.RetiredReason = l.ReapIfEmpty, l.RetiredReason
	m.FanoutQuota, m.OwnerMade, m.SuccessionOf, m.Kind = l.FanoutQuota, l.OwnerMade, l.SuccessionOf, l.Kind
}

// CurrentMetaVersion is the sidecar shape this build writes.
//
//	0 -> 1  form-derived identity fields (mantra, cwd, outfit).
const CurrentMetaVersion = 1

// UnmarshalJSON accepts the pre-rename loadout_* keys existing sidecars carry;
// only outfit_* is written back.
func (m *AriaMeta) UnmarshalJSON(b []byte) error {
	type alias AriaMeta
	var wire struct {
		alias
		LegacyOutfitName    string `json:"loadout_name,omitempty"`
		LegacyOutfitVersion string `json:"loadout_version,omitempty"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	*m = AriaMeta(wire.alias)
	if m.OutfitName == "" {
		m.OutfitName = wire.LegacyOutfitName
	}
	if m.OutfitVersion == "" {
		m.OutfitVersion = wire.LegacyOutfitVersion
	}
	return nil
}

// OwnerInfo names the node owning a main-LT along a trunk's lineage: a parent
// trunk, an outfit (its stump name), or the genesis root.
type OwnerInfo struct {
	Trunk  string
	Outfit string
	IsRoot bool
}

// Backend owns each aria's shared log instance until Remove / Close: callers
// never close what Open returns.
type Backend interface {
	// OpenFigIR returns the canonical IR log. Every call returns the same
	// shared instance, so a live agent and a concurrent reader see the same
	// entries with lock-free reads.
	OpenFigIR(ariaID string) (arialog.Log[message.Message], error)

	// OpenTranslator returns one provider's derived translation of the IR;
	// each entry names the IR entry it translates.
	OpenTranslator(ariaID, providerName string) (arialog.Log[[]json.RawMessage], error)

	// CloseOpenToolCalls closes every outstanding tool invoke with an error
	// result and reports how many. The IR write path does this on its next
	// append anyway; the interrupt path calls it so history is well-formed the
	// moment the turn ends.
	CloseOpenToolCalls(ariaID string) (int, error)

	// FormState folds the reducible form channel; the channel is the durable
	// truth, there is no separate form file.
	FormState(ariaID string) (form.Snapshot, error)
	FormAt(ariaID string) (FormAt, error)

	// FormVersion is the durable index of the last patch appended: the version a conditional Set quotes.
	FormVersion(ariaID string) (uint64, error)

	// LastTS is the newest record timestamp in the node (unix millis), from
	// figwal's lock-free counter; it never wakes an agent. Zero for
	// pre-timestamp history.
	LastTS(id string) int64

	// LoadDefaultForm returns (nil, nil) before first mint.
	LoadDefaultForm() (*DefaultFormRecord, error)
	SaveDefaultForm(rec *DefaultFormRecord) error

	// WatchForm's sink is called on the form's writer, so it must hand off and
	// return. It is registered on one Form instance and dies with it on
	// eviction; a long-lived reader of another aria's form wants
	// Form.SubscribeFrom, whose subscription is a lease the sweep honours.
	WatchForm(ariaID string, fn func(Commit)) error

	// SetObservedForms declares the forms whose positions every IR append
	// stamps. The bound form's system.studies is the durable truth; this is its
	// in-memory mirror, re-declared on boot and on study/drop.
	SetObservedForms(ariaID string, formIDs []string)

	// ForkWith forks a node and lands a patch on the child in one critical
	// section. parent == "" spawns under the null root.
	ForkWith(parent string, atMainLT uint64, patch message.Patch, opts ...BirthOption) (child string, version uint64, err error)

	// CreateForm mints an unbound form from the null root ("") or another
	// form; a conversation parent is refused.
	CreateForm(parent string, patch message.Patch, opts ...BirthOption) (id string, version uint64, err error)

	ApplyFormWrite(ariaID string, w FormWrite) (FormVerdict, error)
	FormLastSeq(ariaID, principal, client string) (uint64, error)

	// ApplyFormPrivileged may touch system-managed keys. There is no wire
	// field for this and must never be one: privilege is a property of the
	// call site.
	ApplyFormPrivileged(ariaID string, patch message.Patch) (uint64, error)

	// ApplyForm appends a patch keyed to the next IR LT.
	ApplyForm(ariaID string, patch message.Patch) (version uint64, err error)

	// FormPatchesBetween returns the patches in (after, upTo] by durable version.
	FormPatchesBetween(ariaID string, after, upTo uint64) ([]VersionedPatch, error)

	FormSince(ariaID string, since uint64) (FormSince, error)

	// CreateOutfit materializes or reuses the node for (name, content version of patch).
	CreateOutfit(name string, patch message.Patch) (string, error)

	CreateConversation(outfitID string, opts ...BirthOption) (string, error)

	// Fork branches at the head: the node freezes and keeps its id as an
	// index node; both children get fresh ids.
	Fork(ariaID string) (cont, alt string, err error)

	// ForkAt freezes the prefix below atMainLT; the original suffix becomes
	// the continuation and a fresh alternative starts empty. Both children
	// get fresh ids.
	ForkAt(ariaID string, atMainLT uint64) (cont, alt string, err error)

	Normalize(dryRun bool) (NormalizeReport, error)

	OwnerResolution(ariaID string, atMainLT uint64) (OwnerInfo, error)

	Node(id string) (NodeView, bool)
	NodeLink(id string) (NodeLink, bool)
	Nodes() []NodeView
	NodeID() string
	MatchID(prefix string, limit int) []string

	// Forms returns every unbound form trunk.
	Forms() []NodeView

	// CollectStump removes a childless outfit stump; stumps are content
	// addressed, so the next aria wanting that outfit re-mints it identically.
	CollectStump(stumpID string) error
	Conversations() []NodeView
	ConversationIDs() []string

	// Meta returns nil if unset.
	Meta(ariaID string) (*AriaMeta, error)

	SetMeta(ariaID string, meta *AriaMeta) error

	SeedMeta(ariaID string, seed func(own AriaMeta) AriaMeta) error

	// UpdateMeta mutates under the sidecar's own lock: the record has more
	// than one writer, and a whole-record write from either drops the other's.
	UpdateMeta(ariaID string, mutate func(*AriaMeta)) error

	HierarchyEngine() hierarchy.Engine

	Feed(TopologyFeed)
	EveryNode() []NodeView

	Close() error
}
