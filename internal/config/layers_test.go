package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

type layerRig struct {
	b1, b2, overlay string
}

func newLayerRig(t *testing.T) layerRig {
	root := t.TempDir()
	r := layerRig{filepath.Join(root, "b1"), filepath.Join(root, "b2"), filepath.Join(root, "overlay")}
	for _, d := range []string{r.b1, r.b2, r.overlay} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r layerRig) load(t *testing.T) *Loaded {
	t.Helper()
	l, err := LoadLayers(r.overlay, []string{r.b1, r.b2}, false)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLayersApplyLowestFirstAndTablesMergeByKey(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "default_outfit = \"one\"\n[cli]\necho_prompt = true\nstatus_line = true\nref_sigil = \"@\"\n")
	put(t, filepath.Join(r.b2, "config.toml"), "default_outfit = \"two\"\n[cli]\nstatus_line = false\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "[cli]\necho_prompt = false\n")
	l := r.load(t)
	if l.Config.DefaultOutfit != "two" {
		t.Errorf("default_outfit = %q, want the higher base's two", l.Config.DefaultOutfit)
	}
	if l.EchoPrompt() {
		t.Error("the overlay's echo_prompt = false lost to a base")
	}
	if l.StatusLine() {
		t.Error("the second base's status_line = false lost to the first")
	}
	if l.Config.CLI.RefSigil != "@" {
		t.Errorf("a key only the lowest base sets was dropped: ref_sigil = %q", l.Config.CLI.RefSigil)
	}
	if got := l.Origin("cli.echo_prompt"); got != filepath.Join(r.overlay, "config.toml") {
		t.Errorf("origin of cli.echo_prompt = %q", got)
	}
	if got := l.Origin("default_outfit"); got != filepath.Join(r.b2, "config.toml") {
		t.Errorf("origin of default_outfit = %q", got)
	}
}

func TestAHigherLayersArrayReplacesTheLowerOneWhole(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "[angelus]\npath = [\"/a\", \"/b\"]\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "[angelus]\npath = [\"/c\"]\n")
	if got := r.load(t).Config.Angelus.Path; !slices.Equal(got, []string{"/c"}) {
		t.Fatalf("angelus.path = %v, want [/c]", got)
	}
}

func TestATableAHigherLayerReplacesWithAScalarLeavesNoStaleOrigin(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "[authz.peercred.uids]\n1001 = \"alice\"\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "[authz.peercred.uids]\n1002 = \"bob\"\n")
	l := r.load(t)
	if len(l.Config.Authz.Peercred.UIDs) != 2 {
		t.Fatalf("uids = %v, want both layers' entries", l.Config.Authz.Peercred.UIDs)
	}
	if got := l.BaseOrigins("authz.peercred.uids"); len(got) != 1 || got[0] != filepath.Join(r.b1, "config.toml") {
		t.Fatalf("base origins = %v", got)
	}
}

func TestNoLayerFileGivesTheDefaults(t *testing.T) {
	r := newLayerRig(t)
	l := r.load(t)
	if l.Config.DefaultOutfit != "" || l.ConfigPath != filepath.Join(r.overlay, "config.toml") {
		t.Fatalf("got %+v", l)
	}
}

func TestOutfitRootsAreABaseAndCombineWithNoRootsKey(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "[outfits]\nroots = [\"x\"]\n")
	_, err := LoadLayers(r.overlay, []string{r.b1}, false)
	if err == nil || !strings.Contains(err.Error(), "[outfits] roots") {
		t.Fatalf("roots in a layered config was accepted: %v", err)
	}
}

