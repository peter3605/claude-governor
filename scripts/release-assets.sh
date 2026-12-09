#!/usr/bin/env bash
# Download every asset of a GitHub release, draft or not, by release id (GOV-B86).
#
#   GH_TOKEN=... scripts/release-assets.sh <release id> <output dir>
#
# release.yml's clean-machine checks run against a DRAFT release, whose assets have no public
# URL and which GitHub's by-tag lookup (releases/tags/<tag>) does not return. The release id
# from the draft job and the asset API, with a token that can push, reach it regardless.

set -euo pipefail

ID="${1:?usage: release-assets.sh <release id> <output dir>}"
OUT="${2:?usage: release-assets.sh <release id> <output dir>}"
REPO="${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is not set}"

mkdir -p "$OUT"
n=0
while IFS=$'\t' read -r asset name; do
	gh api -H 'Accept: application/octet-stream' "repos/$REPO/releases/assets/$asset" > "$OUT/$name"
	[ -s "$OUT/$name" ] || { echo "release-assets: $name downloaded empty" >&2; exit 1; }
	n=$((n + 1))
done < <(gh api --paginate "repos/$REPO/releases/$ID/assets" --jq '.[] | [.id, .name] | @tsv')
[ "$n" -gt 0 ] || { echo "release-assets: release $ID has no assets" >&2; exit 1; }
chmod +x "$OUT"/governor-* 2>/dev/null || true
ls -l "$OUT"
