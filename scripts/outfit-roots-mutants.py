#!/usr/bin/env python3
import pathlib, subprocess, sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
MUTANTS = [
    ("K1 depth cap off by one", "figwal/disk/inherit.go", "byRef = depth < MaxInheritDepth", "byRef = depth <= MaxInheritDepth",
     "./figwal/disk", "TestNoReadResolvesMoreThanTheDepthCap"),
    ("K2 inherited state segment not pinned", "figwal/disk/inherit.go", "func (l *Log) holdsInheritedState(first, last uint64) bool {\n", "func (l *Log) holdsInheritedState(first, last uint64) bool {\n\treturn false\n",
     "./figwal/xwal", "TestADetachedForkKeepsTheStateItInheritedByReference"),
    ("K3 reference ignored on read", "figwal/disk/inherit.go", "\tif !l.inheritsAt(s.BaseIndex()) {\n\t\treturn s.Header(), nil", "\tif true {\n\t\treturn s.Header(), nil",
     "./figwal/disk", "TestAForkThatInheritsByReferenceReadsWhatACopyReads"),
    ("K4 conversion skips the equality check", "figwal/disk/inherit.go", "return plan, same(full, resolved), nil", "return plan, true, nil",
     "./figwal/disk", "TestAWatermarkThatDiffersFromItsParentsStateStaysACopy"),
    ("K5 birth writes the whole dress", "internal/store/xwal_store.go", "\tpatch = changesFromInherited(x, patch)\n", "",
     "./internal/store", "TestABirthWritesOnlyWhatItChangesOfItsInheritedForm"),
    ("K6 collector ignores edits", "internal/store/default_form_collect.go", "|| v != rec.BirthVersion ", "",
     "./internal/store", "TestASupersededDefaultFormGoesWhenNothingIsBornFromIt"),
    ("K7 old flat store not restamped", "figwal/xwal/trunks.go", "\tif flatWithoutInheritance(man.Layout) {", "\tif false && flatWithoutInheritance(man.Layout) {",
     "./figwal/xwal", "TestAFlatStoreFromBeforeInheritanceOpensAndIsRefusedByTheBuildThatWroteIt"),
    ("K8 placeholder is the full watermark", "figwal/disk/log.go", "\t\tif l.inheritsAt(baseIndex) {\n\t\t\theader = []byte(`{}`)\n\t\t}\n", "",
     "./figwal/disk", "TestAForkThatInheritsByReferenceWritesNoWatermarkOfItsOwn"),
    ("K9 conversion applies without checking its plan", "figwal/disk/inherit.go", "\tif !l.inheritPlanHolds(plan) {", "\tif false && !l.inheritPlanHolds(plan) {",
     "./figwal/disk", "TestAConversionPlannedWhileAWriteLandsLeavesTheForkACopyThatReadsTheSame"),
    ("K10 plan ignores a rotation", "figwal/disk/inherit.go", " || len(l.sealed) != plan.sealed", "",
     "./figwal/disk", "TestAConversionPlannedOnASealedSegmentDeclinesWhenTheLogMovesUnderIt"),
    ("K11 a write does not warm the header", "figwal/disk/log.go", "\tl.warmInherited()\n\tl.mu.Lock()", "\tl.mu.Lock()",
     "./figwal/disk", "TestAWriteThatRotatesOutOfAnInheritingSegmentResolvesTheParentBeforeItsLock"),
    ("K12 a header read does not warm the header", "figwal/disk/log.go", "(header []byte, base uint64, err error) {\n\tl.warmInherited()\n", "(header []byte, base uint64, err error) {\n",
     "./figwal/disk", "TestAnInheritedHeaderIsResolvedWithoutHoldingTheForksLock"),
    ("K13 the log plans a conversion under its write lock", "figwal/log/log.go", "\tplan, ok, err := l.inner.PlanInheritOwnWatermark(same)\n", "\tl.wmu.Lock()\n\tplan, ok, err := l.inner.PlanInheritOwnWatermark(same)\n\tl.wmu.Unlock()\n",
     "./figwal/log", "TestAWriteThroughTheLogIsNotHeldBehindAConversionResolvingItsParent"),
    ("K14 the pass reads the topology before the cut lock", "figwal/xwal/inherit.go", "\tt.cutMu.Lock()\n\tdefer t.cutMu.Unlock()\n\tend, err := t.beginTrackedRead()\n\tif err != nil {\n\t\treturn 0, false, err\n\t}\n\tdefer end()\n", "\tend, err := t.beginTrackedRead()\n\tif err != nil {\n\t\treturn 0, false, err\n\t}\n\tdefer end()\n\tt.cutMu.Lock()\n\tdefer t.cutMu.Unlock()\n",
     "./figwal/xwal", "TestTheInheritPassTakesTheCutLockBeforeTheTopologyRead"),
    ("K15 a missing fork point is read as no reference", "figwal/disk/inherit.go", "\tif s == nil {\n\t\treturn 0, ErrNotFound\n\t}", "\tif s == nil {\n\t\treturn 0, nil\n\t}",
     "./figwal/disk", "TestAForkPointTheParentNoLongerHoldsIsRefusedWhetherTheForkInheritsByReferenceOrByCopy"),
]

def run(pkg, test):
    return subprocess.run(["go", "test", pkg, "-run", "^" + test + "$", "-count=1"], cwd=ROOT, capture_output=True, text=True)

failed = 0
for name, rel, old, new, pkg, test in MUTANTS:
    path = ROOT / rel
    src = path.read_text()
    if src.count(old) != 1:
        print(f"{name}: pattern matches {src.count(old)} times", flush=True)
        failed += 1
        continue
    if run(pkg, test).returncode != 0:
        print(f"{name}: test red before mutation", flush=True)
        failed += 1
        continue
    path.write_text(src.replace(old, new))
    try:
        r = run(pkg, test)
    finally:
        path.write_text(src)
    state = "KILLED" if r.returncode != 0 else "SURVIVED"
    if state == "SURVIVED":
        failed += 1
    print(f"{name}: {state} ({test})", flush=True)
sys.exit(1 if failed else 0)