func TestEachLayersOutfitsAreARootAndOnlyTheOverlayTakesWrites(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "outfits", "seat.toml"), "[system]\nmodel = \"a\"\n")
	put(t, filepath.Join(r.b2, "outfits", "seat.toml"), "[system]\nmodel = \"b\"\n")
	put(t, filepath.Join(r.overlay, "outfits", "mine.toml"), "[system]\nmodel = \"c\"\n")
	l := r.load(t)
	roots := l.OutfitRoots()
	if len(roots.Dirs) != 3 || !roots.Dirs[0].Managed || !roots.Dirs[1].Managed || roots.Dirs[2].Managed {
		t.Fatalf("roots = %+v", roots.Dirs)
	}
	idx, err := l.OutfitIndex()
	if err != nil {
		t.Fatal(err)
	}
	if e := idx["seat"]; e == nil || e.Paths[0] != filepath.Join(r.b2, "outfits", "seat.toml") {
		t.Fatalf("seat resolves to %+v, want the higher base", e)
	}
	path, err := l.OutfitWritePath("fresh")
	if err != nil || path != filepath.Join(r.overlay, "outfits", "fresh.toml") {
		t.Fatalf("write path = %q, %v", path, err)
	}
}

func TestProvidersMergeByKeyAcrossLayers(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "providers", "gw.toml"), "base_url = \"http://base\"\nsend_figaro_id = true\n")
	put(t, filepath.Join(r.overlay, "providers", "gw.toml"), "api_key_file = \"gw.key\"\n")
	put(t, filepath.Join(r.b2, "providers", "other.toml"), "base_url = \"http://other\"\n")
	l := r.load(t)
	var pa ProviderAuth
	if err := l.LoadProviderAuth("gw", &pa); err != nil {
		t.Fatal(err)
	}
	if !pa.SendFigaroID || pa.APIKeyFile != "gw.key" {
		t.Fatalf("merged gw = %+v", pa)
	}
	names := l.ListProviders()
	slices.Sort(names)
	if !slices.Equal(names, []string{"gw", "other"}) {
		t.Fatalf("providers = %v", names)
	}
	_, data, err := l.ReadProviderFile("gw")
	if err != nil || !strings.Contains(string(data), "http://base") || !strings.Contains(string(data), "gw.key") {
		t.Fatalf("read gw = %q, %v", data, err)
	}
	if got := l.ProviderAuthPath("gw"); got != filepath.Join(r.overlay, "providers", "gw.toml") {
		t.Fatalf("a provider write lands at %s, not the overlay", got)
	}
}

func TestABaseNeverHoldsASecret(t *testing.T) {
	for _, line := range []string{
		"api_key = \"sk-x\"",
		"access_token = \"a\"",
		"refresh_token = \"r\"",
	} {
		r := newLayerRig(t)
		put(t, filepath.Join(r.b1, "providers", "gw.toml"), line+"\n")
		_, err := LoadLayers(r.overlay, []string{r.b1}, false)
		if err == nil || !strings.Contains(err.Error(), "never holds a secret") {
			t.Errorf("%q in a base was accepted: %v", line, err)
		}
	}
}

func TestABaseNeverHoldsAnOAuthSecret(t *testing.T) {
	for _, line := range []string{
		"client_secret = \"cs\"",
		"secret = \"s\"",
		"signing_secret = \"s\"",
		"refresh_token = \"r\"",
		"Token = \"t\"",
		"refresh_token_prev = \"r\"",
		"password = \"p\"",
		"[oauth.extra]\napi_secret = \"s\"",
		"clientSecret = \"cs\"",
		"client-secret = \"cs\"",
		"refreshToken = \"r\"",
		"private_key = \"k\"",
		"privateKey = \"k\"",
		"client_assertion = \"a\"",
		"api_key = \"k\"",
		"api-key = \"k\"",
		"CLIENT_SECRET = \"cs\"",
		"API_KEY = \"k\"",
		"APIKey = \"k\"",
		"PRIVATE_KEY = \"k\"",
		"ClientSecret = \"cs\"",
		"proxy_password = \"p\"",
		"HTTPSProxyPassword = \"p\"",
		"[[oauth.clients]]\nname = \"a\"\n[[oauth.clients]]\nclient_secret = \"cs\"",
		"[oauth.authorize_params]\nclientSecret = \"cs\"",
	} {
		r := newLayerRig(t)
		put(t, filepath.Join(r.b1, "providers", "gw.toml"), "[oauth]\nclient_id = \"c\"\n"+line+"\n")
		_, err := LoadLayers(r.overlay, []string{r.b1}, false)
		if err == nil || !strings.Contains(err.Error(), "never holds a secret") {
			t.Errorf("[oauth] %q in a base was accepted: %v", line, err)
		}
	}
}

