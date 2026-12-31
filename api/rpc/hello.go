package rpc

// ProtocolVersion mismatch in a Hello is refused.
const ProtocolVersion = 2

type Capability string

const (
	CapQuaImages    Capability = "qua.images"
	CapFormSeq      Capability = "form.seq"
	CapFormAccess   Capability = "form.access"
	CapFormView     Capability = "form.view"
	CapNormalize    Capability = "normalize.report"
	CapUnfollow     Capability = "unfollow"
	CapChannels     Capability = "follow.channels"
	CapStudyKeys    Capability = "study.keys"
	CapDecideOutfit Capability = "decide.outfit"
	CapReadUntil    Capability = "read.until"
	CapListNode     Capability = "list.node"
	CapLogExact     Capability = "log.exact"
	CapQuaID        Capability = "qua.id"
)

type PrincipalKind string

const (
	PrincipalAria    PrincipalKind = "aria"
	PrincipalUser    PrincipalKind = "user"
	PrincipalNode    PrincipalKind = "node"
	PrincipalSandbox PrincipalKind = "sandbox"
)

// Principal is set by the server from how the connection authenticated,
// never from params: CallerKey is attribution only.
type Principal struct {
	Kind PrincipalKind `json:"kind"`
	ID   string        `json:"id"`
	// Node is the node the principal belongs to; empty means this one.
	Node string `json:"node,omitempty"`
}

type HelloRequest struct {
	Version      int          `json:"version"`
	Capabilities []Capability `json:"capabilities,omitempty"`
	// Node is the caller's node id; empty for a CLI or an aria.
	Node string `json:"node,omitempty"`
}

type HelloResponse struct {
	Version         int          `json:"version"`
	Capabilities    []Capability `json:"capabilities,omitempty"`
	Node            string       `json:"node"`
	Principal       Principal    `json:"principal"`
	StoreGeneration int          `json:"store_generation,omitempty"`
}
