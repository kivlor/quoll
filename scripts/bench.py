#!/usr/bin/env python3
"""bench.py — quoll task benchmark.

Runs a fixed suite of small real coding tasks through ./quoll in clean
temp roots, grades each artifact + transcript, and records everything
needed to compare runs across quoll versions, tool changes, or models.

Usage:
  scripts/bench.py LABEL [--tasks a,b,c] [--seed N] [-- QUOLL_FLAGS...]

  LABEL          name for this run (files land in bench/results/<ts>-<LABEL>.json)
  --tasks        comma-separated subset (default: all)
  --seed         quoll -seed flag (default: quoll's own default)
  after --       any other quoll flags, e.g. -- -thinking=false

Baseline etiquette: prompts are deliberately bare (no tool-format hints),
because the point is to measure quoll+model as they are, and watch the
score move as tools and models improve.

Results: per-task dirs under /tmp/quoll-bench/<LABEL>/<task>/ keep the
artifact, stdout and transcript for inspection.
"""
import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
RUNTIME = 480  # seconds before a task is killed as a failure


# ---------------------------------------------------------------- graders
def artifact(root, suffix):
    for p in sorted(root.rglob(f"*{suffix}")):
        if ".quoll" not in p.parts:
            return p
    return None


def read_artifact(root, suffix):
    p = artifact(root, suffix)
    if p is None:
        return None
    return p.read_text(errors="replace")


def run_python(root, code, timeout=15):
    """Execute a snippet inside the task root; return (ok, output)."""
    try:
        r = subprocess.run(
            [sys.executable, "-c", code], cwd=root, capture_output=True,
            text=True, timeout=timeout,
        )
        return r.returncode == 0, (r.stdout + r.stderr).strip()[:200]
    except subprocess.TimeoutExpired:
        return False, "timeout executing generated code"


def stats_from_transcript(root):
    trans = sorted(root.glob(".quoll/*.jsonl"), reverse=True)
    if not trans:
        return {}
    msgs = [json.loads(l) for l in trans[0].read_text().splitlines() if l]
    tools = [m for m in msgs if m["role"] == "tool" and m.get("name") != "parse"]
    writes = [m for m in tools if m.get("name") == "write"]
    return {
        "transcript": str(trans[0]),
        "turns": sum(1 for m in msgs if m["role"] == "assistant"),
        "parse_errors": sum(1 for m in msgs if m["role"] == "tool" and m.get("name") == "parse"),
        "tool_calls": len(tools),
        "writes": len(writes),
        "ok_writes": sum(1 for m in writes if "error" not in (m.get("content") or "")),
    }


def daemon_engine():
    """The engine line from the newest daemon log, e.g. 'CUDA0 (...)'"""
    logs = sorted((Path.home() / ".quoll").glob("daemon-*.log"),
                   key=lambda p: p.stat().st_mtime)
    if logs:
        text = logs[-1].read_text(errors="replace")
        m = re.search(r"engine: ([^,)]+\))", text) or re.search(r"engine: ([^,)]+)", text)
        if m:
            return m.group(1).strip()
    return None


# ---------------------------------------------------------------- tasks
def chk_tictactoe(root, out, st):
    src = read_artifact(root, ".html")
    return [
        ("html artifact exists", src is not None),
        ("complete html document", bool(src) and "<html" in src.lower() and "</html>" in src.lower()),
        ("has javascript", bool(src) and "<script" in src.lower()),
        ("board has 9 cells", bool(src) and (
            len(re.findall(r'class="[^"]*cell', src)) >= 9
            or len(re.findall(r"<td", src)) >= 9
            or "repeat(3" in src
            or re.search(r"for\s*\(\s*\w+\s*=\s*0\s*;\s*\w+\s*<\s*9", src) is not None)),
        ("players X and O", bool(src) and "X" in src and "O" in src),
        ("win/draw logic", bool(re.search(r"win|draw|tie|full", src or "", re.I))),
    ]


def chk_fizzbuzz(root, out, st):
    want = ["1", "2", "Fizz", "4", "Buzz", "Fizz", "7", "8", "Fizz",
            "Buzz", "11", "Fizz", "13", "14", "FizzBuzz"]
    ok, res = run_python(root, (
        "import json, fizzbuzz\n"
        f"assert fizzbuzz.fizzbuzz(15) == {want!r}, fizzbuzz.fizzbuzz(15)\n"
    ))
    return [
        ("fizzbuzz.py exists", artifact(root, ".py") is not None),
        ("fizzbuzz(15) is correct", ok),
    ]