func TestABaseMayDescribeItsOAuthClient(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "providers", "gw.toml"), "[oauth]\nclient_id = \"c\"\ntoken_url = \"https://auth/token\"\nissuer = \"https://auth\"\nclient_secret_file = \"gw-secret\"\ntoken_mode = \"m\"\nsubject_token_type = \"t\"\nclient_assertion_type = \"t\"\nclientId = \"c\"\nredirect-uri = \"u\"\nauthority = \"a\"\ntenant = \"t\"\nflow = \"f\"\ndiscovery = true\nexpires_at = 1\nissued_at = 1\nauthorize_url = \"u\"\nscopes = [\"a\"]\n[oauth.claim_headers]\nx = \"y\"\n[[oauth.clients]]\nclient_id = \"c\"\n")
	if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err != nil {
		t.Fatal(err)
	}
}

func TestABaseMayNameItsCredentialsByFileOrMinter(t *testing.T) {
	for _, body := range []string{
		"api_key_file = \"gw\"\n[cred]\nsocket = \"/run/minter.sock\"\nname = \"gw\"\n",
		"service_token = \"spain\"\n",
	} {
		r := newLayerRig(t)
		put(t, filepath.Join(r.b1, "providers", "gw.toml"), body)
		l, err := LoadLayers(r.overlay, []string{r.b1}, false)
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		var pa ProviderAuth
		if err := l.LoadProviderAuth("gw", &pa); err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if err := pa.ValidateAuthSources(); err != nil {
			t.Fatalf("the fixture %q is not a valid provider: %v", body, err)
		}
	}
}

func TestTheOverlayMayHoldASecret(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.overlay, "providers", "gw.toml"), "api_key = \"AGE-ENC[x]\"\n")
	if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err != nil {
		t.Fatal(err)
	}
}

func TestABaseRefusesLoadoutsAndDaemonEnv(t *testing.T) {
	for _, name := range []string{"loadouts/x.toml", "daemon.env"} {
		r := newLayerRig(t)
		put(t, filepath.Join(r.b1, name), "x = 1\n")
		if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err == nil {
			t.Errorf("a base with %s was accepted", name)
		}
	}
}

func TestARelativePolicyResolvesInTheLayerThatNamesIt(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "[authz]\npolicy = \"policy.toml\"\n")
	l := r.load(t)
	if got := l.PolicyPath(); got != filepath.Join(r.b1, "policy.toml") {
		t.Fatalf("policy path = %s", got)
	}
}

func TestLayerFileTakesTheHighestLayerHoldingIt(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "keys.toml"), "")
	l := r.load(t)
	if got := l.LayerFile("keys.toml"); got != filepath.Join(r.b1, "keys.toml") {
		t.Fatalf("got %s", got)
	}
	put(t, filepath.Join(r.overlay, "keys.toml"), "")
	if got := l.LayerFile("keys.toml"); got != filepath.Join(r.overlay, "keys.toml") {
		t.Fatalf("got %s", got)
	}
}

func TestAReadOnlyLoadNeverReadsTheOverlay(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "default_outfit = \"base\"\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "default_outfit = \"overlay\"\n")
	l, err := LoadLayers(r.overlay, []string{r.b1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if l.Config.DefaultOutfit != "base" || !l.ReadOnly || slices.Contains(l.Layers(), r.overlay) {
		t.Fatalf("read-only load: default %q layers %v", l.Config.DefaultOutfit, l.Layers())
	}
	for _, root := range l.OutfitRoots().Dirs {
		if !root.Managed {
			t.Fatalf("a read-only load has a writable outfits root %s", root.Path)
		}
	}
}

func TestAReloadKeepsTheLayers(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "default_outfit = \"base\"\n")
	l := r.load(t)
	fresh, err := l.Reload()
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Config.DefaultOutfit != "base" || len(fresh.Bases) != 2 {
		t.Fatalf("reload lost the bases: %+v", fresh.Bases)
	}
}

