#!/usr/bin/env bash
# gbx installer / updater for macOS and Linux.
#
#   curl -fsSL https://acpldev.github.io/install.sh | bash
#
# Re-running it upgrades an existing install in place.
#
# Environment:
#   GBX_VERSION         Release to install (e.g. 1.0.0-17 or v1.0.0-17). Default: latest.
#   GBX_INSTALL_DIR     Where to put the binary. Default: /usr/local/bin when run as root,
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

fetch_quiet() { # fetch_quiet <url> <dest>
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 --connect-timeout 15 -o "$2" "$1"
  else
    wget -q -O "$2" "$1"
  fi
}

file_size_bytes() {
  if [ ! -f "$1" ]; then
    printf '0\n'
    return 0
  fi
  if stat -c %s "$1" 2>/dev/null; then
    return 0
  fi
  if stat -f %z "$1" 2>/dev/null; then
    return 0
  fi
  wc -c < "$1" 2>/dev/null | tr -d '[:space:]' || printf '0\n'
}

content_length_from_headers() {
  [ -f "$1" ] || return 0
  awk '
    { sub(/\r$/, "") }
    /^HTTP\// { status = $2 + 0; len = 0; next }
    tolower($1) == "content-length:" && status >= 200 && status < 300 {
      v = $2 + 0
      if (v > 0) len = v
    }
    END { if (len > 0) print len }
  ' "$1" 2>/dev/null || true
}

format_progress() { # format_progress <done_bytes> <total_bytes>
  awk -v d="${1:-0}" -v t="${2:-0}" 'BEGIN {
    mb = 1048576
    kb = 1024
    if (t > 0) {
      if (d > t) d = t
      pct = int((d * 100) / t)
      if (t >= mb) {
        printf "%.1f of %.1f MB (%d%%)", d / mb, t / mb, pct
      } else {
        printf "%.0f of %.0f KB (%d%%)", d / kb, t / kb, pct
      }
    } else if (d > 0) {
      if (d >= mb) {
        printf "%.1f MB", d / mb
      } else {
        printf "%.0f KB", d / kb
      }
    }
  }'
}

