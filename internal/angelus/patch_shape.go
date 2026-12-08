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

var clientPatchFields = map[string][][]string{
	rpc.MethodSet:        {{"patch"}},
	rpc.MethodQua:        {{"form", "patch"}},
	rpc.MethodCreate:     {{"patch"}},
	rpc.MethodFork:       {{"patch"}},
	rpc.MethodFormCreate: {{"patch"}},
	rpc.MethodFormBind:   {{"patch"}},
	rpc.MethodCast:       {{"role_patch"}},
	rpc.MethodReroute:    {{"pins"}},
	rpc.MethodImport:     {{"outfit_patch"}, {"form"}},
}

func refusingWholeFormPatches(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
	fields, ok := clientPatchFields[method]
	if !ok {
		return next
	}
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		for _, path := range fields {
			raw, ok := jsonAt(params, path)
			if !ok {
				continue
			}
			var p form.Patch
			if json.Unmarshal(raw, &p) == nil && (p.Scalar != nil || p.List != nil) {
				return nil, fmt.Errorf("%s: %s replaces the whole form; send an object patch that names the keys it changes", method, strings.Join(path, "."))
			}
		}
		return next(ctx, params)
	}
}

func jsonAt(raw json.RawMessage, path []string) (json.RawMessage, bool) {
	for _, k := range path {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return nil, false
		}
		v, ok := fields[k]
		if !ok {
			return nil, false
		}
		raw = v
	}
	return raw, true
}
