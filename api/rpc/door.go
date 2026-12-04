package rpc

// The node door: the handshake every connection makes first.

// ProtocolVersion mismatch in a Hello is refused.
const ProtocolVersion = 1

var WireShapeDigests = map[int]string{
	1: "sha256:38b9c31f1a1d0f5f1842ef8f994745f05d785195b4a60d83f9d07c0b1abfc263",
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
