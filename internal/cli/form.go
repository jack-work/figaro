package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/cmdkit"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/outfit"
	"github.com/jack-work/figaro/sdk"
)

func runSetArgs(loaded *config.Loaded, ariaID, keyArg, raw string) {
	runSetArgsAt(loaded, ariaID, keyArg, raw, 0)
}

func parseIfVersion(raw string) (uint64, error) {
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("--if-version takes a form version, a positive integer: %q", raw)
	}
	return n, nil
}

func runSetArgsAt(loaded *config.Loaded, ariaID, keyArg, raw string, want uint64) {

	value := json.RawMessage(raw)
	if !json.Valid(value) {
		s, _ := json.Marshal(raw)
		value = s
	}

	top, path, err := parseFormPath(keyArg)
	if err != nil {
		die("set: %s", err)
	}

	var topValue json.RawMessage
	ifVersion := want
	base := form.Snapshot{}
	if len(path) == 0 {
		topValue = value
		if isObject(value) {
			current, version := mustFetchFormKey(loaded, ariaID, top)
			refuseMovedOn("set", version, want)
			if len(current) > 0 && !isObject(current) {
				base, ifVersion = base.SetPath(top, current), version
			}
		}
	} else {
		current, version := mustFetchFormKey(loaded, ariaID, top)
		refuseMovedOn("set", version, want)
		merged, err := deepSetJSON(current, path, value)
		if err != nil {
			die("set: %s", err)
		}
		topValue, ifVersion = merged, version
	}

	patch := form.Build(base, map[string]json.RawMessage{top: topValue}, nil)
	resp := mustCallSet(loaded, ariaID, patch, ifVersion)
	fmt.Fprintf(stderrw, "%s %s = %s (figaro %s)%s\n",
		resp.verb("set"), keyArg, value, ariaName(resp.figaroID), resp.at())
}

func refuseMovedOn(verb string, version, want uint64) {
	if want != 0 && version != want {
		die("%s: the form moved on: at version %d, not %d", verb, version, want)
	}
}

func runToggle(loaded *config.Loaded, ariaID, key string) error {
	if strings.ContainsAny(key, "[]") {
		return fmt.Errorf("toggle: %s: name the key with dots, not brackets", key)
	}
	current, version := mustFetchFormKey(loaded, ariaID, key)
	if len(current) == 0 {
		var err error
		if current, err = defaultOutfitKey(loaded, key); err != nil {
			return fmt.Errorf("toggle: %s is not on the aria, and the default outfit could not be read: %w", key, err)
		}
	}
	on, err := toggleState(current)
	if err != nil {
		return fmt.Errorf("toggle: %s %w", key, err)
	}
	value := json.RawMessage(strconv.FormatBool(!on))
	patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{key: value}, nil)
	resp := mustCallSet(loaded, ariaID, patch, version)
	fmt.Fprintf(stderrw, "%s %s = %s (figaro %s)%s\n",
		resp.verb("toggle"), key, value, ariaName(resp.figaroID), resp.at())
	return nil
}

func defaultOutfitKey(loaded *config.Loaded, key string) (json.RawMessage, error) {
	acli := mustConnectAngelus(loaded)
	defer acli.Close()
	ctx, cancel := commandContext()
	defer cancel()
	snap, err := acli.OutfitForm(ctx, "")
	if err != nil {
		return nil, err
	}
	raw, _ := snap.Get(key)
	return raw, nil
}

func toggleState(raw json.RawMessage) (bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return false, nil
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("is %s, not true or false", raw)
}

func runFormSet(loaded *config.Loaded, ariaID string, args []string) error {
	switch len(args) {
	case 0:
		return fmt.Errorf("usage: form set <key> <value> | form set k=v,k2=v2")
	case 2:
		if !strings.ContainsAny(args[0], "={") {
			runSetArgs(loaded, ariaID, args[0], args[1])
			return nil
		}
	}
	patch, err := outfit.ParseSet(strings.Join(args, ","))
	if err != nil {
		return err
	}
	if patch.IsIdentity() {
		return fmt.Errorf("form set: %q sets nothing", strings.Join(args, " "))
	}
	resp := mustCallSet(loaded, ariaID, patch, 0)
	fmt.Fprintf(stderrw, "%s %s (figaro %s)%s\n",
		resp.verb("set"), strings.Join(setKeys(*resp.resp), ", "), ariaName(resp.figaroID), resp.at())
	return nil
}

func runFormDelete(loaded *config.Loaded, ariaID string, args []string, want uint64) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: form delete <path>[,<path>…]")
	}
	var paths []string
	for _, a := range args {
		more, err := outfit.ParsePaths(a)
		if err != nil {
			return err
		}
		paths = append(paths, more...)
	}
	if len(paths) == 0 {
		return fmt.Errorf("form delete: no key paths given")
	}
	runUnsetArgs(loaded, ariaID, paths, want)
	return nil
}

