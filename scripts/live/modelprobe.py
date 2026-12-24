#!/usr/bin/env python3
"""Ask the newest model of every family, at every provider, and check the answer by rule.

No model judges another. Two turns on a fresh aria, in a daemon of its own:

  1. a sum only arithmetic settles      ANSWER: the number is in the reply
  2. a word that lies in a file         TOOL: the word is in the reply
     and turn 1's number again          REPLAY: the number is there too

and from the redacted wire dump, for the reasoning:

  ASKED  the request asks the provider for readable reasoning
  SENT   the response carries reasoning text
  SHOWN  figaro shows a thinking block

REASONING says it in a word: 'shown'; 'DROPPED', sent and not shown, and
'NOT ASKED' are figaro's fault and fail; 'withheld', asked and not sent, is the
provider's or the model's choice and passes.

A family in modelfamilies.toml is a pattern on the last part of a model's id.
At each provider its newest version is asked. 'skip' names what is left alone, a
provider or the beginning of a provider:model, and it holds for pairs given by
hand too. The daemon knows only the providers of the pairs it asks: a daemon
lists every provider it knows when it starts, and that is a request as well.

  scripts/live/modelprobe.py                      every family at every provider
  scripts/live/modelprobe.py --family grok,glm    some families
  scripts/live/modelprobe.py --provider copilot   one provider
  scripts/live/modelprobe.py copilot:grok-4.7     exactly these
  scripts/live/modelprobe.py --list               what would be asked

Exit 0: every model answered and passed. 1: one failed. 2: only quota or
sign-in stood in the way of the rest.
"""
import argparse
import concurrent.futures
import json
import os
import random
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import tomllib
from pathlib import Path

HERE = Path(__file__).resolve().parent
HOME = Path.home()

ASKED = {
    "responses": lambda b: bool((b.get("reasoning") or {}).get("summary")),
    "messages": lambda b: (b.get("thinking") or {}).get("type") in ("adaptive", "enabled"),
    "chat": lambda b: any(k in b for k in ("reasoning_effort", "reasoning", "thinking", "enable_thinking")),
    "gemini": lambda b: '"includeThoughts":true' in json.dumps(b, separators=(",", ":")),
}
SENT = re.compile(
    r'"reasoning_content"\s*:\s*"[^"]|"reasoning"\s*:\s*"[^"]|"reasoning_text"\s*:\s*"[^"]'
    r'|response\.reasoning_(?:summary_)?text\.delta|"thinking"\s*:\s*"[^"]|"thought"\s*:\s*true'
)
BLOCKED = (
    ("quota", re.compile(r"status 402|\(402\)|quota|insufficient|credit|billing", re.I)),
    ("sign-in", re.compile(r"status 40[13]|\(40[13]\)|sign-in expired|unauthori[sz]ed|no credential|provider login", re.I)),
    ("rate", re.compile(r"status 429|\(429\)|rate.?limit|overloaded|\b529\b", re.I)),
)


def version(model):
    return [float(n) for n in re.findall(r"\d+(?:\.\d+)?", model.rpartition("/")[2])]


def skipped(skip, provider, model):
    return any(f"{provider}:{model}".startswith(s) if ":" in s else provider == s for s in skip)


def discover(figaro, families, providers):
    out = subprocess.run([figaro, "models", "-j"], capture_output=True, text=True, check=True).stdout
    decoder, at, catalog = json.JSONDecoder(), 0, []
    while at < len(out):
        while at < len(out) and out[at].isspace():
            at += 1
        if at == len(out):
            break
        value, at = decoder.raw_decode(out, at)
        catalog += value if isinstance(value, list) else [value]
    cases = []
    for entry in catalog:
        if providers and entry["provider"] not in providers:
            continue
        for family in families:
            pattern = re.compile(family["match"])
            groups = {}
            for model in entry.get("models") or []:
                prefix, _, last = model["id"].rpartition("/")
                if pattern.match(last):
                    groups.setdefault(prefix, []).append(model["id"])
            for ids in groups.values():
                cases.append((family["name"], entry["provider"], max(ids, key=lambda m: (version(m), -len(m)))))
    return cases


