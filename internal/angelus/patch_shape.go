package angelus

import (
	"bytes"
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
		if err := refuseFoldedTwins(raw, reflect.TypeFor[T]()); err != nil {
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

func (h *handlers) refusingWholeFormPatches(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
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
			if c.paths {
				continue
			}
			if name, dotted := dottedMember(*c.patch); dotted {
				return nil, fmt.Errorf("%s: %s names the top-level member %q, and a dot there reads as a path once the form is reloaded; nest it instead", method, c.field, name)
			}
			if h.callerOwnsOutright(ctx) {
				continue
			}
			path, err := dottedUnderHarness(*c.patch, nil)
			if err != nil {
				return nil, fmt.Errorf("%s: %s: a value under system or runtime could not be read: %w", method, c.field, err)
			}
			if path != "" {
				return nil, fmt.Errorf("%s: %s names the member %q, and a dot in a member name under system or runtime reads as a path once the form is exported; nest it instead", method, c.field, path)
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

func (h *handlers) callerOwnsOutright(ctx context.Context) bool {
	c := h.callerKeysOf(ctx)
	if !c.owns || c.boxed {
		return false
	}
	_, delegated := delegatedVia(ctx)
	return !delegated
}

func harnessHeld(path []string) bool {
	return mayHoldHarness(path) && len(path) > 0
}

func mayHoldHarness(path []string) bool {
	switch {
	case len(path) == 0:
		return true
	case path[0] != "system" && path[0] != "runtime":
		return false
	}
	return len(path) < 2 || path[0] != "system" || path[1] != "child_policy"
}

func dottedUnderHarness(p form.Patch, at []string) (string, error) {
	return dottedUnder(p, append(make([]string, 0, 8), at...))
}

func dottedUnder(p form.Patch, path []string) (string, error) {
	if !mayHoldHarness(path) {
		return "", nil
	}
	switch {
	case p.Scalar != nil:
		return dottedInValue(p.Scalar.After.Raw(), path)
	case p.Object != nil:
		for k, v := range p.Object.Set {
			if name, err := dottedAt(path, k, func(at []string) (string, error) { return dottedInValue(v.Raw(), at) }); name != "" || err != nil {
				return name, err
			}
		}
		for k, c := range p.Object.Update {
			if name, err := dottedAt(path, k, func(at []string) (string, error) { return dottedUnder(c, at) }); name != "" || err != nil {
				return name, err
			}
		}
	}
	return "", nil
}

func dottedAt(path []string, k string, below func([]string) (string, error)) (string, error) {
	at := append(path, k)
	if !mayHoldHarness(at) {
		return "", nil
	}
	if strings.Contains(k, ".") {
		return strings.Join(at, "/"), nil
	}
	return below(at)
}

func dottedInValue(raw json.RawMessage, path []string) (string, error) {
	if !mayHoldHarness(path) {
		return "", nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	name, _, err := dottedInStream(dec, path)
	return name, err
}

func dottedInStream(dec *json.Decoder, path []string) (string, bool, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", false, err
	}
	if tok != json.Delim('{') {
		return "", false, skipRest(dec, tok)
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return "", false, err
		}
		k, _ := tok.(string)
		at := append(path, k)
		if !mayHoldHarness(at) {
			if err := skipValue(dec); err != nil {
				return "", false, err
			}
			continue
		}
		if strings.Contains(k, ".") {
			return strings.Join(at, "/"), true, nil
		}
		if name, dotted, err := dottedInStream(dec, at); dotted || err != nil {
			return name, dotted, err
		}
	}
	_, err = dec.Token()
	return "", false, err
}
