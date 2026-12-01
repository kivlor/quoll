#!/usr/bin/env bash
# e2e.sh — end-to-end harness: run quoll on a real coding task in a clean
# temp root, then grade the artifact and the transcript.
#
# Usage:
#   scripts/e2e.sh NAME [QUOLL_FLAGS...] -- PROMPT
#
# NAME       label for the run (dir under /tmp/quoll-e2e)
# QUOLL_FLAGS passed straight to ./quoll (e.g. -seed 7 -thinking=false)
# PROMPT     the task text (everything after --)
#
# Grading (tic-tac-toe task):
#   pass  an .html artifact exists, is a complete interactive 3x3 game
#   fail  prints which check failed; exit 1
#
# The transcript is always kept for inspection under RUNDIR/.quoll/.

set -u
cd "$(dirname "$0")/.."
QUOLL=${QUOLL:-./quoll}

if [ $# -lt 2 ] || [ "$1" = "-h" ] || [ "$1" = "--help" ]; then
    sed -n '2,12p' "$0" >&2; exit 2
fi

NAME=$1; shift
FLAGS=()
while [ $# -gt 0 ] && [ "$1" != "--" ]; do FLAGS+=("$1"); shift; done
[ $# -gt 0 ] && shift || { echo "e2e: missing -- PROMPT" >&2; exit 2; }
PROMPT=$*

RUNDIR=${RUNDIR:-/tmp/quoll-e2e/$NAME}
rm -rf "$RUNDIR"; mkdir -p "$RUNDIR"
BEFORE=$(ls -t ~/.quoll/*.jsonl 2>/dev/null | head -1)

echo "== run '$NAME': quoll ${FLAGS[*]:-} -- \"$PROMPT\""
START=$(date +%s)
"$QUOLL" -root "$RUNDIR" "${FLAGS[@]}" "$PROMPT" >"$RUNDIR/stdout.txt" 2>&1
EXIT=$?
ELAPSED=$(( $(date +%s) - START ))
echo "== exit=$EXIT elapsed=${ELAPSED}s artifact dir=$RUNDIR"
sed -n '1,12p' "$RUNDIR/stdout.txt"

python3 scripts/e2e-grade.py "$RUNDIR" "$BEFORE" "$EXIT"
