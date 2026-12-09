package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

const (
	roleAbove   = "above"
	roleStudied = "studied"
	roleRoot    = "root"

	lsRoleCap = 5
)

type rolePick struct {
	Role   rpc.FigaroInfoResponse
	Holder rpc.FigaroInfoResponse
	Why    string
}

func isRoleRow(f rpc.FigaroInfoResponse) bool {
	return f.Kind == "form" && f.TargetAria != ""
}

func isAriaRow(f rpc.FigaroInfoResponse) bool {
	switch f.Kind {
	case "null", "outfit", "form":
		return false
	}
	return f.State != "anchor"
}

type plainView struct {
	Arias        []rpc.FigaroInfoResponse
	Hidden       int
	ReapedHidden int
	Refused      int
	RefusedWhy   string
	Roles        []rolePick
	MoreRoles    int
	RoleNames    map[string]string
}

// plainListing is what plain ls prints from its two listings: the rows and
// the refusal line from the plain one, the role block from the global one,
// whose refusals mix forms in and so are never shown.
func plainListing(plain, global *rpc.ListResponse, attended string, studies []string, all bool, nowMS int64) plainView {
	v := plainView{Refused: plain.Refused, RefusedWhy: plain.RefusedWhy}
	v.Arias, v.Hidden = dropExpired(plain.Figaros, nowMS)
	v.ReapedHidden = withheldReaped(plain.Figaros, v.Arias)
	if global != nil {
		everything, _ := dropExpired(global.Figaros, nowMS)
		v.Roles, v.MoreRoles = pickRoles(everything, attended, studies, all)
		v.RoleNames = namesOf(everything)
	}
	return v
}

func studiesOf(snap form.Snapshot) []string {
	raw, ok := form.RuntimeGet(snap, form.StudiesKey)
	if !ok {
		return nil
	}
	var ids []string
	if json.Unmarshal(raw, &ids) != nil {
		return nil
	}
	return ids
}

// pickRoles chooses the roles plain ls draws under the attended subtree: the
// roles above it, the roles it studies, then the roles held at top level. It
// returns them and how many roles in the listing it left out.
func pickRoles(figs []rpc.FigaroInfoResponse, attended string, studies []string, all bool) ([]rolePick, int) {
	byID := make(map[string]rpc.FigaroInfoResponse, len(figs))
	for _, f := range figs {
		byID[f.ID] = f
	}
	att, ok := byID[attended]
	if !ok {
		return nil, 0
	}

	var roles []rpc.FigaroInfoResponse
	for _, f := range figs {
		if isRoleRow(f) {
			roles = append(roles, f)
		}
	}
	sort.SliceStable(roles, func(i, j int) bool {
		if roles[i].LastActive != roles[j].LastActive {
			return roles[i].LastActive > roles[j].LastActive
		}
		return roles[i].ID < roles[j].ID
	})

	holderOf := func(r rpc.FigaroInfoResponse) (rpc.FigaroInfoResponse, bool) {
		h, ok := byID[r.TargetAria]
		if !ok || !isAriaRow(h) || h.RetiredAt != 0 || h.ReapedAt != 0 {
			return h, false
		}
		if len(att.Vector) > 0 && h.Node == att.Node && hasVecPrefix(h.Vector, att.Vector) {
			return h, false
		}
		return h, true
	}
	heldBy := map[string][]rpc.FigaroInfoResponse{}
	for _, r := range roles {
		heldBy[r.TargetAria] = append(heldBy[r.TargetAria], r)
	}

	var picks []rolePick
	taken := map[string]bool{}
	full := func() bool { return !all && len(picks) >= lsRoleCap }
	add := func(r rpc.FigaroInfoResponse, why string) {
		if full() || taken[r.ID] {
			return
		}
		h, ok := holderOf(r)
		if !ok {
			return
		}
		taken[r.ID] = true
		picks = append(picks, rolePick{Role: r, Holder: h, Why: why})
	}

	seen := map[string]bool{attended: true}
	for id := drawnUnder(att); id != "" && !seen[id] && !full(); {
		seen[id] = true
		f, ok := byID[id]
		if !ok {
			break
		}
		if isRoleRow(f) {
			add(f, roleAbove)
		}
		for _, r := range heldBy[id] {
			add(r, roleAbove)
		}
		id = drawnUnder(f)
	}

	studied := map[string]bool{}
	for _, s := range studies {
		studied[s] = true
	}
	for _, r := range roles {
		if studied[r.ID] {
			add(r, roleStudied)
		}
	}

	var top []rpc.FigaroInfoResponse
	for _, r := range roles {
		if h, ok := byID[r.TargetAria]; ok && len(h.Vector) == 1 {
			top = append(top, r)
		}
	}
	sort.SliceStable(top, func(i, j int) bool {
		return byID[top[i].TargetAria].LastActive > byID[top[j].TargetAria].LastActive
	})
	for _, r := range top {
		add(r, roleRoot)
	}

	return picks, len(roles) - len(picks)
}

func roleBlockLines(picks []rolePick, short map[string]string) []string {
	if len(picks) == 0 {
		return nil
	}
	rows := [][]string{{"ROLE", "FORM", "HOLDER", "WHY"}}
	for _, p := range picks {
		name := p.Role.Name
		if name == "" {
			name = short[p.Role.ID]
		} else {
			name = "@" + truncRunes(name, 24)
		}
		rows = append(rows, []string{name, nameIn(short, p.Role.ID), "→ " + nameIn(short, p.Holder.ID), p.Why})
	}
	widths := make([]int, len(rows[0]))
	for _, r := range rows {
		for i, c := range r {
			widths[i] = max(widths[i], len([]rune(c)))
		}
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		var b strings.Builder
		for i, c := range r {
			if i == len(r)-1 {
				b.WriteString(c)
				break
			}
			b.WriteString(c + strings.Repeat(" ", widths[i]-len([]rune(c))+2))
		}
		lines = append(lines, b.String())
	}
	return lines
}

func printRoleSlice(out, errw io.Writer, picks []rolePick, more int, short map[string]string, width int) {
	if lines := roleBlockLines(picks, short); len(lines) > 0 {
		fmt.Fprintln(out)
		for _, l := range lines {
			fmt.Fprintln(out, truncateVisible(l, width))
		}
	}
	if more > 0 {
		fmt.Fprintf(errw, "\n… %d more role(s) (figaro ls -g -a, or figaro form ls)\n", more)
	}
}
