#!/usr/bin/env python3
import os, subprocess, sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
HEAVY = os.path.expanduser("~/.local/share/king-of-spain/heavy")

MUTANTS = [
    ("F1 retention ignores the study floor", "internal/store/retain.go",
     "if need, studied := ix.Floor(); studied && need < floor {",
     "if need, studied := ix.Floor(); false && studied && need < floor {",
     "./internal/store", "HistoryPolicy"),
    ("F2 a floor of 0 does not skip", "internal/store/retain.go",
     "\treturn floor, floor == 0\n}", "\treturn floor, false\n}",
     "./internal/store", "StartIsZero|HistoryPolicy"),
    ("F3 unreadable index reads as no studiers", "internal/store/retain.go",
     "\tif err != nil {\n\t\treturn 0, true\n\t}\n\tif need",
     "\tif err != nil {\n\t\tix = StudyIndex{}\n\t}\n\tif need",
     "./internal/store", "UnreadableIndex|CannotBeRebuilt"),
    ("F4 reconcile adds a studier at 0", "internal/store/study_index.go",
     "putStudyEntry(source, bare, StudyEntry{From: b.studyStart(id, sourceID(b, source))})",
     "putStudyEntry(source, bare, StudyEntry{From: 0})",
     "./internal/store", "ReconciledStudier|SweepAdds"),
    ("H1 delete never keeps a husk", "internal/store/hierarchy_engine.go",
     "if !huskKind(b.store.trunks.Kind(t)) || !owed(t) {",
     "if true {",
     "./internal/store", "Husk|DeleteMid|Recursive"),
    ("H2 a husk is collected while studied", "internal/store/husk.go",
     "\t\tif b.studied(id) {\n\t\t\treturn true\n\t\t}\n\t\tif declared == nil {",
     "\t\tif false {\n\t\t\treturn true\n\t\t}\n\t\tif declared == nil {",
     "./internal/store", "ForkAfterTheDelete|Husk"),
    ("H3 a husk is collected while a fork declares it", "internal/store/husk.go",
     "\t\treturn b.repinStudiers(id, \"\", declared[strings.TrimPrefix(id, \"@\")])",
     "\t\treturn b.repinStudiers(strings.TrimPrefix(id, \"@\"), \"\", nil)",
     "./internal/store", "HuskStaysWhileAForkDeclaresIt|HuskCollectorRepins"),
    ("H7 a delete decides husk-or-unlink from the index alone", "internal/store/hierarchy_engine.go",
     "\towed := e.b.studyOwed()\n",
     "\towed := e.b.studied\n",
     "./internal/store", "DeclaredButNotIndexed"),
    ("H4 a last release does not re-pin the declared studiers", "internal/store/study_index.go",
     "mine && len(ix.Studiers) == 1 {\n\t\tb.repinDeclared(source, studier)\n\t}\n",
     "mine && len(ix.Studiers) == 1 {\n\t}\n",
     "./internal/store", "ForksPin|PurgeKeeps"),
    ("K1 a stray entry is removed without re-reading the studier's declaration", "internal/store/study_index.go",
     "\tif b.studierDeclares(studier, source) {\n\t\treturn false, nil\n\t}\n\tif err := b.removeStudyEntry",
     "\tif err := b.removeStudyEntry",
     "./internal/store", "ScanMissedAFreshStudy"),
    ("K2 a study declared during the remove is not pinned again", "internal/store/study_index.go",
     "return !b.repinIfDeclared(source, studier), nil",
     "return true, nil",
     "./internal/store", "DeclaredWhileTheSweepRemoves"),
    ("K3 a settle does not re-read the declaration after its remove", "internal/store/study_index.go",
     "\tif err := b.releasePin(source, studier); err != nil {\n\t\treturn err\n\t}\n\tb.repinIfDeclared(source, studier)\n\treturn nil",
     "\treturn b.releasePin(source, studier)",
     "./internal/store", "DeclaredAgainWhileItsDropSettles"),
    ("K4 a release that empties the index does not re-pin the declared studiers", "internal/store/study_index.go",
     "\tif after, err := b.StudyIndexOf(source); err == nil && len(after.Studiers) == 0 {\n\t\tb.repinDeclared(source, studier)\n\t}\n",
     "",
     "./internal/store", "TwoReleasesAtOnce"),
    ("K5 a repeated study rewrites an entry it cannot read", "internal/store/study_index.go",
     "\t\treturn false, fmt.Errorf(\"%w: %s: %w\", ErrStudyIndexUnreadable, source, err)\n",
     "\t\treturn false, b.putStudyEntry(source, studier, StudyEntry{From: from})\n",
     "./internal/store", "RepeatedOverAnUnreadableEntry"),
    ("K6 a husk is matched by its id prefix", "internal/store/xwal_backend.go",
     "\tif b.buriedState.Load() == buriedNone {\n\t\treturn b.store.MatchID(prefix, limit)",
     "\tif true {\n\t\treturn b.store.MatchID(prefix, limit)",
     "./internal/store", "NotMatchedByItsIDPrefix"),
    ("K7 an unreadable studier's kept pins go unnamed", "internal/cli/doctor_quarantine.go",
     "\tif root == \"\" || e.Channel != store.FormChannel {",
     "\tif true || e.Channel != store.FormChannel {",
     "./internal/cli", "QuarantinedFormNamesTheStudyPins"),
    ("K8 a collector pass scans the bound forms once per husk", "internal/store/husk.go",
     "\towed := b.studyOwed()\n\tfor progress",
     "\towed := func(id string) bool { return b.studyOwed()(id) }\n\tfor progress",
     "./internal/store", "ScansTheBoundFormsOnce"),
    ("D1 a delete never marks the form going", "internal/store/hierarchy_engine.go",
     "\tmarked := e.b.markRemoving(id)\n\tdefer e.b.unmarkRemoving(marked)\n",
     "",
     "./internal/store", "LeavesNoDanglingStudy|NeverLeaveAGoneFormDeclared|KeepsTheHuskTheStudyIsOwed"),
    ("D2 a delete reads the studies before it marks the form going", "internal/store/hierarchy_engine.go",
     "\tmarked := e.b.markRemoving(id)\n\tdefer e.b.unmarkRemoving(marked)\n\te.b.atRemoveStage(id, \"marked\")\n\tset := e.b.huskSet(id, owed)\n",
     "\tset := e.b.huskSet(id, owed)\n\te.b.atRemoveStage(id, \"marked\")\n\tmarked := e.b.markRemoving(id)\n\tdefer e.b.unmarkRemoving(marked)\n",
     "./internal/store", "LeavesNoDanglingStudy|NeverLeaveAGoneFormDeclared|KeepsTheHuskTheStudyIsOwed"),
    ("D3 a study never checks the form is going", "internal/store/study.go",
     "\t\t\tif b.goneOrGoing(sourceFormID) {",
     "\t\t\tif false && b.goneOrGoing(sourceFormID) {",
     "./internal/store", "LeavesNoDanglingStudy|NeverLeaveAGoneFormDeclared|KeepsTheHuskTheStudyIsOwed"),
    ("D4 a study checks the form before it writes", "internal/store/study.go",
     '\t\tnext := append(append([]string(nil), studies...), sourceFormID)\n\t\tlanded, err := b.setStudies(observerID, next, studyKeysEdit{source: sourceFormID, keys: keys}, version)\n\t\tif err == nil {\n\t\t\tif _, err := b.retainStudy(sourceFormID, observerID, from); err != nil {\n\t\t\t\tslog.Warn("study: declared but not indexed; the next sweep indexes it",\n\t\t\t\t\t"aria", observerID, "form", sourceFormID, "err", err)\n\t\t\t}\n\t\t\tif hook := b.studyLanded; hook != nil {\n\t\t\t\thook(observerID, sourceFormID)\n\t\t\t}\n\t\t\tif b.goneOrGoing(sourceFormID) {\n\t\t\t\tb.withdrawStudy(observerID, sourceFormID)\n\t\t\t\treturn StudyDecl{}, fmt.Errorf("%s: no such form", sourceFormID)\n\t\t\t}\n\t\t\treturn StudyDecl{Studies: next, Version: landed, Changed: true}, nil\n',
     '\t\tif b.goneOrGoing(sourceFormID) {\n\t\t\treturn StudyDecl{}, fmt.Errorf("%s: no such form", sourceFormID)\n\t\t}\n\t\tnext := append(append([]string(nil), studies...), sourceFormID)\n\t\tlanded, err := b.setStudies(observerID, next, studyKeysEdit{source: sourceFormID, keys: keys}, version)\n\t\tif err == nil {\n\t\t\tif _, err := b.retainStudy(sourceFormID, observerID, from); err != nil {\n\t\t\t\tslog.Warn("study: declared but not indexed; the next sweep indexes it",\n\t\t\t\t\t"aria", observerID, "form", sourceFormID, "err", err)\n\t\t\t}\n\t\t\tif hook := b.studyLanded; hook != nil {\n\t\t\t\thook(observerID, sourceFormID)\n\t\t\t}\n\t\t\treturn StudyDecl{Studies: next, Version: landed, Changed: true}, nil\n',
     "./internal/store", "LeavesNoDanglingStudy|NeverLeaveAGoneFormDeclared|KeepsTheHuskTheStudyIsOwed"),
    ("D5 the going set is written in place, not swapped", "internal/store/husk.go",
     "\t\tif b.going.CompareAndSwap(old, &next) {\n\t\t\treturn\n\t\t}",
     "\t\tif old != nil {\n\t\t\tfor _, id := range ids {\n\t\t\t\t(*old)[id] += by\n\t\t\t}\n\t\t\treturn\n\t\t}\n\t\tif b.going.CompareAndSwap(old, &next) {\n\t\t\treturn\n\t\t}",
     "-race ./internal/store", "AtOnceLeaveNoDanglingStudy"),
    ("K9 a delete fails open on a studier it cannot read", "internal/store/husk.go",
     "\t\treturn b.repinStudiers(id, \"\", declared[strings.TrimPrefix(id, \"@\")]) || blind\n",
     "\t\treturn b.repinStudiers(id, \"\", declared[strings.TrimPrefix(id, \"@\")]) || blind && false\n",
     "./internal/store", "WhileAStudierCannotBeRead"),
    ("K10 legacy husks are collected from the index alone", "internal/store/librettos_out.go",
     "\t\tif owed(source) {",
     "\t\tif b.studied(source) {",
     "./internal/store", "LegacyHuskIsKept"),
    ("H5 a deleted role is not uncast", "internal/store/xwal_backend.go",
     "\tb.uncast(id)\n", "",
     "./internal/store", "DeletedRole"),
    ("H6 husks narrowed: everything in the set is kept", "internal/store/hierarchy_engine.go",
     "\t\tif keep[t] {\n\t\t\tcontinue\n\t\t}\n\t\tif err := b.store.removeLeaf",
     "\t\tif true {\n\t\t\tcontinue\n\t\t}\n\t\tif err := b.store.removeLeaf",
     "./internal/store", "HusksOnly"),
    ("S1 a study is declared but never indexed", "internal/store/study.go",
     "\t\t\tif _, err := b.retainStudy(sourceFormID, observerID, from); err != nil {\n\t\t\t\tslog.Warn(\"study: declared but not indexed",
     "\t\t\tif err := error(nil); err != nil {\n\t\t\t\tslog.Warn(\"study: declared but not indexed",
     "./internal/store", "EntersTheIndex|BetweenDeclare"),
    ("U1 rows read by channel LT", "internal/formdelta/formdelta.go",
     "for _, e := range store.StudyRowsBetween(log, first-1, last) {",
     "rows, _ := log.ReadPage(first, last+1, int(last-first+1))\n\tfor _, e := range rows {",
     "./internal/formdelta ./internal/figaro", "Folded|Retranslation|EarlyPageOfALongLog"),
    ("U2 a second write for a record appends a second row", "internal/store/xwal_backend.go",
     "\tinner.strict = ch == chanUI\n", "",
     "./internal/formdelta", "Concurrent|OneStudyRow"),
    ("U3 a record that could not be produced is still written", "internal/formdelta/formdelta.go",
     "\t\tif advanced && !readable {\n\t\t\tstopRows = true\n\t\t}",
     "\t\tif advanced && !readable {\n\t\t\treadable = true\n\t\t}",
     "./internal/formdelta", "RecordReadAfter|Survive|MissedAtSeal|Unproducible|NotProduced"),
    ("U4 a delivery does not heal earlier gaps", "internal/formdelta/formdelta.go",
     "\t\tfrom = min(from, sealed.StudySealedThrough(ariaID)+1)\n", "",
     "./internal/formdelta", "MissedAtSeal"),
    ("U5 a reader's page writes rows", "internal/formdelta/formdelta.go",
     "\t\tif heals && advanced && readable && !stopRows {",
     "\t\tif advanced && readable && !stopRows {",
     "./internal/formdelta", "ReaderPageAcrossAGap"),
    ("U6 a window of a form that is gone stalls delivery", "internal/formdelta/formdelta.go",
     "\t\treturn &studiedForm{gone: store.FormGone(err)}",
     "\t\treturn &studiedForm{gone: false && store.FormGone(err)}",
     "./internal/formdelta", "FormThatIsGone"),
    ("U7 a window cut below the floor stalls every later row", "internal/formdelta/formdelta.go",
     "\t\t\t\t\tif ok || sf.src.Cut(upTo) {",
     "\t\t\t\t\tif ok {",
     "./internal/formdelta", "CanNeverBeProduced"),
    ("U8 a seal does not remember how far it sealed", "internal/formdelta/formdelta.go",
     "\tif memo {\n\t\tsealed.MarkStudySealed(ariaID, e.LT)\n\t}\n",
     "",
     "./internal/formdelta", "ReadAConstantEach"),
    ("U9 a window unreadable too long stalls the rows for ever", "internal/formdelta/formdelta.go",
     "\tif !ok || stalls.NoteStudyStall(ariaID, stopAt) < studyStallBound {",
     "\tif !ok || true || stalls.NoteStudyStall(ariaID, stopAt) < studyStallBound {",
     "./internal/formdelta", "UnreadableTooLong"),
    ("U10 the first readable window after a marker is not rebaselined", "internal/formdelta/formdelta.go",
     "\t\t\towesRebase := ledger != nil && ledger.StudyRebaseOwed(ariaID, fid)",
     "\t\t\towesRebase := false && ledger != nil && ledger.StudyRebaseOwed(ariaID, fid)",
     "./internal/formdelta", "UnreadableTooLong"),
    ("U11 a gone form's resync row does not tell the removal", "internal/formdelta/formdelta.go",
     "\t\t\t\t\tdied = withForm(died, fid)\n",
     "",
     "./internal/formdelta", "GoneFormsResyncRowTellsTheRemoval"),
    ("R1 retranslation ignores kept rows", "internal/provider/deriver.go",
     "cached := windows.StudyWindow(d.lastStudyLT[fid], entry.LT, fid); cached {",
     "cached := windows.StudyWindow(d.lastStudyLT[fid], entry.LT, fid); false && cached {",
     "./internal/figaro", "Retranslation"),
    ("R2 a window below the floor re-baselines from an empty base", "internal/formdelta/formdelta.go",
     "\tview, ok := deliveredView(b, ariaID, fid, beforeLT)\n",
     "\t_, ok := deliveredView(b, ariaID, fid, beforeLT)\n\tview := form.Snapshot{}\n",
     "./internal/formdelta", "BelowTheFloor"),
    ("M1 fold removes librettos before keeping their windows", "internal/store/librettos_out.go",
     "\t\t\tif rep, err = b.materializeLegacyUI(); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", "",
     "./internal/store", "Compacted"),
    ("M2 old stamps not mapped", "internal/store/librettos_out.go",
     "return pairs[i].Source, true", "return v, true",
     "./internal/store", "LibrettosFold"),
    ("M3 an unmapped stamp is read as a version of the form", "internal/store/librettos_out.go",
     "return v, s.legacyNumbered[bare]", "return v, true",
     "./internal/store", "Swept|DecidesPerStudy"),
]


