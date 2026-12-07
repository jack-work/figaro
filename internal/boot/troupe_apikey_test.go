package boot

import (
	"bytes"
	"crypto/rand"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/apikey"
)

func TestAnAPIKeyTroupeLoadsAndItsRefusalsAreNamed(t *testing.T) {
	ok := "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n"
	l := troupeConfig(t, "ci", ok)
	tr, err := LoadTroupe(l, "ci")
	if err != nil || !tr.APIKey() || tr.StoredKeyPath() != filepath.Join(StateDir(), "troupe", "ci", "api.key") {
		t.Fatalf("%+v %v", tr, err)
	}
	for body, want := range map[string]string{
		ok + "issuer = \"https://i\"\n":                                                                    "takes key_file only",
		ok + "key_file = \"relative\"\n":                                                                   "absolute",
		"url = \"unix:///run/x.sock\"\n[auth]\nscheme = \"api-key\"\n":                                     "over wss only",
		"url = \"wss://a\"\n[auth]\nscheme = \"oidc-device\"\nissuer = \"https://i\"\nkey_file = \"/k\"\n": "belongs to scheme",
	} {
		l := troupeConfig(t, "x", body)
		if _, err := LoadTroupe(l, "x"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %s", body, err, want)
		}
	}
}

func keyFileTroupe(t *testing.T, mode os.FileMode, body string) Troupe {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\nkey_file = \""+path+"\"\n")
	tr, err := LoadTroupe(l, "ci")
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// A key_file answers before hush, and a workload token is never sent to a
// troupe that signs in with a key.
func TestAKeyFileIsTheBearerAndTheWorkloadSourceIsNotAsked(t *testing.T) {
	wire, _, err := apikey.New(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fw := &fakeWorkload{}
	WorkloadSource = fw
	t.Cleanup(func() { WorkloadSource = nil })
	tr := keyFileTroupe(t, 0o600, wire+"\n")
	tok, err := TroupeResolver(tr).Resolve()
	if err != nil || tok != wire {
		t.Fatalf("Resolve = %q, %v", tok, err)
	}
	if fw.aud != "" {
		t.Fatalf("the workload source was asked for %q", fw.aud)
	}
	if err := TroupeResolver(tr).Invalidate(tok); err == nil || !strings.Contains(err.Error(), "troupe login ci") {
		t.Fatalf("Invalidate = %v", err)
	}
	assertHushUntouched(t)
}

func TestAKeyFileOthersCanReadIsRefused(t *testing.T) {
	wire, _, err := apikey.New(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tr := keyFileTroupe(t, 0o640, wire)
	if _, err := TroupeResolver(tr).Resolve(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("err = %v", err)
	}
	tr = keyFileTroupe(t, 0o600, "sk-not-ours")
	if _, err := TroupeResolver(tr).Resolve(); err == nil || !strings.Contains(err.Error(), "not a figaro api key") {
		t.Fatalf("err = %v", err)
	}
	assertHushUntouched(t)
}

// With nothing stored the resolver says to log in, and hush is not started
// to find that out.
func TestAnAPIKeyTroupeWithNothingStoredSaysToLogIn(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	tr, _ := LoadTroupe(l, "ci")
	if _, err := TroupeResolver(tr).Resolve(); err == nil || !strings.Contains(err.Error(), "troupe login ci") {
		t.Fatalf("err = %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(tr.StoredKeyPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, tr.StoredKeyPath(), "fgk_plaintext\n")
	if _, err := TroupeResolver(tr).Resolve(); err == nil || !strings.Contains(err.Error(), "no sealed key") {
		t.Fatalf("a plaintext key file was read: %v", err)
	}
	assertHushUntouched(t)
}

func TestASealedTroupeKeyLeftInTheConfigDirMovesToTheStateDir(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	old := filepath.Join(l.TroupesDir(), "ci.key")
	writeFile(t, old, "AGE-ENC[sealed]\n")
	tr, err := LoadTroupe(l, "ci")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(tr.StoredKeyPath())
	if err != nil || string(got) != "AGE-ENC[sealed]\n" {
		t.Fatalf("the key did not move: %q %v", got, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("the key stayed in the config dir: %v", err)
	}
	if fi, err := os.Stat(filepath.Dir(tr.StoredKeyPath())); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the key's dir is not private: %v %v", fi, err)
	}
}

func TestAKeyAlreadyInTheStateDirWinsOverAStaleOne(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	writeFile(t, filepath.Join(l.TroupesDir(), "ci.key"), "AGE-ENC[old]\n")
	fresh := filepath.Join(StateDir(), "troupe", "ci", "api.key")
	if err := os.MkdirAll(filepath.Dir(fresh), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, fresh, "AGE-ENC[new]\n")
	if _, err := LoadTroupe(l, "ci"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(fresh); string(got) != "AGE-ENC[new]\n" {
		t.Fatalf("a stale key overwrote the moved one: %q", got)
	}
}

func TestTwoLoadsRacingToMoveTheKeyBothSucceedAndTheKeyLandsOnce(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	writeFile(t, filepath.Join(l.TroupesDir(), "ci.key"), "AGE-ENC[sealed]\n")
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, err := LoadTroupe(l, "ci"); errs <- err }()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("a racing load failed: %v", err)
		}
	}
	got, err := os.ReadFile(filepath.Join(StateDir(), "troupe", "ci", "api.key"))
	if err != nil || string(got) != "AGE-ENC[sealed]\n" {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestAReadOnlyLoadNeverMovesAKey(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	legacy := filepath.Join(l.TroupesDir(), "ci.key")
	writeFile(t, legacy, "AGE-ENC[sealed]\n")
	l.ReadOnly = true
	if _, err := LoadTroupe(l, "ci"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatal("a read-only load moved the key out of its base")
	}
}

func TestALoadWithNoLegacyKeyCreatesNoStateDirAndWarnsOfNothing(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	if _, err := LoadTroupe(l, "ci"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(StateDir(), "troupe", "ci")); !os.IsNotExist(err) {
		t.Fatalf("a load with nothing to move made the state dir: %v", err)
	}
	if strings.Contains(logs.String(), "troupe key not moved") {
		t.Fatalf("a load with no legacy key warned:\n%s", logs.String())
	}
}

func TestALegacyKeyWithNoOwnerWriteBitStillMoves(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	legacy := filepath.Join(l.TroupesDir(), "ci.key")
	writeFile(t, legacy, "AGE-ENC[sealed]\n")
	if err := os.Chmod(legacy, 0o400); err != nil {
		t.Fatal(err)
	}
	tr, err := LoadTroupe(l, "ci")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(tr.StoredKeyPath()); err != nil || string(got) != "AGE-ENC[sealed]\n" {
		t.Fatalf("a 0400 legacy key did not move: %q %v", got, err)
	}
}

func TestAKeyMoveThatALinkPointsIntoABaseIsRefusedAloud(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	base := t.TempDir()
	key := filepath.Join(base, "ci.key")
	writeFile(t, key, "AGE-ENC[base]\n")
	if err := os.Symlink(key, filepath.Join(l.TroupesDir(), "ci.key")); err != nil {
		t.Fatal(err)
	}
	l.Bases = []string{base}
	if _, err := LoadTroupe(l, "ci"); err == nil || !strings.Contains(err.Error(), "config base") {
		t.Fatalf("a key move into a base was not refused aloud: %v", err)
	}
	if _, err := os.Stat(key); err != nil {
		t.Fatalf("the base key was removed: %v", err)
	}
}

func TestADanglingLegacyKeyLinkIsLeftAndTheTroupeStillLoads(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	legacy := filepath.Join(l.TroupesDir(), "ci.key")
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone.key"), legacy); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	tr, err := LoadTroupe(l, "ci")
	if err != nil {
		t.Fatalf("a dangling legacy key link failed the load: %v", err)
	}
	if _, err := os.Lstat(tr.StoredKeyPath()); !os.IsNotExist(err) {
		t.Fatalf("a dangling link was moved into the state dir: %v", err)
	}
	if !strings.Contains(logs.String(), "troupe key not moved") || !strings.Contains(logs.String(), legacy) {
		t.Fatalf("no warning names the dangling link:\n%s", logs.String())
	}
}

func TestALegacyKeyLinkedOutOfTreeMovesItsLinkAndLeavesTheTarget(t *testing.T) {
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	dotfiles := filepath.Join(t.TempDir(), "ci.key")
	writeFile(t, dotfiles, "AGE-ENC[dotfiles]\n")
	legacy := filepath.Join(l.TroupesDir(), "ci.key")
	if err := os.Symlink(dotfiles, legacy); err != nil {
		t.Fatal(err)
	}
	tr, err := LoadTroupe(l, "ci")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(tr.StoredKeyPath()); err != nil || string(got) != "AGE-ENC[dotfiles]\n" {
		t.Fatalf("the key did not reach the state dir: %q %v", got, err)
	}
	if got, err := os.ReadFile(dotfiles); err != nil || string(got) != "AGE-ENC[dotfiles]\n" {
		t.Fatalf("the out-of-tree target was removed or changed: %q %v", got, err)
	}
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Fatalf("the legacy link stayed: %v", err)
	}
}

func TestALegacyKeyLinkedIntoTheStoreIsRefusedAloud(t *testing.T) {
	stored, err := filepath.EvalSymlinks("/run/current-system/sw/bin/sh")
	if err != nil || !strings.HasPrefix(stored, "/nix/store/") {
		t.Skip("no Nix store file to link to")
	}
	l := troupeConfig(t, "ci", "url = \"wss://fig.example\"\n[auth]\nscheme = \"api-key\"\n")
	if err := os.Symlink(stored, filepath.Join(l.TroupesDir(), "ci.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTroupe(l, "ci"); err == nil || !strings.Contains(err.Error(), "Nix store") {
		t.Fatalf("a key move from the store was not refused: %v", err)
	}
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("the store file is gone: %v", err)
	}
}
