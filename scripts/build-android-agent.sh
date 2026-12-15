#!/usr/bin/env bash
set -euo pipefail

# Compiles internal/mcpserver/android_agent/GbxTouchAgent.java into the tiny
# Dalvik bytecode bundle internal/mcpserver/gbx_touch_agent.dex embedded by Go.
# Requires JDK (javac) and Android SDK (android.jar + d8).

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SRC="$ROOT/internal/mcpserver/android_agent/GbxTouchAgent.java"
OUT_JAR="$ROOT/internal/mcpserver/gbx_touch_agent.jar"

ANDROID_SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-/opt/android-sdk}}"
ANDROID_JAR="${ANDROID_JAR:-}"
if [ -z "$ANDROID_JAR" ]; then
  for api in 36 35 34 33; do
    if [ -f "$ANDROID_SDK/platforms/android-$api/android.jar" ]; then
      ANDROID_JAR="$ANDROID_SDK/platforms/android-$api/android.jar"
      break
    fi
  done
fi
if [ -z "$ANDROID_JAR" ] || [ ! -f "$ANDROID_JAR" ]; then
  echo "error: android.jar not found under $ANDROID_SDK/platforms" >&2
  exit 1
fi

D8_BIN="${D8_BIN:-$(command -v d8 || true)}"
if [ -z "$D8_BIN" ]; then
  for candidate in \
    "$ANDROID_SDK/cmdline-tools/latest/bin/d8" \
    "$ANDROID_SDK/build-tools/35.0.0/d8" \
    "$ANDROID_SDK/build-tools/34.0.0/d8" \
    "$ANDROID_SDK/build-tools/33.0.2/d8"; do
    if [ -x "$candidate" ]; then
      D8_BIN="$candidate"
      break
    fi
  done
fi
if [ -z "$D8_BIN" ] || [ ! -x "$D8_BIN" ]; then
  echo "error: Android SDK d8 not found" >&2
  exit 1
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

mkdir -p "$TMP_DIR/classes"
javac -source 8 -target 8 -bootclasspath "$ANDROID_JAR" -Xlint:-options -d "$TMP_DIR/classes" "$SRC"
"$D8_BIN" --release --min-api 24 --lib "$ANDROID_JAR" --output "$TMP_DIR/gbx_touch_agent.jar" \
  "$TMP_DIR/classes/com/acpldev/gbx/"*.class

cp "$TMP_DIR/gbx_touch_agent.jar" "$OUT_JAR"
chmod 644 "$OUT_JAR"
echo "Built $OUT_JAR ($(wc -c < "$OUT_JAR") bytes)"
