#!/usr/bin/env python3
"""Grade one e2e run: artifact checks + transcript stats.

Usage: e2e-grade.py RUNDIR PREV_NEWEST_TRANSCRIPT EXIT_CODE

Checks are ordered cheap-to-deep; first failure prints and exits 1.
"""
import json, os, re, sys

rundir, prev, exit_code = sys.argv[1], sys.argv[2], int(sys.argv[3])
fails = []


def check(cond, label):
    if cond:
        print(f"  ok   {label}")
    else:
        print(f"  FAIL {label}")
        fails.append(label)
    return cond


# --- transcript stats ---------------------------------------------------
trans = None
for fn in sorted(
    (f for f in os.listdir(os.path.join(rundir, ".quoll")) if f.endswith(".jsonl")),
    reverse=True,
):
    trans = os.path.join(rundir, ".quoll", fn)
if trans:
    msgs = [json.loads(l) for l in open(trans)]
    steps = sum(1 for m in msgs if m["role"] == "assistant")
    parse_err = sum(1 for m in msgs if m["role"] == "tool" and m.get("name") == "parse")
    tools = [m for m in msgs if m["role"] == "tool" and m.get("name") != "parse"]
    writes = [m for m in tools if m.get("name") == "write"]
    ok_writes = sum(1 for m in writes if "error" not in (m.get("content") or ""))
    print(f"  transcript: {os.path.basename(trans)}")
    print(f"  turns={steps} parse_errors={parse_err} tool_calls={len(tools)} "
          f"writes={len(writes)} ok_writes={ok_writes}")
    if steps >= 40:
        check(False, "finished within max-steps (turns < 40)")
    else:
        check(True, "finished within max-steps (turns < 40)")

# --- artifact checks ----------------------------------------------------
htmls = []
for dirpath, dirnames, filenames in os.walk(rundir):
    dirnames[:] = [d for d in dirnames if d != ".quoll"]
    htmls += [os.path.join(dirpath, f) for f in filenames if f.endswith(".html")]
check(bool(htmls), "an .html artifact exists")
if not htmls:
    print("\nRESULT: FAIL"); sys.exit(1)

art = htmls[0]
src = open(art, encoding="utf-8", errors="replace").read()
print(f"  artifact: {art} ({len(src)} bytes)")
check("<html" in src.lower() and "</html>" in src.lower(), "complete html document")
check("<script" in src.lower(), "has javascript (interactive)")
board = (
    len(re.findall(r'class="[^"]*cell', src)) >= 9
    or len(re.findall(r"<td", src)) >= 9
    or "repeat(3" in src
    or re.search(r"for\s*\(\s*\w+\s*=\s*0\s*;\s*\w+\s*<\s*9", src) is not None
)
check(board, "board has 9 cells (3x3)")
check("X" in src and "O" in src, "players X and O")
check(bool(re.search(r"win|draw|tie|full", src, re.I)), "win/draw logic present")
final = exit_code == 0
check(final, "quoll exited 0 (final answer delivered)")

print("\nRESULT:", "PASS" if not fails else f"FAIL ({'; '.join(fails)})")
sys.exit(0 if not fails else 1)
