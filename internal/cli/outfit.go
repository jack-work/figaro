package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jack-work/figaro/sdk"

	jkrpc "github.com/jack-work/jkrpc"

	"github.com/jack-work/figaro/api/command"
	"github.com/jack-work/figaro/api/glyph"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/cli/figtree"
	"github.com/jack-work/figaro/internal/cmdkit"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/outfit"
)

func runStateOutfit(loaded *config.Loaded, ctx *cmdkit.RunContext, args []string) error {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	if len(args) > 1 {
		return fmt.Errorf("one spec, comma-separated: `state outfit %s`", strings.Join(args, ","))
	}
	switch {
	case ctx.BoolFlag("refresh"):
		runOutfitRefresh(loaded)
	case ctx.BoolFlag("list"):
		runOutfitList(loaded)
	case ctx.BoolFlag("tree"):
		runOutfitTree(loaded, arg)
	case arg == "":
		return fmt.Errorf("usage: figaro state outfit [--id <id>] <spec>")
	default:
		runOutfit(loaded, ctx.Flag("id"), arg)
	}
	return nil
}

func completeStateArgs(c *cmdkit.CompleteContext) []string {
	if c == nil {
		return nil
	}
	for _, a := range c.Args {
		switch a {
		case "outfit":
			return completeOutfits(c)
		case "help":
			return []string{"outfits", "form", "state"}
		case "set", "delete":
			return completeAriaIDsAfterFlag(completeFormKeys)(c)
		case "show":
			return ariaCandidates(c)
		}
	}
	state, _ := command.Shell("state")
	var words []string
	for _, ch := range state.Choices() {
		words = append(words, ch.Name)
	}
	return append(words, completeAriaIDsPositionalOrFlag(c)...)
}

// completeOutfits sources names from the config, so it works with no aria
// attached; a comma list completes its last segment.
func completeOutfits(c *cmdkit.CompleteContext) []string {
	if c == nil {
		return nil
	}
	if len(c.Args) > 0 && c.Args[len(c.Args)-1] == "--id" {
		return ariaCandidates(c)
	}
	names := softFetchOutfitNames()
	if len(names) == 0 {
		return nil
	}
	prefix := ""
	if i := strings.LastIndex(c.Current, ","); i >= 0 {
		prefix = c.Current[:i+1]
	}
	if prefix == "" {
		return names
	}
	chosen := map[string]bool{}
	if names, err := outfit.TermNames(prefix); err == nil {
		for _, n := range names {
			chosen[n] = true
		}
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if !chosen[n] {
			out = append(out, prefix+n)
		}
	}
	return out
}

// runOutfit sends outfit names only; keys go through `form set`.
func runOutfit(loaded *config.Loaded, ariaID, arg string) {
	names, err := parseNames(arg)
	if err != nil {
		die("%s", err)
	}
	label := arg
	if len(label) > 72 {
		label = label[:69] + "..."
	}

	ctx := context.Background()
	acli := mustConnectAngelus(loaded)
	defer acli.Close()

	_, ep, terr := resolveTargetEndpoint(ctx, loaded, acli, ariaID, false, dressing{})
	if terr != nil {
		die("%s", terr)
	}

	fcli, err := sdk.DialAria(ep, nil)
	if err != nil {
		die("dial aria: %s", err)
	}
	defer fcli.Close()

	resp, err := fcli.SetDressed(ctx, names, rpc.FormPatch{}, 0)
	if err != nil {
		dieOutfitFailure(label, err)
	}
	noteKeptRoute(ctx, fcli.ID(), names)
	set := setKeys(*resp)
	if len(set) == 0 {
		fmt.Fprintf(stderrw, "outfit %s: no changes (form already matches)\n", label)
		return
	}
	fmt.Fprintf(stderrw, "outfit %s applied (%d keys):\n", label, len(set))
	for _, k := range set {
		fmt.Fprintf(stderrw, "  %s\n", k)
	}
}

func dieOutfitFailure(label string, err error) {
	dieWithClosure(err, "outfit %s: %s", label, err)
}

