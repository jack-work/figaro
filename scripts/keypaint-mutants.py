#!/usr/bin/env python3
"""Revert each guard of the slow-key report in turn and check a named test goes red.

    python3 scripts/keypaint-mutants.py
"""
import subprocess
import sys

MUTANTS = [
    ("K1 no report", "internal/cli/keypaint.go", "\t\tw.report()\n", "", "TestASlowKeySaysWhatItWaitedOn"),
    ("K2 every key reported", "internal/cli/keypaint.go", "if d > slowKey {", "if d >= 0 {", "TestAQuickKeyReportsNothing"),
    ("K3 fill not counted", "internal/cli/keypaint.go", "{ k.fillSpent += d }", "{}", "TestASlowKeySaysWhatItWaitedOn"),
    ("K4 held frames not counted", "internal/cli/keypaint.go", "\tif k.owed() {\n\t\tk.refused++\n\t}\n", "", "TestASlowKeyCountsTheFramesThatWereHeldBack"),
    ("K5 input not measured", "internal/cli/keypaint.go", "slowest.handled.Sub(slowest.read)", "0", "TestASlowKeySaysWhatItWaitedOn"),
    ("K6 answering frame not counted", "internal/cli/keypaint.go", "\t\t\trender += at.Sub(k.frameAt)\n\t\t\tframes++\n", "\t\t\trender += at.Sub(k.frameAt)\n", "TestASlowKeySaysWhatItWaitedOn"),
    ("K7 fill charged from before the read", "internal/cli/livelog_bridge.go", "\tt.tr.keys.fillMark = t.tr.keys.fillSpent\n", "", "TestRowsFilledBeforeAKeyWasReadAreNotChargedToIt"),
]

env = None
failed = False
for name, path, old, new, test in MUTANTS:
    src = open(path).read()
    if src.count(old) != 1:
        print(f"{name}: pattern found {src.count(old)} times in {path}", file=sys.stderr)
        failed = True
        continue
    open(path, "w").write(src.replace(old, new))
    try:
        r = subprocess.run(
            ["env", "-u", "FIGARO_ARIA", "-u", "FIGARO_NO_BIND", "go", "test", "./internal/cli/", "-run", "^" + test + "$", "-count=1"],
            capture_output=True, text=True,
        )
    finally:
        open(path, "w").write(src)
    verdict = "KILLED" if r.returncode != 0 else "SURVIVED"
    if verdict == "SURVIVED":
        failed = True
    print(f"{name}: {verdict} by {test}")
sys.exit(1 if failed else 0)
