package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkrpc"
)

var methodsTakingAPatch = map[string]bool{
	rpc.MethodSet:        true,
	rpc.MethodCreate:     true,
	rpc.MethodFork:       true,
	rpc.MethodFormCreate: true,
}

func refusingShapelessPatches(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
	if !methodsTakingAPatch[method] {
		return next
	}
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var p struct {
			Patch json.RawMessage `json:"patch"`
		}
		if json.Unmarshal(params, &p) == nil {
			if err := form.CheckPatchJSON(p.Patch); err != nil {
				return nil, fmt.Errorf("%s: %w", method, err)
			}
		}
		return next(ctx, params)
	}
}

type clientPatch struct {
	field string
	patch *form.Patch
	paths bool
}

type clientRequest func(json.RawMessage) (json.RawMessage, []clientPatch, error)

func canonicalRequest[T any](patches func(*T) []clientPatch) clientRequest {
	return func(raw json.RawMessage) (json.RawMessage, []clientPatch, error) {
		if err := refuseFoldedTwins(raw, reflect.TypeFor[T](), ""); err != nil {
			return nil, nil, err
		}
		var req T
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, nil, err
		}
		canonical, err := reencoded(raw, &req)
		return canonical, patches(&req), err
	}
}

var clientPatchesOf = map[string]clientRequest{
	rpc.MethodSet: canonicalRequest(func(r *rpc.SetRequest) []clientPatch {
		return []clientPatch{{"patch", &r.Patch, false}}
	}),
	rpc.MethodQua: canonicalRequest(func(r *rpc.QuaRequest) []clientPatch {
		if r.Form == nil {
			return nil
		}
		return []clientPatch{{"form.patch", r.Form.Patch, false}}
	}),
	rpc.MethodCreate: canonicalRequest(func(r *rpc.CreateRequest) []clientPatch {
		return []clientPatch{{"patch", r.Patch, false}}
	}),
	rpc.MethodFork: canonicalRequest(func(r *rpc.ForkRequest) []clientPatch {
		return []clientPatch{{"patch", r.Patch, false}}
	}),
	rpc.MethodFormCreate: canonicalRequest(func(r *rpc.FormCreateRequest) []clientPatch {
		return []clientPatch{{"patch", r.Patch, false}}
	}),
	rpc.MethodFormBind: canonicalRequest(func(r *rpc.FormBindRequest) []clientPatch {
		return []clientPatch{{"patch", r.Patch, false}}
	}),
	rpc.MethodCast: canonicalRequest(func(r *rpc.CastRequest) []clientPatch {
		return []clientPatch{{"role_patch", r.RolePatch, false}}
	}),
	rpc.MethodReroute: canonicalRequest(func(r *rpc.RerouteRequest) []clientPatch {
		return []clientPatch{{"pins", r.Pins, true}}
	}),
	rpc.MethodImport: canonicalRequest(func(r *rpc.ImportRequest) []clientPatch {
		return []clientPatch{{"outfit_patch", &r.OutfitPatch, false}, {"form", &r.Form, false}}
	}),
}

func refusingWholeFormPatches(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
	patchesOf, ok := clientPatchesOf[method]
	if !ok {
		return next
	}
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		canonical, patches, err := patchesOf(params)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		for _, c := range patches {
			if c.patch == nil {
				continue
			}
			switch {
			case c.patch.Scalar != nil:
				return nil, fmt.Errorf("%s: %s is one value at its root, which would replace the whole form; send an object patch that names the keys it changes", method, c.field)
			case c.patch.List != nil:
				return nil, fmt.Errorf("%s: %s is a list patch at its root, and a form is not a list; send an object patch that names the keys it changes", method, c.field)
			}
			if name, dotted := dottedMember(*c.patch); dotted && !c.paths {
				return nil, fmt.Errorf("%s: %s names the top-level member %q, and a dot there reads as a path once the form is reloaded; nest it instead", method, c.field, name)
			}
		}
		return next(ctx, canonical)
	}
}

func dottedMember(p form.Patch) (string, bool) {
	if p.Object == nil {
		return "", false
	}
	for k := range p.Object.Set {
		if strings.Contains(k, ".") {
			return k, true
		}
	}
	for k := range p.Object.Update {
		if strings.Contains(k, ".") {
			return k, true
		}
	}
	return "", false
}
