#!/usr/bin/env bash
# Regenerate apps/web/src/surface/vendor from an idp-eii checkout (design docs/adr/workspace-surface-rendering-design.md 2.2, ADR-0001 D44).
# The copy is byte for byte what the commit holds (read from git, not from the working tree) and is never edited here.
# Usage: bash scripts/update-idp-eii.sh CHECKOUT [COMMIT]     (default commit: the one SOURCE names)
set -euo pipefail
checkout="$(cd "${1:?usage: update-idp-eii.sh CHECKOUT [COMMIT]}" && pwd)"
cd "$(dirname "$0")/../apps/web/src/surface"
commit="${2:-$(sed -n 's/^commit //p' vendor/SOURCE)}"
commit="$(git -C "$checkout" rev-parse --verify "${commit:?no commit}^{commit}")"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
# vectors.json and golden.json are for the tests only; the build check fails if they reach the build.
printf '%s\n' LICENSE catalog/a2ui-catalog.v1.json catalog/catalog.json catalog/currencies.json conformance/vectors.json contract/golden.json ts/runtime/runtime.ts | LC_ALL=C sort -u > "$tmp/files"
umask 022
while read -r f; do
  mkdir -p "$tmp/copy/$(dirname "$f")"
  git -C "$checkout" show "$commit:$f" > "$tmp/copy/$f"
done < "$tmp/files"
{
  echo "# A copy of github.com/idp-xyz/idp-eii made by scripts/update-idp-eii.sh. Do not edit: change idp-eii and copy again."
  echo "commit $commit"
  (cd "$tmp/copy" && xargs sha256sum < "$tmp/files")
} > "$tmp/SOURCE"
rm -rf vendor && mv "$tmp/copy" vendor && mv "$tmp/SOURCE" vendor/SOURCE
chmod 755 vendor
echo "OK: idp-eii $commit, $(wc -l < "$tmp/files") files"