// dieWithClosure draws the layer closure when the server sent one: found
// outfits green, missing red.
func dieWithClosure(err error, format string, args ...any) {
	if !reportClosure(err, format, args...) {
		fmt.Fprintf(stderrw, "error: "+format+"\n", args...)
	}
	if text := notSent(err); text != "" {
		fmt.Fprintf(stderrw, "\nnot sent:\n%s\n", text)
	}
	exitNow(1)
}

func notSent(err error) string {
	var jerr *jkrpc.Error
	var back rpc.RefusedPrompt
	if !errors.As(err, &jerr) || jerr.Code != rpc.ErrCodePromptRefused || json.Unmarshal(jerr.Data, &back) != nil {
		return ""
	}
	return back.Text
}

func reportClosure(err error, format string, args ...any) bool {
	closure := outfitClosureFrom(err)
	if closure == nil {
		return false
	}
	fmt.Fprintf(stderrw, "error: "+format+"\n\n", args...)
	fmt.Fprint(stderrw, renderOutfitClosure(closure))
	fmt.Fprintln(stderrw)
	return true
}

func outfitClosureFrom(err error) *rpc.OutfitLayer {
	var jerr *jkrpc.Error
	if !errors.As(err, &jerr) || len(jerr.Data) == 0 {
		return nil
	}
	var data rpc.ErrorData
	if json.Unmarshal(jerr.Data, &data) != nil {
		return nil
	}
	return data.OutfitClosure
}

const (
	fieldFound = "found"
	fieldPath  = "path"
)

var outfitClosureColors = []figtree.FieldColor{{
	FieldName: fieldFound,
	Rules: []figtree.ColorRule{
		{Value: "yes", Color: "present"},
		{Value: "no", Color: "absent"},
	},
}}

// The synthetic root holding several requested outfits is not drawn; its
// children become the roots.
func renderOutfitClosure(root *rpc.OutfitLayer) string {
	tree := figtree.Tree{
		Columns: []figtree.Column{
			{Header: "OUTFIT"},
			{Header: "LAYERS FROM", Field: fieldPath},
		},
		Colors: outfitClosureColors,
	}
	for _, node := range outfitClosureRoots(root) {
		tree.Roots = append(tree.Roots, outfitClosureNode(node))
	}
	return tree.Render(listOutputWidth())
}

func outfitClosureRoots(root *rpc.OutfitLayer) []*rpc.OutfitLayer {
	if root == nil {
		return nil
	}
	if root.Name == "" {
		return root.Layers
	}
	return []*rpc.OutfitLayer{root}
}

func outfitClosureNode(l *rpc.OutfitLayer) *figtree.Node {
	found, where := "no", "not found"
	switch {
	case l.Cycle:
		found, where = "no", "cycle: already a layer above this one"
	case l.Found:
		found, where = "yes", outfitProvenance(l.Origin, l.Path, l.Shadowed, l.Refused, l.Overlaid)
	case len(l.Refused) > 0 || len(l.Overlaid) > 0:
		where = strings.Join(append(append([]string{where}, outfitRefusedParts(l.Refused)...), outfitOverlaidParts(l.Overlaid)...), "; ")
	}
	n := &figtree.Node{
		Marker: outfitClosureMarker(l),
		Label:  l.Name,
		Fields: map[string]string{fieldFound: found, fieldPath: where},
	}
	for _, child := range l.Layers {
		n.Children = append(n.Children, outfitClosureNode(child))
	}
	return n
}

func outfitProvenance(origin, path string, shadowed, refused, overlaid []rpc.OutfitSource) string {
	if origin == "" {
		return path
	}
	parts := []string{origin + " " + path}
	for _, s := range shadowed {
		parts = append(parts, "shadows "+s.Origin+" "+s.Path)
	}
	parts = append(parts, outfitRefusedParts(refused)...)
	parts = append(parts, outfitOverlaidParts(overlaid)...)
	return strings.Join(parts, "; ")
}

func outfitRefusedParts(refused []rpc.OutfitSource) []string {
	var parts []string
	for _, r := range refused {
		parts = append(parts, "refused "+r.Origin+" "+r.Path+" (locked)")
	}
	return parts
}

