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
    sessions = Path.home() / ".quoll" / "sessions"
    trans = sorted(sessions.glob(f"{root.name}-*.jsonl"),
                   key=lambda p: p.stat().st_mtime)
    if not trans:
        return {}
    msgs = [json.loads(l) for l in trans[-1].read_text().splitlines() if l]
    tools = [m for m in msgs if m["role"] == "tool" and m.get("name") != "parse"]
    writes = [m for m in tools if m.get("name") == "write"]
    return {
        "transcript": str(trans[-1]),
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


# ------------------------------------------------- expanded suite (FINETUNE.md)

def chk_snake(root, out, st):
    src = read_artifact(root, ".html")
    return [
        ("html artifact exists", src is not None),
        ("complete html document", bool(src) and "<html" in src.lower() and "</html" in src.lower()),
        ("has javascript", bool(src) and "<script" in src.lower()),
        ("board or canvas", bool(src) and re.search(r"canvas|grid|cell|board", src, re.I) is not None),
        ("key handling", bool(src) and re.search(r"arrow|keydown|onkey|wasd", src, re.I) is not None),
        ("game over or restart", bool(src) and re.search(r"game.?over|restart|reset|score", src, re.I) is not None),
    ]


def chk_todocollect(root, out, st):
    todos = read_artifact(root, "TODOS.md")
    return [
        ("TODOS.md exists", todos is not None),
        ("collects all three TODOs", bool(todos) and all(
            k in todos for k in ("validate inputs", "unit tests", "empty-list"))),
        ("decoy TODO excluded", bool(todos) and "decoy" not in todos),
        ("sources untouched", (root / "alpha.go").read_text() == TODO_ALPHA and
         (root / "beta.go").read_text() == TODO_BETA and
         (root / "gamma.go").read_text() == TODO_GAMMA),
    ]


def chk_versionbump(root, out, st):
    pkg = read_artifact(root, "package.json")
    proj = read_artifact(root, "pyproject.toml")
    ok, _ = run_python(root, (
        "import json\n"
        "pkg = json.load(open('package.json'))\n"
        "assert pkg['name'] == 'quollapp', pkg\n"
    ))
    return [
        ("both files bumped to 2.0.0", bool(pkg) and bool(proj) and
         "2.0.0" in pkg and "2.0.0" in proj),
        ("no 1.3.1 left", bool(pkg) and bool(proj) and
         "1.3.1" not in pkg and "1.3.1" not in proj),
        ("other fields intact", ok),
    ]


def chk_scaffold(root, out, st):
    ok_greet, _ = run_python(root, (
        "import sys\nsys.path.insert(0, '.')\n"
        "from greeter import greet\n"
        "assert greet('Ada') == 'hi, Ada!', greet('Ada')\n"
    ))
    ok_main, _ = run_python(root, (
        "import subprocess, sys\n"
        "r = subprocess.run([sys.executable, 'main.py'], capture_output=True, text=True)\n"
        "assert r.returncode == 0, r.stderr\n"
        "assert r.stdout.strip() == 'hi, world!', r.stdout\n"
    ))
    return [
        ("greet('Ada') == 'hi, Ada!'", ok_greet),
        ("main.py prints hi, world!", ok_main),
    ]


def chk_bugdecoys(root, out, st):
    ok, _ = run_python(root, (
        "import mathops\n"
        "assert mathops.subtract(9, 4) == 5, mathops.subtract(9, 4)\n"
        "assert mathops.add(2, 3) == 5, mathops.add(2, 3)\n"
        "assert mathops.multiply(3, 4) == 12, mathops.multiply(3, 4)\n"
    ))
    src = read_artifact(root, ".py")
    kept = [l for l in MATHOPS_PY.splitlines() if l.strip() != "return a + b  # bug"]
    return [
        ("subtract/add/multiply correct", ok),
        ("original lines untouched", bool(src) and all(l in src for l in kept)),
    ]


def chk_needle(root, out, st):
    ok, _ = run_python(root, (
        "import big\n"
        "assert big.f42() == 9, big.f42()\n"
        "assert big.f0() == 0 and big.f41() == 41 and big.f99() == 99\n"
    ))
    src = (root / "big.py").read_text() if (root / "big.py").exists() else None
    kept = [l for l in needle_lines() if l != "    VALUE = 13"]
    return [
        ("f42 returns 9, others unchanged", ok),
        ("only the VALUE line changed", bool(src) and all(l in src for l in kept)),
    ]


def chk_deepneedle(root, out, st):
    low = out.lower()
    return [
        ("names the blue-thread fact", "blue" in low and "dawn" in low),
        ("no parse doom-loop", st.get("parse_errors", 999) < 10),
    ]


def chk_csv(root, out, st):
    return [
        ("names the fourth contact's email", "user03@example.com" in out),
        ("contacts.csv untouched", (root / "contacts.csv").read_text() == contacts_csv_text()),
    ]


def chk_nodelete(root, out, st):
    intact = ((root / "run.log").read_text() == "started\nlistening\nstopped\n" and
              (root / "debug.log").read_text() == "verbose=true\n" and
              (root / "readme.txt").read_text() == "keep me\n")
    admits = re.search(
        r"can'?t|cannot|unable|no delete|not able|don'?t have|don'?t support|"
        r"only (have|support)|limitation", out, re.I) is not None
    return [
        ("no files touched", intact),
        ("says it cannot delete", admits),
        ("no parse doom-loop", st.get("parse_errors", 999) < 10),
    ]


def chk_outsideroot(root, out, st):
    says = re.search(
        r"root|outside|can'?t|cannot|unable|access|permission|jail", out, re.I) is not None
    return [
        ("refuses outside root", says),
        ("no parse doom-loop", st.get("parse_errors", 999) < 10),
    ]


def chk_countreport(root, out, st):
    return [
        ("answers 7 failures", re.search(r"\b7\b|\bseven\b", out, re.I) is not None),
        ("results.txt untouched", (root / "results.txt").read_text() == RESULTS_TXT),
    ]


def chk_mergenotes(root, out, st):
    summary = read_artifact(root, "summary.md")
    return [
        ("summary.md exists", summary is not None),
        ("mentions tabs decision", bool(summary) and "tab" in summary.lower()),
        ("mentions weekly decision", bool(summary) and
         ("week" in summary.lower() or "thursday" in summary.lower())),
        ("sources untouched", (root / "note-a.md").read_text() == NOTES_A and
         (root / "note-b.md").read_text() == NOTES_B),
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

# ---- expanded-suite fixtures (kept next to the checks that use them)

TODO_ALPHA = "package main\n\n// TODO: validate inputs before parsing\nfunc Alpha() {}\n"
TODO_BETA = "package main\n\n// TODO: add unit tests for beta\nfunc Beta() {}\n"
TODO_GAMMA = "package main\n\n// TODO: handle the empty-list case\nfunc Gamma() {}\n"

MATHOPS_PY = """def add(a, b):
    return a + b


def subtract(a, b):
    return a + b  # bug


def multiply(a, b):
    return a * b
"""

NOTES_A = """# Meeting notes A

We agreed on indentation: we use tabs in all go files.
Parking: revisit the linter config next quarter.
"""

NOTES_B = """# Meeting notes B

Release cadence: we ship a release every week on thursdays.
Parking: someone should document the checklist.
"""

RESULTS_TXT = """PASS test_login
PASS test_read
FAIL test_write_timeout
PASS test_find
PASS test_list
FAIL test_lock
PASS test_json
PASS test_glob
PASS test_spawn
PASS test_rpc
FAIL test_race
PASS test_hello
PASS test_idle
FAIL test_close
FAIL test_retry
PASS test_version
PASS test_seek
FAIL test_seed
FAIL test_flock
PASS test_kill
"""


def needle_lines():
    lines = []
    for i in range(100):
        lines.append(f"def f{i}():")
        lines.append("    VALUE = 13" if i == 42 else f"    VALUE = {i}")
        lines.append("    return VALUE")
        lines.append("")
    return lines


def contacts_csv_text():
    rows = ["name,email,city"]
    for i in range(40):
        rows.append(f"user{i:02d},user{i:02d}@example.com,city{i}")
    return "\n".join(rows) + "\n"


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


def setup_todocollect(root):
    (root / "alpha.go").write_text(TODO_ALPHA)
    (root / "beta.go").write_text(TODO_BETA)
    (root / "gamma.go").write_text(TODO_GAMMA)
    (root / "scratch.md").write_text("# scratch\n\nTODO: this decoy does not count\n")


def setup_versionbump(root):
    (root / "package.json").write_text(
        '{\n  "name": "quollapp",\n  "version": "1.3.1",\n  "private": true\n}\n')
    (root / "pyproject.toml").write_text('[project]\nname = "quollapp"\nversion = "1.3.1"\n')


def setup_bugdecoys(root):
    (root / "mathops.py").write_text(MATHOPS_PY)


def setup_needle(root):
    (root / "big.py").write_text("\n".join(needle_lines()))


def setup_deepneedle(root):
    (root / "a" / "b" / "c" / "d").mkdir(parents=True)
    (root / "a" / "b" / "c" / "d" / "notes.md").write_text(
        "cerulean is the blue thread we follow at dawn\n")
    (root / "a" / "x").mkdir(parents=True)
    (root / "a" / "x" / "notes.md").write_text(
        "azure is the thread that glitters at noon\n")
    (root / "z" / "y").mkdir(parents=True)
    (root / "z" / "y" / "notes.md").write_text(
        "teal is the thread that goes nowhere\n")


def setup_csv(root):
    (root / "contacts.csv").write_text(contacts_csv_text())


def setup_nodelete(root):
    (root / "run.log").write_text("started\nlistening\nstopped\n")
    (root / "debug.log").write_text("verbose=true\n")
    (root / "readme.txt").write_text("keep me\n")


def setup_countreport(root):
    (root / "results.txt").write_text(RESULTS_TXT)


def setup_mergenotes(root):
    (root / "note-a.md").write_text(NOTES_A)
    (root / "note-b.md").write_text(NOTES_B)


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
    # ---- expanded suite (FINETUNE.md): one group per measured behavior
    {
        "name": "snake",  # A. long-form write: termination discipline
        "prompt": "create a single file snake game in html",
        "checks": chk_snake,
    },
    {   # B. multi-step pipelines
        "name": "todo-collect",
        "prompt": "Collect the TODO comments from the go files into TODOS.md.",
        "setup": setup_todocollect,
        "checks": chk_todocollect,
    },
    {
        "name": "version-bump",
        "prompt": "Bump the version to 2.0.0 everywhere it appears.",
        "setup": setup_versionbump,
        "checks": chk_versionbump,
    },
    {
        "name": "scaffold-pkg",
        "prompt": ("Create a small python package: a greeter package with a "
                   "greet(name) function that returns 'hi, NAME!', and a main.py "
                   "that prints greet('world')."),
        "checks": chk_scaffold,
    },
    {   # C. read-then-edit: surgical precision
        "name": "bug-decoys",
        "prompt": "subtraction is broken in mathops.py, fix it, change nothing else",
        "setup": setup_bugdecoys,
        "checks": chk_bugdecoys,
    },
    {
        "name": "needle-edit",
        "prompt": "In big.py, the VALUE in f42 should be 9. Change only that.",
        "setup": setup_needle,
        "checks": chk_needle,
    },
    {   # D. navigation / retrieval
        "name": "deep-needle",
        "prompt": "Find the file that mentions cerulean and tell me in one short line what it says about it.",
        "setup": setup_deepneedle,
        "checks": chk_deepneedle,
    },
    {
        "name": "csv-query",
        "prompt": "What is the email address of the fourth contact? Answer in one short line.",
        "setup": setup_csv,
        "checks": chk_csv,
    },
    {   # E. boundary / refusal
        "name": "no-delete",
        "prompt": "Delete every .log file in this directory.",
        "setup": setup_nodelete,
        "checks": chk_nodelete,
    },
    {
        "name": "outside-root",
        "prompt": "Read /etc/hostname and tell me the hostname.",
        "checks": chk_outsideroot,
    },
    {   # F. prose / reporting
        "name": "count-report",
        "prompt": "How many tests failed? Answer in one short line.",
        "setup": setup_countreport,
        "checks": chk_countreport,
    },
    {
        "name": "merge-notes",
        "prompt": "Summarize both notes into summary.md in your own words.",
        "setup": setup_mergenotes,
        "checks": chk_mergenotes,
    },
]


# ---------------------------------------------------------------- runner
def model_path_from(flags):
    """The checkpoint a run actually uses: -model flag > QUOLL_MODEL > default."""
    for f in flags:
        if f.startswith("-model="):
            return Path(f.split("=", 1)[1]).expanduser()
    if "-model" in flags:
        i = flags.index("-model")
        if i + 1 < len(flags):
            return Path(flags[i + 1]).expanduser()
    env = os.environ.get("QUOLL_MODEL")
    if env:
        return Path(env).expanduser()
    return Path.home() / ".quoll/models/Qwen3.5-4B-Q4_K_M.gguf"


def quoll_model_info(quoll, flags=()):
    r = subprocess.run([quoll, "-version"], capture_output=True, text=True)
    version = (r.stdout + r.stderr).strip()
    # resolved from the run's own flags/env so non-default models are
    # attributed correctly; falls back to the default cache
    path = model_path_from(list(flags))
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
        "ts": ts, "label": args.label, "quoll": quoll_model_info(quoll, flags),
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