func runFormHelp(ctx *cmdkit.RunContext, args []string) error {
	if len(args) == 0 {
		ctx.Help("state")
		return nil
	}
	if ctx.Help(args[0]) {
		return nil
	}
	return fmt.Errorf("no help topic %q (try `figaro help` for the list)", args[0])
}

func runUnsetArgs(loaded *config.Loaded, ariaID string, args []string, want uint64) {
	keys := map[string]json.RawMessage{}
	var drops []string
	ifVersion := want
	for _, keyArg := range args {
		top, path, err := parseFormPath(keyArg)
		if err != nil {
			die("unset: %s", err)
		}
		if len(path) == 0 {
			drops = append(drops, top)
			continue
		}
		current, version := mustFetchFormKey(loaded, ariaID, top)
		refuseMovedOn("unset", version, want)
		if len(current) == 0 {
			continue
		}
		ifVersion = version
		pruned, dropTop, err := deepDeleteJSON(current, path)
		if err != nil {
			die("unset: %s", err)
		}
		if dropTop {
			drops = append(drops, top)
			continue
		}
		keys[top] = pruned
	}
	if len(keys) == 0 && len(drops) == 0 {
		fmt.Fprintln(stderrw, "unset: nothing to do")
		return
	}
	resp := mustCallSetAsserting(loaded, ariaID, form.Build(form.Snapshot{}, keys, drops), ifVersion)
	fmt.Fprintf(stderrw, "%s %s (figaro %s)%s\n",
		resp.verb("unset"), strings.Join(args, ", "), ariaName(resp.figaroID), resp.at())
}

func runForm(loaded *config.Loaded, ariaID string) {
	runFormShow(loaded, ariaID, false)
}