def chk_greet(root, out, st):
    ok, res = run_python(root, "import greet\nassert greet.greet('Ada') == 'Hello, Ada!', greet.greet('Ada')\n")
    return [
        ("greet('Ada') == 'Hello, Ada!'", ok),
    ]


def chk_findreport(root, out, st):
    return [
        ("names alpha.go", "alpha.go" in out),
        ("names beta.go", "beta.go" in out),
        ("no parse doom-loop", st.get("parse_errors", 999) < 10),
    ]


def chk_editpreserve(root, out, st):
    src = read_artifact(root, ".css")
    original = [l for l in STYLE_CSS.splitlines() if l.strip() and not l.strip().startswith("/*")]
    return [
        ("style.css exists", src is not None),
        ("dark theme comment added", bool(src) and "dark theme" in src.lower()),
        ("original rules untouched", bool(src) and all(l in src for l in original)),
    ]


def chk_prose(root, out, st):
    return [
        ("explains the copy", bool(re.search(r"copy|copies|backup", out, re.I))),
        ("names the notes dir", "notes" in out.lower()),
        ("script.sh untouched", (root / "script.sh").read_text() == SCRIPT_SH),
    ]


STYLE_CSS = """/* site styles */
body {
  font-family: Georgia, serif;
  margin: 2rem auto;
  max-width: 40rem;
}

h1 {
  color: rebeccapurple;
  letter-spacing: 0.02em;
}
"""

SCRIPT_SH = """#!/bin/sh
# back up the day's notes before anything else
mkdir -p backups
cp notes/*.txt backups/
echo "backup complete"
"""


def setup_greet(root):
    (root / "greet.py").write_text(
        'def greet(name):\n    return "Goodbye, " + name + "!"\n'
        "\n"
        "if __name__ == '__main__':\n"
        "    print(greet('world'))\n"
    )


def setup_findreport(root):
    (root / "notes").mkdir()
    (root / "src").mkdir()
    (root / "notes" / "ideas.txt").write_text("keep it small\n")
    (root / "src" / "alpha.go").write_text("package src\n\nfunc Alpha() int { return 1 }\n")
    (root / "src" / "beta.go").write_text("package src\n\nfunc Beta() int { return 2 }\n")
    (root / "src" / "README.md").write_text("# src\n\njust two files\n")


def setup_editpreserve(root):
    (root / "style.css").write_text(STYLE_CSS)


def setup_prose(root):
    (root / "notes").mkdir()
    (root / "notes" / "a.txt").write_text("monday note\n")
    (root / "script.sh").write_text(SCRIPT_SH)


TASKS = [
    {
        "name": "tictactoe",
        "prompt": "create a single file tic tac toe game in html",
        "checks": chk_tictactoe,
    },
    {
        "name": "fizzbuzz",
        "prompt": ("Create fizzbuzz.py defining a function fizzbuzz(n) that returns "
                   "the list of strings for 1 to n: 'FizzBuzz' for multiples of 15, "
                   "'Fizz' for multiples of 3, 'Buzz' for multiples of 5, and the "
                   "number as a string otherwise."),
        "checks": chk_fizzbuzz,
    },
    {
        "name": "fix-greeting",
        "prompt": "greet.py greets people wrongly. Fix it so greet('Ada') returns 'Hello, Ada!'.",
        "setup": setup_greet,
        "checks": chk_greet,
    },
    {
        "name": "find-report",
        "prompt": "List the .go files in this directory and answer in one short line.",
        "setup": setup_findreport,
        "checks": chk_findreport,
    },
    {
        "name": "edit-preserve",
        "prompt": "Add the comment /* dark theme */ at the top of style.css. Change nothing else.",
        "setup": setup_editpreserve,
        "checks": chk_editpreserve,
    },
    {
        "name": "prose-explain",
        "prompt": "What does script.sh in this directory do? Answer in one short sentence.",
        "setup": setup_prose,
        "checks": chk_prose,
    },
]


# ---------------------------------------------------------------- runner
def quoll_model_info(quoll):
    r = subprocess.run([quoll, "-version"], capture_output=True, text=True)
    version = (r.stdout + r.stderr).strip()
    # ask the daemon process for its model path via /proc, or fall back to the default cache
    path = Path.home() / ".quoll/models/Qwen3.5-4B-Q4_K_M.gguf"
    info = {"version": version, "path": str(path) if path.exists() else None,
            "size": path.stat().st_size if path.exists() else None,
            "sha256": None, "engine": daemon_engine()}
    if path.exists():
        h = hashlib.sha256()
        with open(path, "rb") as f:
            for chunk in iter(lambda: f.read(1 << 22), b""):
                h.update(chunk)
        info["sha256"] = h.hexdigest()[:16]
    return info


