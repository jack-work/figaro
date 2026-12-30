package rpc

import (
	"slices"
	"strconv"
)

type FigaroInfoResponse struct {
	ID               string   `json:"id"`
	Short            string   `json:"short,omitempty"`
	Handle           string   `json:"handle,omitempty"`
	Node             string   `json:"node,omitempty"`
	State            string   `json:"state"`
	Provider         string   `json:"provider"`
	Model            string   `json:"model"`
	MessageCount     int      `json:"message_count"`
	TurnCount        int      `json:"turn_count,omitempty"`
	TokensIn         int      `json:"tokens_in"`
	TokensOut        int      `json:"tokens_out"`
	CacheReadTokens  int      `json:"cache_read_tokens"`
	CacheWriteTokens int      `json:"cache_write_tokens"`
	ContextTokens    int      `json:"context_tokens"`          // estimated next-turn input size
	ContextLimit     int      `json:"context_limit,omitempty"` // when known
	ContextExact     bool     `json:"context_exact"`           // from a Usage watermark
	CreatedAt        int64    `json:"created_at"`              // unix millis
	LastActive       int64    `json:"last_active"`             // unix millis
	AgentSince       int64    `json:"agent_since,omitempty"`   // unix millis; live rows only
	WokeBy           string   `json:"woke_by,omitempty"`       // the RPC method that restored a dormant aria
	Mantra           string   `json:"mantra"`                  // form "mantra"
	Cwd              string   `json:"cwd"`                     // form "system.cwd"
	OutfitName       string   `json:"outfit_name,omitempty"`   // form system.outfit_name
	OutfitVer        string   `json:"outfit_ver,omitempty"`    // "live" if the stamped hash matches the current outfit, else its short hash
	BoundPIDs        []int    `json:"bound_pids"`
	Unreaped         []string `json:"unreaped,omitempty"`

	// TTLMS is bound form key system.ttl; ExpiresAt is CreatedAt + TTLMS. Zero
	// when no lifetime is stated.
	TTLMS         int64  `json:"ttl_ms,omitempty"`
	ExpiresAt     int64  `json:"expires_at,omitempty"`
	ReapsAt       int64  `json:"reaps_at,omitempty"`
	KeepaliveMS   int64  `json:"keepalive_ms,omitempty"`
	RetiredAt     int64  `json:"retired_at,omitempty"`
	RetiredReason string `json:"retired_reason,omitempty"`
	ReapedAt      int64  `json:"reaped_at,omitempty"`
	HeldBy        string `json:"held_by,omitempty"`
	HeldWhy       string `json:"held_why,omitempty"`
	HeldSince     int64  `json:"held_since,omitempty"`

	// Fork-tree position. Vector is the child-index path; Trunk flows down
	// the continuation line; Parent is the aria branched from.
	Vector     []int  `json:"vector,omitempty"`
	Trunk      string `json:"trunk,omitempty"`
	Parent     string `json:"parent,omitempty"`
	BranchedLT uint64 `json:"branched_lt,omitempty"`
	// Present is where the row is drawn: Parent unless a promote moved it.
	// Vector follows Present.
	Present string `json:"present,omitempty"`
	Kind    string `json:"kind,omitempty"` // "conversation" | "log" | "form" | "outfit" | "null"; "log" in every listing, the rest in global listings only

	// Unbound-form rows only; TargetAria is set when the form is a role.
	Name       string `json:"name,omitempty"`
	TargetAria string `json:"target_aria,omitempty"`
	Sandbox    string `json:"sandbox,omitempty"`

	Roles []string `json:"roles,omitempty"`

	FanUsed  int  `json:"fan_used,omitempty"`
	FanQuota *int `json:"fan_quota,omitempty"`
}

// AttachRequest restores a dormant aria without binding a pid.
type AttachRequest struct {
	FigaroID string `json:"figaro_id"`
}

