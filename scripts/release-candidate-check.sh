#!/usr/bin/env bash
# The clean-machine install check against a release that is NOT published yet (GOV-B86).
#
#   scripts/release-candidate-check.sh <dir holding the draft release's assets> <tag>
#
# release.yml creates each release as a DRAFT and runs this on a fresh macOS runner before it
# publishes anything. A draft's assets are not public: an anonymous curl of
# releases/download/<tag>/... answers 404 until the release is published. So the job downloads
# the draft's assets with the workflow's token, and this script serves them, unmodified, over
# TLS on 127.0.0.1 in the same layout GitHub serves a release in. The release's own install.sh,
# pinned to <tag>, then fetches from releases/download/<tag>/ exactly as it will once published,
# only from a different host, through install.sh's documented GOVERNOR_BASE_URL override.
#
# What runs against it is the same as before GOV-B86, when this job tested the published
# release: scripts/clean-install-in-container.sh (install, doctor, reinstall over a running
# install, thermal is not unknown on macOS, byte-identical uninstall) and then
# scripts/installsh-refusals.sh (a mismatched and a missing checksums.txt are both refused).
#
# Run it in a throwaway HOME: it installs, starts a daemon and uninstalls under $HOME.

set -euo pipefail

DIST="${1:?usage: release-candidate-check.sh <assets dir> <tag>}"
TAG="${2:?usage: release-candidate-check.sh <assets dir> <tag>}"
HERE="$(cd "$(dirname "$0")" && pwd)"

fail() { echo "FAIL: $*" >&2; exit 1; }

for f in install.sh checksums.txt; do
	[ -s "$DIST/$f" ] || fail "$DIST/$f is missing or empty; the draft release does not carry it."
done
# The pinned install.sh is what the documented one-liner will fetch once this release is
# latest. If it is not pinned to this tag it would install some other release's binary.
grep -qx 'VERSION="${GOVERNOR_VERSION:-'"$TAG"'}"' "$DIST/install.sh" ||
	fail "the draft's install.sh is not pinned to $TAG."

WORK="$(mktemp -d)"
SERVER_PID=""
cleanup() {
	[ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true
	rm -rf "$WORK"
}
trap cleanup EXIT INT TERM

# releases/download/<tag>/ is the path a pinned install.sh reads; the files are copied, not
# rebuilt, so what is checked is byte for byte what the draft would publish.
mkdir -p "$WORK/releases/download/$TAG"
cp "$DIST"/* "$WORK/releases/download/$TAG/"
cp "$DIST/install.sh" "$WORK/install.sh"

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
# 30 s and a log, for the reason installsh-refusals.sh gives: on a loaded runner 10 s was not
# always enough, and a server that fails silently leaves nothing to diagnose.
for _ in $(seq 1 150); do
	[ -s "$WORK/port" ] && break
	kill -0 "$SERVER_PID" 2>/dev/null || break
	sleep 0.2
done
if [ ! -s "$WORK/port" ]; then
	cat "$WORK/server.log" >&2 || true
	fail "the local release server did not start (its log is above)."
fi
port=$(cat "$WORK/port")

echo "--- serving the draft's assets for $TAG at https://127.0.0.1:$port/releases"
GOVERNOR_BASE_URL="https://127.0.0.1:$port/releases" CURL_CA_BUNDLE="$WORK/cert.pem" \
	INSTALL_SH="$WORK/install.sh" sh "$HERE/clean-install-in-container.sh"

case "$(uname -s)" in Darwin) os=darwin ;; Linux) os=linux ;; *) fail "unsupported host" ;; esac
case "$(uname -m)" in arm64 | aarch64) arch=arm64 ;; x86_64 | amd64) arch=amd64 ;; *) fail "unsupported arch" ;; esac
bash "$HERE/installsh-refusals.sh" "$WORK/install.sh" "$DIST/governor-$os-$arch"
