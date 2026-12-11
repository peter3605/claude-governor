#!/bin/sh
d="$CAPDIR"; t0=$(python3 -c 'import time;print("%.6f"%time.time())')
cat > "$d/$t0-$1.json"
case "$1" in PostToolUse|PostToolUseFailure) sleep 3; python3 -c 'import time;print("%.6f"%time.time())' > "$d/$t0-$1.end";; esac
exit 0
