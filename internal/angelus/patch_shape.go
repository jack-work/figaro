package angelus

import (
	"context"
	"encoding/json"
	"fmt"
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

var clientPatchesOf = map[string]func(json.RawMessage) ([]clientPatch, error){
	rpc.MethodSet: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.SetRequest
		err := json.Unmarshal(raw, &req)
		return []clientPatch{{"patch", &req.Patch, false}}, err
	},
	rpc.MethodQua: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.QuaRequest
		if err := json.Unmarshal(raw, &req); err != nil || req.Form == nil {
			return nil, err
		}
		return []clientPatch{{"form.patch", req.Form.Patch, false}}, nil
	},
	rpc.MethodCreate: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.CreateRequest
		err := json.Unmarshal(raw, &req)
		return []clientPatch{{"patch", req.Patch, false}}, err
	},
	rpc.MethodFork: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.ForkRequest
		err := json.Unmarshal(raw, &req)
		return []clientPatch{{"patch", req.Patch, false}}, err
	},
	rpc.MethodFormCreate: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.FormCreateRequest
		err := json.Unmarshal(raw, &req)
		return []clientPatch{{"patch", req.Patch, false}}, err
	},
	rpc.MethodFormBind: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.FormBindRequest
		err := json.Unmarshal(raw, &req)
		return []clientPatch{{"patch", req.Patch, false}}, err
	},
	rpc.MethodCast: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.CastRequest
		err := json.Unmarshal(raw, &req)
		return []clientPatch{{"role_patch", req.RolePatch, false}}, err
	},
	rpc.MethodReroute: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.RerouteRequest
		err := json.Unmarshal(raw, &req)
		return []clientPatch{{"pins", req.Pins, true}}, err
	},
	rpc.MethodImport: func(raw json.RawMessage) ([]clientPatch, error) {
		var req rpc.ImportRequest
		err := json.Unmarshal(raw, &req)
		return []clientPatch{{"outfit_patch", &req.OutfitPatch, false}, {"form", &req.Form, false}}, err
	},
}

func refusingWholeFormPatches(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
	patchesOf, ok := clientPatchesOf[method]
	if !ok {
		return next
	}
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		patches, err := patchesOf(params)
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
		return next(ctx, params)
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
