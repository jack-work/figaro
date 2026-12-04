#!/usr/bin/env python3
import fcntl, json, os, pty, select, struct, sys, termios, threading, time


def winsz(fd, cols, rows):
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))


def cpu_ms(pid):
    f = open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()
    return (int(f[11]) + int(f[12])) * 10


def main():
    out, interval_ms, full_w, split_w, rows, roundtrips, nwidths = sys.argv[1:8]
    sep = sys.argv.index("--")
    widths = [int(w) for w in sys.argv[8:sep]]
    cmd = sys.argv[sep + 1:]
    interval, full_w, split_w, rows, roundtrips = float(interval_ms) / 1000, int(full_w), int(split_w), int(rows), int(roundtrips)
    pid, fd = pty.fork()
    if pid == 0:
        os.environ["TERM"] = "xterm-256color"
        os.execvp(cmd[0], cmd)
    winsz(fd, full_w, rows)
    os.kill(pid, 28)
    stop = threading.Event()

    seen = bytearray()

    def drain():
        while not stop.is_set():
            r, _, _ = select.select([fd], [], [], 0.2)
            if r:
                try:
                    b = os.read(fd, 65536)
                    if not b:
                        return
                    for q, a in ((b"\x1b]11;?", b"\x1b]11;rgb:0000/0000/0000\x1b\\"), (b"\x1b]10;?", b"\x1b]10;rgb:ffff/ffff/ffff\x1b\\"), (b"\x1b[6n", b"\x1b[1;1R"), (b"\x1b[c", b"\x1b[?62;c"), (b"\x1b[?u", b"\x1b[?0u")):
                        for _ in range(b.count(q)):
                            os.write(fd, a)
                    if len(seen) < 4096:
                        seen.extend(b[:4096 - len(seen)])
                except OSError:
                    return

    t = threading.Thread(target=drain, daemon=True)
    t.start()
    time.sleep(5)
    c0 = cpu_ms(pid)
    start = time.monotonic()
    stamps = []
    for i, w in enumerate(widths):
        due = start + i * interval
        delay = due - time.monotonic()
        if delay > 0:
            time.sleep(delay)
        stamps.append(time.monotonic())
        winsz(fd, w, rows)
    storm_end = time.monotonic()
    time.sleep(2.5)
    c1 = cpu_ms(pid)
    toggles = []
    for _ in range(roundtrips):
        a = cpu_ms(pid)
        winsz(fd, split_w, rows)
        time.sleep(0.7)
        b = cpu_ms(pid)
        winsz(fd, full_w, rows)
        time.sleep(0.7)
        toggles.append([b - a, cpu_ms(pid) - b])
    rss = 0
    for line in open(f"/proc/{pid}/status"):
        if line.startswith("VmHWM"):
            rss = int(line.split()[1])
    gaps = sorted((b - a) * 1000 for a, b in zip(stamps, stamps[1:]))
    open(out + ".out", "wb").write(bytes(seen))
    json.dump({"storm_cpu_ms": c1 - c0, "drive_gap_ms_p50": gaps[len(gaps) // 2] if gaps else None,
               "drive_gap_ms_max": gaps[-1] if gaps else None, "storm_start_ns": int(time.time_ns() - (time.monotonic() - start) * 1e9),
               "storm_end_ns": int(time.time_ns() - (time.monotonic() - storm_end) * 1e9), "peak_rss_kb": rss, "toggle_cpu_ms": toggles}, open(out, "w"))
    stop.set()
    try:
        os.kill(pid, 15)
    except OSError:
        pass


main()