class Daemon:
    def __init__(self, figaro, effort, timeout, options, cases):
        self.bin, self.effort, self.timeout, self.options = figaro, effort, timeout, options
        self.root = Path(tempfile.mkdtemp(prefix="figprobe.", dir="/var/tmp"))
        config = self.root / "config"
        source = Path(os.environ.get("FIGARO_CONFIG_DIR", HOME / ".config/figaro"))
        (config / "outfits").mkdir(parents=True)
        if (source / "hush").is_dir():
            shutil.copytree(source / "hush", config / "hush")
        (config / "providers").mkdir()
        for name in {provider for _, provider, _ in cases}:
            if (source / "providers" / f"{name}.toml").exists():
                shutil.copy(source / "providers" / f"{name}.toml", config / "providers")
            else:
                (config / "providers" / f"{name}.toml").touch(mode=0o600)
        kept, skip = [], False
        for line in (source / "config.toml").read_text().splitlines():
            if line.startswith("["):
                skip = bool(re.match(r"\[+(endpoint|troupe|authz|tools|telemetry)", line))
            if not skip and not line.startswith("default_outfit"):
                kept.append(line)
        (config / "config.toml").write_text('default_outfit = "probe"\n' + "\n".join(kept) + "\n")
        (config / "credo.md").write_text("You are a terse test agent. Do exactly what the message asks.\n")
        (self.root / "wire").mkdir()
        self.outfit("probe", *cases[0][1:])
        os.chmod(self.root, 0o700)
        for name in ("state", "rt"):
            (self.root / name).mkdir()
        signed_in = Path(os.environ.get("FIGARO_STATE_DIR", HOME / ".local/state/figaro")) / "oauth"
        if signed_in.is_dir():
            (self.root / "state/oauth").symlink_to(signed_in)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("FIGARO_")}
        self.env.update(
            FIGARO_STATE_DIR=str(self.root / "state"),
            FIGARO_RUNTIME_DIR=str(self.root / "rt"),
            FIGARO_CONFIG_DIR=str(config),
            FIGARO_CONFIG_BASE="",
        )

    def outfit(self, name, provider, model):
        lines = [
            "[system]",
            f"provider = {json.dumps(provider)}",
            f"model = {json.dumps(model)}",
            "max_tokens = 16000",
            f"thinking_effort = {json.dumps(self.effort)}",
            'credo = { fileName = "credo.md" }',
            *self.options,
            "[system.environment]",
            f"figaro_wire_dir = {json.dumps(str(self.root / 'wire'))}",
        ]
        (self.root / "config/outfits" / f"{name}.toml").write_text("\n".join(lines) + "\n")

    def run(self, *args, timeout=60):
        return subprocess.run([self.bin, *args], capture_output=True, text=True, env=self.env, cwd=self.root, timeout=timeout)

    def json(self, *args):
        done = self.run(*args)
        try:
            return json.loads(done.stdout)
        except ValueError:
            raise RuntimeError((done.stderr or done.stdout).strip()[:400]) from None

    def why(self, aria):
        last = ""
        for path in (self.root / "state").glob("*.jsonl"):
            for line in path.read_text(errors="replace").splitlines():
                if aria not in line or "turn failed" not in line:
                    continue
                for attr in json.loads(line).get("Attributes") or []:
                    if attr["Key"] == "reason":
                        last = str(attr["Value"]["Value"])
        return last

    def ask(self, aria, text):
        before = self.json("status", "--id", aria, "-j").get("message_count") or 0
        sent = self.run("send", "-f", "--id", aria, "--", text)
        if sent.returncode:
            raise RuntimeError(sent.stderr.strip()[:400])
        end = time.monotonic() + self.timeout
        while time.monotonic() < end:
            status = self.json("status", "--id", aria, "-j")
            if (status.get("message_count") or 0) > before and status.get("state") in ("idle", "dormant"):
                break
            if self.why(aria):
                break
            time.sleep(1)
        else:
            raise TimeoutError(f"no answer in {self.timeout} s")
        nodes = [n for part in self.json("show", "--id", aria, "-n", "1", "-j").get("parts") or [] for n in part.get("nodes") or []]
        said = " ".join(n.get("markdown") or "" for n in nodes if n["type"] == "prose" and n.get("role") == "output")
        return said, any(n["type"] == "thinking" and (n.get("markdown") or "").strip() for n in nodes), any(n["type"] == "tool" for n in nodes)

    def wire(self, aria):
        route, asked, sent = "-", False, False
        for path in sorted((self.root / "wire" / aria).glob("*.req.http")):
            raw = path.read_text(errors="replace").replace("\r\n", "\n")
            head, _, body = raw.partition("\n\n")
            line = head.split("\n", 1)[0]
            for name, key in (("responses", "/responses"), ("messages", "/messages"), ("chat", "/chat/completions"), ("gemini", "enerateContent")):
                if key in line:
                    route = name
            try:
                asked = asked or ASKED.get(route, lambda b: False)(json.loads(body))
            except ValueError:
                pass
            answer = Path(str(path).replace(".req.http", ".resp.http"))
            if answer.exists():
                sent = sent or bool(SENT.search(answer.read_text(errors="replace")))
        return route, asked, sent

    def close(self, keep):
        self.run("stop")
        shutil.rmtree(self.root / "config", ignore_errors=True)
        if keep:
            print(f"kept without its config: {self.root}", file=sys.stderr)
        else:
            shutil.rmtree(self.root, ignore_errors=True)


