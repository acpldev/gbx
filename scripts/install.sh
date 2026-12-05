#!/usr/bin/env bash
# gbx installer / updater for macOS and Linux.
#
#   curl -fsSL https://acpldev.github.io/install.sh | bash
#
# Re-running it upgrades an existing install in place.
#
# Environment:
#   GBX_VERSION      Release to install (e.g. 1.0.0-11 or v1.0.0-11). Default: latest.
#   GBX_INSTALL_DIR  Where to put the binary. Default: the directory of an existing
#                    `gbx` on PATH, else ~/.local/bin.
#   GBX_REPO         GitHub repo to download from. Default: acpldev/gbx.
set -euo pipefail

REPO="${GBX_REPO:-acpldev/gbx}"
VERSION="${GBX_VERSION:-${1:-}}"

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 \
  || die "curl or wget is required"
command -v gzip >/dev/null 2>&1 || die "gzip is required"

fetch() { # fetch <url> <dest>
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 -o "$2" "$1"
  else
    wget -q -O "$2" "$1"
  fi
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    die "sha256sum or shasum is required to verify the download"
  fi
}

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux)  os=linux ;;
  *) die "unsupported OS: $(uname -s) (Windows: use install.ps1)" ;;
esac
case "$(uname -m)" in
  x86_64|amd64)  arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) die "unsupported architecture: $(uname -m)" ;;
esac
# A Rosetta-translated shell on Apple Silicon reports x86_64; prefer native.
if [ "$os" = darwin ] && [ "$arch" = amd64 ] \
  && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || echo 0)" = 1 ]; then
  arch=arm64
fi

archive="gbx-${os}-${arch}.gz"
if [ -n "$VERSION" ]; then
  tag="v${VERSION#v}"
  base="https://github.com/${REPO}/releases/download/${tag}"
else
  tag="latest"
  base="https://github.com/${REPO}/releases/latest/download"
fi

# Pick the install directory:
#   1. GBX_INSTALL_DIR if set;
#   2. the directory of a gbx already on PATH (so re-running upgrades it in
#      place), unless that copy is owned by a package manager (npm);
#   3. /usr/local/bin if writable (already on PATH), else ~/.local/bin.
npm_owned=""
dir=""
if [ -n "${GBX_INSTALL_DIR:-}" ]; then
  dir="$GBX_INSTALL_DIR"
elif existing="$(command -v gbx 2>/dev/null)" && [ -n "$existing" ]; then
  resolved="$(readlink -f "$existing" 2>/dev/null || echo "$existing")"
  case "$resolved" in
    */node_modules/*) npm_owned="$resolved" ;;
    *) dir="$(dirname "$resolved")" ;;
  esac
fi
if [ -z "$dir" ]; then
  if [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
    dir=/usr/local/bin
  else
    dir="$HOME/.local/bin"
  fi
fi
mkdir -p "$dir"
[ -w "$dir" ] || die "$dir is not writable; set GBX_INSTALL_DIR to a writable directory"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

say "Downloading gbx (${tag}, ${os}/${arch})..."
fetch "${base}/${archive}" "$tmp/$archive" || die "download failed: ${base}/${archive}"
fetch "${base}/SHA256SUMS" "$tmp/SHA256SUMS" || die "download failed: ${base}/SHA256SUMS"

want="$(awk -v f="$archive" '{n=$2; sub(/^\*/, "", n)} n==f {print tolower($1)}' "$tmp/SHA256SUMS")"
[ -n "$want" ] || die "SHA256SUMS lists no checksum for $archive"
got="$(sha256_of "$tmp/$archive")"
[ "$got" = "$want" ] || die "checksum mismatch for $archive (got $got, want $want)"

gzip -dc "$tmp/$archive" > "$tmp/gbx"
chmod 0755 "$tmp/gbx"
[ "$os" = darwin ] && xattr -d com.apple.quarantine "$tmp/gbx" >/dev/null 2>&1 || true

# Stage next to the target, then rename: atomic, and safe while gbx is running.
mv -f "$tmp/gbx" "$dir/.gbx.new.$$"
mv -f "$dir/.gbx.new.$$" "$dir/gbx"

say "Installed: $dir/gbx"
case ":$PATH:" in
  *":$dir:"*) ;;
  *)
    say ""
    say "$dir is not on your PATH. Add it, e.g.:"
    say "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.zshrc   # or ~/.bashrc"
    ;;
esac
if [ -n "$npm_owned" ]; then
  say ""
  say "Found an npm-installed gbx at $npm_owned; it was left untouched."
  say "Remove it so it does not shadow this install:"
  say "  npm uninstall -g @grokbuildx/gbx"
fi
say "Run 'gbx --help' to get started."
