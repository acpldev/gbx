#!/usr/bin/env bash
# gbx installer / updater for macOS and Linux.
#
#   curl -fsSL https://acpldev.github.io/install.sh | bash
#
# Re-running it upgrades an existing install in place.
#
# Environment:
#   GBX_VERSION         Release to install (e.g. 1.0.0-17 or v1.0.0-17). Default: latest.
#   GBX_INSTALL_DIR     Where to put the binary. Default: the directory of an existing
#                       `gbx` on PATH (unless npm-owned), /usr/local/bin when run as root,
#                       else ~/.local/bin.
#   GBX_NO_MODIFY_PATH  Set to 1 to skip automatically adding the install directory to
#                       your shell profile when it is not on PATH.
#   GBX_REPO            GitHub repo to download from. Default: acpldev/gbx.
#   GBX_DOWNLOAD_BASE   Override release download base URL (for mirrors or testing).
set -euo pipefail

REPO="${GBX_REPO:-acpldev/gbx}"
VERSION="${GBX_VERSION:-${1:-}}"

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 \
  || die "curl or wget is required to install or upgrade gbx"
command -v gzip >/dev/null 2>&1 || die "gzip is required to unpack gbx"

fetch() { # fetch <url> <dest> [show_progress]
  local url="$1" dest="$2" show_progress="${3:-0}"
  if command -v curl >/dev/null 2>&1; then
    if [ "$show_progress" = "1" ] && [ -t 2 ]; then
      curl -fSL --progress-bar --retry 3 --connect-timeout 15 -o "$dest" "$url"
    else
      curl -fsSL --retry 3 --connect-timeout 15 -o "$dest" "$url"
    fi
  else
    wget -q -O "$dest" "$url"
  fi
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print tolower($1)}'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha256 "$1" | awk '{print tolower($NF)}'
  else
    die "sha256sum, shasum, or openssl is required to verify the download"
  fi
}

strip_trailing_slashes() {
  local p="$1"
  while [ "$p" != "/" ] && [ "${p%/}" != "$p" ]; do
    p="${p%/}"
  done
  printf '%s\n' "$p"
}

path_contains() {
  case ":${PATH:-}:" in
    *":$1:"*|*":$1/:"*) return 0 ;;
    *) return 1 ;;
  esac
}

profile_has_dir() {
  local file="$1" target="$2"
  [ -f "$file" ] || return 1
  if grep -Fq -- "$target" "$file" 2>/dev/null; then
    return 0
  fi
  if [ -n "${HOME:-}" ]; then
    local home_clean
    home_clean="$(strip_trailing_slashes "$HOME")"
    if [ "$target" = "$home_clean" ]; then
      grep -Fq -- '$HOME' "$file" 2>/dev/null && return 0
    elif [ "${target#"$home_clean/"}" != "$target" ]; then
      local rel="${target#"$home_clean/"}"
      grep -Fq -- "\$HOME/$rel" "$file" 2>/dev/null && return 0
      grep -Fq -- "\${HOME}/$rel" "$file" 2>/dev/null && return 0
      grep -Fq -- "~/$rel" "$file" 2>/dev/null && return 0
    fi
  fi
  return 1
}

configure_path() {
  local target="$1"
  if path_contains "$target"; then
    return 0
  fi

  local path_expr="$target"
  if [ -n "${HOME:-}" ]; then
    local home_clean
    home_clean="$(strip_trailing_slashes "$HOME")"
    if [ "$target" = "$home_clean" ]; then
      path_expr='$HOME'
    elif [ "${target#"$home_clean/"}" != "$target" ]; then
      path_expr="\$HOME/${target#"$home_clean/"}"
    fi
  fi

  local shell_name="${SHELL:-}"
  shell_name="${shell_name##*/}"
  local export_line="export PATH=\"${path_expr}:\$PATH\""
  local is_fish=0

  if [ "$shell_name" = "fish" ]; then
    is_fish=1
    export_line="set -gx PATH \"${path_expr}\" \$PATH"
  fi

  if [ "${GBX_NO_MODIFY_PATH:-0}" = "1" ] || [ -z "${HOME:-}" ]; then
    say ""
    say "$target is not on your PATH. Add it to your shell profile:"
    say "  $export_line"
    return 0
  fi

  local profile_files=()
  case "$shell_name" in
    zsh)
      profile_files=("$HOME/.zshrc" "$HOME/.zprofile" "$HOME/.zshenv")
      ;;
    bash)
      if [ "$os" = darwin ]; then
        profile_files=("$HOME/.bash_profile" "$HOME/.profile" "$HOME/.bashrc")
      else
        profile_files=("$HOME/.bashrc" "$HOME/.bash_profile" "$HOME/.profile")
      fi
      ;;
    fish)
      profile_files=("${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish")
      ;;
    *)
      profile_files=("$HOME/.profile" "$HOME/.bashrc" "$HOME/.zshrc")
      ;;
  esac

  local config_file="" f=""
  for f in "${profile_files[@]}"; do
    if [ -f "$f" ]; then
      config_file="$f"
      break
    fi
  done
  if [ -z "$config_file" ]; then
    config_file="${profile_files[0]}"
  fi

  if profile_has_dir "$config_file" "$target"; then
    say ""
    say "Note: $target is already in $config_file, but not in your current PATH."
    say "Please run 'source $config_file' or restart your terminal to apply."
    return 0
  fi

  if [ "$is_fish" = "1" ]; then
    mkdir -p "$(dirname "$config_file")" 2>/dev/null || true
  fi
  if [ ! -e "$config_file" ]; then
    touch "$config_file" 2>/dev/null || true
  fi

  if [ -w "$config_file" ]; then
    printf '\n# Added by gbx installer\n%s\n' "$export_line" >> "$config_file"
    say ""
    say "Added $target to PATH in $config_file"
    say "Please run 'source $config_file' or restart your terminal to apply."
  else
    say ""
    say "Could not automatically add $target to PATH. Please add it manually:"
    say "  $export_line"
  fi
}

