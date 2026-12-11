#!/bin/sh
# probe-only capture hook: $1 = event name as registered; raw stdin payload to one file per firing
d="$CAPDIR"; [ -n "$d" ] || d=/private/tmp/claude-501/s/309845691261/scratchpad/probe/cap
ts=$(python3 -c 'import time;print("%.6f"%time.time())')
cat > "$d/$ts-$1.json"
exit 0
