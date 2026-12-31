# Pinned Runtime (`gbx-runtime-gb`)

gbx release binaries for macOS and Linux pin a `grok` runtime compiled from the
open-source [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb)
fork of [xai-org/grok-build](https://github.com/xai-org/grok-build) (Apache
License 2.0, see [LICENSE](LICENSE)).

- `VERSION` pins the exact GitHub Release tag in `haiboyuwen/gbx-runtime-gb`
  (for example `v1.0.45`, `v1.0.45-1`).
- The release workflow downloads `manifest.json` from that release, validates
  its commit SHA and per-platform SHA-256 checksums, and passes `GROK_TAG`,
  `GROK_VERSION`, `GROK_REVISION`, and `GROK_SHA256` to `scripts/build-release.sh`
  to stamp into `internal/grokbundle`.
- At runtime gbx downloads `gbx-runtime-<os>-<arch>.gz` from
  `https://github.com/haiboyuwen/gbx-runtime-gb/releases/download/<tag>/` on
  first launch, verifies the stamped SHA-256, unpacks it to
  `~/.gbx/grok/<tag>-<commit>/grok`, and launches it with
  `GROK_DISABLE_AUTOUPDATER=1` and `GROK_CHANGELOG_OFFLINE=1`. Upgrading gbx
  downloads nothing unless the pinned runtime release changed.

To move to a newer runtime release, update `VERSION` and cut a `gbx` release.
To run a different runtime binary, set `GBX_GROK_BIN`.
