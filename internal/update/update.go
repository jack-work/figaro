package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

type Channel string

const (
	ChannelGoInstall Channel = "go-install"
	ChannelNix       Channel = "nix"
	ChannelDevShell  Channel = "dev-shell"
	ChannelScript    Channel = "script"
	ChannelHomebrew  Channel = "homebrew"
	ChannelUnknown   Channel = "unknown"
)

const ChannelMarker = ".figaro-channel"

type Info struct {
	Current    string    `json:"current"`
	Latest     string    `json:"latest"`
	Available  bool      `json:"available"`
	Channel    Channel   `json:"channel"`
	Exe        string    `json:"exe"`
	CheckedAt  time.Time `json:"checked_at"`
	FetchError string    `json:"fetch_error,omitempty"`
	NixEntry   string    `json:"nix_entry,omitempty"`
}

func DetectChannel() Channel {
	exe, err := os.Executable()
	if err != nil {
		return ChannelUnknown
	}
	return channelFor(exe)
}

func channelFor(exe string) Channel {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if strings.HasPrefix(exe, "/nix/store/") {
		if os.Getenv("FIGARO_DEV_ROOT") != "" {
			return ChannelDevShell
		}
		return ChannelNix
	}
	if b, err := os.ReadFile(filepath.Join(filepath.Dir(exe), ChannelMarker)); err == nil {
		switch ch := Channel(strings.TrimSpace(string(b))); ch {
		case ChannelScript, ChannelHomebrew, ChannelGoInstall, ChannelNix:
			return ch
		}
	}
	if strings.Contains(exe, string(os.PathSeparator)+"Cellar"+string(os.PathSeparator)) {
		return ChannelHomebrew
	}
	if gobin := os.Getenv("GOBIN"); gobin != "" && strings.HasPrefix(exe, gobin+string(os.PathSeparator)) {
		return ChannelGoInstall
	}
	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		if home, err := os.UserHomeDir(); err == nil {
			gopath = filepath.Join(home, "go")
		}
	}
	if gopath != "" {
		binDir := filepath.Join(gopath, "bin")
		if strings.HasPrefix(exe, binDir+string(os.PathSeparator)) {
			return ChannelGoInstall
		}
	}
	return ChannelUnknown
}

func CurrentVersion(commitFallback string) string {
	info, ok := debug.ReadBuildInfo()
	if ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	if commitFallback != "" {
		if len(commitFallback) > 12 {
			commitFallback = commitFallback[:12]
		}
		return "dev-" + commitFallback
	}
	if ok {
		return info.Main.Version
	}
	return "(unknown)"
}

func FetchLatest(ctx context.Context, module string) (string, error) {
	url := "https://proxy.golang.org/" + module + "/@latest"
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return "", fmt.Errorf("proxy returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var payload struct {
		Version string `json:"Version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Version == "" {
		return "", fmt.Errorf("proxy returned empty version")
	}
	return payload.Version, nil
}

func Compare(a, b string) int {
	am, ap, ao, aok := parseSemver(a)
	bm, bp, bo, bok := parseSemver(b)
	if !aok && !bok {
		return 0
	}
	if !aok {
		return -1
	}
	if !bok {
		return +1
	}
	if am != bm {
		return sign(am - bm)
	}
	if ap != bp {
		return sign(ap - bp)
	}
	if ao != bo {
		return sign(ao - bo)
	}
	as := suffix(a)
	bs := suffix(b)
	switch {
	case as == "" && bs != "":
		return +1
	case as != "" && bs == "":
		return -1
	case as < bs:
		return -1
	case as > bs:
		return +1
	}
	return 0
}

func sign(n int) int {
	switch {
	case n > 0:
		return 1
	case n < 0:
		return -1
	}
	return 0
}

func parseSemver(s string) (int, int, int, bool) {
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.SplitN(s, ".", 3)
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	nums := [3]int{}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0, 0, 0, false
		}
		nums[i] = n
	}
	return nums[0], nums[1], nums[2], true
}

func suffix(s string) string {
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		return s[i:]
	}
	return ""
}

func UpgradeCommand(info *Info, module string) string {
	switch info.Channel {
	case ChannelGoInstall:
		v := info.Latest
		if v == "" {
			v = "latest"
		}
		return "go install " + module + "/cmd/figaro@" + v
	case ChannelNix:
		if info.NixEntry != "" {
			return "nix profile upgrade '" + strings.ReplaceAll(info.NixEntry, "'", `'\''`) + "'"
		}
		return "nix profile upgrade <figaro's name in: nix profile list>"
	case ChannelDevShell:
		return "git pull && exit && nix develop   # (dev shell: rebuild by re-entering)"
	case ChannelScript:
		return "curl -fsSL https://figar.org/install.sh | sh"
	case ChannelHomebrew:
		return "brew upgrade figaro"
	}
	return ""
}

var nixProfileList = func(ctx context.Context) ([]byte, error) {
	return exec.CommandContext(ctx, "nix", "profile", "list", "--json").Output()
}

func nixProfileEntry(ctx context.Context, exe string) string {
	out, err := nixProfileList(ctx)
	if err != nil {
		return ""
	}
	return NixProfileEntry(exe, out)
}

func NixProfileEntry(exe string, listJSON []byte) string {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	rest, ok := strings.CutPrefix(exe, "/nix/store/")
	if !ok {
		return ""
	}
	pkg, _, _ := strings.Cut(rest, "/")
	storePath := "/nix/store/" + pkg
	var list struct {
		Elements map[string]struct {
			StorePaths []string `json:"storePaths"`
		} `json:"elements"`
	}
	if json.Unmarshal(listJSON, &list) != nil {
		return ""
	}
	for name, el := range list.Elements {
		for _, p := range el.StorePaths {
			if p == storePath {
				return name
			}
		}
	}
	return ""
}