raw_os="$(uname -s)"
case "$raw_os" in
  Darwin) os=darwin ;;
  Linux)  os=linux ;;
  *) die "unsupported OS: $raw_os (Windows: use install.ps1)" ;;
esac

raw_arch="$(uname -m)"
case "$raw_arch" in
  x86_64|amd64)  arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) die "unsupported architecture: $raw_arch" ;;
esac
# A Rosetta-translated shell on Apple Silicon reports x86_64; prefer native.
if [ "$os" = darwin ] && [ "$arch" = amd64 ] \
  && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || echo 0)" = 1 ]; then
  arch=arm64
fi

archive="gbx-${os}-${arch}.gz"
if [ -n "${GBX_DOWNLOAD_BASE:-}" ]; then
  base="${GBX_DOWNLOAD_BASE%/}"
  tag="${VERSION:-custom}"
elif [ -n "$VERSION" ]; then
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
#   3. /usr/local/bin when run as root and writable, else ~/.local/bin.
npm_owned=""
dir=""
if [ -n "${GBX_INSTALL_DIR:-}" ]; then
  dir="$GBX_INSTALL_DIR"
elif existing="$(command -v gbx 2>/dev/null || true)" && [ -n "$existing" ]; then
  resolved="$(readlink -f "$existing" 2>/dev/null || true)"
  link_target="$(readlink "$existing" 2>/dev/null || true)"
  case "${resolved:-$link_target}" in
    */node_modules/*) npm_owned="${resolved:-$existing}" ;;
    *)
      if [ -n "$resolved" ]; then
        dir="$(dirname "$resolved")"
      else
        dir="$(dirname "$existing")"
      fi
      ;;
  esac
fi
if [ -z "$dir" ]; then
  if [ "$(id -u)" = "0" ] && [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
    dir="/usr/local/bin"
  else
    [ -n "${HOME:-}" ] || die "HOME is not set; set GBX_INSTALL_DIR explicitly"
    dir="$HOME/.local/bin"
  fi
fi

mkdir -p "$dir" 2>/dev/null || die "cannot create $dir; set GBX_INSTALL_DIR to a writable directory"
dir="$(cd "$dir" && pwd)"
[ -w "$dir" ] || die "$dir is not writable; re-run with sudo or set GBX_INSTALL_DIR to a writable directory"

tmp="$(mktemp -d)"
stage=""
cleanup() {
  rm -rf "$tmp"
  if [ -n "$stage" ]; then
    rm -f "$stage"
  fi
}
trap cleanup EXIT

say "Installing gbx (${tag}, ${os}/${arch})..."
say "Downloading ${archive}..."
fetch "${base}/${archive}" "$tmp/$archive" 1 || die "download failed: ${base}/${archive}"
fetch "${base}/SHA256SUMS" "$tmp/SHA256SUMS" 0 || die "download failed: ${base}/SHA256SUMS"

say "Verifying SHA-256 checksum..."
want="$(awk -v f="$archive" '{n=$2; sub(/^\*/, "", n)} n==f {print tolower($1)}' "$tmp/SHA256SUMS")"
[ -n "$want" ] || die "SHA256SUMS lists no checksum for $archive"
got="$(sha256_of "$tmp/$archive")"
[ "$got" = "$want" ] || die "checksum mismatch for $archive (got $got, want $want)"

say "Installing to $dir..."
gzip -dc "$tmp/$archive" > "$tmp/gbx"
chmod 0755 "$tmp/gbx"
[ "$os" = darwin ] && xattr -d com.apple.quarantine "$tmp/gbx" >/dev/null 2>&1 || true

# Stage next to the target, then rename: atomic, and safe while gbx is running.
stage="$dir/.gbx.new.$$"
mv -f "$tmp/gbx" "$stage"
mv -f "$stage" "$dir/gbx"
stage=""

installed_version=""
if version_out="$("$dir/gbx" version 2>/dev/null)"; then
  installed_version="$(printf '%s\n' "$version_out" | head -n 1)"
fi

configure_path "$dir"

if [ -n "$npm_owned" ]; then
  say ""
  say "Found an npm-installed gbx at $npm_owned; it was left untouched."
  say "Remove it so it does not shadow this install:"
  say "  npm uninstall -g @grokbuildx/gbx"
elif other="$(command -v gbx 2>/dev/null || true)" && [ -n "$other" ]; then
  other_dir="$(cd "$(dirname "$other")" 2>/dev/null && pwd || dirname "$other")"
  if [ "$other_dir" != "$dir" ]; then
    say ""
    say "Note: another gbx exists at $other; ensure $dir appears earlier on PATH."
  fi
fi

say ""
say "----------------------------------------"
if [ -n "$installed_version" ]; then
  say "Success! $installed_version is ready to use."
else
  say "Success! gbx is ready to use."
fi
say "Installed: $dir/gbx"
say "----------------------------------------"
say "Run 'gbx --help' to get started."