func TestBaseDirsSplitsTheListAndSkipsEmpties(t *testing.T) {
	t.Setenv(BaseEnv, "/a"+string(os.PathListSeparator)+string(os.PathListSeparator)+"/b/")
	if got := BaseDirs(); !slices.Equal(got, []string{"/a", "/b"}) {
		t.Fatalf("got %v", got)
	}
}

func BenchmarkLoadLayered(b *testing.B) {
	root := b.TempDir()
	b1, b2, overlay := filepath.Join(root, "b1"), filepath.Join(root, "b2"), filepath.Join(root, "o")
	writeBenchConfig(b, b1)
	for _, d := range []string{b2, overlay} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			b.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(b2, "config.toml"), []byte("[cli]\nstatus_line = false\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, "config.toml"), []byte("[cli]\necho_prompt = false\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l, err := LoadLayers(overlay, []string{b1, b2}, false)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := l.OutfitIndex(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRefuseBaseOwnedNamesTheBaseAndPassesOverlayKeys(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "[troupe]\nname = \"estate\"\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "[endpoint.tls]\nlisten = \"x\"\n")
	l := r.load(t)
	err := l.RefuseBaseOwned("troupe")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(r.b1, "config.toml")) {
		t.Fatalf("a base-owned table passed: %v", err)
	}
	if err := l.RefuseBaseOwned("endpoint.tls"); err != nil {
		t.Fatalf("an overlay table was refused: %v", err)
	}
	if err := l.RefuseBaseOwned("troupe.name"); err == nil {
		t.Fatal("a base-owned key passed")
	}
}

func TestAFlatConfigOwnsNothingAsABase(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "config.toml"), "[troupe]\nname = \"estate\"\n")
	l, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.RefuseBaseOwned("troupe"); err != nil {
		t.Fatal(err)
	}
}

func TestAConfigProfileSitsAboveEveryBaseAndUnderTheOverlay(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "config_profile = \"work\"\ndefault_outfit = \"b1\"\n[cli]\necho_prompt = true\n")
	put(t, filepath.Join(r.b2, "config.toml"), "default_outfit = \"b2\"\n")
	put(t, filepath.Join(r.b1, "profiles", "work", "config.toml"), "default_outfit = \"work\"\n[cli]\necho_prompt = false\nstatus_line = false\n")
	put(t, filepath.Join(r.b1, "profiles", "work", "outfits", "desk.toml"), "[system]\nmodel = \"w\"\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "[cli]\nstatus_line = true\n")
	l := r.load(t)
	if l.Config.DefaultOutfit != "work" {
		t.Errorf("default_outfit = %q, want the profile's over the higher base", l.Config.DefaultOutfit)
	}
	if l.EchoPrompt() || !l.StatusLine() {
		t.Error("the profile did not sit between the bases and the overlay")
	}
	if idx, err := l.OutfitIndex(); err != nil || idx["desk"] == nil {
		t.Fatalf("a profile's outfits are not a root: %v", err)
	}
}

func TestTheOverlayPicksTheProfile(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "config_profile = \"work\"\n")
	put(t, filepath.Join(r.b1, "profiles", "work", "config.toml"), "default_outfit = \"work\"\n")
	put(t, filepath.Join(r.b1, "profiles", "home", "config.toml"), "default_outfit = \"home\"\n")
	put(t, filepath.Join(r.overlay, "config.toml"), "config_profile = \"home\"\n")
	if got := r.load(t).Config.DefaultOutfit; got != "home" {
		t.Fatalf("default_outfit = %q, want home", got)
	}
}

func TestAProfileNeverPicksAProfile(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.overlay, "config.toml"), "config_profile = \"work\"\n")
	put(t, filepath.Join(r.b1, "profiles", "work", "config.toml"), "config_profile = \"other\"\n")
	if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err == nil {
		t.Fatal("a profile that names a profile was accepted")
	}
}

func TestAProfileNameIsOneDirectory(t *testing.T) {
	for _, name := range []string{"../x", "a/b", ".."} {
		r := newLayerRig(t)
		put(t, filepath.Join(r.overlay, "config.toml"), "config_profile = \""+name+"\"\n")
		if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err == nil {
			t.Errorf("config_profile %q was accepted", name)
		}
	}
}

