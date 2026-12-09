import os
import re
import subprocess
import tempfile

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
FA = "internal/store/fork_authority.go"
FO = "internal/store/form.go"
XB = "internal/store/xwal_backend.go"
XS = "internal/store/xwal_store.go"
TH = "internal/angelus/topology_handlers.go"
LB = "internal/angelus/fork_live_bound.go"
STORE = ("./internal/store", "SyncBudget|NoResidentBoard|Interior|Restart|ExactlyThe|Recast|LeavesNothing|TailMovesBeforeSpawn|CutCannotBeRead|RefusedInItsWrite|NoParentCanBoundIt|CrashAfterTheSpawn|RetentionTrimmed|CannotBeReadIsRefusedWithout|CorruptFormRecord")
RPC = ("./internal/angelus", "TestAGuestCannotForkAHostCopyOfAFigaroItsOwnerJustBoxed|TestAGuestsForkRightAfterTheOwnerNarrowsIsBornNarrow|AtACutBefore|AtTheSameCut|HoldersLifetime|AtTheCutKeeps|ExactlyTheTail|ChildPolicyAsOneValue|TheLiveBoundCovers|LiveScopesCover|RetiredFigaro|BoundInItsBirthRecord|TheLiveBoundReadsTheParent|ChildPolicyLeafTheBirthChose")
PATHS = 'var residentAuthorityPaths = []string{"system", form.SandboxBoundKey, form.SandboxUnreapedKey}'

NO_LIFT = (XB, "\t\tlift, err := b.authorityAtFork(parent, atMainLT, warm)\n", "\t\t_, err := b.authorityAtFork(parent, atMainLT, warm)\n\t\tvar lift authorityLift\n")
NO_BELT = (TH, "\t\t\t\topts = append(opts, store.BoundBy(h.boundByTheLiveBoard(req.FigaroID, birth)))", "\t\t\t\t_ = birth")
NO_LIFETIME_BOUND = (LB, "				if h.lifetimeShortened(key, live, born) {", "				if true {")