def probe(daemon, number, case):
    family, provider, model = case
    row = dict(family=family, provider=provider, model=model, reach="ok", route="-", answer=False, tool=False,
               replay=False, asked=False, sent=False, shown=False, seconds=0, why="")
    started, rng = time.monotonic(), random.Random()
    top = rng.randrange(700, 1400)
    total = sum(1 for n in range(1, top + 1) if (n % 3 == 0 or n % 5 == 0) and n % 7)
    word = "".join(rng.choices("bcdfghjkmnpqrstvwxz", k=10))
    (daemon.root / f"word{number}").write_text(word + "\n")
    aria = ""
    try:
        daemon.outfit(f"m{number}", provider, model)
        aria = daemon.json("new", "-j", "-O", f"m{number}")["aria_id"]
        said, shown, _ = daemon.ask(aria, f"How many integers from 1 to {top} are divisible by 3 or by 5, but not by 7? Work it out without any tool, then reply with the number alone.")
        row["answer"], row["shown"] = str(total) in said.replace(",", ""), shown
        if not said.strip() and not daemon.why(aria):
            row["why"] = "the turn ended without a word"
        if said.strip():
            said, shown, called = daemon.ask(aria, f"Use the bash tool to run: cat {daemon.root}/word{number}\nThen reply with the word it prints, a space, and the number of your last answer.")
            row["tool"], row["replay"], row["shown"] = called and word in said, str(total) in said.replace(",", ""), row["shown"] or shown
    except (RuntimeError, TimeoutError, subprocess.TimeoutExpired, KeyError) as err:
        row["why"] = str(err)
    if aria:
        row["route"], row["asked"], row["sent"] = daemon.wire(aria)
        row["why"] = daemon.why(aria) or row["why"]
        row["aria"] = aria
    if row["why"]:
        row["reach"] = next((name for name, pattern in BLOCKED if pattern.search(row["why"])), "error")
    row["seconds"] = round(time.monotonic() - started)
    return row