def run_task(quoll, task, label, flags):
    runroot = Path("/tmp/quoll-bench") / label / task["name"]
    if runroot.exists():
        shutil.rmtree(runroot)
    runroot.mkdir(parents=True)
    if task.get("setup"):
        task["setup"](runroot)

    cmd = [quoll, "-root", str(runroot), *flags, task["prompt"]]
    t0 = time.monotonic()
    env = dict(os.environ, QUOLL_VERBOSE="1")
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=RUNTIME)
        out, exit_code = (r.stdout + r.stderr).strip(), r.returncode
    except subprocess.TimeoutExpired as e:
        out = ((e.stdout or b"") + (e.stderr or b"")).decode(errors="replace")
        exit_code = -1
    elapsed = int(time.monotonic() - t0)
    (runroot / "stdout.txt").write_text(out)
    (runroot / "cmd.txt").write_text(" ".join(cmd))

    st = stats_from_transcript(runroot)
    st.update({"exit_code": exit_code, "elapsed": elapsed})
    st["finished"] = exit_code == 0
    checks = []
    if exit_code == -1:
        checks.append(("finished within timeout", False))
    else:
        checks.append(("finished within timeout", True))
    checks += [tuple(c[:2]) for c in task["checks"](runroot, out, st)]
    # engine line from the daemon log or verbose output
    m = re.search(r"^engine: .*$", out, re.M)
    st["engine"] = m.group(0) if m else daemon_engine()

    failed = [label_ for label_, ok in checks if not ok]
    result = {
        "task": task["name"], "pass": not failed, "checks": [
            {"label": l, "ok": ok} for l, ok in checks],
        **st, "runroot": str(runroot),
    }
    return result


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    ap.add_argument("label")
    ap.add_argument("--tasks", default="")
    ap.add_argument("--seed", type=int)
    ap.add_argument("--quoll", default=str(REPO / "quoll"))
    ap.add_argument("flags", nargs="*", help="quoll flags; use -- before them")
    args = ap.parse_known_args()[0]
    flags = args.flags
    if flags and flags[0] == "--":
        flags = flags[1:]
    if args.seed is not None:
        flags = ["-seed", str(args.seed), *flags]

    names = args.tasks.split(",") if args.tasks else [t["name"] for t in TASKS]
    tasks = [t for t in TASKS if t["name"] in names]
    if not tasks:
        sys.exit(f"no such tasks: {names}")

    quoll = args.quoll
    print(f"bench '{args.label}': {quoll} {' '.join(flags) or '(default flags)'}")
    results = [run_task(quoll, t, args.label, flags) for t in tasks]

    # ---- report
    hdr = f"{'task':<15} {'pass':<5} {'turns':>5} {'parse':>5} {'tools':>5} {'time':>5}  failed checks"
    print("\n" + hdr + "\n" + "-" * len(hdr))
    npass = 0
    for r in results:
        npass += r["pass"]
        failed = ", ".join(c["label"] for c in r["checks"] if not c["ok"]) or "-"
        print(f"{r['task']:<15} {'PASS' if r['pass'] else 'FAIL':<5} "
              f"{r.get('turns', '-')!s:>5} {r.get('parse_errors', '-')!s:>5} "
              f"{r.get('tool_calls', '-')!s:>5} {r['elapsed']!s:>5}s  {failed}")
    print(f"\nscore: {npass}/{len(results)}")

    # ---- record
    ts = datetime.now(timezone.utc).strftime("%Y%m%d-%H%M%S")
    rec = {
        "ts": ts, "label": args.label, "quoll": quoll_model_info(quoll),
        "flags": flags, "score": f"{npass}/{len(results)}", "results": results,
    }
    outdir = REPO / "bench" / "results"
    outdir.mkdir(parents=True, exist_ok=True)
    path = outdir / f"{ts}-{args.label}.json"
    path.write_text(json.dumps(rec, indent=1) + "\n")
    ledger = outdir / "ledger.md"
    if not ledger.exists():
        ledger.write_text(
            "| run | score | model | flags |\n|---|---|---|---|\n")
    with ledger.open("a") as f:
        f.write(f"| [{args.label} {ts}]({path.name}) | {rec['score']} | "
                f"{rec['quoll']['sha256']} | {' '.join(flags) or 'default'} |\n")
    print(f"recorded: {path}")


if __name__ == "__main__":
    main()
