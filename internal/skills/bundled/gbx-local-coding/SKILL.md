---
name: gbx-local-coding
description: Use when working on local Git repositories in Gemini for Mac Tasks mode (or another MCP host) with connected folders and @gbx-mcp — inspecting repos, editing files, managing Git worktrees, running Go/Swift/Xcode/Node/Homebrew builds and tests, or committing changes with minimal approval prompts. Do NOT trigger for standalone desktop app automation (use gbx-macos or gbx-windows), browser tab/DOM inspection (use gbx-chrome), or Android/iOS device automation (use gbx-android or gbx-ios).
---

# GBX Local Coding Workflow (Gemini for Mac & MCP Hosts)

Combine **native Connected Folder file tools** (zero popups for edits) with **`@gbx-mcp`** (zero popups for batched multi-repo inspection via `read_batch`, single batched approval per build/test/commit round via `run_batch`).

## Core Principles & Applicability

- **Zero-popup file edits via native tools:** Always edit existing files and create new files with the host's built-in connected-folder file tools when running with `--no-file-tools` / `"no_file_tools": true`. Do not call `@gbx-mcp` `edit_file` or `write_file`, and never work around an unconnected folder by mutating source files through `run_command`.
- **One `read_batch` call for read-only inspection (0 popups):** All read-only `@gbx-mcp` tools (`read_batch`, `workspace_list`, `list_dir`, `read_file`, `search_code`, `git_status`, `git_diff`, `git_log`, `worktree_list`, plus `browser_read_page`/`ui_list_windows`/`ui_inspect`/`ui_screenshot` when `--enable-computer-use` is also active) are annotated `readOnlyHint: true`. Group related reads into ONE `read_batch` call.
- **One `run_batch` call per verification/commit round (1 popup):** Finish all file edits natively first, then chain builds, linters, tests, and (when requested) `git_commit` in ONE `run_batch` call. `run_batch` halts automatically on the first error or non-zero `exit_code`, so `git_commit` never runs if checks fail.
- **macOS App Sandbox awareness:** `Gemini.app` runs inside macOS App Sandbox (`com.apple.security.app-sandbox`), so local stdio `@gbx-mcp` child processes inherit Seatbelt and cannot spawn nested `sandbox-exec` or write into protected `~/Library/Caches/*` or `~/Library/Developer/Xcode/DerivedData`. Always keep caches/derived data in `$TMPDIR` or the workspace and pass `--disable-sandbox` to SwiftPM.
- **Multi-repo & enriched `PATH` out of the box:** `gbx mcp-server` discovers 1-level and 2-level nested Git repos (pass `"workspace": "<repo>"` or `"<group>/<repo>"`), preserves persisted flags (`background_only`, `allowed_apps`, `computer_use`, `no_file_tools`) across `workspace_remove`, and enriches `PATH` with `/opt/homebrew/bin`, `/usr/local/go/bin`, `/etc/paths.d/*`, `mise`, `asdf`, `volta`, `bun`, `cargo`, and `~/go/bin`.

## Workflow

1. **Inspect state in one `read_batch` call:** Check `git_status`, search symbols with `search_code`, and read files with `read_file` (`paths: [...]` supports multi-file reads) in a single call. Never revert or stage unrelated user modifications.
2. **Edit files natively (0 popups):** Apply all planned edits with native connected-folder tools. If the target repo is not connected, stop and ask the user to attach their code root folder via the bottom `文件夹` selector.
3. **Verify and (if asked) commit in one `run_batch` call:** Chain `gofmt` / `go vet` / `go test`, `swift build --disable-sandbox`, `xcodebuild -derivedDataPath ...`, or `npm test` inside `run_command`, followed by `git_commit` with explicit `"paths"` for only the files you intentionally changed.
4. **Iterate cleanly on failures:** If `run_batch` stops on a build/test error, fix all reported errors natively (0 popups), then re-run one fresh `run_batch`.

## Tool Usage Guide

