#!/usr/bin/env python3
"""Revert each guard of the hush agent start's wait in turn and check a named test goes red.

    python3 scripts/hush-start-wait-mutants.py
"""
import subprocess
import sys

AGENT = "internal/boot/hushagent.go"
WAIT = "internal/boot/hushwait_unix.go"
STOP = "internal/cli/hushagent.go"

MUTANTS = [
    ("W1 no retry once the holder lets go", AGENT, "\t}\n\treturn ensure()\n}", "\t}\n\treturn err\n}", "./internal/boot/", "TestAStartThatMeetsAHolderWaitsForItToLetGoAndTriesAgain"),
    ("W2 a start nobody holds the lock against is retried", AGENT, "\tcase !held:\n\t\treturn err\n", "", "./internal/boot/", "TestAFailedStartWithNoHolderIsNotWaitedOnOrRetried"),
    ("W3 a holder that never lets go does not fail the start", AGENT, "\tcase !settled:", "\tcase false:", "./internal/boot/", "TestAStartThatMeetsAHolderThatNeverLetsGoFailsNamingThePidAndTheLock"),
    ("W4 a holder that starts answering does not end the wait", WAIT, "if lockFree(f) || hushAgentAnswers(runtimeDir) {", "if lockFree(f) {", "./internal/boot/", "TestAHolderThatBindsDuringTheWaitEndsTheWait"),
    ("W5 an unlocked pid file counts as a holder", WAIT, "\tif lockFree(f) {\n\t\treturn false, true, \"\"\n\t}\n", "", "./internal/boot/", "TestAPidFileNobodyLocksIsNotWaitedOn"),
    ("W6 the start path signals a process", WAIT, "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\treturn true", "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\tsyscall.Kill(0, 0)\n\treturn true", "./internal/boot/", "TestNothingInTheHushStartPathSignalsAProcess"),
    ("W8 the agent lock is held across the wait", AGENT, "\treturn ensureReadyAfterTheHolderLetsGo(ensure, runtimeDir, hushStartWait)\n", "\thushAgentMu.Lock()\n\tdefer hushAgentMu.Unlock()\n\treturn ensureReadyAfterTheHolderLetsGo(ensure, runtimeDir, hushStartWait)\n", "./internal/boot/", "TestTheAgentLockIsNotHeldWhileAStartWaitsForAHolder"),
    ("W7 stop does not name the pid", STOP, "recordedHushAgentPid(sock), filepath.Join(", "\"unknown\", filepath.Join(", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
]

failed = False
for name, path, old, new, pkg, test in MUTANTS:
    src = open(path).read()
    if src.count(old) != 1:
        print(f"{name}: pattern found {src.count(old)} times in {path}", file=sys.stderr)
        failed = True
        continue
    open(path, "w").write(src.replace(old, new))
    try:
        r = subprocess.run(
            ["env", "-u", "FIGARO_ARIA", "-u", "FIGARO_NO_BIND", "go", "test", pkg, "-run", "^" + test + "$", "-count=1"],
            capture_output=True, text=True,
        )
    finally:
        open(path, "w").write(src)
    verdict = "KILLED" if r.returncode != 0 else "SURVIVED"
    if verdict == "SURVIVED":
        failed = True
    print(f"{name}: {verdict} by {test}")
sys.exit(1 if failed else 0)
