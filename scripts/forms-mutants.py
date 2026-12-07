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
     "./internal/store", "ReconciledStudier|HistoryPolicy|FirstReconcile|StartIsZero"),
    ("F3 unreadable index reads as no studiers", "internal/store/retain.go",
     "\tif err != nil {\n\t\treturn 0, true\n\t}\n\tif need",
     "\tif err != nil {\n\t\tix = StudyIndex{}\n\t}\n\tif need",
     "./internal/store", "UnreadableIndex|CannotBeRebuilt"),
    ("F4 reconcile adds a studier at 0", "internal/store/study_index.go",
     "s[bare] = StudyEntry{From: b.studyStart(id, sourceID(b, source))}",
     "s[bare] = StudyEntry{From: 0}",
     "./internal/store", "ReconciledStudier|SweepAdds"),
    ("H1 delete never keeps a husk", "internal/store/husk.go",
     "\t\tif b.studied(t) {\n\t\t\treturn taken\n\t\t}",
     "\t\tif false && b.studied(t) {\n\t\t\treturn taken\n\t\t}",
     "./internal/store", "Husk|DeleteMid|Recursive"),
    ("H2 husk collected while studied", "internal/store/husk.go",
     "if b.studied(id) || len(b.store.tree.DeleteSet(id)) > 1 {",
     "if len(b.store.tree.DeleteSet(id)) > 1 {",
     "./internal/store", "ForkAfterTheDelete|Husk"),
    ("H3 drop releases at once", "internal/store/study.go",
     "Changed: true}, b.dropStudy(sourceFormID, observerID)",
     "Changed: true}, b.releaseStudy(sourceFormID, observerID)",
     "./internal/store ./internal/formdelta", "DropLeaves|RecordReadAfter"),
    ("U1 rows read by channel LT", "internal/formdelta/formdelta.go",
     "for _, e := range store.StudyRowsBetween(log, first-1, last) {",
     "rows, _ := log.ReadPage(first, last+1, int(last-first+1))\n\tfor _, e := range rows {",
     "./internal/formdelta ./internal/figaro", "Folded|Retranslation|EarlyPageOfALongLog"),
    ("U2 racing first writes not serialized", "internal/store/xwal_backend.go",
     "\tif _, ok := log.Lookup(lt); ok {\n\t\treturn nil\n\t}\n\t_, err = log.Append",
     "\t_, err = log.Append",
     "./internal/formdelta", "Concurrent|OneStudyRow"),
    ("U3 a failed fold caches an empty row", "internal/formdelta/formdelta.go",
     "if advanced && readable && (i > 0 || !seed.zero()) {",
     "if advanced && (i > 0 || !seed.zero()) {",
     "./internal/formdelta", "RecordReadAfter|Survive"),
    ("M1 fold removes librettos before keeping their windows", "internal/store/librettos_out.go",
     "\t\t\tif err := b.materializeLegacyUI(); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n",
     "",
     "./internal/store", "Compacted"),
    ("M2 old stamps not mapped", "internal/store/librettos_out.go",
     "\tif found {\n\t\treturn pairs[i].Source\n\t}",
     "\tif found {\n\t\treturn v\n\t}",
     "./internal/store", "LibrettosFold"),
    ("R1 retranslation ignores kept rows", "internal/provider/deriver.go",
     "if ps, elided, cached := windows.StudyWindow(d.lastStudyLT[fid], entry.LT, fid); cached {",
     "if ps, elided, cached := windows.StudyWindow(d.lastStudyLT[fid], entry.LT, fid); false && cached {",
     "./internal/figaro", "Retranslation"),
]

def run(pkgs, pattern):
    env = {k: v for k, v in os.environ.items() if k not in ("FIGARO_ARIA", "FIGARO_NO_BIND", "FIGARO_NO_SELF_SPAWN")}
    env["FIGARO_RUNTIME_DIR"] = subprocess.check_output(["mktemp", "-d"], text=True).strip()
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
    rows.append((name, "KILLED" if rc != 0 else "SURVIVED"))
    print(name, rows[-1][1], flush=True)

print("\n| mutant | result |\n|---|---|")
for name, res in rows:
    print("| %s | %s |" % (name, res))
sys.exit(1 if any(r[1] != "KILLED" for r in rows) else 0)
