#!/bin/sh
# claude-governor bootstrap (design.md section 13.2).
#
#   curl -fsSL https://github.com/peter3605/claude-governor/releases/latest/download/install.sh | sh
#
# Detects the OS and architecture, fetches the matching release binary, checks it against the
# release's checksums.txt, and hands off to `governor install`, which does everything that touches the machine. This script deliberately
# knows almost nothing: it downloads one file and runs it. Every decision about what to write
# and how to undo it lives in the binary, where it is tested — a shell script that also
# edited settings.json would be a second implementation of the one thing that must not be got
# wrong, and it would not be covered by the byte-identical uninstall test.
#
# POSIX sh, not bash: this is the first thing a stranger runs, and /bin/sh is what every
# target has.
#
# Remove everything it installs with:  governor uninstall

set -eu

REPO="${GOVERNOR_REPO:-peter3605/claude-governor}"
# The release to install. The copy of this file in the repository says latest; the copy
# attached to each release has this line rewritten to that release's own tag by release.yml
# (GOV-B74), so the documented one-liner fetches a script, a binary and a checksums.txt that all
# belong to one release. KEEP THIS LINE'S SHAPE: release.yml rewrites it with sed and checks the
# result.
VERSION="${GOVERNOR_VERSION:-latest}"
# Where releases are served from. Overridable for a mirror, a private fork, or a test that
# needs to exercise this script without publishing a release to do it.
BASE_URL="${GOVERNOR_BASE_URL:-https://github.com/$REPO/releases}"

die() {
	echo "install: $*" >&2
	exit 1
}

# detect names the release artefact for this host.
#
# The four targets of design.md section 13.5, and nothing else. An unrecognised host is an
# error rather than a guess: downloading the wrong architecture produces "cannot execute
# binary file" three steps later, which reads like a corrupt download rather than an
# unsupported platform.
detect() {
	os=$(uname -s)
	arch=$(uname -m)
	case "$os" in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*) die "unsupported operating system: $os. claude-governor supports macOS and Linux." ;;
	esac
	case "$arch" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*) die "unsupported architecture: $arch. claude-governor supports arm64 and amd64." ;;
	esac
	echo "governor-$os-$arch"
}

# sha256 prints one file's digest. coreutils and busybox have sha256sum; macOS has shasum and
# not sha256sum.
sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		return 1
	fi
}

have_sha256() {
	command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1
}

fetch() {
	url=$1
	out=$2
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto '=https' --tlsv1.2 -o "$out" "$url"
	elif command -v wget >/dev/null 2>&1; then
		wget -qO "$out" "$url"
	else
		die "neither curl nor wget is installed, so there is nothing to download with."
	fi
}

main() {
	artefact=$(detect)

	# Asked before anything is downloaded: a binary that cannot be checked is not run, so
	# there is no point fetching one.
	have_sha256 || die "cannot verify the download: neither sha256sum nor shasum is installed. Install coreutils (sha256sum) or perl (shasum) and run this again."

	if [ "$VERSION" = latest ]; then
		# THE RACE, NAMED. releases/latest is resolved by the server once per request, so a
		# release published between the two downloads below pairs the new binary with the old
		# checksums.txt, or the reverse. That fails as a checksum mismatch and never as a wrong
		# binary run: rerunning fixes it. The script attached to a release has no race, because
		# release.yml writes that release's tag into VERSION above.
		release="$BASE_URL/latest/download"
	else
		release="$BASE_URL/download/$VERSION"
	fi
	url="$release/$artefact"

	# A directory of our own, removed on the way out however this exits. The binary is NOT
	# downloaded over any existing install: `governor install` is what puts it in place, and
	# it renames rather than overwrites for the reason design.md section 13.4 measured —
	# writing onto a running binary on macOS invalidates its code signature and the kernel
	# SIGKILLs every later execution.
	tmp=$(mktemp -d) || die "cannot create a temporary directory."
	trap 'rm -rf "$tmp"' EXIT INT TERM

	echo "Downloading $artefact"
	fetch "$url" "$tmp/governor" || die "download failed: $url"
	[ -s "$tmp/governor" ] || die "downloaded an empty file from $url"

	# The digest comes from the same release, through the same BASE_URL, as the binary
	# (design.md section 13.2). It is checked BEFORE the binary is made executable or run:
	# "does it run" below executes the download, so it must not see one that is not the
	# release's.
	# curl's own error is dropped here and the refusal below names the URL instead, so a
	# release without the file is refused in one line rather than two.
	fetch "$release/checksums.txt" "$tmp/checksums.txt" 2>/dev/null ||
		die "could not download $release/checksums.txt, so the binary cannot be verified. Not running it."
	expect=$(awk -v a="$artefact" '$2 == a || $2 == "*" a { print $1; exit }' "$tmp/checksums.txt")
	[ -n "$expect" ] || die "checksums.txt in $release has no line for $artefact, so the binary cannot be verified. Not running it."
	got=$(sha256 "$tmp/governor") || die "could not compute the sha256 of the download."
	[ "$got" = "$expect" ] ||
		die "checksum mismatch for $artefact: checksums.txt lists $expect, the download is $got. Not running it."
	echo "Verified $artefact against checksums.txt"
	chmod +x "$tmp/governor"

	# Prove it runs before it is asked to install anything. A wrong architecture or a
	# truncated download fails here, with one line about the download, rather than halfway
	# through writing files.
	"$tmp/governor" version >/dev/null 2>&1 || die "the downloaded binary does not run on this machine."

	echo
	exec "$tmp/governor" install "$@"
}

main "$@"
