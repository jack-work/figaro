package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jack-work/figaro/sdk"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
)

type castOutcome struct {
	AriaID      string   `json:"aria_id"`
	RoleID      string   `json:"role_id,omitempty"`
	Minted      bool     `json:"minted_figaro"`
	Studied     bool     `json:"studied"`
	Patched     bool     `json:"patched"`
	CastOK      bool     `json:"cast"`
	Err         string   `json:"error,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	RoleStudies []string `json:"role_studies,omitempty"`
	MintedBy    string   `json:"-"`
}

func autocast(loaded *config.Loaded, ariaID, formID string, role dressing) castOutcome {
	out := castOutcome{AriaID: ariaID, RoleID: formID}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	WithSessionFor(loaded, ariaID, func(s *Session) error {
		resp, cerr := s.Figaro.Cast(ctx, rpc.CastRequest{
			FormID:    formID,
			Outfits:   role.names,
			RolePatch: role.patch,
		})
		if cerr != nil {
			out.Err = cerr.Error()
			return nil
		}
		out.RoleID, out.Studied, out.Patched = resp.RoleID, resp.Studied, resp.Patched
		out.Warnings, out.RoleStudies = append(resp.Warnings, roleStudiesUnapplied(loaded, resp.RoleID)...), resp.RoleStudies
		out.CastOK = true
		return nil
	})
	return out
}

func reportCast(out castOutcome, asJSON bool) {
	if asJSON {
		_ = json.NewEncoder(stdout).Encode(out)
		if !out.CastOK {
			os.Exit(1)
		}
		return
	}
	if !out.CastOK {
		if out.Minted {
			die("cast: figaro %s was minted, but the casting failed: %s", ariaName(out.AriaID), out.Err)
		}
		die("cast: %s", out.Err)
	}
	fmt.Fprintf(stdout, "cast %s into %s\n", ariaName(out.AriaID), ariaName(out.RoleID))
	reportRoleStudies(out.RoleStudies)
	for _, w := range out.Warnings {
		fmt.Fprintf(stderrw, "cast: %s\n", w)
	}
	fmt.Fprintf(stderrw,
		"the role follows: `fig send --id %s -- …` reaches %s until it is repointed\n",
		out.RoleID, out.AriaID)
}

func liftRoleArg(args []string) (string, []string, error) {
	role := ""
	kept := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			kept = append(kept, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "@") {
			if role != "" {
				return "", nil, fmt.Errorf("name one role, not two (%s and %s)", role, a)
			}
			role = a
			continue
		}
		kept = append(kept, a)
	}
	return role, kept, nil
}

func mintFigaroFor(loaded *config.Loaded, d dressing) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	acli := mustConnectAngelus(loaded)
	defer acli.Close()
	id, _ := mustCreate(ctx, acli, loaded, d)
	if id == "" {
		return "", fmt.Errorf("the daemon minted no aria")
	}
	return id, nil
}

func attendAfterCast(loaded *config.Loaded, roleID string, minted, stay bool) {
	if stay || !minted || roleID == "" || bindingDisabled() {
		return
	}
	acli := mustConnectAngelus(loaded)
	defer acli.Close()
	ctx, cancel := commandContext()
	defer cancel()
	if err := bindBinding(ctx, acli, shellPID, roleID, 0); err != nil {
		fmt.Fprintf(stderrw, "cast: minted %s but could not attend it: %s\n", ariaName(roleID), err)
		return
	}
	fmt.Fprintf(stderrw, "attending %s (--stay to keep your previous attendance)\n", ariaName(roleID))
}

func runNewCast(loaded *config.Loaded, roleID string, d dressing, prompt string, set renderSettings, stay bool) {
	ariaDress, roleDress := d, dressing{}
	if roleID == "" {
		if d.IsEmpty() {
			die("new -C: name a role or mint one: fig new -C <@form> | fig new -CO <names> [-CS k=v]")
		}
		ariaDress, roleDress = dressing{}, d
	}

	ariaID, err := mintFigaroFor(loaded, ariaDress)
	if err != nil {
		die("new -C: %s", err)
	}

	mintedRole := roleID == ""
	out := autocast(loaded, ariaID, roleID, roleDress)
	out.Minted = true
	if out.CastOK {
		attendAfterCast(loaded, out.RoleID, mintedRole, stay)
	}
	if !out.CastOK || set.jsonMode {
		reportCast(out, set.jsonMode)
		if prompt == "" {
			return
		}
	} else {
		reportCast(out, false)
	}
	if prompt != "" {
		promptMinted(loaded, ariaID, prompt, set, dressing{images: d.images})
	}
}

func promptMinted(loaded *config.Loaded, ariaID, prompt string, set renderSettings, d dressing) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if set.jsonMode {
		submitAndExit(ctx, loaded, ariaID, prompt, d)
		return
	}
	mustPromptFigaro(ctx, ariaAddr(ariaID), ariaID, prompt, loaded, set, d)
}

func runCastFromAttendedForm(loaded *config.Loaded, formID string, d dressing, asJSON, stay bool) {
	ariaID, err := mintFigaroFor(loaded, d)
	if err != nil {
		die("cast: attending %s, but minting a figaro for it failed: %s", formID, err)
	}
	fmt.Fprintf(stderrw, "attending %s: minted %s to play it\n", ariaName(formID), ariaName(ariaID))
	out := autocast(loaded, ariaID, formID, dressing{})
	out.Minted = true
	_ = stay
	reportCast(out, asJSON)
}

func attendedForm(ctx context.Context, acli *sdk.Angelus) string {
	r, err := resolveBinding(ctx, acli, shellPID)
	if err != nil || r == nil || !r.Found {
		return ""
	}
	if strings.HasPrefix(r.FigaroID, "@") {
		return r.FigaroID
	}
	return ""
}

func roleStudiesUnapplied(loaded *config.Loaded, roleID string) []string {
	if roleID == "" || !daemonLacks(rpc.CapRoleStudies) {
		return nil
	}
	return unappliedRoleStudies(roleID, fetchFormSnapshot(loaded, roleID))
}

func unappliedRoleStudies(roleID string, role form.Snapshot) []string {
	declared, err := form.DeclaredStudies(role)
	if err != nil || len(declared) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("this daemon predates role studies: the %d studies %s declares were not applied; upgrade the daemon and cast again", len(declared), ariaName(roleID))}
}

func reportRoleStudies(forms []string) {
	if len(forms) == 0 {
		return
	}
	names := make([]string, len(forms))
	for i, f := range forms {
		names[i] = ariaName(f)
	}
	fmt.Fprintf(stderrw, "the role's studies: now studying %s\n", strings.Join(names, ", "))
}
