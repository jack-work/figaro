import os
import re
import subprocess

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
F = os.path.join(REPO, "internal/angelus/arias_form.go")

def swap(a, b):
    def f(s):
        assert a in s, a
        return s.replace(a, b, 1)
    return f

tick_shared_old = """		h.placeSharedBut(nil)
		h.deriveArias(shared)"""
tick_shared_after = """		h.deriveArias(shared)
		h.placeSharedBut(nil)"""
tick_own_old = """		h.evictChangedMembers(w)
		if w.isShared() {
			sharedLive = true
			continue
		}
		h.placeArias(w)
		h.deriveArias(w.current())"""
tick_own_after = """		if w.isShared() {
			h.evictChangedMembers(w)
			sharedLive = true
			continue
		}
		h.placeArias(w)
		h.deriveArias(w.current())
		h.evictChangedMembers(w)"""

MUTANTS = [
    ("M1 rebuild/follow: own watch not rechecked", swap("\th.evictChangedMembers(w)\n\th.refreshShared(w.wantsGlobalForms())", "\th.refreshShared(w.wantsGlobalForms())"),
     "TestANarrowedMemberIsNotPushedARowWhenAFigaroOfItsOldScopesOpens|TestAFollowClosesOutAMemberOfItsWatchWhoseScopesChanged"),
    ("M2 rebuild/follow: own watch not placed", swap("\th.refreshShared(w.wantsGlobalForms())\n\th.placeArias(w)\n", "\th.refreshShared(w.wantsGlobalForms())\n"),
     "TestAFollowJoinsTheListItsCallerMayReadNow|TestAReaderThatCannotReadEveryRowIsNeverServedTheSharedList"),
    ("M3 rebuild: other shared watches not placed", swap("\t\th.placeSharedBut(w)\n", ""),
     "TestAFollowerOfTheSharedListIsNotPushedARowItCannotRead"),
    ("M4 placeSharedBut: members not rechecked", swap("\t\t\th.evictChangedMembers(o)\n", ""),
     "TestAFollowerWhoseScopesNarrowedIsNotPushedARowItLost"),
    ("M5 tick: shared watches not placed (placeSharedBut(nil) removed)", swap("\t\th.placeSharedBut(nil)\n", ""),
     "TestTheTickClosesAFollowerOutBeforeItPushesARowItCannotRead|TestAFigaroThatLosesARowLeavesTheSharedList"),
    ("M6 tick: shared placed after the shared derive", swap(tick_shared_old, tick_shared_after),
     "TestTheTickClosesAFollowerOutBeforeItPushesARowItCannotRead"),
    ("M7 tick: members rechecked after the own-list derive", swap(tick_own_old, tick_own_after),
     "TestTheTickClosesANarrowedMemberOutBeforeItMovesItsOwnList"),
    ("M8 follow: joins a dropped watch (currency check removed)", swap("\tif a.watches[w.key] != w || w.generation != h.policyGeneration() {", "\tif false {"),
     "TestAFollowWhoseWatchWasDroppedJoinsTheCurrentOne"),
    ("M10 swap: the prelist thrown away, relisted under the lock", swap("\t\tswapped := pre != nil && journaled &&", "\t\tswapped := false && pre != nil && journaled &&"),
     "TestUnderChurnTheTicksRelistLandsWithoutListingUnderTheLock"),
    ("M11 swap: changes made while it was built not replayed", swap("\t\tif swapped {\n\t\t\th.replayShared(journal, pre.live, live)\n\t\t}\n", ""),
     "TestTheTicksRelistDoesNotRewindARowAnOpenPatchedIn|TestUnderChurnTheTicksRelistLandsWithoutListingUnderTheLock"),
    ("M9 tick: policy generation check removed", swap("\t\tif w.generation != generation {", "\t\tif false && w.generation != generation {"),
     "TestAPolicyReloadClosesTheOldViewsSoFollowersReopen"),
]

orig = open(F).read()
results = []
try:
    for name, mut, tests in MUTANTS:
        open(F, "w").write(mut(orig))
        env = dict(os.environ)
        env.pop("FIGARO_ARIA", None)
        env.pop("FIGARO_NO_BIND", None)
        r = subprocess.run(["go", "test", "./internal/angelus", "-run", tests, "-count=1"], cwd=REPO, env=env, capture_output=True, text=True)
        killed = r.returncode != 0 and "FAIL" in r.stdout + r.stderr and "build failed" not in r.stdout + r.stderr
        failed = sorted(set(re.findall(r"--- FAIL: (\w+)", r.stdout)))
        results.append((name, tests, killed, failed))
        print(("KILLED " if killed else "SURVIVED ") + name + " :: " + ",".join(failed), flush=True)
finally:
    open(F, "w").write(orig)
