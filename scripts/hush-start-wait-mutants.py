#!/usr/bin/env python3
"""Revert each guard of the hush agent start's wait in turn and check a named test goes red.

    python3 scripts/hush-start-wait-mutants.py
"""
import os
import subprocess
import sys

AGENT = "internal/boot/hushagent.go"
WAIT = "internal/boot/hushwait_unix.go"
STOP = "internal/cli/hushagent.go"
RETIRE = "internal/boot/hushretire_unix.go"

MUTANTS = [
    ("W1 no retry once the holder lets go", AGENT, "\t}\n\treturn ensure()\n}", "\t}\n\treturn err\n}", "./internal/boot/", "TestAStartThatMeetsAHolderWaitsForItToLetGoAndTriesAgain"),
    ("W2 a start nobody holds the lock against is retried", AGENT, "\tcase !held:\n\t\treturn err\n", "\tcase false && !held:\n\t\treturn err\n", "./internal/boot/", "TestAFailedStartWithNoHolderIsNotWaitedOnOrRetried"),
    ("W3 a holder that never lets go does not fail the start", AGENT, "\tcase !settled:\n", "\tcase false:\n", "./internal/boot/", "TestAStartThatMeetsAHolderThatNeverLetsGoFailsNamingThePidAndTheLock"),
    ("W4 a holder that starts answering does not end the wait", WAIT, "if lockFree(f) || hushAgentAnswers(runtimeDir) {\n\t\t\treturn true, true, pid", "if lockFree(f) {\n\t\t\treturn true, true, pid", "./internal/boot/", "TestAHolderThatBindsDuringTheWaitEndsTheWait"),
    ("W5 an unlocked pid file counts as a holder", WAIT, "\tif lockFree(f) {\n\t\treturn false, true, \"\"\n\t}\n", "", "./internal/boot/", "TestAPidFileNobodyLocksIsNotWaitedOn"),
    ("W6 the start path signals a process (plain call)", WAIT, "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\treturn true", "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\tsyscall.Kill(0, 0)\n\treturn true", "./internal/cli/", "TestNothingThatStartsOrStopsAHushAgentSignalsAProcess"),
    ("W6b the start path signals a process (raw syscall)", WAIT, "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\treturn true", "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\tsyscall.RawSyscall(syscall.SYS_KILL, 0, 0, 0)\n\treturn true", "./internal/cli/", "TestNothingThatStartsOrStopsAHushAgentSignalsAProcess"),
    ("W6c stop signals a process through the cli helper", STOP, "\tdefault:\n\t\treturn sock, false, nil,", "\tdefault:\n\t\tkillPid(0, syscall.SIGTERM)\n\t\treturn sock, false, nil,", "./internal/cli/", "TestNothingThatStartsOrStopsAHushAgentSignalsAProcess"),
    ("W6d the wait imports syscall under another name", WAIT, ("\t\"syscall\"\n", "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\treturn true"), ("\t\"syscall\"\n\tsc \"syscall\"\n", "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\tsc.Kill(0, 0)\n\treturn true"), "./internal/cli/", "TestNothingThatStartsOrStopsAHushAgentSignalsAProcess"),
    ("W12 renewal starts the agent directly", AGENT, "return renewed, ensureHushReadyWith(ctx, h, lockedEnsure(h.EnsureReady))", "return renewed, h.EnsureReady()", "./internal/cli/", "TestEveryStartOfTheHushAgentGoesThroughTheOneEntryPoint"),
    ("W13 an old agent in a dir that is not ours is talked to", RETIRE, "\tif !dirIsOurs(oldDir) {", "\tif false {", "./internal/boot/", "TestAnOldAgentInADirWeDoNotOwnIsLeftAloneAndTheStartSaysSo"),
    ("W14 the old agent's owner is not checked", RETIRE, "\tcase uid != expectedPeerUID():", "\tcase uid < 0:", "./internal/boot/", "TestAnOldAgentRunByAnotherUserIsNotTalkedTo"),
    ("W19 an old agent of ours in an open dir is skipped", RETIRE, "\tif !dirIsOurs(oldDir) {", "\tif !dirIsOurs(oldDir) || func() bool { fi, _ := os.Lstat(oldDir); return fi.Mode().Perm()&0o077 != 0 }() {", "./internal/boot/", "TestOurOwnOldAgentInADirOthersCanReadIsStillAskedToShutDown"),
    ("W25 a refused dial drops the claim without waiting for the old agent's lock", RETIRE, "\tcase \"\", oldAgentGone:\n", "\tcase \"\":\n\tcase oldAgentGone:\n\t\tos.Remove(HushClaimPath())\n\t\treturn nil\n", "./internal/boot/", "TestARefusedDialDoesNotDropTheClaimWhileTheOldAgentStillHoldsItsLock|TestARefusedDialWaitsForTheOldAgentsLockAndThenStarts"),
    ("W30 a live holder on a refused dial is not reported as alive", RETIRE, "no longer answers on its socket but is still alive: it holds the lock of", "did not exit within 30s: it holds the lock of", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile"),
    ("W27 the refusal for a pid path that is not ours offers hush down", RETIRE, "once the agent has stopped, remove %s yourself", "stop it with `hush down` (%s)", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W29 the refusal for a pid path that is not ours drops the claim", RETIRE, "\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s:", "\tos.Remove(HushClaimPath())\n\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s:", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W15 a refusal over a live holder forgets the claim", RETIRE, "\tcase agentHeld:\n\t\tif refusedDial {", "\tcase agentHeld:\n\t\tos.Remove(HushClaimPath())\n\t\tif refusedDial {", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile"),
    ("W23 an unreadable pid file is blamed on the exit", RETIRE, "cannot be opened to check whether the agent still holds its lock", "did not exit within 30s", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfAPidFileWeCannotRead"),
    ("W35 the lock probe is not released", WAIT, "\tsyscall.Flock(int(f.Fd()), syscall.LOCK_UN)\n\treturn true", "\treturn true", "./internal/boot/", "TestTheProbeOfALockLeavesItFreeForTheAgentThatTakesItNext"),
    ("W37 the contents of a loose pid file are believed", WAIT, "\tif err != nil || fi.Mode().Perm()&0o077 != 0 {\n\t\treturn \"unknown\"", "\tif err != nil || fi.Mode().Perm()&0o077 != 0 && false {\n\t\treturn \"unknown\"", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile"),
    ("W39 a pid path is opened before it is known to be a regular file", WAIT, "!before.Mode().IsRegular() || !ok ||", "!ok ||", "./internal/boot/", "TestNothingIsOpenedBeforeThePidPathIsKnownToBeOurRegularFile"),
    ("W40 a socket is not named as one", RETIRE, "\t\treturn \"socket\"\n", "\t\treturn \"special file\"\n", "./internal/boot/", "TestAnyKindOfPidPathIsNamedByItsKind"),
    ("W41 a device is not named as one", RETIRE, "\t\treturn \"device\"\n", "\t\treturn \"special file\"\n", "./internal/boot/", "TestAnyKindOfPidPathIsNamedByItsKind"),
    ("W42 a path owned by us is described as someone else's", RETIRE, "\tcase owner == ownUID():\n", "\tcase false:\n", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W43 the owner is not checked before a pid path is opened", WAIT, "!ok || int(st.Uid) != ownUID() {\n\t\treturn nil, errNotOurPidFile\n\t}\n\tfd, err := openPidPath", "!ok || int(st.Uid) < 0 {\n\t\treturn nil, errNotOurPidFile\n\t}\n\tfd, err := openPidPath", "./internal/boot/", "TestNothingIsOpenedBeforeThePidPathIsKnownToBeOurRegularFile"),
    ("W44 figaro stop reads the pid file by path", STOP, "boot.HushAgentPidText(filepath.Dir(sock))", "func() string { b, _ := os.ReadFile(filepath.Join(filepath.Dir(sock), \"agent.pid\")); return string(b) }()", "./internal/cli/", "TestStopNeverOpensAFifoAtThePidPath"),
    ("W45 an unreadable pid file does not refuse before the shutdown is sent", RETIRE, "\tdefault:\n\t\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that cannot be opened", "\tdefault:\n\t\tpidFile = nil\n\t\t_ = fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that cannot be opened", "./internal/boot/", "TestAStartThatWillRefuseForAnUnreadablePidFileSendsTheOldAgentNothing"),
    ("W36 the wait leaks the pid file's descriptor", WAIT, "\tdefer f.Close()\n\treturn awaitLockOf(ctx, f, within)", "\treturn awaitLockOf(ctx, f, within)", "./internal/boot/", "TestNoCheckOfAPidFileLeaksADescriptor"),
    ("W38 the old agent is sent the shutdown before its pid path is checked", RETIRE, "\trefusedDial := status == oldAgentGone\n", "\trefusedDial := status == oldAgentGone\n\tif conn != nil {\n\t\taskToShutDown(conn)\n\t}\n", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W22 a refused shutdown removes the claim", RETIRE, "\t\tif refusal := askToShutDown(conn); refusal != \"\" {\n", "\t\tif refusal := askToShutDown(conn); refusal != \"\" {\n\t\t\tos.Remove(HushClaimPath())\n", "./internal/boot/", "TestAnOldAgentThatRefusesTheShutdownKeepsTheClaimAndRefusesTheStart"),
    ("W18 an old agent whose exit cannot be shown is taken for gone", WAIT, "\t\treturn \"unknown\", agentUnverifiable\n\t}\n\tdefer f.Close()\n\treturn awaitLockOf", "\t\treturn \"\", agentGone\n\t}\n\tdefer f.Close()\n\treturn awaitLockOf", "./internal/boot/", "TestWaitingForAnAgentWhosePidPathIsNotOurRegularFileIsUnverifiableNotGone"),
    ("M1 an agent outside the runtime dir is not asked to shut down", RETIRE, "if refusal := askToShutDown(conn); refusal != \"\" {", "if refusal := \"\"; refusal != \"\" {", "./internal/boot/", "TestAnAgentOutsideTheRuntimeDirIsAskedToShutDownThenTheStartProceeds"),
    ("M2 the start does not wait for the old agent to exit", RETIRE, "switch pid, state := awaitLockOf(ctx, pidFile, hushRetireWait); state {", "switch pid, state := \"\", agentGone; state {", "./internal/boot/", "TestAnAgentOutsideTheRuntimeDirIsAskedToShutDownThenTheStartProceeds"),
    ("W28 the retirement judges a loose pid file of ours as strictly as a private one", RETIRE, "pidFile, err := openPidFile(pidPath, false)", "pidFile, err := openPidFile(pidPath, true)", "./internal/boot/", "TestARefusedDialNeverStartsOverARealHolderOfALooseOwnPidFile"),
    ("W31 a non-regular pid path is not refused", RETIRE, "\tif kind == \"regular file\" && owner == ownUID() {\n\t\treturn nil\n\t}\n", "\treturn nil\n", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W32 the pid path's owner is not checked", RETIRE, "kind == \"regular file\" && owner == ownUID()", "kind == \"regular file\"", "./internal/boot/", "TestARegularPidFileOwnedBySomeoneElseIsRefusedByTheCheck"),
    ("W33 a symlink is followed", RETIRE, "fi, err := os.Lstat(pidPath)", "fi, err := os.Stat(pidPath)", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W34 the refusal removes the path", RETIRE, "\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s:", "\tos.Remove(pidPath)\n\treturn fmt.Errorf(\"an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s:", "./internal/boot/", "TestAPidPathThatIsNotOurRegularFileRefusesTheStartAndIsNeverTouched"),
    ("W20 a skipped old agent is not logged", RETIRE, "\t\tslog.Warn(\"an older hush agent's directory is not ours; leaving it alone\", \"dir\", oldDir)\n", "", "./internal/boot/", "TestAnOldAgentInADirWeDoNotOwnIsLeftAloneAndTheStartSaysSo"),
    ("W21 the check and the request use two connections", RETIRE, "\tconn.SetDeadline(time.Now().Add(5 * time.Second))\n", "\taddr := conn.RemoteAddr().String()\n\tconn.Close()\n\tconn, _ = net.DialTimeout(\"unix\", addr, time.Second)\n\tconn.SetDeadline(time.Now().Add(5 * time.Second))\n", "./internal/boot/", "TestTheCheckAndTheShutdownRequestShareOneConnection"),
    ("W24 the renewal wait opens the pid file by path", "internal/boot/hushagent_unix.go", "f, err := openOwnPidFile(pid)", "f, err := os.Open(pid)", "./internal/boot/", "TestTheRenewalWaitDoesNotBlockOnAFifoPidFile"),
    ("W16 a pid file is followed through a link", WAIT, "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "./internal/boot/", "TestAPathSwappedBetweenTheCheckAndTheOpenIsStillSafe"),
    ("W17 a pid file is opened blocking", WAIT, "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC", "syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC", "./internal/boot/", "TestAPathSwappedBetweenTheCheckAndTheOpenIsStillSafe"),
    ("W7 stop does not name the pid", STOP, "boot.HushAgentPidText(filepath.Dir(sock)), filepath.Join(", "\"unknown\", filepath.Join(", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W7b stop signals the agent that does not answer (round 1's behaviour)", STOP, "\tdefault:\n\t\treturn sock, false, nil,", "\tdefault:\n\t\tvar p int\n\t\tfmt.Sscanf(boot.HushAgentPidText(filepath.Dir(sock)), \"%d\", &p)\n\t\tsyscall.Kill(p, syscall.SIGTERM)\n\t\treturn sock, false, nil,", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W7c a stuck stop forgets the claim", STOP, "\t\tif !errors.Is(err, errHushAgentStuck) {\n\t\t\tos.Remove(boot.HushClaimPath())\n\t\t}\n", "\t\tos.Remove(boot.HushClaimPath())\n", "./internal/cli/", "TestRetireHushAgentNeverSignalsAnAgentThatDoesNotAnswerTheShutdown"),
    ("W8 the agent lock is held across the wait", AGENT, "\treturn ensureReadyAfterTheHolderLetsGo(ctx, ensure, runtimeDir, hushStartWait)\n", "\thushAgentMu.Lock()\n\tdefer hushAgentMu.Unlock()\n\treturn ensureReadyAfterTheHolderLetsGo(ctx, ensure, runtimeDir, hushStartWait)\n", "./internal/boot/", "TestTheAgentLockIsNotHeldWhileAStartWaitsForAHolder"),
    ("W9 the wait ignores its context", WAIT, "if time.Now().After(deadline) || ctx.Err() != nil {\n\t\t\treturn true, false, pid", "if time.Now().After(deadline) {\n\t\t\treturn true, false, pid", "./internal/boot/", "TestACancelledWaitStopsAtOnceAndSaysSo"),
    ("W11 the pid text reaches the error unfiltered", WAIT, "\tpid = digitsOnly(pidText(f))\n\tfor deadline", "\tpid = strings.TrimSpace(pidText(f))\n\tfor deadline", "./internal/boot/", "TestThePidInTheErrorIsOnlyDigits"),
    ("M3 an old agent that does not exit is not refused", RETIRE, "\tcase agentHeld:\n\t\tif refusedDial", "\tcase 99:\n\t\tif refusedDial", "./internal/boot/", "TestAnOldAgentThatIgnoresTheShutdownRefusesTheStartNamingIt"),
    ("M4 the agent in the runtime dir is shut down too", RETIRE, "if sock == \"\" || oldDir == filepath.Clean(runtimeDir) {", "if sock == \"\" {", "./internal/boot/", "TestAnAgentInTheRuntimeDirItselfIsLeftAlone"),
    ('W46 a refusal after the shutdown reads the pid text from the path again', RETIRE, 'func olderAgentRefusal(sock, runtimeDir, pid, why string) error {\n\toldDir := filepath.Dir(sock)\n', 'func olderAgentRefusal(sock, runtimeDir, pid, why string) error {\n\toldDir := filepath.Dir(sock)\n\tpid = HushAgentPidText(oldDir)\n', './internal/boot/', 'TestARefusalAfterTheShutdownNamesThePidOfTheFileItVerified'),
    ('W47 the wait after the shutdown follows the path, not the verified file', RETIRE, 'switch pid, state := awaitLockOf(ctx, pidFile, hushRetireWait); state {', 'switch pid, state := awaitHushAgentExit(ctx, oldDir, hushRetireWait); state {', './internal/boot/', 'TestAStartWaitsOnTheFileItVerifiedNotOnWhateverNowHoldsThePath'),
    ('W48 the owner is not checked again on the opened file', WAIT, '!ok || int(st.Uid) != ownUID() || (requirePrivate', '!ok || int(st.Uid) != int(st.Uid) || (requirePrivate', './internal/boot/', 'TestAPidFileWhoseOwnerChangesBetweenTheCheckAndTheOpenIsRefused'),
    ('W49 a foreign agent falls through to the pid path check', RETIRE, '"the agent at the old socket is not run by this user; leaving it alone", "socket", sock)\n\t\treturn nil\n', '"the agent at the old socket is not run by this user; leaving it alone", "socket", sock)\n', './internal/boot/', 'TestAForeignOldAgentWithANonRegularPidPathIsLeftAloneWithoutOpeningAnything'),
    ('W50 a refused shutdown names the pid read from the path', RETIRE, 'pidOfVerifiedFile(pidFile), refusal)', 'HushAgentPidText(oldDir), refusal)', './internal/boot/', 'TestARefusedShutdownNamesThePidOfTheFileTheStartVerified'),
    ('W51 a held lock after a refused dial names the pid read from the path', RETIRE, 'return olderAgentRefusal(sock, runtimeDir, pid, fmt.Sprintf("no longer answers', 'return olderAgentRefusal(sock, runtimeDir, HushAgentPidText(oldDir), fmt.Sprintf("no longer answers', './internal/boot/', 'TestAHeldLockAfterARefusedDialNamesThePidOfTheFileTheStartVerified'),
]

failed = False
only = sys.argv[1:]
root = subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True)
if root.returncode != 0 or os.path.realpath(root.stdout.strip()) != os.path.realpath(os.getcwd()):
    print("run this from the root of the git work tree: the scans in the cli tests find nothing elsewhere and the mutants would pass for free", file=sys.stderr)
    sys.exit(2)
known = {m[0].split()[0] for m in MUTANTS}
unknown = [n for n in only if n not in known]
if unknown:
    for n in unknown:
        print(f"{n}: ERROR (no such mutant)")
    sys.exit(1)
for name, path, old, new, pkg, test in MUTANTS:
    if only and name.split()[0] not in only:
        continue
    src = open(path).read()
    pairs = list(zip(old, new)) if isinstance(old, tuple) else [(old, new)]
    mutated, bad = src, False
    for o, n in pairs:
        if mutated.count(o) != 1:
            print(f"{name}: pattern found {mutated.count(o)} times in {path}", file=sys.stderr)
            bad = True
            break
        mutated = mutated.replace(o, n)
    if bad:
        failed = True
        continue
    open(path, "w").write(mutated)
    try:
        r = subprocess.run(
            ["env", "-u", "FIGARO_ARIA", "-u", "FIGARO_NO_BIND", "go", "test", pkg, "-run", "^" + test + "$", "-count=1"],
            capture_output=True, text=True,
        )
    finally:
        open(path, "w").write(src)
    out = r.stdout + r.stderr
    if r.returncode == 0:
        verdict = "SURVIVED"
    elif "[build failed]" in out or "[setup failed]" in out:
        verdict = "ERROR (did not compile)"
    else:
        verdict = "KILLED"
    if verdict != "KILLED":
        failed = True
    print(f"{name}: {verdict} by {test}")
sys.exit(1 if failed else 0)
