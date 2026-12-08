#!/usr/bin/env python3
"""Revert each guard of the hush agent start's wait in turn and check a named test goes red.

    python3 scripts/hush-start-wait-mutants.py
"""
import subprocess
import sys

AGENT = "internal/boot/hushagent.go"
WAIT = "internal/boot/hushwait_unix.go"
STOP = "internal/cli/hushagent.go"
RETIRE = "internal/boot/hushretire_unix.go"

MUTANTS = [
    ("W1 no retry once the holder lets go", AGENT, "\t}\n\treturn ensure()\n}", "\t}\n\treturn err\n}", "./internal/boot/", "TestAStartThatMeetsAHolderWaitsForItToLetGoAndTriesAgain"),
    ("W2 a start nobody holds the lock against is retried", AGENT, "\tcase !held:\n\t\treturn err\n", "", "./internal/boot/", "TestAFailedStartWithNoHolderIsNotWaitedOnOrRetried"),
    ("W3 a holder that never lets go does not fail the start", AGENT, "\tcase !settled:\n", "\tcase false:\n", "./internal/boot/", "TestAStartThatMeetsAHolderThatNeverLetsGoFailsNamingThePidAndTheLock"),
    ("W4 a holder that starts answering does not end the wait", WAIT, "if lockFree(f) || hushAgentAnswers(runtimeDir) {\n\t\t\treturn true, true, pid", "if lockFree(f) {\n\t\t\treturn true, true, pid", "./internal/boot/", "TestAHolderThatBindsDuringTheWaitEndsTheWait"),
    ("W5 an unlocked pid file counts as a holder", WAIT, "\tif lockFree(f) {\n\t\treturn false, true, \"\"\n\t}\n", "", "./internal/boot/", "TestAPidFileNobodyLocksIsNotWaitedOn"),
    ("W6 the start path signals a process (plain call)", WAIT, "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\treturn true", "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\tsyscall.Kill(0, 0)\n\treturn true", "./internal/cli/", "TestNothingThatStartsOrStopsAHushAgentSignalsAProcess"),
    ("W6b the start path signals a process (raw syscall)", WAIT, "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\treturn true", "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\tsyscall.RawSyscall(syscall.SYS_KILL, 0, 0, 0)\n\treturn true", "./internal/cli/", "TestNothingThatStartsOrStopsAHushAgentSignalsAProcess"),
    ("W6c stop signals a process through the cli helper", STOP, "\tdefault:\n\t\treturn sock, false, nil,", "\tdefault:\n\t\tkillPid(0, syscall.SIGTERM)\n\t\treturn sock, false, nil,", "./internal/cli/", "TestNothingThatStartsOrStopsAHushAgentSignalsAProcess"),
    ("W6d the wait imports syscall under another name", WAIT, "\t\"syscall\"\n", "\tsc \"syscall\"\n", "./internal/cli/", "TestNothingThatStartsOrStopsAHushAgentSignalsAProcess"),
    ("W12 renewal starts the agent directly", AGENT, "return renewed, ensureHushReadyWith(ctx, h, lockedEnsure(h.EnsureReady))", "return renewed, h.EnsureReady()", "./internal/cli/", "TestEveryStartOfTheHushAgentGoesThroughTheOneEntryPoint"),
    ("W13 the old agent's dir is not checked", RETIRE, " || !ownedPrivateDir(oldDir)", "", "./internal/boot/", "TestAnOldDirOthersCanWriteIsNeitherTalkedToNorTrusted"),
    ("W14 the old agent's owner is not checked", RETIRE, " || !agentIsRunByUs(sock)", "", "./internal/boot/", "TestAnOldAgentRunByAnotherUserIsNotTalkedTo"),
    ("W15 a refused retirement forgets the claim", RETIRE, "\t\treturn olderAgentRefusal(sock, runtimeDir, fmt.Sprintf(", "\t\tos.Remove(HushClaimPath())\n\t\treturn olderAgentRefusal(sock, runtimeDir, fmt.Sprintf(", "./internal/boot/", "TestARefusedRetirementKeepsTheClaimAndStartsNothing"),
    ("W16 a pid file is followed through a link", WAIT, "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "./internal/boot/", "TestAPidFileIsOpenedOnlyWhenItIsRegularOursAndPrivate"),
    ("W17 a pid file is opened blocking", WAIT, "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC", "./internal/boot/", "TestAPidFileIsOpenedOnlyWhenItIsRegularOursAndPrivate"),
    ("W18 an old agent whose exit cannot be shown is taken for gone", WAIT, "\tif err != nil {\n\t\treturn \"unknown\", true\n\t}\n\tdefer f.Close()\n\tfor deadline", "\tif err != nil {\n\t\treturn \"\", false\n\t}\n\tdefer f.Close()\n\tfor deadline", "./internal/boot/", "TestAnOldAgentWithAFifoPidFileRefusesTheStartInsteadOfHangingIt"),
    ("W7 stop does not name the pid", STOP, "boot.HushAgentPidText(filepath.Dir(sock)), filepath.Join(", "\"unknown\", filepath.Join(", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W7b stop signals the agent that does not answer (round 1's behaviour)", STOP, "\tdefault:\n\t\treturn sock, false, nil,", "\tdefault:\n\t\tvar p int\n\t\tfmt.Sscanf(boot.HushAgentPidText(filepath.Dir(sock)), \"%d\", &p)\n\t\tsyscall.Kill(p, syscall.SIGTERM)\n\t\treturn sock, false, nil,", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W7c a stuck stop forgets the claim", STOP, "\t\tif !errors.Is(err, errHushAgentStuck) {\n\t\t\tos.Remove(boot.HushClaimPath())\n\t\t}\n", "\t\tos.Remove(boot.HushClaimPath())\n", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W8 the agent lock is held across the wait", AGENT, "\treturn ensureReadyAfterTheHolderLetsGo(ctx, ensure, runtimeDir, hushStartWait)\n", "\thushAgentMu.Lock()\n\tdefer hushAgentMu.Unlock()\n\treturn ensureReadyAfterTheHolderLetsGo(ctx, ensure, runtimeDir, hushStartWait)\n", "./internal/boot/", "TestTheAgentLockIsNotHeldWhileAStartWaitsForAHolder"),
    ("W9 the wait ignores its context", WAIT, "if time.Now().After(deadline) || ctx.Err() != nil {\n\t\t\treturn true, false, pid", "if time.Now().After(deadline) {\n\t\t\treturn true, false, pid", "./internal/boot/", "TestACancelledWaitStopsAtOnceAndSaysSo"),
    ("W10 a fifo pid file is opened", WAIT, "\tif err != nil || !fi.Mode().IsRegular() {\n\t\treturn false, true, \"\"\n\t}\n\tf, err := os.Open(pidPath)\n\tif err != nil {\n\t\treturn false, true, \"\"\n\t}\n\tdefer f.Close()\n\tif lockFree(f) {", "\tf, err := os.Open(pidPath)\n\tif err != nil {\n\t\treturn false, true, \"\"\n\t}\n\tdefer f.Close()\n\tif lockFree(f) {", "./internal/boot/", "TestAPidFileThatIsAFifoIsNotOpenedOrWaitedOn"),
    ("W11 the pid text reaches the error unfiltered", WAIT, "\tpid = digitsOnly(string(raw))\n\tfor deadline", "\tpid = strings.TrimSpace(string(raw))\n\tfor deadline", "./internal/boot/", "TestThePidInTheErrorIsOnlyDigits"),
    ("M1 an agent outside the runtime dir is not asked to shut down", RETIRE, "\tif err := hushclient.NewWithSocket(sock).Shutdown(); err != nil && !dialRefused(err) {", "\tif err := error(nil); err != nil && !dialRefused(err) {", "./internal/boot/", "TestAnAgentOutsideTheRuntimeDirIsAskedToShutDownThenTheStartProceeds"),
    ("M2 the start does not wait for the old agent to exit", RETIRE, "\tif _, held := awaitHushAgentExit(ctx, oldDir, hushRetireWait); held {", "\tif held := false; held {", "./internal/boot/", "TestAnAgentOutsideTheRuntimeDirIsAskedToShutDownThenTheStartProceeds"),
    ("M3 an old agent that ignores the shutdown is not refused", RETIRE, "\tif _, held := awaitHushAgentExit(ctx, oldDir, hushRetireWait); held {", "\tif _, held := awaitHushAgentExit(ctx, oldDir, 0); false && held {", "./internal/boot/", "TestAnOldAgentThatIgnoresTheShutdownRefusesTheStartNamingIt"),
    ("M4 the agent in the runtime dir is shut down too", RETIRE, "oldDir == filepath.Clean(runtimeDir) || ", "", "./internal/boot/", "TestAnAgentInTheRuntimeDirItselfIsLeftAlone"),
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
