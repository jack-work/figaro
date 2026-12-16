package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
)

const Protocol1 = 1

const Protocol1RemovedBy = "2027-01-15"

const (
	protocol1LapseMethod  = "door.lapsed"
	protocol1AddressField = "door"
	addressField          = "endpoint"
)

const HellolessProtocol = Protocol1

func Protocol1Protocols() []int { return []int{Protocol1, ProtocolVersion} }

func Protocol1MismatchNote(daemonProtocol int, daemonProtocols []int) string {
	if daemonProtocol == Protocol1 && len(daemonProtocols) == 0 {
		return fmt.Sprintf("the daemon is figaro 0.103 or older: it speaks only protocol %d and this CLI speaks %d", Protocol1, ProtocolVersion)
	}
	return ""
}

func Protocol1RecordHello(ctx context.Context, method string, params json.RawMessage) {
	if method != MethodHello {
		return
	}
	var req HelloRequest
	if json.Unmarshal(params, &req) == nil && Protocol1Accepts(req.Version) {
		Protocol1Record(ctx, req.Version)
	}
}

func Protocol1Accepts(version int) bool {
	return version == ProtocolVersion || version == Protocol1
}

type connProtocolKey struct{}

type connProtocol struct {
	version atomic.Int32
	said    atomic.Bool
}

func WithConnProtocol(ctx context.Context, version int) context.Context {
	return withConnProtocol(ctx, version, false)
}

func WithPeerProtocol(ctx context.Context, version int) context.Context {
	return withConnProtocol(ctx, version, true)
}

func withConnProtocol(ctx context.Context, version int, said bool) context.Context {
	if _, ok := ctx.Value(connProtocolKey{}).(*connProtocol); ok {
		return ctx
	}
	c := &connProtocol{}
	c.version.Store(int32(version))
	c.said.Store(said)
	return context.WithValue(ctx, connProtocolKey{}, c)
}

func Protocol1Record(ctx context.Context, version int) {
	if c, ok := ctx.Value(connProtocolKey{}).(*connProtocol); ok && c.said.CompareAndSwap(false, true) {
		c.version.Store(int32(version))
	}
}

func ConnProtocol(ctx context.Context) int {
	if c, ok := ctx.Value(connProtocolKey{}).(*connProtocol); ok {
		return int(c.version.Load())
	}
	return ProtocolVersion
}

func PeerProtocol(advertised int) int {
	if advertised == 0 {
		return Protocol1
	}
	return advertised
}

func protocol1Passage(advertised int) bool {
	return PeerProtocol(advertised) == Protocol1
}

func Protocol1LapseMethod(version int) string {
	if version == Protocol1 {
		return protocol1LapseMethod
	}
	return MethodEndpointLapsed
}

func Protocol1LapseIn(method string) string {
	if method == protocol1LapseMethod {
		return MethodEndpointLapsed
	}
	return method
}

func Protocol1Relay(method string, version int) string {
	if Protocol1LapseIn(method) == MethodEndpointLapsed {
		return Protocol1LapseMethod(version)
	}
	return method
}

func Protocol1AddressIn(raw json.RawMessage) json.RawMessage {
	return renameKey(raw, protocol1AddressField, addressField)
}

func Protocol1AddressOut(version int, raw json.RawMessage) json.RawMessage {
	if version != Protocol1 {
		return raw
	}
	return renameKey(raw, addressField, protocol1AddressField)
}

func Protocol1EntriesOut(version int, entries []json.RawMessage) []json.RawMessage {
	if version != Protocol1 {
		return entries
	}
	out := make([]json.RawMessage, len(entries))
	for i, e := range entries {
		out[i] = Protocol1AddressOut(version, e)
	}
	return out
}

func renameKey(raw json.RawMessage, from, to string) json.RawMessage {
	if !bytes.Contains(raw, []byte(`"`+from+`"`)) {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	v, ok := fields[from]
	if !ok {
		return raw
	}
	delete(fields, from)
	if _, has := fields[to]; !has {
		fields[to] = v
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}
