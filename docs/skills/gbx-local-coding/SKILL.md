---
name: gbx-local-coding
description: Use when working on local Git repositories in Gemini for Mac Tasks mode with connected folders and @gbx-mcp — inspecting repos, editing files, running Go/Swift/Xcode/Node/Homebrew builds and tests, or committing changes with minimal approval prompts.
---

# GBX Local Coding Workflow (Gemini for Mac)

Combine **Gemini's native Connected Folder tools** (zero popups for file edits) with **`@gbx-mcp`** (zero popups for multi-repo reads, single batched approval for host builds/tests/commits).

## 1. Tool Routing Rules

### A. File Edits & Creating Files → Use Native Connected Folder Tools (0 popups)
- Always edit existing files and create new files with Gemini's built-in connected-folder file tools.
- Do **not** call `@gbx-mcp` `edit_file` or `write_file` (they are disabled when `gbx mcp-server` runs with `--no-file-tools` / `"no_file_tools": true`).
- If native file tools fail because the target directory is not attached to the current chat, **stop and ask the user to connect `/Users/yalla/Space/GitHub` using the bottom `文件夹` selector** — never work around it by editing source files via `run_command` (`python3`, `sed`, shell redirection, etc.).

### B. Multi-Repo Reading, Code Search & Git Inspection → Use `@gbx-mcp` `read_batch` (0 popups)
- All read-only `@gbx-mcp` tools (`read_batch`, `workspace_list`, `list_dir`, `read_file`, `search_code`, `git_status`, `git_diff`, `git_log`, `worktree_list`) are annotated `readOnlyHint: true` and execute automatically without confirmation prompts.
- Batch related inspection steps into **one** `read_batch` call instead of making sequential tool calls.
- `gbx-mcp` automatically discovers 1-level and 2-level nested Git repos (e.g., `gbx`, `Swifty/SwiftyKit`, `Swifty/SwiftyDiff`, `Swifty/SwiftyHosts`, `Swifty/SwiftyRedis`, `Swifty/SwiftyEtcd`, `Swifty/SwiftyKafka`). Pass `"workspace": "<repo-name>"` or `"Swifty/<repo-name>"`.

### C. Builds, Tests, Toolchains & Commits → Use ONE `@gbx-mcp` `run_batch` Call (1 popup per round)
- **Do not run builds or external toolchains in Gemini's native sandboxed terminal**:
  - Gemini's native terminal restricts `PATH` to `/usr/bin:/bin:/usr/sbin:/sbin` (`go`, `node`, `npm`, `cargo`, `protoc`, `brotli`, and Homebrew binaries fail with exit 127).
  - `swift build` / `swift test` fail inside the native sandbox (`sandbox-exec: sandbox_apply: Operation not permitted` and blocked `~/Library/.../org.swift.swiftpm` caches).
  - `xcodebuild` fails inside the native sandbox because `/Applications/Xcode.app` is unreachable from the sandbox.
- **macOS App Sandbox rules inside local stdio `@gbx-mcp` `run_command`**:
  - Because `Gemini.app` runs in macOS App Sandbox (`com.apple.security.app-sandbox`), local stdio MCP child processes inherit Seatbelt and **cannot invoke nested `sandbox-exec`** or write into protected `~/Library/Caches/*` directories.
  - **SwiftPM**: ALWAYS pass `--disable-sandbox` and put build/cache directories in `$TMPDIR` or the workspace (e.g., `swift build --disable-sandbox --scratch-path "${TMPDIR:-/tmp}/swift-build" --cache-path "${TMPDIR:-/tmp}/swiftpm-cache" ...`, or compile standalone verification harnesses directly with `swiftc`). Avoid running scripts that invoke plain `swift build` without `--disable-sandbox` unless you override or invoke `swift build --disable-sandbox` directly.
  - **Xcode**: pass `-derivedDataPath "${TMPDIR:-/tmp}/xcode-dd"` (and `-clonedSourcePackagesDirPath "${TMPDIR:-/tmp}/xcode-spm"` if needed) so builds do not write to `~/Library/Developer/Xcode/DerivedData`.
  - **Go**: if `~/Library/Caches/go-build` is blocked, set `GOCACHE="${TMPDIR:-/tmp}/go-build"` (and `GOMODCACHE` if needed).
- Only use the native terminal for trivial `/usr/bin` utilities (e.g., simple `/usr/bin/git` checks) when convenient.
- For real builds, tests, linters, scripts, and `git_commit`:
  1. Complete **all** file edits first using native connected-folder tools.
  2. Send **one** `@gbx-mcp` `run_batch` call that chains build/test verification and (when requested) `git_commit`.
  3. Because `run_batch` halts automatically on any error or non-zero `exit_code`, `git_commit` will not run if formatting, vet, build, or tests fail.

## 2. Exact `@gbx-mcp` Call Format

Always pass each step's arguments as a JSON string in `args_json`.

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

### Example 3: Single-Approval Swift / Xcode Verify (`run_batch`)

```json
{
  "steps": [
    {
      "tool": "run_command",
      "args_json": "{\"workspace\":\"Swifty/SwiftyKit\",\"command\":\"swift build --disable-sandbox --scratch-path \\\"${TMPDIR:-/tmp}/swiftykit-build\\\" --cache-path \\\"${TMPDIR:-/tmp}/swiftpm-cache\\\" --product SwiftyKit\",\"timeout_seconds\":180}"
    }
  ]
}
```

Or for an Xcode app project:

```json
{
  "steps": [
    {
      "tool": "run_command",
      "args_json": "{\"workspace\":\"Swifty/SwiftyHosts\",\"command\":\"xcodebuild -project SwiftyHosts.xcodeproj -scheme SwiftyHosts -configuration Debug -derivedDataPath \\\"${TMPDIR:-/tmp}/swiftyhosts-dd\\\" test\",\"timeout_seconds\":240}"
    }
  ]
}
```

## 3. Working Hygiene & Safety

- Check `git_status` first via `read_batch`; never revert or stage unrelated user changes. When committing via `git_commit`, always pass explicit `"paths"` for only the files you intentionally modified.
- Never read, print, or commit plaintext secrets (`~/.gbx/config.yaml`, `.env`, API keys, private tokens).
- If a test fails inside `run_batch`, inspect the failure output, fix the files natively (0 popups), and then run one fresh `run_batch` to re-verify.
