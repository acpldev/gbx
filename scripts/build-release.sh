#!/usr/bin/env bash
set -euo pipefail

# One target per runner: avoid competing cross-compilers. Keep release flags
# identical locally and in CI; preserve the existing raw-binary install flow.
: "${GOOS:?GOOS must be set}"
: "${GOARCH:?GOARCH must be set}"
: "${OUTPUT:?OUTPUT must be set}"
VERSION="${VERSION:-dev}"
case "$GOOS/$GOARCH" in
  darwin/amd64|darwin/arm64|linux/amd64|linux/arm64|windows/amd64|windows/arm64) ;;
  *) echo "Unsupported release target: $GOOS/$GOARCH" >&2; exit 1 ;;
esac

export CGO_ENABLED=0
LDFLAGS="-s -w -X github.com/acpldev/gbx/cmd.Version=$VERSION"
if [[ -n "${GOOGLE_OAUTH_CLIENT_ID:-}" ]]; then
  LDFLAGS="$LDFLAGS -X github.com/acpldev/gbx/internal/cloudsync.googleOAuthClientID=$GOOGLE_OAUTH_CLIENT_ID"
fi
if [[ -n "${GOOGLE_OAUTH_CLIENT_SECRET:-}" ]]; then
  LDFLAGS="$LDFLAGS -X github.com/acpldev/gbx/internal/cloudsync.googleOAuthClientSecret=$GOOGLE_OAUTH_CLIENT_SECRET"
fi
# GROK_TAG / GROK_VERSION / GROK_REVISION / GROK_SHA256: the open-source runtime
# release this gbx pins, published by haiboyuwen/gbx-runtime-gb (see
# third_party/grok-build/VERSION). gbx downloads and verifies it on first use;
# without them gbx uses a system Grok Build.
root="$(cd "$(dirname "$0")/.." && pwd)"
if [[ -n "${GROK_SHA256:-}" ]]; then
  [[ "$GROK_SHA256" =~ ^[0-9a-f]{64}$ ]] || { echo "GROK_SHA256 must be a sha256 hex digest" >&2; exit 1; }
  : "${GROK_VERSION:?GROK_VERSION is required with GROK_SHA256}"
  : "${GROK_REVISION:?GROK_REVISION is required with GROK_SHA256}"
  [[ "$GROK_REVISION" =~ ^[0-9a-f]{40}$ ]] || { echo "GROK_REVISION must be a 40-char git commit SHA" >&2; exit 1; }
  grok_tag="${GROK_TAG:-}"
  if [[ -z "$grok_tag" && -f "$root/third_party/grok-build/VERSION" ]]; then
    grok_tag="$(tr -d '[:space:]' < "$root/third_party/grok-build/VERSION")"
  fi
  if [[ -z "$grok_tag" ]]; then
    grok_tag="v${GROK_VERSION#v}"
  fi
  LDFLAGS="$LDFLAGS -X github.com/acpldev/gbx/internal/grokbundle.Tag=$grok_tag"
  LDFLAGS="$LDFLAGS -X github.com/acpldev/gbx/internal/grokbundle.Version=$GROK_VERSION"
  LDFLAGS="$LDFLAGS -X github.com/acpldev/gbx/internal/grokbundle.Revision=$GROK_REVISION"
  LDFLAGS="$LDFLAGS -X github.com/acpldev/gbx/internal/grokbundle.SHA256=$GROK_SHA256"
fi
mkdir -p "$(dirname "$OUTPUT")"
OUTPUT="$(cd "$(dirname "$OUTPUT")" && pwd)/$(basename "$OUTPUT")"
(cd "$root" && go build -trimpath -ldflags="$LDFLAGS" -o "$OUTPUT" .)
