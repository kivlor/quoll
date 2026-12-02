#!/usr/bin/env python3
"""bench-diff.py — compare two recorded bench runs.

Usage: scripts/bench-diff.py bench/results/A.json bench/results/B.json
"""
import json
import sys

a, b = (json.load(open(p)) for p in sys.argv[1:3])


def row(r):
    return f"{r['task']:<15} {'PASS' if r['pass'] else 'FAIL':<5} " \
           f"turns={r.get('turns', '-')} parse={r.get('parse_errors', '-')} " \
           f"tools={r.get('tool_calls', '-')} t={r.get('elapsed', '-')}s"


print(f"A = {a['label']} ({a['ts']})  {a['quoll'].get('version')} "
      f"model {a['quoll'].get('sha256')}  flags {a['flags'] or 'default'}")
print(f"B = {b['label']} ({b['ts']})  {b['quoll'].get('version')} "
      f"model {b['quoll'].get('sha256')}  flags {b['flags'] or 'default'}\n")

A = {r["task"]: r for r in a["results"]}
B = {r["task"]: r for r in b["results"]}
same_model = a["quoll"].get("sha256") == b["quoll"].get("sha256")
print(f"model unchanged: {same_model}\n")

for task in A.keys() | B.keys():
    ra, rb = A.get(task), B.get(task)
    mark = "  " if not ra or not rb else ("==" if ra["pass"] == rb["pass"] else "->")
    print(f"{mark} {task}")
    if ra:
        print(f"   A: {row(ra)}")
    if rb:
        print(f"   B: {row(rb)}")
    if ra and rb:
        new_ok = [c["label"] for c in rb["checks"] if c["ok"] and not
                  next(x for x in ra["checks"] if x["label"] == c["label"])["ok"]]
        new_bad = [c["label"] for c in rb["checks"] if not c["ok"] and
                   next(x for x in ra["checks"] if x["label"] == c["label"])["ok"]]
        for l in new_ok:
            print(f"      + gained: {l}")
        for l in new_bad:
            print(f"      - lost:   {l}")
print(f"\nscore A={a['score']}  B={b['score']}")