func outfitOverlaidParts(overlaid []rpc.OutfitSource) []string {
	var parts []string
	for _, o := range overlaid {
		parts = append(parts, "ignores "+o.Origin+" "+o.Path+" (layer of a locked outfit)")
	}
	return parts
}

func outfitClosureMarker(l *rpc.OutfitLayer) string {
	if l.Found && !l.Cycle {
		return glyph.OK
	}
	return glyph.Fail
}

func runOutfitTree(loaded *config.Loaded, arg string) {
	acli := mustConnectAngelus(loaded)
	defer acli.Close()
	resp, err := acli.Outfits(context.Background(), arg)
	if err != nil {
		dieWithClosure(err, "state outfit --tree: %s", err)
	}
	if resp.Closure == nil {
		die("state outfit --tree: name an outfit, or set a default with the first-run flow")
	}
	fmt.Fprint(stdout, renderOutfitClosure(resp.Closure))
	if broken := outfitClosureBroken(resp.Closure); len(broken) > 0 {
		fmt.Fprintf(stderrw, "\n%d unresolved: %s\n", len(broken), strings.Join(broken, ", "))
		exitNow(1)
	}
}

func outfitClosureBroken(l *rpc.OutfitLayer) []string {
	if l == nil {
		return nil
	}
	var out []string
	if l.Name != "" && (!l.Found || l.Cycle) {
		out = append(out, l.Name)
	}
	for _, child := range l.Layers {
		out = append(out, outfitClosureBroken(child)...)
	}
	return out
}

func runOutfitRefresh(loaded *config.Loaded) {
	acli := mustConnectAngelus(loaded)
	defer acli.Close()
	resp, err := acli.Configure(context.Background(), rpc.ConfigureRequest{Refresh: true})
	if err != nil {
		die("state outfit --refresh: %s", err)
	}
	fmt.Fprintln(stderrw, "config reloaded")
	for _, line := range outfitRefusalLines(resp.Refused) {
		fmt.Fprintln(stderrw, line)
	}
}

func outfitRefusalLines(refused []rpc.OutfitRefusal) []string {
	var out []string
	for _, r := range refused {
		out = append(out, fmt.Sprintf("refused: %s overlays %s, locked by %s; the managed one stays in force", r.Path, r.Name, r.LockedBy))
	}
	return out
}

func runDoctorOutfits(loaded *config.Loaded) error {
	acli := mustConnectAngelus(loaded)
	defer acli.Close()
	resp, err := acli.Outfits(context.Background(), "")
	if err != nil {
		return fmt.Errorf("doctor outfits: %w", err)
	}
	lines := outfitRefusalLines(resp.Refused)
	for _, line := range lines {
		fmt.Fprintln(stdout, line)
	}
	for _, lo := range resp.LockedLayerOverlays {
		fmt.Fprintf(stdout, "ignored: %s overlays %s, a layer of locked %s; the managed one stays in force there\n", lo.Path, lo.Layer, lo.Locked)
	}
	if len(lines) > 0 {
		return fmt.Errorf("%s refused by a lock; rename or delete it", plural(len(lines), "outfit file"))
	}
	fmt.Fprintf(stdout, "%s, none refused\n", plural(len(resp.Names), "outfit"))
	return nil
}

func runOutfitList(loaded *config.Loaded) {
	acli := mustConnectAngelus(loaded)
	defer acli.Close()
	resp, err := acli.Outfits(context.Background(), "")
	if err != nil {
		die("state outfit --list: %s", err)
	}
	if len(resp.Names) == 0 {
		fmt.Fprintln(stderrw, "no outfits found")
		return
	}
	listings := map[string]rpc.OutfitListing{}
	for _, l := range resp.Outfits {
		listings[l.Name] = l
	}
	for _, n := range resp.Names {
		marker := ""
		if n == resp.Default {
			marker = " (default)"
		}
		where := ""
		if l, ok := listings[n]; ok && l.Origin != "" {
			where = "  " + outfitProvenance(l.Origin, l.Path, l.Shadowed, nil, nil)
		}
		fmt.Fprintf(stdout, "%s%s%s\n", n, marker, where)
	}
}
