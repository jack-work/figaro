package authz

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func (p *Policies) provenFigaro(r Request, figaro string) string {
	if _, delegated := DelegatedVia(r.Subject); delegated || figaro == "" {
		return ""
	}
	if r.Tool != "" {
		if r.Tool == figaro {
			return figaro
		}
		return ""
	}
	if r.Endpoint != EndpointBox {
		return ""
	}
	if pinned, _ := p.pinnedToBox(r.Subject, figaro); pinned {
		return figaro
	}
	return ""
}

func writesOwnBoard(r Request, self string) bool {
	if r.Method != rpc.MethodSet || self == "" || r.Aria != self {
		return false
	}
	var req rpc.SetRequest
	if json.Unmarshal(r.Params, &req) != nil || len(req.Outfits) > 0 || req.Patch.Object == nil {
		return false
	}
	entries := req.Patch.Entries()
	if len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		if !OwnBoardKey(e.Key) {
			return false
		}
	}
	return true
}

func OwnBoardKey(key string) bool {
	if emptySegment(key) || namesIdentity(key) != "" || form.WriterOf(key) != form.WriterSelf {
		return false
	}
	if root := rootSegment(key); root == "system" || root == form.RuntimeRoot {
		return false
	}
	return !holdsAnotherWritersKey(key)
}

func holdsAnotherWritersKey(key string) bool {
	for _, w := range []form.Writer{form.WriterOwner, form.WriterLineage, form.WriterRuntime} {
		for _, root := range form.RootsOf(w) {
			if strings.HasPrefix(root, key+".") {
				return true
			}
		}
	}
	return false
}

type ownBoardKey struct{}

func withOwnBoard(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownBoardKey{}, true)
}

func WritesOwnBoard(ctx context.Context) bool {
	b, _ := ctx.Value(ownBoardKey{}).(bool)
	return b
}