| Tool | When | Key params / Notes |
| :--- | :--- | :--- |
| Native Connected Folder tools | Every file edit or creation | Zero approval popups; required when `--no-file-tools` is enabled. |
| `@gbx-mcp` `read_batch` | Multi-step repo inspection (0 popups) | Group `workspace_list`, `list_dir`, `search_code`, `read_file`, `git_status`, `git_diff`, `git_log`, `worktree_list` (and read-only `browser_read_page`/`ui_inspect` if CUA is enabled). Pass each step's args as a JSON string in `args_json`. |
| `@gbx-mcp` `run_batch` | Builds, tests, linters, worktrees, commits (1 popup) | Chain `run_command`, `worktree_create`/`merge`/`remove`, and `git_commit`. Halts on non-zero `exit_code` unless `continue_on_error: true`. |
| `@gbx-mcp` `worktree_*` | Parallel isolated branch work | `worktree_create` creates an isolated Git worktree under `~/.gbx/serve`; pass `"worktree": "<name>"` to subsequent tools. |
| Native sandboxed terminal | Trivial `/usr/bin` utilities only | Restricted to `/usr/bin:/bin:/usr/sbin:/sbin`; do **not** run `go`, `node`, `npm`, `cargo`, `swift`, `xcodebuild`, or Homebrew tools here. |

## Scope Boundaries & Gotchas

- **Hand off non-coding automation:** Use `gbx-chrome` for browser tabs/DOM/CDP, `gbx-macos` or `gbx-windows` for desktop app UI automation, and `gbx-android` or `gbx-ios` for mobile devices/simulators.
- **SwiftPM inside App Sandbox:** Always pass `--disable-sandbox` and redirect scratch/cache paths: `--scratch-path "${TMPDIR:-/tmp}/swift-build" --cache-path "${TMPDIR:-/tmp}/swiftpm-cache"` (or invoke `swiftc` directly for standalone harnesses). Avoid wrapper scripts that invoke plain `swift build`.
- **Xcode inside App Sandbox:** Always pass `-derivedDataPath "${TMPDIR:-/tmp}/xcode-dd"` (and `-clonedSourcePackagesDirPath "${TMPDIR:-/tmp}/xcode-spm"` when using SPM packages).
- **Go cache inside App Sandbox:** If `~/Library/Caches/go-build` is denied, set `GOCACHE="${TMPDIR:-/tmp}/go-build"` (and `GOMODCACHE` if needed).
- **Secrets & Git hygiene:** Never read, print, or commit plaintext secrets (`~/.gbx/config.yaml`, `.env`, API keys, tokens). Always pass explicit `"paths"` to `git_commit`.
- **`args_json` encoding:** Every step in `read_batch` and `run_batch` expects `"args_json"` to be a JSON-encoded string (use `"{}"` when no arguments are needed).

## Examples

### Example 1: Zero-Popup Multi-Step Inspection (`read_batch`)

```json
{
  "steps": [
    {"tool": "git_status", "args_json": "{\"workspace\":\"gbx\"}"},
    {"tool": "search_code", "args_json": "{\"workspace\":\"gbx\",\"query\":\"NoFileTools\"}"},
    {"tool": "read_file", "args_json": "{\"workspace\":\"gbx\",\"paths\":[\"go.mod\",\"cmd/mcp_server.go\"]}"}
  ]
}
```

### Example 2: Single-Approval Go Verify + Commit (`run_batch`)

```json
{
  "steps": [
    {
      "tool": "run_command",
      "args_json": "{\"workspace\":\"gbx\",\"command\":\"test -z \\\"$(gofmt -l .)\\\" && go vet ./... && go test -race ./...\",\"timeout_seconds\":180}"
    },
    {
      "tool": "git_commit",
      "args_json": "{\"workspace\":\"gbx\",\"message\":\"feat: ...\",\"paths\":[\"cmd/mcp_server.go\"]}"
    }
  ]
}
```

### Example 3: Single-Approval SwiftPM / Xcode Verify (`run_batch`)

```json
{
  "steps": [
    {
      "tool": "run_command",
      "args_json": "{\"workspace\":\"org/mylib\",\"command\":\"swift build --disable-sandbox --scratch-path \\\"${TMPDIR:-/tmp}/mylib-build\\\" --cache-path \\\"${TMPDIR:-/tmp}/swiftpm-cache\\\" --product MyLib\",\"timeout_seconds\":180}"
    }
  ]
}
```

```json
{
  "steps": [
    {
      "tool": "run_command",
      "args_json": "{\"workspace\":\"org/myapp\",\"command\":\"xcodebuild -project MyApp.xcodeproj -scheme MyApp -configuration Debug -derivedDataPath \\\"${TMPDIR:-/tmp}/myapp-dd\\\" test\",\"timeout_seconds\":240}"
    }
  ]
}
```