MUTANTS = [
    ("M1 a fork never lifts the resident authority", [NO_LIFT], [STORE, RPC], r"--- FAIL"),
    ("M2 interior forks skip the lift", [(FA, "\t\tif inherited >= target {", "\t\tif inherited >= target || atMainLT > 0 {")], [STORE], r"--- FAIL"),
    ("M9 interior forks lift the resident head, not the cut", [(FA, "\tif atMainLT > 0 && !b.store.atOrPastMainTail(parent, atMainLT) {", "\tif false {")], [STORE, RPC], r"--- FAIL"),
    ("M10 a fork asked at the tail takes the cut branch", [(FA, "\tif atMainLT > 0 && !b.store.atOrPastMainTail(parent, atMainLT) {", "\tif atMainLT > 0 {")], [STORE], r"--- FAIL"),
    ("M11 a cut that cannot be read forks on the durable tail", [(FA, "\t\t\treturn nil, fmt.Errorf(\"%w: the cut: %w\", ErrParentUnreadable, err)\n\t\t}\n\t\tcutState", "\t\t\treturn nil, nil\n\t\t}\n\t\tcutState")], [STORE], r"--- FAIL: TestAForkWhoseCutCannotBeReadIsRefusedBeforeSpawn"),
    ("M12 a birth refused in its write leaves its node", [(XS, "\t\tif rerr := s.removeLocked(child, false); rerr != nil {", "\t\tif rerr := error(nil); rerr != nil {")], [STORE], r"--- FAIL: TestABirthRefusedInItsWriteLeavesNoNodeEvenAfterAReopen"),
    ("M13 a bound with no parent to bound it by is dropped", [(XS, "\tif b.bound != nil && b.lift == nil {\n\t\treturn \"\", 0, message.Patch{}, ErrBoundWithoutAParent\n\t}", "")], [STORE], r"--- FAIL: TestABoundGivenWhereNoParentCanBoundItIsRefused"),
    ("M14 trimmed history refuses the fork", [(FA, "\treturn errors.Is(err, ErrBelowFloor) || errors.Is(err, disk.ErrCompacted)", "\treturn false && errors.Is(err, disk.ErrCompacted)")], [STORE], r"--- FAIL: TestAForkWhoseInheritedFormRetentionTrimmedTakesTheParentsLiveAuthority"),
    ("M15 an unreadable parent asks for a retry", [(FA, "\t\t\t\treturn message.Patch{}, fmt.Errorf(\"%w: the inherited form: %w\", ErrParentUnreadable, err)", "\t\t\t\treturn message.Patch{}, fmt.Errorf(\"%w: the inherited form: %w\", ErrParentNotDurable, err)")], [STORE], r"--- FAIL: TestAForkWhoseParentCannotBeReadIsRefusedWithoutAskingForARetry"),
    ("M16 any log error is branded as trimmed history", [(FO, "\t\tif errors.Is(err, disk.ErrCompacted) {\n\t\t\treturn nil, fmt.Errorf(\"%w: %w\", ErrBelowFloor, err)\n\t\t}\n\t\treturn nil, err", "\t\t_ = disk.ErrCompacted\n\t\treturn nil, fmt.Errorf(\"%w: %w\", ErrBelowFloor, err)")], [STORE], r"--- FAIL: TestACorruptFormRecordIsNotTakenForTrimmedHistory"),
    ("M3 a key removed on the parent is kept", [(FA, "\t\to.Delete = map[string]form.Value{leaf: was}", "\t\treturn message.Patch{}")], [STORE], r"--- FAIL"),
    ("M4 role and identity keys lifted too", [(FA, PATHS, PATHS[:-1] + ', "target-aria", "name", "role-name"}')], [STORE], r"--- FAIL"),
    ("M5 the lift laid over the caller's birth patch", [(FA, "\t\t\t\tpatch = form.Merge(lifted, patch)", "\t\t\t\tpatch = form.Merge(patch, lifted)")], [STORE], r"--- FAIL"),
    ("M6 no resident board never refuses", [(FA, "\t\t\treturn nil, ErrParentNotDurable\n\t\t}\n\t\treturn nil, nil", "\t\t\treturn nil, nil\n\t\t}\n\t\treturn nil, nil")], [STORE], r"--- FAIL"),
    ("M7 the runtime sandbox keys not lifted", [(FA, PATHS, 'var residentAuthorityPaths = []string{"system"}')], [STORE], r"--- FAIL"),
    ("M8 form.create from a live form skips the lift", [(XB, "\t\tlift, err := b.authorityAtFork(parent, 0, b.residentForm(parent))", "\t\tlift, err := b.authorityAtFork(parent, 0, nil)")], [STORE], r"--- FAIL"),
    ("B1 no live bound on a guest's interior fork", [NO_BELT], [RPC], r"--- FAIL: TestAGuestsInteriorFork"),
    ("B3 the live bound applied to the owner too", [(TH, "\t\t\tif !byOwner {\n\t\t\t\topts = append(opts, store.BoundBy(", "\t\t\tif true {\n\t\t\t\topts = append(opts, store.BoundBy(")], [RPC], r"--- FAIL: TestTheOwnersInteriorFork"),
    ("B4 a list keeps the cut's value instead of the intersection", [(LB, "\t\tout, _ := json.Marshal(both)\n\t\treturn out, true", "\t\treturn have, true")], [RPC], r"--- FAIL: TestAGuestsInteriorForkAtACutBeforeTheOwnerRemoved"),
    ("B6 a child policy walked leaf by leaf", [(LB, "\t\t\tif strings.HasPrefix(key, form.ChildPolicyKey+\".\") {\n\t\t\t\tkey = form.ChildPolicyKey\n\t\t\t}", "")], [RPC], r"--- FAIL: TestAGuestsInteriorForkTakesTheChildPolicyAsOneValue"),
    ("B7 the live bound walks a hand list", [(LB, "\t\t\tif w := form.WriterOf(key); w == form.WriterOwner || w == form.WriterLineage {", "\t\t\tif w := form.WriterOf(key); slices.Contains([]string{\"system.sandbox\", \"system.scopes\", \"system.grants.outfits\", \"system.tools\"}, key) && (w == form.WriterOwner || w == form.WriterLineage) {")], [RPC], r"--- FAIL: TestTheLiveBoundCovers"),
    ("B8 scopes intersected as strings", [(LB, "\t\tif key == form.ScopesKey && had && has && !form.NewValue(have).Equal(form.NewValue(now)) && h.angelus.Policies != nil {", "\t\tif false {")], [RPC], r"--- FAIL: TestAGuestsInteriorForkKeepsACutScopeTheLiveScopesCover"),
    ("B9 the bound reads the parent when it is built, not when applied", [(LB, "\treturn func(born form.Snapshot) (form.Patch, error) {\n\t\tlive, err := h.angelus.Backend.FormState(parent)\n\t\tif err != nil {\n\t\t\treturn form.Patch{}, err\n\t\t}", "\tlive, err := h.angelus.Backend.FormState(parent)\n\treturn func(born form.Snapshot) (form.Patch, error) {\n\t\tif err != nil {\n\t\t\treturn form.Patch{}, err\n\t\t}")], [RPC], r"--- FAIL: TestTheLiveBoundReadsTheParentWhenItIsApplied"),
    ("B10 a birth-chosen policy leaf skips the whole policy", [(LB, "\tfor k, v := range now {\n\t\tif !chosen[k] {", "\tfor k, v := range was {\n\t\tif !chosen[k] {")], [RPC], r"--- FAIL: TestAChildPolicyLeafTheBirthChose"),
    ("B5 the live sandbox never binds", [(LB, "\treturn key == \"system.sandbox\" && !liveHas", "\treturn key == \"system.sandbox\"")], [RPC], r"--- FAIL: TestAGuestsInteriorForkAtACutBeforeTheOwnerBoxed"),
    ("B2 the bound leaves lifetimes to a later write", [NO_LIFETIME_BOUND], [RPC], r"--- FAIL: TestAGuestsForkIsBoundInItsBirthRecord"),
]