def reasoning(row):
    if row["shown"]:
        return "shown"
    if row["sent"]:
        return "DROPPED"
    return "withheld" if row["asked"] else "NOT ASKED"


def passed(row):
    return row["reach"] == "ok" and row["answer"] and row["tool"] and row["replay"] and reasoning(row) in ("shown", "withheld")


def table(rows):
    def mark(value):
        return "yes" if value else "NO"
    lines = [("FAMILY", "PROVIDER", "MODEL", "ROUTE", "REACH", "ANSWER", "TOOL", "REPLAY", "REASONING", "SEC", "WHY")]
    for r in rows:
        checks = [mark(r[k]) for k in ("answer", "tool", "replay")] + [reasoning(r)] if r["reach"] == "ok" else ["-"] * 4
        if r["reach"] != "ok" and r["route"] != "-" and not r["asked"]:
            checks[3] = "NOT ASKED"
        lines.append((r["family"], r["provider"], r["model"], r["route"], r["reach"], *checks, str(r["seconds"]), re.sub(r"\s+", " ", r["why"])[:150]))
    widths = [max(len(line[i]) for line in lines) for i in range(len(lines[0]) - 1)]
    return "\n".join("  ".join([*(cell.ljust(w) for cell, w in zip(line, widths)), line[-1]]).rstrip() for line in lines)


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("case", nargs="*", metavar="provider:model")
    p.add_argument("--family", default="")
    p.add_argument("--provider", default="")
    p.add_argument("--families", default=str(HERE / "modelfamilies.toml"))
    p.add_argument("--figaro", default=shutil.which("figaro"))
    p.add_argument("--effort", default="medium")
    p.add_argument("--option", action="append", default=[], help="a line more for [system], e.g. 'reasoning_summary = \"auto\"'")
    p.add_argument("--jobs", type=int, default=4)
    p.add_argument("--timeout", type=int, default=240)
    p.add_argument("--json", help="write the rows to this file too")
    p.add_argument("--list", action="store_true")
    p.add_argument("--keep", action="store_true", help="keep store and wire dump")
    a = p.parse_args()

    table_of = tomllib.loads(Path(a.families).read_text())
    families, skip = table_of["family"], set(table_of.get("skip", []))
    wanted = set(filter(None, a.family.split(",")))
    if wanted - {f["name"] for f in families}:
        p.error(f"no such family: {', '.join(sorted(wanted - {f['name'] for f in families}))}")
    if a.case:
        cases = [("-", *c.split(":", 1)) for c in a.case]
        if held := [c for c in cases if skipped(skip, *c[1:])]:
            p.error("left alone by 'skip': " + ", ".join(f"{pr}:{m}" for _, pr, m in held))
    else:
        cases = discover(a.figaro, [f for f in families if not wanted or f["name"] in wanted], set(filter(None, a.provider.split(","))))
        cases = [c for c in cases if not skipped(skip, *c[1:])]
    if a.list or not cases:
        print("\n".join(f"{f:9} {pr}:{m}" for f, pr, m in cases) or "no model matches")
        return 0 if cases else 1

    daemon = Daemon(a.figaro, a.effort, a.timeout, a.option, cases)

    def stopped(number, _):
        daemon.close(keep=False)
        os._exit(128 + number)

    for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(number, stopped)
    try:
        daemon.json("new", "-j")
        with concurrent.futures.ThreadPoolExecutor(a.jobs) as pool:
            rows = list(pool.map(lambda c: probe(daemon, *c), enumerate(cases)))
    finally:
        daemon.close(a.keep)
    print(table(rows))
    if a.json:
        Path(a.json).write_text("".join(json.dumps(r) + "\n" for r in rows))
    failed = [r for r in rows if not passed(r)]
    if not failed:
        return 0
    return 2 if all(r["reach"] in ("quota", "sign-in", "rate") for r in failed) else 1


if __name__ == "__main__":
    sys.exit(main())