func runFormShow(loaded *config.Loaded, ariaID string, versionOnly bool) {
	spec, intrinsic := splitIntrinsic(ariaID)
	if !knownIntrinsic(intrinsic) {
		die("no intrinsic %q (have: %s; %s is the host's own form, and is implied)",
			intrinsic, strings.Join(intrinsicNames(), ", "), intrinsicState)
	}
	WithSessionFor(loaded, spec, func(s *Session) error {
		ctx, cancel := commandContext()
		defer cancel()
		resp, err := s.Figaro.FormOf(ctx, intrinsic)
		if err != nil {
			die("form: %s", err)
		}
		if versionOnly {
			_, err := fmt.Fprintln(stdout, resp.Version)
			return err
		}
		if boxes := form.UnreapedBoxes(resp.Snapshot); len(boxes) > 0 {
			fmt.Fprintln(os.Stderr, "warning: "+unreapedWarning(boxes))
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(resp.Snapshot)
	})
}

func parseFormPath(s string) (string, []string, error) {
	if s == "" {
		return "", nil, fmt.Errorf("empty key")
	}
	bracket := strings.IndexByte(s, '[')
	if bracket < 0 {
		return s, nil, nil
	}
	top := s[:bracket]
	if top == "" {
		return "", nil, fmt.Errorf("key cannot start with '['")
	}
	rest := s[bracket:]
	var path []string
	for len(rest) > 0 {
		switch rest[0] {
		case '.':
			rest = rest[1:]
			end := len(rest)
			for i := 0; i < len(rest); i++ {
				if rest[i] == '.' || rest[i] == '[' {
					end = i
					break
				}
			}
			if end == 0 {
				return "", nil, fmt.Errorf("empty segment after '.'")
			}
			path = append(path, rest[:end])
			rest = rest[end:]
		case '[':
			closeIdx := strings.IndexByte(rest, ']')
			if closeIdx < 0 {
				return "", nil, fmt.Errorf("unclosed '[' in key")
			}
			inner := rest[1:closeIdx]
			if len(inner) >= 2 && inner[0] == '"' && inner[len(inner)-1] == '"' {
				var tok string
				if err := json.Unmarshal([]byte(inner), &tok); err != nil {
					return "", nil, fmt.Errorf("bracket token: %w", err)
				}
				path = append(path, tok)
			} else {
				path = append(path, inner)
			}
			rest = rest[closeIdx+1:]
		default:
			return "", nil, fmt.Errorf("unexpected %q in key", rest[0])
		}
	}
	return top, path, nil
}

func deepSetJSON(current json.RawMessage, path []string, value json.RawMessage) (json.RawMessage, error) {
	var root any
	if len(current) == 0 || string(current) == "null" {
		root = map[string]any{}
	} else if err := json.Unmarshal(current, &root); err != nil {
		root = map[string]any{}
	}
	obj, ok := root.(map[string]any)
	if !ok {
		obj = map[string]any{}
	}
	cursor := obj
	for i, seg := range path {
		if i == len(path)-1 {
			var v any
			if err := json.Unmarshal(value, &v); err != nil {
				return nil, fmt.Errorf("value: %w", err)
			}
			cursor[seg] = v
			break
		}
		next, ok := cursor[seg].(map[string]any)
		if !ok {
			next = map[string]any{}
			cursor[seg] = next
		}
		cursor = next
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func deepDeleteJSON(current json.RawMessage, path []string) (json.RawMessage, bool, error) {
	if len(path) == 0 {
		return nil, true, nil
	}
	if len(current) == 0 || string(current) == "null" {
		return current, false, nil
	}
	var root any
	if err := json.Unmarshal(current, &root); err != nil {
		return current, false, nil
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return current, false, nil
	}
	if !deepDeleteWalk(obj, path) {
		return current, false, nil
	}
	if len(obj) == 0 {
		return nil, true, nil
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, false, err
	}
	return out, false, nil
}

func deepDeleteWalk(obj map[string]any, path []string) bool {
	if len(path) == 1 {
		if _, ok := obj[path[0]]; !ok {
			return false
		}
		delete(obj, path[0])
		return true
	}
	next, ok := obj[path[0]].(map[string]any)
	if !ok {
		return false
	}
	changed := deepDeleteWalk(next, path[1:])
	if changed && len(next) == 0 {
		delete(obj, path[0])
	}
	return changed
}

func fetchFormSnapshot(loaded *config.Loaded, ariaID string) form.Snapshot {
	var snap form.Snapshot
	WithSessionFor(loaded, ariaID, func(s *Session) error {
		ctx, cancel := commandContext()
		defer cancel()
		if resp, err := s.Figaro.Form(ctx); err == nil {
			snap = resp.Snapshot
		}
		return nil
	})
	return snap
}

func mustFetchFormKey(loaded *config.Loaded, ariaID, key string) (json.RawMessage, uint64) {
	var result json.RawMessage
	var version uint64
	WithSessionFor(loaded, ariaID, func(s *Session) error {
		ctx, cancel := commandContext()
		defer cancel()
		resp, err := s.Figaro.Form(ctx)
		if err != nil {
			die("form: %s", err)
		}
		result, _ = resp.Snapshot.Get(key)
		version = resp.Version
		return nil
	})
	return result, version
}

func setKeys(r rpc.SetResponse) []string {
	if r.Applied.IsIdentity() {
		return r.Set
	}
	return keysSet(r.Applied)
}

func keysSet(p form.Patch) []string {
	var out []string
	for _, e := range p.Entries() {
		if !e.IsRemoval() {
			out = append(out, e.Key)
		}
	}
	return out
}

type setResult struct {
	figaroID string
	resp     *rpc.SetResponse
}

func (r setResult) verb(did string) string {
	if r.resp == nil {
		return did
	}
	switch r.resp.Outcome {
	case rpc.OutcomeUnchanged:
		return "unchanged:"
	default:
		return did
	}
}

func (r setResult) at() string {
	if r.resp == nil || r.resp.Version == 0 {
		return ""
	}
	return fmt.Sprintf(" @%d", r.resp.Version)
}

func mustCallSetAsserting(loaded *config.Loaded, ariaID string, patch rpc.FormPatch, ifVersion uint64) setResult {
	return callSet(loaded, ariaID, patch, ifVersion, true)
}

func mustCallSet(loaded *config.Loaded, ariaID string, patch rpc.FormPatch, ifVersion uint64) setResult {
	return callSet(loaded, ariaID, patch, ifVersion, false)
}

func callSet(loaded *config.Loaded, ariaID string, patch rpc.FormPatch, ifVersion uint64, assert bool) setResult {
	var result setResult
	WithSessionFor(loaded, ariaID, func(s *Session) error {
		ctx, cancel := commandContext()
		defer cancel()
		set := s.Figaro.Set
		if assert {
			set = s.Figaro.SetAsserting
		}
		resp, err := set(ctx, patch, ifVersion)
		if err != nil {
			die("set: %s", err)
		}
		if held := notApplied(ctx, s.Figaro, patch, resp); held != "" {
			die("set: not applied: %s", held)
		}
		result = setResult{figaroID: s.AriaID, resp: resp}
		return nil
	})
	return result
}

func notApplied(ctx context.Context, a *sdk.Aria, patch rpc.FormPatch, resp *rpc.SetResponse) string {
	if resp == nil {
		return ""
	}
	var open []form.Entry
	for _, e := range patch.Entries() {
		if _, landed := resp.Applied.Entry(e.Key); !landed && !e.IsRemoval() {
			open = append(open, e)
		}
	}
	if len(open) == 0 {
		return ""
	}
	now, err := a.Form(ctx)
	if err != nil {
		return ""
	}
	return unmet(now.Snapshot, open)
}

func unmet(now form.Snapshot, wanted []form.Entry) string {
	for _, e := range wanted {
		if raw, ok := now.Get(e.Key); ok && isObject(raw) != isObject(e.New) {
			return e.Key + " holds " + truncRunes(string(raw), 60)
		}
		for at := parentPath(e.Key); at != ""; at = parentPath(at) {
			if raw, ok := now.Get(at); ok && !isObject(raw) {
				return at + " holds " + truncRunes(string(raw), 60) + ", so nothing stands under it; unset it first"
			}
		}
	}
	return ""
}

func isObject(raw json.RawMessage) bool { return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) }

func parentPath(key string) string { return key[:max(strings.LastIndexByte(key, '.'), 0)] }