def go_test(pkg, run):
    env = {k: v for k, v in os.environ.items() if k not in ("FIGARO_ARIA", "FIGARO_CALLER", "FIGARO_NO_BIND") and not k.startswith("HUSH_")}
    env["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=/nonexistent"
    env["TMPDIR"] = tempfile.mkdtemp(prefix="fam")
    r = subprocess.run(["go", "test", pkg, "-run", run, "-count=1"], cwd=REPO, env=env, capture_output=True, text=True)
    return r.stdout + r.stderr


baseline = go_test(*STORE) + go_test(*RPC)
if "--- FAIL" in baseline or "build failed" in baseline:
    print("BASELINE RED: fix the tree before judging mutants")
    print("\n".join(sorted(set(re.findall(r"--- FAIL: (\w+)", baseline)))))
    raise SystemExit(1)

for name, swaps, suites, killed_by in MUTANTS:
    saved = {}
    for path, old, new in swaps:
        f = os.path.join(REPO, path)
        text = saved.setdefault(f, open(f).read()) if f not in saved else open(f).read()
        assert text.count(old) == 1, (name, old)
        open(f, "w").write(text.replace(old, new))
    try:
        out = "".join(go_test(pkg, run) for pkg, run in suites)
    finally:
        for f, text in saved.items():
            open(f, "w").write(text)
    built = "build failed" not in out
    if killed_by is None:
        print(("EQUIVALENT " if built and "--- FAIL" not in out else "NOT EQUIVALENT ") + name, flush=True)
        continue
    killed = built and re.search(killed_by, out) is not None
    failed = sorted(set(re.findall(r"--- FAIL: (\w+)", out)))
    print(("KILLED " if killed else ("NO BUILD " if not built else "SURVIVED ")) + name + " :: " + ",".join(failed), flush=True)