fetch_archive() { # fetch_archive <url> <dest> <label>
  local url="$1" dest="$2" label="$3"
  local hdr="$tmp/download.headers"
  local err="$tmp/download.stderr"
  rm -f "$hdr" "$err" "$dest"

  if [ -t 1 ]; then
    if command -v curl >/dev/null 2>&1; then
      curl -fsSL -D "$hdr" --retry 3 --connect-timeout 15 -o "$dest" "$url" 2>"$err" &
    else
      wget -q -O "$dest" "$url" 2>"$err" &
    fi
    dl_pid=$!

    local total=0 done_bytes=0 progress=""
    printf 'Downloading %s...' "$label"
    while kill -0 "$dl_pid" 2>/dev/null; do
      if [ "$total" = "0" ]; then
        total="$(content_length_from_headers "$hdr")"
        [ -n "$total" ] || total=0
      fi
      done_bytes="$(file_size_bytes "$dest")"
      progress="$(format_progress "$done_bytes" "$total")"
      if [ -n "$progress" ]; then
        printf '\r\033[KDownloading %s...  %s' "$label" "$progress"
      fi
      sleep 0.15 2>/dev/null || sleep 1
    done

    local rc=0
    wait "$dl_pid" || rc=$?
    dl_pid=""
    if [ "$rc" -ne 0 ]; then
      printf '\n'
      if [ -s "$err" ]; then
        cat "$err" >&2
      fi
      return "$rc"
    fi

    done_bytes="$(file_size_bytes "$dest")"
    total="$(content_length_from_headers "$hdr")"
    [ -n "$total" ] || total="$done_bytes"
    progress="$(format_progress "$done_bytes" "$total")"
    if [ -n "$progress" ]; then
      printf '\r\033[KDownloading %s...  %s\n' "$label" "$progress"
    else
      printf '\n'
    fi
  else
    if command -v curl >/dev/null 2>&1; then
      curl -fsSL -D "$hdr" --retry 3 --connect-timeout 15 -o "$dest" "$url" || return $?
    else
      wget -q -O "$dest" "$url" || return $?
    fi
    local done_bytes total progress
    done_bytes="$(file_size_bytes "$dest")"
    total="$(content_length_from_headers "$hdr")"
    [ -n "$total" ] || total="$done_bytes"
    progress="$(format_progress "$done_bytes" "$total")"
    if [ -n "$progress" ]; then
      say "Downloading ${label}...  ${progress}"
    else
      say "Downloading ${label}..."
    fi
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

canonical_path() {
  local p="$1"
  local resolved=""
  if resolved="$(readlink -f "$p" 2>/dev/null)" && [ -n "$resolved" ]; then
    printf '%s\n' "$resolved"
    return 0
  fi
  local dir_part base_part dir_abs
  dir_part="$(dirname "$p")"
  base_part="$(basename "$p")"
  if dir_abs="$(cd "$dir_part" 2>/dev/null && pwd -P)"; then
    printf '%s/%s\n' "${dir_abs%/}" "$base_part"
  else
    printf '%s\n' "$p"
  fi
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

warn_other_installs() {
  local installed="$1"
  local installed_canon
  installed_canon="$(canonical_path "$installed")"
  local seen=":"
  local candidate="" cand_canon="" link_target=""

  # Surface any older gbx copies elsewhere on PATH (e.g. from `go install`,
  # `npm install -g`, or an older `/usr/local/bin` install) with removal steps.
  while IFS= read -r candidate; do
    [ -n "$candidate" ] || continue
    cand_canon="$(canonical_path "$candidate")"
    if [ "$cand_canon" = "$installed_canon" ] || [ "$candidate" = "$installed" ]; then
      continue
    fi
    case "$seen" in
      *":$cand_canon:"*) continue ;;
    esac
    seen="${seen}${cand_canon}:"

    link_target="$(readlink "$candidate" 2>/dev/null || true)"
    case "${cand_canon}:${link_target}" in
      */node_modules/*)
        say ""
        say "Found an npm-installed gbx at $candidate; it was left untouched."
        say "Remove it so it does not shadow this install:"
        say "  npm uninstall -g @grokbuildx/gbx"
        ;;
      *)
        say ""
        say "Found another gbx at $candidate."
        say "Remove the old copy so your shell uses $installed:"
        say "  rm -f \"$candidate\""
        ;;
    esac
  done < <(type -aP gbx 2>/dev/null || true)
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

# Always install into a predictable user-owned directory (~/.local/bin by
# default, or /usr/local/bin when run as root) rather than hijacking a Go SDK
# GOPATH/bin, npm, or package-manager directory found on PATH.
if [ -n "${GBX_INSTALL_DIR:-}" ]; then
  dir="$GBX_INSTALL_DIR"
elif [ "$(id -u)" = "0" ] && [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
  dir="/usr/local/bin"
else
  [ -n "${HOME:-}" ] || die "HOME is not set; set GBX_INSTALL_DIR explicitly"
  dir="$HOME/.local/bin"
fi

mkdir -p "$dir" 2>/dev/null || die "cannot create $dir; set GBX_INSTALL_DIR to a writable directory"
dir="$(cd "$dir" && pwd)"
[ -w "$dir" ] || die "$dir is not writable; re-run with sudo or set GBX_INSTALL_DIR to a writable directory"

tmp="$(mktemp -d)"
stage=""
dl_pid=""
cleanup() {
  if [ -n "$dl_pid" ]; then
    kill "$dl_pid" 2>/dev/null || true
    wait "$dl_pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
  if [ -n "$stage" ]; then
    rm -f "$stage"
  fi
}
trap cleanup EXIT

say "Installing gbx (${tag}, ${os}/${arch})..."
fetch_archive "${base}/${archive}" "$tmp/$archive" "$archive" || die "download failed: ${base}/${archive}"
fetch_quiet "${base}/SHA256SUMS" "$tmp/SHA256SUMS" || die "download failed: ${base}/SHA256SUMS"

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
warn_other_installs "$dir/gbx"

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
