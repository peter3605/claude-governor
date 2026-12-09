#!/usr/bin/env bash
# install.sh refuses a binary it cannot verify (GOV-B74), on THIS host, with its own hashing tool.
#
#   scripts/installsh-refusals.sh <install.sh> <binary: a path or an https URL>
#
# A real release cannot serve a wrong digest, so release.yml's clean-macos job runs this (through
# scripts/release-candidate-check.sh) against a local copy of the draft release: the real binary, served over TLS beside
# a checksums.txt that lists someone else's digest, and then beside no checksums.txt at all.
# Each run must exit non-zero, say why in one line, and leave nothing installed.
#
# The container half of the same assertion is in scripts/clean-install-test.sh; the unit half,
# with every refusal and the no-hashing-tool case, is cmd/governor/installsh_test.go.

set -euo pipefail

SCRIPT="$1"
SRC="$2"
WORK="$(mktemp -d)"
SERVER_PID=""
cleanup() {
	[ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true
	rm -rf "$WORK"
}
trap cleanup EXIT INT TERM

case "$(uname -s)" in Darwin) os=darwin ;; Linux) os=linux ;; *) echo "unsupported host" >&2; exit 1 ;; esac
case "$(uname -m)" in arm64 | aarch64) arch=arm64 ;; x86_64 | amd64) arch=amd64 ;; *) echo "unsupported arch" >&2; exit 1 ;; esac
artefact="governor-$os-$arch"

for kind in mismatch missing; do mkdir -p "$WORK/$kind/latest/download"; done
case "$SRC" in
https://*) curl -fsSL --proto '=https' --tlsv1.2 -o "$WORK/mismatch/latest/download/$artefact" "$SRC" ;;
*) cp "$SRC" "$WORK/mismatch/latest/download/$artefact" ;;
esac
cp "$WORK/mismatch/latest/download/$artefact" "$WORK/missing/latest/download/$artefact"
# A well-formed line, in sha256sum's format, with a digest that is not the file's.
printf '%s  %s\n' "$(printf 'ab%.0s' $(seq 1 32))" "$artefact" > "$WORK/mismatch/latest/download/checksums.txt"

openssl req -x509 -newkey rsa:2048 -sha256 -days 1 -nodes \
	-keyout "$WORK/key.pem" -out "$WORK/cert.pem" -subj "/CN=localhost" \
	-addext "subjectAltName=DNS:localhost,IP:127.0.0.1" >/dev/null 2>&1

python3 - "$WORK" 2>"$WORK/server.log" <<'PY' &
import http.server, functools, ssl, sys, pathlib
root = pathlib.Path(sys.argv[1])
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=str(root))
httpd = http.server.HTTPServer(("127.0.0.1", 0), handler)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(root / "cert.pem", root / "key.pem")
httpd.socket = ctx.wrap_socket(httpd.socket, server_side=True)
(root / "port.tmp").write_text(str(httpd.server_address[1]))
(root / "port.tmp").rename(root / "port")
httpd.serve_forever()
PY
SERVER_PID=$!
# Up to 30 s, not 10: v0.1.19's clean-macos (run 48423574403) ran this on a heavily loaded runner
# straight after the clean install, and the server had not written its port after 10 s. Its
# stderr went to /dev/null then, so why is unknown; it now goes to server.log, which is printed
# if the server dies or never comes up, so a recurrence names its own cause.
for _ in $(seq 1 150); do
	[ -s "$WORK/port" ] && break
	kill -0 "$SERVER_PID" 2>/dev/null || break
	sleep 0.2
done
if [ ! -s "$WORK/port" ]; then
	if kill -0 "$SERVER_PID" 2>/dev/null; then
		echo "FAIL: the local TLS server did not report a port within 30 s. Its log:" >&2
	else
		echo "FAIL: the local TLS server exited before reporting a port. Its log:" >&2
	fi
	cat "$WORK/server.log" >&2 || true
	exit 1
fi
port=$(cat "$WORK/port")

status=0
for kind in mismatch missing; do
	case $kind in
	mismatch) want="checksum mismatch for $artefact" ;;
	missing) want="could not download" ;;
	esac
	rc=0
	out=$(env GOVERNOR_BASE_URL="https://127.0.0.1:$port/$kind" GOVERNOR_VERSION=latest \
		CURL_CA_BUNDLE="$WORK/cert.pem" sh "$SCRIPT" 2>&1) || rc=$?
	if [ "$rc" -eq 0 ]; then
		echo "FAIL ($kind): install.sh exited 0 with an unverifiable binary:" >&2; echo "$out" >&2; status=1
	elif ! grep -qF "$want" <<<"$out" || ! grep -qF "Not running it." <<<"$out"; then
		echo "FAIL ($kind): install.sh refused, but not saying '$want':" >&2; echo "$out" >&2; status=1
	elif [ -e "$HOME/.claude/skills/build-governor" ]; then
		echo "FAIL ($kind): install.sh refused, yet a plugin tree exists under $HOME/.claude" >&2; status=1
	else
		echo "ok   $kind: $(grep -F "$want" <<<"$out")"
	fi
done
exit $status
