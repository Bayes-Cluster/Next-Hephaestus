#!/bin/sh
# Install the heph CLI from Next-Hephaestus GitHub Releases.
#
#   install.sh          install the latest stable release
#   install.sh --edge   install the latest master build (the rolling "edge"
#                       pre-release published by .github/workflows/edge.yml)
#
# Override the target directory with HEPH_INSTALL_DIR (default /usr/local/bin).
#
# POSIX sh with no pipefail: the README pipes this script into /bin/sh, which
# is dash on Debian and Ubuntu and rejects `set -o pipefail`. The only
# pipeline here is the checksum check, whose status is the checker's anyway.
set -eu

REPO="Bayes-Cluster/Next-Hephaestus"
BASE="https://github.com/${REPO}"
RAW_URL="https://raw.githubusercontent.com/${REPO}/master/scripts/install.sh"

die() {
  printf 'install.sh: %s\n' "$1" >&2
  exit 1
}

usage() {
  cat >&2 <<EOF
Usage: sh install.sh [--edge]

  --edge  install the latest master build instead of the latest release

Environment:
  HEPH_INSTALL_DIR  target directory (default: /usr/local/bin)
EOF
}

case "${1:-}" in
  '') ;;
  --edge) edge=1 ;;
  -h|--help) usage; exit 0 ;;
  *) usage >&2; exit 1 ;;
esac
if [ "$#" -gt 1 ]; then
  usage >&2
  exit 1
fi

# Only darwin/linux on amd64/arm64 have release assets; anything else gets the
# build-from-source hint instead of a wrong or missing binary.
case "$(uname -s)" in
  Darwin) os=darwin; sum=shasum ;;
  Linux) os=linux; sum=sha256sum ;;
  *) die "unsupported OS '$(uname -s)' — build from source instead: make build-heph" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) die "unsupported architecture '$(uname -m)' — build from source instead: make build-heph" ;;
esac
asset="heph-${os}-${arch}"

install_dir=${HEPH_INSTALL_DIR:-/usr/local/bin}
# Every write (downloads included) happens inside the install directory, so
# the script cannot scatter files anywhere else. It never elevates privileges;
# on a permission failure it prints the exact command to re-run instead.
mkdir -p "$install_dir" 2>/dev/null || true
if [ ! -w "$install_dir" ]; then
  # $0 carries a slash when the script runs from a file on disk and none in
  # piped mode (curl | sh), which is how the hint picks the right re-run form.
  # The edge flag is part of the word so the hint has no trailing space.
  case "$0" in
    */*) die "'$install_dir' is not writable — re-run elevated: sudo sh '$0'${edge:+ --edge}" ;;
    *) die "'$install_dir' is not writable — re-run elevated: curl -fsSL '$RAW_URL' | sudo sh -s --${edge:+ --edge}" ;;
  esac
fi
stage=$(mktemp -d "${install_dir}/.heph-install.XXXXXX")
trap 'rm -rf "$stage"' EXIT
# dash skips the EXIT trap when killed by a fatal signal, so an interrupted
# download would leave the staging directory behind; catching the signal with
# an explicit exit routes it back through the cleanup.
trap 'exit 1' INT TERM HUP

# -f fails on HTTP errors, -L follows redirects, --proto =https refuses any
# non-HTTPS hop. Each fetched URL is then checked to end on the hosts GitHub
# serves release assets from, so a redirect cannot move the download elsewhere.
fetch() {
  final=$(curl -fsSL --proto '=https' -o "$2" -w '%{url_effective}' "$1") \
    || die "could not download $1"
  case "$final" in
    https://github.com/*|https://objects.githubusercontent.com/*|https://release-assets.githubusercontent.com/*) ;;
    *) die "download redirected to a host outside github.com: $final" ;;
  esac
}

if [ "${edge:-0}" -eq 1 ]; then
  # The edge pre-release is recreated on tag "edge" by every master build.
  tag=edge
else
  # /releases/latest redirects to /releases/tag/<tag>; reading the final URL
  # resolves the newest stable release on github.com alone, without the JSON
  # API and its unauthenticated rate limit.
  final=$(curl -fsSL --proto '=https' -o /dev/null -w '%{url_effective}' "${BASE}/releases/latest") \
    || die "could not resolve the latest release"
  case "$final" in
    https://github.com/*) ;;
    *) die "release resolution redirected to a host outside github.com: $final" ;;
  esac
  tag=${final##*/}
  case "$tag" in
    ''|*[!A-Za-z0-9._-]*) die "unexpected release tag from ${BASE}/releases/latest: $tag" ;;
  esac
fi

fetch "${BASE}/releases/download/${tag}/${asset}" "${stage}/${asset}"
fetch "${BASE}/releases/download/${tag}/SHA256SUMS" "${stage}/SHA256SUMS"

# Refuse to install anything the checksum file does not cover: a missing or
# renamed asset means the release layout changed under us.
line=$(grep -E "^[0-9a-fA-F]{64}[[:space:]]+${asset}\$" "${stage}/SHA256SUMS") || true
if [ -z "$line" ]; then
  die "SHA256SUMS of release $tag has no entry for $asset — refusing to install"
fi
if [ "$sum" = shasum ]; then
  (cd "$stage" && printf '%s\n' "$line" | shasum -a 256 -c -)
else
  (cd "$stage" && printf '%s\n' "$line" | sha256sum -c -)
fi

# Everything past this point is local: no network call after the checksum
# check, so an install can never mix a newer download into a verified file.
mv "${stage}/${asset}" "${install_dir}/heph"
chmod 755 "${install_dir}/heph"

echo "installed ${tag} ${asset} -> ${install_dir}/heph"
