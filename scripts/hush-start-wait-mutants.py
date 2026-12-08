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
    ("W13 an old agent in a dir that is not ours is talked to", RETIRE, "\tif !dirIsOurs(oldDir) {", "\tif false {", "./internal/boot/", "TestAnOldAgentInADirWeDoNotOwnIsLeftAloneAndTheStartSaysSo"),
    ("W14 the old agent's owner is not checked", RETIRE, "\tcase uid != expectedPeerUID():", "\tcase false:", "./internal/boot/", "TestAnOldAgentRunByAnotherUserIsNotTalkedTo"),
    ("W19 an old agent of ours in an open dir is skipped", RETIRE, "\tif !dirIsOurs(oldDir) {", "\tif !dirIsOurs(oldDir) || func() bool { fi, _ := os.Lstat(oldDir); return fi.Mode().Perm()&0o077 != 0 }() {", "./internal/boot/", "TestOurOwnOldAgentInADirOthersCanReadIsStillAskedToShutDown"),
    ("W25 a refused dial drops the claim without waiting for the old agent's lock", RETIRE, "\tcase \"\", oldAgentGone:\n", "\tcase \"\":\n\tcase oldAgentGone:\n\t\tos.Remove(HushClaimPath())\n\t\treturn nil\n", "./internal/boot/", "TestARefusedDialDoesNotDropTheClaimWhileTheOldAgentStillHoldsItsLock|TestARefusedDialWaitsForTheOldAgentsLockAndThenStarts"),
    ("W28 a refused dial treats a loose pid file of ours as gone while it is held", WAIT, "\tf, err := openPidFile(pidPath, false)\n\tif errors.Is(err, os.ErrNotExist) {\n\t\treturn \"\", agentGone\n\t}\n\tif err != nil {\n\t\treturn \"unknown\", agentUnverifiable\n\t}\n\tdefer f.Close()\n", "\tf, err := openPidFile(pidPath, true)\n\tif errors.Is(err, os.ErrNotExist) {\n\t\treturn \"\", agentGone\n\t}\n\tif err != nil {\n\t\treturn \"unknown\", agentUnverifiable\n\t}\n\tdefer f.Close()\n", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile|TestAnAcceptedShutdownWithALoosePidFileOfOursWaitsForTheLockAndThenProceeds"),
    ("W30 a live holder on a refused dial is not reported as alive", RETIRE, "no longer answers on its socket but is still alive: it holds the lock of", "did not exit within 30s: it holds the lock of", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile"),
    ("W27 the refusal for a pid path that is not ours offers hush down", RETIRE, "once the agent has stopped, remove %s yourself", "stop it with `hush down` (%s)", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W29 the refusal for a pid path that is not ours drops the claim", RETIRE, "\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s:", "\tos.Remove(HushClaimPath())\n\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s:", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W15 a refusal over a live holder forgets the claim", RETIRE, "\tcase agentHeld:\n\t\tif refusedDial {", "\tcase agentHeld:\n\t\tos.Remove(HushClaimPath())\n\t\tif refusedDial {", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile"),
    ("W23 an unreadable pid file is blamed on the exit", RETIRE, "cannot be opened to check whether the agent still holds its lock", "did not exit within 30s", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfAPidFileWeCannotRead"),
    ("W35 the lock probe is not released", WAIT, "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\treturn true", "\treturn true", "./internal/boot/", "TestTheProbeOfALockLeavesItFreeForTheAgentThatTakesItNext"),
    ("W36 the wait leaks the pid file's descriptor", WAIT, "\tdefer f.Close()\n\tfor deadline := time.Now().Add(within); ; {\n\t\tif lockFree(f) {\n\t\t\treturn \"\", agentGone", "\tfor deadline := time.Now().Add(within); ; {\n\t\tif lockFree(f) {\n\t\t\treturn \"\", agentGone", "./internal/boot/", "TestNoCheckOfAPidFileLeaksADescriptor"),
    ("W37 the contents of a loose pid file are believed", WAIT, "\tif err != nil || fi.Mode().Perm()&0o077 != 0 {\n\t\treturn \"unknown\"", "\tif err != nil {\n\t\treturn \"unknown\"", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile"),
    ("W38 the old agent is sent the shutdown before the pid path is checked", RETIRE, "\tif err := refuseAPidPathThatIsNotOurRegularFile(sock, runtimeDir, filepath.Join(oldDir, \"agent.pid\")); err != nil {\n\t\treturn err\n\t}\n\trefusal := shutDownOldAgent(sock)\n\trefusedDial := refusal == oldAgentGone\n", "\trefusal := shutDownOldAgent(sock)\n\trefusedDial := refusal == oldAgentGone\n\tif err := refuseAPidPathThatIsNotOurRegularFile(sock, runtimeDir, filepath.Join(oldDir, \"agent.pid\")); err != nil {\n\t\treturn err\n\t}\n", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W39 a pid path is opened before it is known to be a regular file", WAIT, "!before.Mode().IsRegular() || !ok ||", "!ok ||", "./internal/boot/", "TestNothingIsOpenedBeforeThePidPathIsKnownToBeOurRegularFile"),
    ("W40 a socket is not named as one", RETIRE, "\t\treturn \"socket\"\n", "\t\treturn \"special file\"\n", "./internal/boot/", "TestAnyKindOfPidPathIsNamedByItsKind"),
    ("W41 a device is not named as one", RETIRE, "\t\treturn \"device\"\n", "\t\treturn \"special file\"\n", "./internal/boot/", "TestAnyKindOfPidPathIsNamedByItsKind"),
    ("W42 a path owned by us is described as someone else's", RETIRE, "\tcase owner == ownUID():\n", "\tcase false:\n", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W31 a non-regular pid path is not refused", RETIRE, "\tif kind == \"regular file\" && owner == ownUID() {\n\t\treturn nil\n\t}\n", "\treturn nil\n", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W32 the pid path's owner is not checked", RETIRE, "kind == \"regular file\" && owner == ownUID()", "kind == \"regular file\"", "./internal/boot/", "TestARegularPidFileOwnedBySomeoneElseIsRefusedByTheCheck"),
    ("W33 a symlink is followed", RETIRE, "fi, err := os.Lstat(pidPath)", "fi, err := os.Stat(pidPath)", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W34 the refusal removes the path", RETIRE, "\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s:", "\tos.Remove(pidPath)\n\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s:", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W20 a skipped old agent is not logged", RETIRE, "\t\tslog.Warn(\"an older hush agent's directory is not ours; leaving it alone\", \"dir\", oldDir)\n", "", "./internal/boot/", "TestAnOldAgentInADirWeDoNotOwnIsLeftAloneAndTheStartSaysSo"),
    ("W21 the check and the request use two connections", RETIRE, "\tconn.SetDeadline(time.Now().Add(5 * time.Second))\n", "\tconn.Close()\n\tconn, _ = net.DialTimeout(\"unix\", sock, time.Second)\n\tconn.SetDeadline(time.Now().Add(5 * time.Second))\n", "./internal/boot/", "TestTheCheckAndTheShutdownRequestShareOneConnection"),
    ("W22 a refused shutdown removes the claim", RETIRE, "\tdefault:\n\t\treturn olderAgentRefusal(sock, runtimeDir, refusal)", "\tdefault:\n\t\tos.Remove(HushClaimPath())\n\t\treturn olderAgentRefusal(sock, runtimeDir, refusal)", "./internal/boot/", "TestAnOldAgentThatRefusesTheShutdownKeepsTheClaimAndRefusesTheStart"),
    ("W24 the renewal wait opens the pid file by path", "internal/boot/hushagent_unix.go", "f, err := openOwnPidFile(pid)", "f, err := os.Open(pid)", "./internal/boot/", "TestTheRenewalWaitDoesNotBlockOnAFifoPidFile"),
    ("W16 a pid file is followed through a link", WAIT, "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "./internal/boot/", "TestAPathSwappedBetweenTheCheckAndTheOpenIsStillSafe"),
    ("W17 a pid file is opened blocking", WAIT, "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC", "./internal/boot/", "TestAPathSwappedBetweenTheCheckAndTheOpenIsStillSafe"),
    ("W18 an old agent whose exit cannot be shown is taken for gone", WAIT, "\tif err != nil {\n\t\treturn \"unknown\", agentUnverifiable\n\t}\n\tdefer f.Close()\n\tfor deadline", "\tif err != nil {\n\t\treturn \"\", agentGone\n\t}\n\tdefer f.Close()\n\tfor deadline", "./internal/boot/", "TestWaitingForAnAgentWhosePidPathIsNotOurRegularFileIsUnverifiableNotGone"),
    ("W7 stop does not name the pid", STOP, "boot.HushAgentPidText(filepath.Dir(sock)), filepath.Join(", "\"unknown\", filepath.Join(", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W7b stop signals the agent that does not answer (round 1's behaviour)", STOP, "\tdefault:\n\t\treturn sock, false, nil,", "\tdefault:\n\t\tvar p int\n\t\tfmt.Sscanf(boot.HushAgentPidText(filepath.Dir(sock)), \"%d\", &p)\n\t\tsyscall.Kill(p, syscall.SIGTERM)\n\t\treturn sock, false, nil,", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W7c a stuck stop forgets the claim", STOP, "\t\tif !errors.Is(err, errHushAgentStuck) {\n\t\t\tos.Remove(boot.HushClaimPath())\n\t\t}\n", "\t\tos.Remove(boot.HushClaimPath())\n", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W8 the agent lock is held across the wait", AGENT, "\treturn ensureReadyAfterTheHolderLetsGo(ctx, ensure, runtimeDir, hushStartWait)\n", "\thushAgentMu.Lock()\n\tdefer hushAgentMu.Unlock()\n\treturn ensureReadyAfterTheHolderLetsGo(ctx, ensure, runtimeDir, hushStartWait)\n", "./internal/boot/", "TestTheAgentLockIsNotHeldWhileAStartWaitsForAHolder"),
    ("W9 the wait ignores its context", WAIT, "if time.Now().After(deadline) || ctx.Err() != nil {\n\t\t\treturn true, false, pid", "if time.Now().After(deadline) {\n\t\t\treturn true, false, pid", "./internal/boot/", "TestACancelledWaitStopsAtOnceAndSaysSo"),
    ("W11 the pid text reaches the error unfiltered", WAIT, "\tpid = digitsOnly(pidText(f))\n\tfor deadline", "\tpid = strings.TrimSpace(pidText(f))\n\tfor deadline", "./internal/boot/", "TestThePidInTheErrorIsOnlyDigits"),
    ("M1 an agent outside the runtime dir is not asked to shut down", RETIRE, "\trefusal := shutDownOldAgent(sock)\n", "\trefusal := \"\"\n", "./internal/boot/", "TestAnAgentOutsideTheRuntimeDirIsAskedToShutDownThenTheStartProceeds"),
    ("M2 the start does not wait for the old agent to exit", RETIRE, "\tswitch pid, state := awaitHushAgentExit(ctx, oldDir, hushRetireWait); state {", "\tswitch pid, state := \"\", agentGone; state {", "./internal/boot/", "TestAnAgentOutsideTheRuntimeDirIsAskedToShutDownThenTheStartProceeds"),
    ("M3 an old agent that does not exit is not refused", RETIRE, "\tcase agentHeld:\n\t\tif refusedDial", "\tcase 99:\n\t\tif refusedDial", "./internal/boot/", "TestAnOldAgentThatIgnoresTheShutdownRefusesTheStartNamingIt"),
    ("M4 the agent in the runtime dir is shut down too", RETIRE, "if sock == \"\" || oldDir == filepath.Clean(runtimeDir) {", "if sock == \"\" {", "./internal/boot/", "TestAnAgentInTheRuntimeDirItselfIsLeftAlone"),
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
