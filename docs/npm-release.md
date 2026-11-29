# Platform-specific npm releases

The launcher package remains `@grokbuildx/gbx`. Its exact-version optional dependencies each contain one native binary, with npm `os` and `cpu` metadata selecting the current platform:

| Package suffix | Release asset |
| --- | --- |
| `darwin-x64` | `gbx-darwin-amd64.gz` |
| `darwin-arm64` | `gbx-darwin-arm64.gz` |
| `linux-x64` | `gbx-linux-amd64.gz` |
| `linux-arm64` | `gbx-linux-arm64.gz` |
| `win32-x64` | `gbx-win32-x64.exe.gz` |
| `win32-arm64` | `gbx-win32-arm64.exe.gz` |

Each suffix is prefixed with `@grokbuildx/gbx-`. The launcher contains no native binaries: its `gbx` command is the `bin/gbx.exe` placeholder, which the `bin/install.js` postinstall replaces with a hard link to (or copy of) the platform binary. The installed command therefore runs without Node.js.

The placeholder has no shebang, so npm's Windows shim executes the placed binary directly. When postinstall did not run (`--ignore-scripts`, pnpm or bun without trusted scripts, `--omit=optional`), Unix shells run the placeholder with `sh`, which hands off to `node bin/wrapper.js`; `node bin/install.js` places the binary afterwards. Older bundled installations are still recognized by the wrapper.

## Publishing credentials

The release workflow publishes with npm Trusted Publishing (GitHub Actions OIDC via `id-token: write`) and requires no `NPM_TOKEN` secret. The npm job intentionally omits `NODE_AUTH_TOKEN` and `actions/setup-node`'s `registry-url` so no empty `_authToken` line in `.npmrc` blocks npm's automatic OIDC token exchange. `npm publish --provenance` records build provenance alongside each upload.

All seven packages must trust `release.yml` in `grokbuildx/gbx` (`@grokbuildx/gbx` plus the six `@grokbuildx/gbx-<os>-<arch>` packages). To configure (or add a future platform package once it has been published at least once):

```bash
for pkg in gbx gbx-darwin-x64 gbx-darwin-arm64 gbx-linux-x64 gbx-linux-arm64 gbx-win32-x64 gbx-win32-arm64; do
  npx -y npm@latest trust github "@grokbuildx/$pkg" --file release.yml --repository grokbuildx/gbx --allow-publish -y
done
```

`npm trust` needs npm 11.15 or newer, an existing package, and a browser 2FA confirmation per call. Alternatively, add the GitHub Actions Trusted Publisher (`grokbuildx` / `gbx` / `release.yml`) under each package's **Settings -> Trusted Publisher** page on npmjs.com. Any legacy `NPM_TOKEN` repository secret can be removed (`gh secret delete NPM_TOKEN -R grokbuildx/gbx`).

## Release workflow

`node scripts/build-npm-packages.js vMAJOR.MINOR.PATCH` validates all six compressed release assets under `dist/` and stages seven packages under `dist/npm/`. A release tag is the npm version with a leading `v`: `v1.0.0` publishes `1.0.0`, and `v1.0.0-0` publishes the prerelease `1.0.0-0` under the `latest` dist-tag (npm 11 requires an explicit tag for prereleases).

`node scripts/publish-npm-packages.js dist/npm` skips versions that already exist, publishes the six platform packages in parallel, and publishes the launcher once npm has accepted all six. It does not wait for npm to serve them: npm can take from about one to more than thirteen minutes per package, and an install in that window skips the unresolved optional dependency without failing. `bin/install.js` then downloads the same `.gz` asset from the GitHub release (`GBX_RELEASE_DOWNLOAD_URL` overrides the base URL), verifies it against `SHA256SUMS`, and places it; the npm job runs after the GitHub release job for that reason. A failed download fails the install. Reruns safely continue from already-published versions.

The launcher declares `engines.node >=22`.

`node --test scripts/npm-packages.test.js` checks the package layout, supported targets, binary resolution, postinstall placement, the GitHub release download when npm skipped the platform package, the placeholder fallback, legacy installs, CLI argument forwarding and exit codes. Packaging checks do not publish anything or require registry credentials.