def run(pkgs, pattern):
    env = {k: v for k, v in os.environ.items() if k not in ("FIGARO_ARIA", "FIGARO_NO_BIND", "FIGARO_NO_SELF_SPAWN")}
    env["FIGARO_RUNTIME_DIR"] = subprocess.check_output(["mktemp", "-d"], text=True).strip()
    build = ["go", "test", "-count=1", "-run", "XXX"] + pkgs.split()
    if subprocess.run(build, cwd=ROOT, env=env, capture_output=True, text=True).returncode != 0:
        return None
    cmd = [HEAVY, "go", "test", "-count=1", "-run", pattern] + pkgs.split()
    return subprocess.run(cmd, cwd=ROOT, env=env, capture_output=True, text=True).returncode

rows = []
ONLY = os.environ.get("MUTANTS_ONLY", "")
for name, path, old, new, pkgs, pattern in MUTANTS:
    if ONLY and name.split()[0] not in ONLY.split(","):
        continue
    p = os.path.join(ROOT, path)
    src = open(p).read()
    if src.count(old) != 1:
        rows.append((name, "NOT APPLIED (pattern count %d)" % src.count(old)))
        continue
    open(p, "w").write(src.replace(old, new))
    try:
        rc = run(pkgs, pattern)
    finally:
        open(p, "w").write(src)
    rows.append((name, "DOES NOT COMPILE" if rc is None else "KILLED" if rc != 0 else "SURVIVED"))
    print(name, rows[-1][1], flush=True)

print("\n| mutant | result |\n|---|---|")
for name, res in rows:
    print("| %s | %s |" % (name, res))
sys.exit(1 if any(r[1] != "KILLED" for r in rows) else 0)
