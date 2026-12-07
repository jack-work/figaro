package authz

import (
	"context"
	"encoding/json"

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
	if (r.Door == DoorBox || r.Door == DoorHost) && p.pinnedToBox(r.Subject, figaro) {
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
	root := rootSegment(key)
	return !emptySegment(key) && root != "system" && root != form.RuntimeRoot
}

type ownBoardKey struct{}

func withOwnBoard(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownBoardKey{}, true)
}

func WritesOwnBoard(ctx context.Context) bool {
	b, _ := ctx.Value(ownBoardKey{}).(bool)
	return b
}