func TestABaseWithNoConfigDirSetIsReadAlone(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "config.toml"), "default_outfit = \"base\"\n")
	t.Setenv(BaseEnv, r.b1)
	t.Setenv("FIGARO_CONFIG_DIR", "")
	l, err := Load(r.overlay)
	if err != nil {
		t.Fatal(err)
	}
	if !l.ReadOnly || l.Config.DefaultOutfit != "base" {
		t.Fatalf("read-only %v default %q", l.ReadOnly, l.Config.DefaultOutfit)
	}
	t.Setenv("FIGARO_CONFIG_DIR", r.overlay)
	if l, err = Load(r.overlay); err != nil || l.ReadOnly {
		t.Fatalf("both set: read-only %v, %v", l.ReadOnly, err)
	}
}

func TestBaseFileAndProviderKeyRefusalsUseTheirEffectiveOrigins(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "keys.toml"), "# base\n")
	put(t, filepath.Join(r.b1, "providers/gw.toml"), "base_url=\"http://base\"\n")
	l := r.load(t)
	if err := l.RefuseBaseFile("keys.toml"); err == nil {
		t.Fatal("base keys writable")
	}
	if err := l.RefuseProviderKeys("gw", "base_url"); err == nil {
		t.Fatal("base provider key writable")
	}
	if err := l.RefuseProviderKeys("gw", "headers"); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(r.overlay, "keys.toml"), "# overlay\n")
	put(t, filepath.Join(r.overlay, "providers/gw.toml"), "base_url=\"http://overlay\"\n")
	l = r.load(t)
	if err := l.RefuseBaseFile("keys.toml"); err != nil {
		t.Fatal(err)
	}
	if err := l.RefuseProviderKeys("gw", "base_url"); err != nil {
		t.Fatal(err)
	}
}

func TestABaseNeverShipsASecretHeader(t *testing.T) {
	for _, body := range []string{
		"[headers]\nAuthorization = \"Bearer x\"\n",
		"[headers]\ncookie = \"s=1\"\n",
		"[transport_headers.responses]\nAuthorization = \"Bearer x\"\n",
		"[transport_headers.chat]\nX-Api-Key = \"k\"\n",
	} {
		r := newLayerRig(t)
		put(t, filepath.Join(r.b1, "providers", "gw.toml"), body)
		if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err == nil || !strings.Contains(err.Error(), "never holds a secret") {
			t.Errorf("%q in a base was accepted: %v", body, err)
		}
	}
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "providers", "gw.toml"), "[headers]\nX-Org = \"fleet\"\n[transport_headers.responses]\nX-Org = \"fleet\"\n")
	if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err != nil {
		t.Fatalf("a plain header in a base was refused: %v", err)
	}
}

func TestABaseRefusesATroupeKeyAndAGoogleKeyHeaderAndAllowsOAuthSettings(t *testing.T) {
	r := newLayerRig(t)
	put(t, filepath.Join(r.b1, "troupes", "estate.key"), "AGE-ENC[x]\n")
	if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err == nil || !strings.Contains(err.Error(), "troupe key") {
		t.Fatalf("a troupe key in a base: %v", err)
	}
	r = newLayerRig(t)
	put(t, filepath.Join(r.b1, "providers", "gw.toml"), "[headers]\nX-Goog-Api-Key = \"k\"\n")
	if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err == nil || !strings.Contains(err.Error(), "never holds a secret") {
		t.Fatalf("x-goog-api-key in a base: %v", err)
	}
	r = newLayerRig(t)
	put(t, filepath.Join(r.b1, "providers", "gw.toml"), "[oauth]\nissuer = \"https://i\"\nclient_id = \"c\"\n")
	if _, err := LoadLayers(r.overlay, []string{r.b1}, false); err != nil {
		t.Fatalf("OAuth settings, which hold no secret, were refused: %v", err)
	}
}

func TestARelativeBaseIsMadeAbsolute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv(BaseEnv, "rel")
	got := BaseDirs()
	if len(got) != 1 || got[0] != filepath.Join(dir, "rel") {
		t.Fatalf("got %v", got)
	}
}
