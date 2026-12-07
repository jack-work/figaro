#!/usr/bin/env python3
import argparse
import pathlib
import subprocess
import tempfile

p = argparse.ArgumentParser()
p.add_argument("--commit", default="HEAD")
a = p.parse_args()
mutants = [
    ("L1-overlay-loses", "internal/config/layers.go", "order = append(order, top)", "order = append([]doc{top}, order...)", "TestLayersApplyLowestFirst"),
    ("L2-base-order-reversed", "internal/config/layers.go", "order := slices.Clone(baseDocs)", "order := reversed(baseDocs)", "TestLayersApplyLowestFirst"),
    ("L3-table-replaced", "internal/config/layers.go", "if have, ok := dst[k].(map[string]any); ok && isTable {", "if have, ok := dst[k].(map[string]any); false && ok && isTable {", "TestLayersApplyLowestFirst"),
    ("L4-base-delete-allowed", "internal/config/layers.go", "if files := l.BaseOrigins(key); len(files) > 0 {", "if files := l.BaseOrigins(key); false && len(files) > 0 {", "TestRefuseBaseOwned"),
    ("L5-secret-admitted", "internal/config/layers.go", "if len(held) > 0 {", "if false && len(held) > 0 {", "TestABaseNeverHoldsASecret"),
    ("L6-profile-below-bases", "internal/config/layers.go", "order = append(order, d)", "order = append([]doc{d}, order...)", "TestAConfigProfileSits"),
    ("L7-lock-ignored", "internal/config/locks.go", "if matches {", "if false && matches {", "TestAPolicyLockCovers"),
    ("L9-provider-key-set-allowed", "internal/config/layers.go", "if (k == key || strings.HasPrefix(k, key+\".\")) && l.IsBase(filepath.Dir(p)) {", "if false && (k == key || strings.HasPrefix(k, key+\".\")) && l.IsBase(filepath.Dir(p)) {", "TestBaseFileAndProviderKeyRefusals"),
    ("L10-secret-header-admitted", "internal/config/layers.go", "held = append(held, \"headers.\"+name)", "_ = name", "TestABaseNeverShipsASecretHeader"),
    ("L11-profile-labelled-base", "internal/config/provenance.go", "if strings.HasPrefix(dir+string(filepath.Separator), profiles) {", "if false && strings.HasPrefix(dir+string(filepath.Separator), profiles) {", "TestEveryKeyIsLabelledWithTheLayerThatSetsIt"),
    ("L12-flat-origin-dropped", "internal/config/config.go", "mergeTOML(map[string]any{}, flat, \"\", configPath, origin)", "_ = flat", "TestAFlatConfigNamesOnlyTheKeysItSets"),
    ("C1-layer-skew-ignored", "internal/cli/daemon_config_env.go", "if !slices.Equal(splitBases(cli[config.BaseEnv], cwd), splitBases(daemon[config.BaseEnv], daemonCwd)) {", "if false && !slices.Equal(splitBases(cli[config.BaseEnv], cwd), splitBases(daemon[config.BaseEnv], daemonCwd)) {", "TestAConfigWriteIsRefusedWhenTheShellAndTheDaemonDisagree"),
    ("W1-store-link-written", "internal/config/write_target.go", "	if withinDir(target, strings.TrimSuffix(nixStore, string(filepath.Separator)), foldsCase) {", "	if false {", "TestAnEditThroughALinkIntoTheStore"),
    ("W2-read-only-link-written", "internal/config/write_target.go", "tfi.Mode().Perm()&0o200 == 0 {", "false && tfi.Mode().Perm()&0o200 == 0 {", "ReadOnly"),
    ("F1a-base-target-written", "internal/config/write_target.go", "if withinDir(target, rb, foldsCase) {", "if false && withinDir(target, rb, foldsCase) {", "LinkFromTheOverlayIntoAWritableBase"),
    ("F1b-only-last-component", "internal/config/write_target.go", "target, err := ResolveOutfitRoot(path)", "target, err := filepath.Clean(path), error(nil)", "TestADirectoryLinkFromTheOverlayIntoAWritableBase"),
    ("F4-plain-read-only-replaced", "internal/config/write_target.go", "if err == nil && tfi.Mode().Perm()&0o200 == 0 {", "if err == nil && target != filepath.Clean(path) && tfi.Mode().Perm()&0o200 == 0 {", "TestAPlainReadOnlyOverlayFileIsRefusedAsBefore"),
    ("F2-transport-header-secret-admitted", "internal/config/layers.go", "held = append(held, \"transport_headers.\"+transport+\".\"+name)", "_ = transport", "TestABaseNeverShipsASecretHeader"),
    ("F3-fence-keeps-config-base", "internal/testfence/testfence.go", "var inheritedLayers = []string{\"FIGARO_CONFIG_BASE\", \"FIGARO_CONFIG_DIR\"}", "var inheritedLayers = []string{\"FIGARO_CONFIG_BASE\"}", "TestInstallClearsAnInheritedConfigBaseAndItsOverlay"),
    ("F5-policy-shadow-unnamed", "internal/config/provenance.go", "names := []string{\"keys.toml\", \"credo.md\", \"policy.toml\"}", "names := []string{\"keys.toml\", \"credo.md\"}", "TestADelegationOverABasePolicyCopiesItUpAndDoctorNamesTheShadow", "./internal/cli"),
    ("L-dangling-target-created", "internal/config/write_target.go", "if _, err := os.Stat(path); err != nil {", "if _, err := os.Stat(path); false && err != nil {", "TestADanglingLinkIsRefused"),
    ("L-migrate-in-house", "internal/config/migrate.go", "if len(bases) > 0 && os.Getenv(\"FIGARO_CONFIG_DIR\") == \"\" {", "if false && len(bases) > 0 {", "TestTheLegacyMigrationWritesNothingWhenTheConfigIsABaseAlone"),
    ("G-wizard-unguarded", "internal/cli/firstrun.go", "if err := refuseConfigWrite(loaded, \"setup\"); err != nil {", "if err := refuseConfigWrite(loaded, \"setup\"); false && err != nil {", "TestTheWizardRefuses"),
    ("G-azure-unguarded", "internal/cli/azure_login.go", "if err := refuseConfigWrite(loaded, \"azure login\"); err != nil {", "if err := refuseConfigWrite(loaded, \"azure login\"); false && err != nil {", "TestAzureLoginRefuses"),
    ("G-oauth-after-signin", "internal/cli/oauth_login.go", "if err := loaded.RefuseProviderHeaders(name, claimHeaderNames(s)); err != nil {", "if err := loaded.RefuseProviderHeaders(name, claimHeaderNames(s)); false && err != nil {", "TestOAuthLoginRefusesABaseOwnedHeader"),
    ("G-troupe-loop-dropped", "internal/cli/troupe_verbs.go", "if err := loaded.RefuseBaseOwned(key); err != nil {", "if err := loaded.RefuseBaseOwned(key); false && err != nil {", "TestTroupeJoinRefusesATroupeTableABaseSets"),
    ("G-credo-shadow-unnamed", "internal/config/provenance.go", "names := []string{\"keys.toml\", \"credo.md\", \"policy.toml\"}", "names := []string{\"keys.toml\", \"policy.toml\"}", "TestACredoInTwoLayersIsAShadow"),
    ("G-troupe-login-over-refused", "internal/cli/troupe_verbs.go", "if verb == \"login\" {", "if false {", "TestTroupeLoginIsNotRefused"),
    ("K-read-only-moves", "internal/boot/troupe.go", "	if loaded.ReadOnly {\n		return t, nil\n	}\n", "", "TestAReadOnlyLoadNeverMovesAKey"),
    ("B-troupe-key-in-base", "internal/config/layers.go", "if keys, _ := filepath.Glob(filepath.Join(b, \"troupes\", \"*.key\")); len(keys) > 0 {", "if keys, _ := filepath.Glob(filepath.Join(b, \"troupes\", \"*.key\")); false && len(keys) > 0 {", "TestABaseRefusesATroupeKey"),
    ("P4-unset-dir-raw", "internal/cli/daemon_config_env.go", "\"FIGARO_CONFIG_DIR\": config.DefaultConfigDir(),", "\"FIGARO_CONFIG_DIR\": os.Getenv(\"FIGARO_CONFIG_DIR\"),", "TestAnUnsetShellConfigDirMatchesADaemonThatNamesTheDefault"),
    ("N1-outfit-create-unguarded", "internal/angelus/configure.go", "if path, err = loaded.WriteTarget(path); err != nil {", "if false {", "TestAnOutfitCreateThroughAnOutfitsLinkIntoABaseIsRefused", "./internal/daemon"),
    ("R-relative-base", "internal/config/layers.go", "if abs, err := filepath.Abs(d); err == nil {", "if abs, err := filepath.Abs(d); false && err == nil {", "TestARelativeBaseIsMadeAbsolute"),
    ("F1c-bases-unresolved", "internal/config/write_target.go", "rb, err := ResolveOutfitRoot(b)", "rb, err := b, error(nil)", "TestABaseNamedThroughALinkStillGuardsItsFiles"),
    ("F1d-bare-prefix", "internal/config/write_target.go", "return target == dir || strings.HasPrefix(target, dir+string(filepath.Separator))", "return strings.HasPrefix(target, dir)", "TestABaseDoesNotGuardASiblingThatSharesItsNamePrefix"),
    ("K-key-move-through-base", "internal/boot/troupe.go", "	source, err := loaded.ResolveOutsideBases(legacy)\n	if err != nil {\n		return fmt.Errorf(\"move the troupe key to the state dir: %w\", err)\n	}\n", "	source, err := legacy, error(nil)\n", "TestAKeyMoveThatALinkPointsIntoABaseIsRefusedAloud"),
    ("K-state-dir-always", "internal/boot/troupe.go", "	fi, err := os.Lstat(legacy)\n	if err != nil {\n		return nil\n	}\n", "	fi, _ := os.Lstat(legacy)\n", "TestALoadWithNoLegacyKeyCreatesNoStateDirAndWarnsOfNothing"),
    ("D-case-not-folded", "internal/config/write_target.go", "		target, dir = strings.ToLower(target), strings.ToLower(dir)\n", "", "TestWithinDirFoldsCaseWhereTheFilesystemDoes"),
    ("F3-fence-clears-helper-dir", "internal/testfence/testfence.go", "	if os.Getenv(\"FIGARO_CONFIG_BASE\") != \"\" {\n		inherited = append(inherited, inheritedLayers...)\n	}", "	inherited = append(inherited, inheritedLayers...)", "TestInstallKeepsAConfigDirSetWithoutABase"),
    ("K-move-needs-write-bit", "internal/boot/troupe.go", "source, err := loaded.ResolveOutsideBases(legacy)", "source, err := loaded.WriteTarget(legacy)", "TestALegacyKeyWithNoOwnerWriteBitStillMoves"),
    ("K-dangling-moved", "internal/boot/troupe.go", "	if _, err := os.Stat(legacy); err != nil {\n		slog.Warn(", "	if _, err := os.Stat(legacy); false && err != nil {\n		slog.Warn(", "TestADanglingLegacyKeyLinkIsLeftAndTheTroupeStillLoads"),
    ("T-box-sees-layers", "internal/sandbox/local/local.go", "	if !p.InBox {\n		return env\n	}", "	if true {\n		return env\n	}", "TestABoxToolDoesNotSeeTheHostsConfigLayers"),
    ("T-local-stripped", "internal/sandbox/local/local.go", "	if !p.InBox {\n		return env\n	}", "	if false {\n		return env\n	}", "TestALocalToolSeesTheDaemonsConfigLayers"),
    ("T-box-serve-not-in-box", "internal/sandbox/box/serve.go", "local.Provider{Host: c.srv.host, InBox: true}", "local.Provider{Host: c.srv.host}", "TestABoxServerOpensItsToolsInTheBox"),
    ("K-move-removes-target", "internal/boot/troupe.go", "	return os.Remove(legacy)\n}\n\nfunc checkTroupeAuth", "	return os.Remove(source)\n}\n\nfunc checkTroupeAuth", "TestALegacyKeyLinkedOutOfTreeMovesItsLinkAndLeavesTheTarget"),
    ("K-store-check-dropped", "internal/config/write_target.go", "	if withinDir(target, strings.TrimSuffix(nixStore, string(filepath.Separator)), foldsCase) {", "	if false {", "TestALegacyKeyLinkedIntoTheStoreIsRefusedAloud", "./internal/boot"),
    ("S-relative-raw", "internal/cli/daemon_config_env.go", "		if !filepath.IsAbs(d) {\n			d = filepath.Join(cwd, d)\n		}\n", "", "TestTheLayerCheckComparesBasesAsTheLoaderReadsThem"),
    ("D-store-case-not-folded", "internal/config/write_target.go", "withinDir(target, strings.TrimSuffix(nixStore, string(filepath.Separator)), foldsCase)", "withinDir(target, strings.TrimSuffix(nixStore, string(filepath.Separator)), false)", "TestTheStoreCheckFoldsCaseWhereTheFilesystemDoes"),
    ("T-open-env-carries-layers", "internal/sandbox/box/serve.go", "	maps.Copy(env, c.srv.env)\n	dropHostConfigLayers(env)", "	maps.Copy(env, c.srv.env)", "TestABoxRequestCannotCarryTheHostsConfigLayersIn"),
    ("T-exec-env-carries-layers", "internal/sandbox/box/wire.go", "	dropHostConfigLayers(r.Env)\n", "", "TestABoxRequestCannotCarryTheHostsConfigLayersIn"),
    ("W3-link-replaced", "internal/config/write_target.go", "change it at its source\", path, dir)\n\t}\n\treturn target, nil\n}", "change it at its source\", path, dir)\n\t}\n\treturn path, nil\n}", "TestAnEditThroughALinkToAWritableFile"),
    ("W4-target-mode-reset", "internal/config/tomledit.go", "mode = keepMode(path, mode)", "_ = keepMode", "TestAnEditThroughALinkToAWritableFile"),
    ("L8-house-overlay-read", "internal/config/config.go", "if readOnly {\n\t\tconfigDir = bases[len(bases)-1]", "readOnly = false; if readOnly {\n\t\tconfigDir = bases[len(bases)-1]", "TestAReadOnlyLoadNeverReads"),
]
with tempfile.TemporaryDirectory(prefix="figaro-cl-mutants-") as temp:
    root = pathlib.Path(temp)
    archive = subprocess.Popen(["git", "archive", a.commit], stdout=subprocess.PIPE)
    subprocess.run(["tar", "xf", "-", "-C", temp], stdin=archive.stdout, check=True)
    archive.stdout.close()
    if archive.wait():
        raise SystemExit("git archive failed")
    for name, path, old, new, test, *where in mutants:
        f = root / path
        src = f.read_text()
        if src.count(old) != 1:
            raise SystemExit(f"{name}: expected one edit, got {src.count(old)}")
        try:
            f.write_text(src.replace(old, new))
            pkg = where[0] if where else "./" + str(pathlib.Path(path).parent)
            r = subprocess.run(["go", "test", pkg, "-run", test, "-count=1"], cwd=root, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            if r.returncode == 0:
                print(f"{name}: SURVIVED", flush=True)
                raise SystemExit(1)
            if "[build failed]" in r.stdout or "setup failed" in r.stdout:
                print(r.stdout)
                raise SystemExit(f"{name}: invalid mutant")
            print(f"{name}: KILLED", flush=True)
        finally:
            f.write_text(src)