type AttachResponse struct {
	FigaroID string      `json:"figaro_id"`
	May      []Verb      `json:"may,omitempty"`
	Role     *RoleHolder `json:"role,omitempty"`
}

type RoleHolder struct {
	Holder  string `json:"holder,omitempty"`
	Sandbox string `json:"sandbox,omitempty"`
	Refused string `json:"refused,omitempty"`
}

func (r AttachResponse) MayNot(v Verb) bool {
	return r.May != nil && !slices.Contains(r.May, v)
}

// IDsOnly skips the per-aria form and tree fills. Global also lists the
// ceremonial anchors (null root, versioned outfits) with Kind/Parent set.
type ListRequest struct {
	IDsOnly bool   `json:"ids_only,omitempty"`
	Global  bool   `json:"global,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Before  string `json:"before,omitempty"`

	ExceptNodes []string `json:"except_nodes,omitempty"`
	Own         bool     `json:"own,omitempty"`
	Node        string   `json:"node,omitempty"`
}

type ListResponse struct {
	Figaros     []FigaroInfoResponse `json:"figaros"`
	NextBefore  string               `json:"next_before,omitempty"`
	Unreachable []NodeUnreachable    `json:"unreachable,omitempty"`

	PeersUnasked int      `json:"peers_unasked,omitempty"`
	Peers        []string `json:"peers,omitempty"`

	Refused    int    `json:"refused,omitempty"`
	RefusedWhy string `json:"refused_why,omitempty"`
}

type BindRequest struct {
	PID      int    `json:"pid"`
	FigaroID string `json:"figaro_id"`
	AtMainLT uint64 `json:"at_main_lt,omitempty"` // pending fork-point; 0 = leaf
}

type BindResponse struct {
	OK bool `json:"ok"`
}

type ResolveRequest struct {
	PID int `json:"pid"`
}

type ResolveResponse struct {
	FigaroID string   `json:"figaro_id,omitempty"`
	Found    bool     `json:"found"`
	AtMainLT uint64   `json:"at_main_lt,omitempty"` // pending fork-point bound to this pid
	History  []string `json:"history,omitempty"`
	Pos      int      `json:"pos,omitempty"`
}

type HopRequest struct {
	PID   int `json:"pid"`
	Steps int `json:"steps"`
}

type HopDropped struct {
	ID  string `json:"id"`
	Why string `json:"why"`
}

type HopResponse struct {
	FigaroID string       `json:"figaro_id,omitempty"`
	Moved    bool         `json:"moved"`
	Pos      int          `json:"pos"`
	Total    int          `json:"total"`
	Dropped  []HopDropped `json:"dropped,omitempty"`
}

const NavFormPrefix = "@navstack-"

func NavFormID(pid int) string { return NavFormPrefix + strconv.Itoa(pid) }

type UnbindRequest struct {
	PID int `json:"pid"`
}

type UnbindResponse struct {
	OK bool `json:"ok"`
}

const ReapedFormID = "@reaped"

const SuccessionsFormID = "@successions"

const AriasFormID = "@arias"

const GlobalAriasFormID = "@arias-global"

const TroupeFormID = "@troupe"

const TopologyFormID = "@topology"

const RecentFormID = "@recent"

func (r FigaroInfoResponse) ListingRow() FigaroInfoResponse {
	return FigaroInfoResponse{
		ID:         r.ID,
		Short:      r.Short,
		Handle:     r.Handle,
		Node:       r.Node,
		State:      r.State,
		CreatedAt:  r.CreatedAt,
		LastActive: r.LastActive,
		Mantra:     r.Mantra,
		RetiredAt:  r.RetiredAt,
		ReapedAt:   r.ReapedAt,
		Vector:     r.Vector,
		Trunk:      r.Trunk,
		Parent:     r.Parent,
		Present:    r.Present,
		Kind:       r.Kind,
		Name:       r.Name,
		TargetAria: r.TargetAria,
		Roles:      r.Roles,
	}
}
