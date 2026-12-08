#!/usr/bin/env python3
import os
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

MUTANTS = [
    ("R1 the key reuses system.studies, the old name of runtime.studies",
     "api/form/role_studies.go",
     'const RoleStudiesKey = "system.role_studies"',
     'const RoleStudiesKey = "system.studies"',
     "./api/form", "TestANormalizeLeavesARolesDeclaredStudiesAlone"),
    ("R2 an empty key list declares a study",
     "api/form/role_studies.go",
     "\tif len(keys) == 0 {\n\t\treturn false, nil, want(\"null or a non-empty list of keys\", raw)\n\t}\n",
     "",
     "./api/form", "TestAnEmptyKeyListIsNotAWholeFormStudy"),
    ("R3 any figaro writes a role's declared studies",
     "api/form/registry.go",
     "Managed apply may set it\", Writer: WriterOwner, Operator: true, Shape: ShapeRoleStudies()}",
     "Managed apply may set it\", Writer: WriterSelf, Operator: true, Shape: ShapeRoleStudies()}",
     "./api/form", "TestOnlyTheOwnerDeclaresARolesStudies"),
    ("R4 the caster's read decides, not the holder's",
     "internal/angelus/role_studies.go",
     "func (h *handlers) holderMayRead(holder string, d form.DeclaredStudy) string {\n",
     "func (h *handlers) holderMayRead(holder string, d form.DeclaredStudy) string {\n\treturn \"\"\n",
     "./internal/angelus", "TestARolesDeclaredStudyIsJudgedByTheHoldersReadNotTheCasters"),
    ("R5 a cast drops a study and re-studies it to change its globs",
     "internal/angelus/role_studies.go",
     "\tif err := h.studyManyAsHolder(holder, take); err != nil {",
     "\tfor _, s := range take {\n\t\t_, _ = h.studyForHub(holder, s.Form, nil, true)\n\t}\n\tif err := h.studyManyAsHolder(holder, take); err != nil {",
     "./internal/angelus", "TestACastWidensAStudyTheHolderAlreadyHasAndKeepsItsOwnGlobs"),
    ("R6 a cast elsewhere strips the old holder's role studies",
     "internal/angelus/study_hub.go",
     "\tres := rpc.CastResponse{RoleID: req.FormID}\n",
     "\tres := rpc.CastResponse{RoleID: req.FormID}\n\tif prev, err := b.FormState(req.FormID); err == nil {\n\t\tif t := prev.Lookup(\"target-aria\"); t != nil && *t != ariaID {\n\t\t\tif ds, _ := form.DeclaredStudies(prev); len(ds) > 0 {\n\t\t\t\tfor _, d := range ds {\n\t\t\t\t\t_, _ = h.studyForHub(*t, d.Form, nil, true)\n\t\t\t\t}\n\t\t\t}\n\t\t}\n\t}\n",
     "./internal/angelus", "TestARoleThatMovesAwayLeavesItsStudiesWithTheOldHolder"),
    ("R7 a succession strips the predecessor's role studies",
     "internal/angelus/study_hub.go",
     "\tres := rpc.CastResponse{RoleID: req.FormID}\n",
     "\tres := rpc.CastResponse{RoleID: req.FormID}\n\tif prev, err := b.FormState(req.FormID); err == nil {\n\t\tif t := prev.Lookup(\"target-aria\"); t != nil && *t != ariaID {\n\t\t\tif ds, _ := form.DeclaredStudies(prev); len(ds) > 0 {\n\t\t\t\tfor _, d := range ds {\n\t\t\t\t\t_, _ = h.studyForHub(*t, d.Form, nil, true)\n\t\t\t\t}\n\t\t\t}\n\t\t}\n\t}\n",
     "./internal/angelus", "TestASuccessorTakesTheRolesStudiesAndThePredecessorKeepsThem"),
    ("R8 succession does not apply the role's studies",
     "internal/angelus/succession.go",
     "\th.logRoleStudies(ctx, role, successor)\n\treturn nil\n",
     "\treturn nil\n",
     "./internal/angelus", "TestASuccessorTakesTheRolesStudiesAndThePredecessorKeepsThem"),
    ("R11 a cast reads the held globs, waits a scheduling jitter, then drops and writes their union back",
     "internal/angelus/role_studies.go",
     ["\t\ttake = append(take, store.StudySpec{Form: d.Form, Keys: d.Keys})",
      "\tif err := h.studyManyAsHolder(holder, take); err != nil {",
      "\t\"strings\"\n"],
     ["\t\ttake = append(take, store.StudySpec{Form: d.Form, Keys: append(form.StudyGlobs(hsnap, d.Form), d.Keys...)})",
      "\ttime.Sleep(time.Duration(rand.Intn(300)) * time.Millisecond)\n\tfor _, s := range take {\n\t\t_, _ = h.studyForHub(holder, s.Form, nil, true)\n\t}\n\tif err := h.studyManyAsHolder(holder, take); err != nil {",
      "\t\"strings\"\n\t\"time\"\n\t\"math/rand\"\n"],
     "./internal/angelus", "TestTwoRolesAppliedToOneHolderAtOnceLeaveBothGlobs"),
    ("R12 a cast writes the holder's form once per study",
     "internal/angelus/role_studies.go",
     "\tif err := h.studyManyAsHolder(holder, take); err != nil {",
     "\tfor _, s := range take[:len(take)-1] {\n\t\t_ = h.studyManyAsHolder(holder, []store.StudySpec{s})\n\t}\n\tif err := h.studyManyAsHolder(holder, take[len(take)-1:]); err != nil {",
     "./internal/angelus", "TestACastWritesTheHoldersFormOnceForAllTheRolesStudies"),
    ("R13 a batch keeps a study of a form a delete took while it landed",
     "internal/store/study_many.go",
     "\t\tif b.goneOrGoing(s.Form) {",
     "\t\tif false && b.goneOrGoing(s.Form) {",
     "./internal/store", "TestABatchOfStudiesRacingADeleteLeavesNoDanglingStudy"),
    ("R9 the daemon does not advertise role studies",
     "internal/angelus/capabilities.go",
     ", rpc.CapRoleStudies}",
     "}",
     "./internal/angelus", "TestTheDaemonSaysItAppliesRoleStudies"),
    ("R10 an old daemon's cast says nothing about unapplied studies",
     "internal/cli/cast_new.go",
     "\tif err != nil || len(declared) == 0 {\n\t\treturn nil\n\t}\n\treturn []string{",
     "\tif true {\n\t\treturn nil\n\t}\n\t_, _ = declared, err\n\treturn []string{",
     "./internal/cli", "TestAnOldDaemonsCastNamesTheRoleStudiesItDidNotApply"),
]


