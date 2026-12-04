package rpc

// The node door: the handshake every connection makes first.

// ProtocolVersion mismatch in a Hello is refused.
const ProtocolVersion = 2

var WireShapeDigests = map[int]string{
	1: "sha256:bc530832e540d474a0f7a054a7ce4bbd2d5a295f8316ac0cfdff49c4c8686bf6",
	2: "sha256:bc530832e540d474a0f7a054a7ce4bbd2d5a295f8316ac0cfdff49c4c8686bf6",
}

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
	CapLogExact     Capability = "log.exact"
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
	Version      int          `json:"version"`
	Capabilities []Capability `json:"capabilities,omitempty"`
	Node         string       `json:"node"`
	Principal    Principal    `json:"principal"`
}