def run(pkg, test):
    env = dict(os.environ)
    for k in ("FIGARO_ARIA", "FIGARO_CALLER", "FIGARO_NO_BIND", "FIGARO_CONFIG_BASE", "FIGARO_CONFIG_DIR"):
        env.pop(k, None)
    r = subprocess.run(["go", "test", pkg, "-run", "^" + test + "$", "-count=1"], cwd=ROOT, env=env,
                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    return r.returncode == 0


def main():
    survived = []
    for name, path, old, new, pkg, test in MUTANTS:
        full = os.path.join(ROOT, path)
        src = open(full).read()
        olds, news = (old, new) if isinstance(old, list) else ([old], [new])
        if any(src.count(o) != 1 for o in olds):
            print(f"{name}: SITE NOT FOUND exactly once in {path}")
            survived.append(name)
            continue
        mutated = src
        for o, n in zip(olds, news):
            mutated = mutated.replace(o, n, 1)
        open(full, "w").write(mutated)
        try:
            ok = run(pkg, test)
        finally:
            open(full, "w").write(src)
        print(f"{name}: {'SURVIVED' if ok else 'KILLED'}")
        if ok:
            survived.append(name)
    print(f"{len(MUTANTS) - len(survived)}/{len(MUTANTS)} killed")
    sys.exit(1 if survived else 0)


if __name__ == "__main__":
    main()
