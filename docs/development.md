# Development, Building & Testing Guide

**English** | [简体中文](./development.zh-CN.md)

[← Back to README](../README.md) · [Standalone LSP](./standalone-lsp.md) · [Configuration](./configuration.md) · [Architecture](./architecture.md) · **Development** · [Changelog](../CHANGELOG.md)

This guide explains how to build **AutoIt LSP (Go)** from source, run Go unit tests and real VS Code VSIX end-to-end tests, add new localizations (i18n / l10n), maintain the synchronized bilingual documentation, refresh the embedded AutoIt3 built-in dataset, and understand the GitHub Actions CI/CD pipeline.

---

## 1. Prerequisites

- **Go**: `1.27+` (see `server/go.mod`)
- **Node.js**: `24.5+` or `26 LTS` (`@vscode/test-electron@4` requires `>=24.5`; CI runs Node.js `26 LTS`) with bundled `npm`
- **Visual Studio Code**: `1.107.0+` (matches `engines.vscode: "^1.107.0"` in `package.json`)
- **Windows environment (optional, for live integration & E2E)**: Required if you want to test `AU3Check.exe`, Run/Compile/Tidy commands, interactive debugging, or the Windows VSIX E2E test suite against a local AutoIt3 installation (with optional SciTE4AutoIt3)

---

## 2. Repository Directory Structure

```text
.
├── client/src/                 # VS Code extension client TypeScript source
│   ├── extension.ts            # Activation, LSP client, autoit-builtin virtual doc provider & config sync
│   ├── debug.ts                # DAP adapter factory, config provider, Function CodeLens, quick breakpoints, smart F5 & single-func debug commands
│   ├── config.ts               # Settings resolution, variable expansion, Windows Registry & code page detection
│   ├── commands.ts             # AutoIt3 Run/Compile/Build/Tidy/Help command implementations
│   ├── processRunner.ts        # Subprocess runner, iconv-lite decoding & process-tree termination
│   └── formatter.ts            # Temp-file Tidy document formatting provider
├── server/                     # Standalone Go 1.27 language & debug server source
│   ├── cmd/autoit-lsp/         # CLI entry point (--version / --stdio / --dap / --log-file)
│   └── internal/
│       ├── protocol/           # LSP 3.17 types & JSON-RPC 2.0 Content-Length transport
│       ├── lexer/              # AutoIt3 lexer & UTF-16 line/column index
│       ├── parser/             # Fault-tolerant structural AST parser
│       ├── workspace/          # Workspace scanner, inverted indexes, local stdlib indexer (stdlib.go), bidirectional #include graph & Registry
│       ├── builtins/           # Embedded docs (builtins.json.gz), offline constants (extra_constants.go) & read-only stub (stub.go)
│       ├── au3check/           # AU3Check.exe scheduler, output parser, decoding & multi-owner tracker
│       ├── server/             # LSP request/notification dispatch, Quick Fix (handlers_actions.go), virtual doc & diagnostics scheduler
│       └── dap/                # DAP 1.x adapter, source instrumenter, entryFunction harness, Source Map, embedded runtime/au3dap_runtime.au3, Named Pipe IPC & elevation handoff
├── l10n/                       # VS Code runtime localization bundles (l10n = Localization, lowercase letter l)
│   ├── bundle.l10n.json        # Canonical English source template
│   └── bundle.l10n.zh-cn.json  # Simplified Chinese runtime bundle
├── syntaxes/                   # TextMate grammars & language configuration
├── snippets/                   # AutoIt3 code snippets & abbreviations
├── img/                        # Extension icon
├── scripts/
│   └── export-builtins.mjs     # Exports embedded built-in dataset from AutoIt-VSCode
├── test/e2e/                   # Real VS Code VSIX end-to-end test harness & 14 tests
├── docs/                       # Synchronized bilingual technical documentation
│   ├── architecture.md         # Architecture & technical design (English default)
│   ├── architecture.zh-CN.md   # Architecture & technical design (Simplified Chinese)
│   ├── configuration.md        # Configuration & commands reference (English default)
│   ├── configuration.zh-CN.md  # Configuration & commands reference (Simplified Chinese)
│   ├── development.md          # Development, building & testing guide (English default)
│   ├── development.zh-CN.md    # Development, building & testing guide (Simplified Chinese)
│   ├── standalone-lsp.md       # Standalone LSP server & editor integration guide (English default)
│   └── standalone-lsp.zh-CN.md # Standalone LSP server & editor integration guide (Simplified Chinese)
├── README.md                   # English default homepage (with top switcher to Chinese)
├── README.zh-CN.md             # Simplified Chinese companion homepage
├── CHANGELOG.md                # English default changelog
├── CHANGELOG.zh-CN.md          # Simplified Chinese companion changelog
├── package.json                # VS Code extension manifest (with "l10n": "./l10n") & npm scripts
├── package.nls.json            # English manifest localization
├── package.nls.zh-cn.json      # Simplified Chinese manifest localization
└── .github/                    # GitHub Actions workflows & release helper scripts
    ├── scripts/
    │   └── update-release-checksums.mjs  # Concurrency-safe inline Release SHA-256 updater
    └── workflows/
        ├── build-vsix.yml                # Primary VSIX test, package, Windows E2E & Release workflow
        ├── build-server-windows.yml      # Standalone Windows (amd64/arm64) server build & attach workflow
        ├── build-server-linux.yml        # Standalone Linux (amd64/arm64) server build, smoke-test & attach workflow
        └── build-server-macos.yml        # Standalone macOS (amd64/arm64) server build & attach workflow
```

---

## 3. Go Language Server Development & Testing

### 3.1 Running Static Analysis & Unit Tests

```bash
cd server
go vet ./...
GOOS=windows GOARCH=amd64 go vet ./...
go test -race -v ./...
```

> **About the `server/internal/dap/` test suite**: The commands above cover all 9 Go packages, including the `--dap` pipe handshake test in `cmd/autoit-lsp/main_test.go` and the full debugger test suite under `server/internal/dap/` (`instrument_test.go`, `runtime_test.go`, `session_test.go`). `runtime_test.go` and `instrument_test.go` run `parser.Parse` to verify zero syntax errors across the embedded `au3dap_runtime.au3` and all instrumented outputs (including single-function `entryFunction`/`entryArgs` top-level skipping, macro rewriting, and `#include` target functions), while enforcing `Opt("MustDeclareVars", 1)`, UTF-8 BOM, the 4095-char line limit, DBCS-safe hex newline scanning, and `$__au3dap_*` scope-prefix guards. `session_test.go` drives a real `IPCServer` (Unix domain sockets off Windows) with a mock runtime to test the full DAP lifecycle, pre-launch breakpoint ID preservation and `changed` events, single-function `entryFunction` one-shot auto-pause and user-breakpoint preservation, `#RequireAdmin` elevation handoff, dynamic `ShellExecute("runas")` overlapping handoff, invalid-token rejection, UAC timeout cleanup, and `/ErrorStdOut` line remapping. `GOOS=windows GOARCH=amd64 go vet ./...` verifies Win32 API compilation in `ipc_windows.go` and `proc_windows.go`.

### 3.2 Building Language Server Binaries

**Cross-compile the Windows 64-bit binary (required for VSIX packaging)**:

```bash
mkdir -p bin
cd server
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build \
  -trimpath \
  -ldflags="-s -w -X main.version=0.2.3" \
  -o ../bin/autoit-lsp.exe \
  ./cmd/autoit-lsp
```

**Build a local native binary (Linux / macOS development)**:

```bash
mkdir -p bin
cd server
go build -o ../bin/autoit-lsp ./cmd/autoit-lsp
```

On non-Windows hosts the extension automatically falls back to `bin/autoit-lsp`, or you can point `autoit.lsp.path` directly to any custom binary. Pre-built standalone `autoit-lsp` bare executables (`autoit-lsp-<version>-windows-{amd64,arm64}.exe`, `autoit-lsp-<version>-linux-{amd64,arm64}`, and `autoit-lsp-<version>-darwin-{amd64,arm64}`, with inline SHA-256 checksums in the Release notes) are also attached directly to [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) for standalone LSP/DAP usage or `autoit.lsp.path` (see the [Standalone LSP Server & Editor Integration Guide](./standalone-lsp.md) for non-VS Code editor setup and plugin authoring).

### 3.3 Command-Line Flags

The `autoit-lsp` binary accepts the following flags:

| Flag | Description |
| :--- | :--- |
| `--version` | Prints the server version (e.g., `autoit-lsp 0.2.3`) and exits |
| `--stdio` | Explicitly runs in LSP mode over stdio (default mode) |
| `--dap` | Runs as a Debug Adapter Protocol (DAP 1.x) interactive debugger over stdio (can be combined with `--log-file`) |
| `--log-file <path>` | Appends server logs to the given file (defaults to `stderr`, captured by VS Code's `AutoIt LSP (Go)` output channel in LSP mode) |

> **Runtime memory limit (`GOMEMLIMIT`)**: When running in LSP mode (`--stdio`, excluding `--version` and `--dap`), `autoit-lsp` sets a default Go soft memory limit of `512 MiB` via `debug.SetMemoryLimit` if `GOMEMLIMIT` is unset or empty. Set `GOMEMLIMIT` explicitly (for example, `GOMEMLIMIT=1GiB` or `GOMEMLIMIT=off`) to override the default.

---

## 4. VS Code Client Build & Debugging

From the repository root:

```bash
# Install dependencies
npm ci

# TypeScript typecheck (tsc --noEmit)
npm run typecheck

# Bundle dist/extension.js with esbuild (target: node22)
npm run build

# Typecheck + bundle in one step
npm run check

# Watch source files and rebuild on change
npm run watch
```

> **Bundle target (`node22` / `ES2024`) vs. CI/dev Node.js (`26 LTS` / `24.5+`)**: `esbuild.config.mjs` intentionally bundles `dist/extension.js` with `target: 'node22'` (paired with `tsconfig.json` `ES2024`) to match VS Code `^1.107.0`'s bundled Electron Extension Host (Node.js `22.21.1` in VS Code `1.107.0` through Node.js `24.22.3` in VS Code `1.151.x`), while CI and the local dev/test toolchain run on Node.js `26 LTS` (`24.5+`).

> When debugging the extension inside VS Code, ensure `bin/autoit-lsp` (or `bin/autoit-lsp.exe`) is built and run `npm run build` / `npm run watch`, then press `F5` to launch an Extension Development Host.

---

## 5. Packaging & Verifying the VSIX

Generate `bin/autoit-lsp.exe` (Section 3.2) and `dist/extension.js` before packaging:

```bash
# Preview every file included in the VSIX (catch missing or stray files)
npx @vscode/vsce ls

# Build the client and package the .vsix
npm run build
npx @vscode/vsce package --out autoit-lsp-go-0.2.3.vsix
```

> You can also run `npm run package` (equivalent to `npm run build && vsce package`).

Verification checklist:
- **Must include**: `dist/extension.js`, `bin/autoit-lsp.exe`, `package.json`, `package.nls.json`, `package.nls.zh-cn.json`, `l10n/bundle.l10n.json`, `l10n/bundle.l10n.zh-cn.json` (all `package.nls*.json` and `l10n/bundle.l10n*.json`), `LICENSE`, `NOTICE`, `README.md`, `CHANGELOG.md`, `syntaxes/`, `snippets/`, `img/`.
- **Must exclude**: `server/`, `client/`, `scripts/`, `test/`, `docs/`, `.github/`, `server-bins/`, `README.zh-CN.md`, `CHANGELOG.zh-CN.md`, `node_modules/`, and other development/test/companion files (excluded via `.vscodeignore`; `vsce` automatically rewrites relative links in `README.md` and `CHANGELOG.md` pointing to `./README.zh-CN.md`, `./CHANGELOG.zh-CN.md`, `./docs/*`, `./LICENSE`, and `./NOTICE` to GitHub repository URLs).

Local install test:

```bash
code --install-extension autoit-lsp-go-0.2.3.vsix --force
```

---

## 6. Running Real VS Code VSIX End-to-End Tests

The repository includes a real VS Code E2E suite powered by `@vscode/test-electron` (`test/e2e/runVsixTest.mjs` and `test/e2e/suite.cjs`). It downloads/launches real VS Code stable, installs the target `.vsix` into an isolated temporary profile, opens a fixture workspace containing multi-file `#include`s, sibling modules, CJK UTF-16 comments, nested `#cs`/`#ce` blocks, `_` continuations, and Map accesses, and verifies activation plus **14 core LSP / DAP / CodeLens capabilities**:

1. Hover (native `MsgBox` and user UDF `_AddNumbers` doc comments)
2. Completion (`MsgBox`, `_ArrayDisplay` + auto-`#include`, `$GUI_EVENT_CLOSE` + auto-`#include`, and Map key completions)
3. Signature Help (`MsgBox` and `_`-continued calls)
4. Go to Definition (same-file, `#include` path, downward include, sibling cross-file, and native `MsgBox` read-only virtual stub `autoit-builtin:///builtins.au3`)
5. Document Links (clickable `#include` paths)
6. Document Symbols & Workspace Symbols
7. Cross-file Find References
8. Folding Ranges (including `#Region` and `#cs..#ce`)
9. Safe Rename
10. Quick Fix (`Ctrl+.` offering `Add #include <GUIConstantsEx.au3>` and `Add #include <Array.au3>`)
11. Real-time Diagnostics on edit and clean clear on revert
12. `autoit.restartServer` recovery and post-restart hover health
13. Debugger manifest & API verification (`autoit.debugScript`, `autoit.debugFunction`, `autoit.toggleFunctionBreakpoint`, `autoit.toggleBreakpoint`, `autoit.addConditionalBreakpoint`, `autoit.debug.enableCodeLens`, `contributes.breakpoints`, all **15** `contributes.debuggers` launch attributes, smart `F5` `when` clause, and `SourceBreakpoint` registration)
14. Function CodeLens & quick breakpoint toggling (`vscode.executeCodeLensProvider` returning `Debug Func` and `Breakpoint` lenses above `Func` declarations, dynamic `Breakpoint` ↔ `Remove Breakpoint` refresh via `autoit.toggleFunctionBreakpoint`, and active-line toggling via `autoit.toggleBreakpoint`)

```bash
# Run against a specific VSIX path
npm run test:e2e:vsix -- --vsix ./autoit-lsp-go-0.2.3.vsix

# Or via environment variable (auto-discovers autoit-lsp-go-*.vsix in repo root or vsix-artifact/ if omitted)
VSIX_PATH=./autoit-lsp-go-0.2.3.vsix npm run test:e2e:vsix
```

> **Note**: Because the packaged VSIX ships Windows `autoit-lsp.exe`, run this suite on Windows. On headless Linux, run under `xvfb-run` with a matching Linux binary.

---

## 7. Internationalization (i18n / l10n) & Bilingual Documentation

The extension uses VS Code's standard two-layer localization architecture, automatically following the active VS Code display language (English default and Simplified Chinese `zh-cn` built in):

### 7.1 Two-Layer File Architecture

| Layer | Scope | Files & Mechanism |
| :--- | :--- | :--- |
| **Manifest Layer (NLS)** | Extension display name & description, all setting & enum descriptions, command titles, context menus, debugger launch descriptions | Referenced in `package.json` via `%key%`; English default in `package.nls.json`, locales in `package.nls.<locale>.json` (e.g., `package.nls.zh-cn.json`) |
| **Runtime Layer (`vscode.l10n`)** | Client runtime info/warning/error dialogs, CodeLens titles & tooltips, input prompts, status messages, action labels & formatting errors | Declared via `"l10n": "./l10n"` in `package.json`; all `client/src/*.ts` calls use `vscode.l10n.t(...)`; canonical English template in `l10n/bundle.l10n.json`, locales in `l10n/bundle.l10n.<locale>.json` (e.g., `l10n/bundle.l10n.zh-cn.json`) |

> **Why is the folder named `l10n` (with a lowercase letter L)?**
> `l10n` is the standard numeronym for **Localization** (lowercase **`l`** + 10 letters + **`n`**, analogous to `i18n` for Internationalization — the first character is the letter `l`, not the digit `1`). VS Code's official extension manifest specification mandates the `"l10n"` property and `l10n/bundle.l10n*.json` naming convention, so the directory must remain `l10n`.

> **Intentionally kept in English (do not translate)**:
> - Output-panel protocol lines emitted by `client/src/processRunner.ts` that match `syntaxes/vscode-autoit-output.tmLanguage.json` (`Starting process #...`, `>Exit code ...`, `! Process error:...`, `! Stopping process...`).
> - Internal `[client]` debug logs written to the `AutoIt LSP (Go)` output channel.
> - AutoIt `#FUNCTION#` / `#INTERNAL_USE_ONLY#` header templates generated by `client/src/commands.ts` (`buildFunctionHeader`), preserving SciTE / AutoIt community conventions.

### 7.2 Contributing a New Locale (e.g., `zh-tw`, `ja`, `de`)

1. **Translate manifest strings (NLS)**:
   - Copy root `package.nls.json` to `package.nls.<locale>.json` (using VS Code's lowercase locale tag such as `zh-tw`, `ja`, or `de`).
   - Translate JSON values only, keeping all keys intact and preserving `#autoit.*#` setting references and path variables like `${workspaceFolder}` and `${home}`.
2. **Translate runtime strings (`vscode.l10n`)**:
   - Copy `l10n/bundle.l10n.json` to `l10n/bundle.l10n.<locale>.json`.
   - Keep every JSON key **byte-for-byte identical** to the first string argument passed to `vscode.l10n.t(...)` in `client/src/*.ts`, translating only values while preserving `{0}`, `{1}`, `{2}` positional placeholders.
3. **When adding or changing client strings during development**:
   - Always pass user-facing messages through `vscode.l10n.t("...", arg0, arg1)` in `client/src/*.ts` instead of concatenating hardcoded fragments.
   - Update `l10n/bundle.l10n.json` and every existing `l10n/bundle.l10n.<locale>.json` simultaneously to preserve 100% key and placeholder parity.
4. **Validation & packaging checks**:
   - Save all JSON files as **UTF-8 (no BOM) with LF line endings** and zero trailing whitespace.
   - `.vscodeignore` already includes `package.nls*.json` and `l10n/**`; run `npm run check` and `npx @vscode/vsce ls` to confirm `package.nls.<locale>.json` and `l10n/bundle.l10n.<locale>.json` appear in the VSIX listing.
   - Launch the Extension Development Host (`F5`), switch language via `Configure Display Language` (or `--locale=<locale>`), and verify Settings, Command Palette, Function CodeLens, and runtime dialogs.
   - Optionally add CI packaging assertions in `.github/workflows/build-vsix.yml` under `Verify VSIX contents`.

### 7.3 Synchronized Bilingual Documentation Layout

All 6 Markdown documentation pairs in the repository are maintained in lockstep as **English default + Simplified Chinese companion (`.zh-CN.md`)**:

| English Default | Simplified Chinese Companion |
| :--- | :--- |
| [README.md](../README.md) | `README.zh-CN.md` |
| [CHANGELOG.md](../CHANGELOG.md) | `CHANGELOG.zh-CN.md` |
| [docs/architecture.md](./architecture.md) | `docs/architecture.zh-CN.md` |
| [docs/configuration.md](./configuration.md) | `docs/configuration.zh-CN.md` |
| [docs/development.md](./development.md) | `docs/development.zh-CN.md` |
| [docs/standalone-lsp.md](./standalone-lsp.md) | `docs/standalone-lsp.zh-CN.md` |

Documentation conventions:
- **Top language switcher**: English docs display `**English** | [简体中文](./<name>.zh-CN.md)` at the top; Simplified Chinese companions display `**简体中文** | [English](./<name>.md)`.
- **Language-consistent internal links**: All body links inside English documents point to English documents, and all body links inside `.zh-CN.md` documents point to `.zh-CN.md` documents (both share `LICENSE` and `NOTICE`).
- **Parity & file hygiene**: Update both language files whenever adding settings, commands, launch attributes, or architectural changes, and keep every file **UTF-8 (no BOM), LF-only, with zero trailing whitespace**.

---

## 8. Refreshing the Built-in AutoIt3 Dataset

`server/internal/builtins/data/builtins.json.gz` is exported from [loganch/AutoIt-VSCode](https://github.com/loganch/AutoIt-VSCode) using `scripts/export-builtins.mjs`, which applies deterministic sorting, deduplication, and known header-name fixes (such as `ButtonConstant.au3` → `ButtonConstants.au3` and `WinAPITHeme.au3` → `WinAPITheme.au3`).

To regenerate the dataset from an updated upstream checkout:

```bash
node scripts/export-builtins.mjs \
  --source /path/to/AutoIt-VSCode/src \
  --out server/internal/builtins/data/builtins.json.gz
```

After exporting, verify decoding and index integrity with Go tests:

```bash
cd server && go test -v ./internal/builtins/...
```

---

## 9. GitHub Actions CI/CD Pipeline

Release automation is split between a **primary VSIX workflow** that publishes the GitHub Release immediately once VSIX validation succeeds and **three independent per-platform standalone server workflows** that cross-compile bare executables, attach them to the Release, and update inline SHA-256 tables in the Release description.

### 9.1 Primary VSIX Workflow (`.github/workflows/build-vsix.yml`)

`Build and Package VSIX` runs automatically on pushes to `main`, `v*` tags, pull requests, and manual `workflow_dispatch` triggers (using Go `1.27`, Node.js `26 LTS`, `actions/checkout@v7`, `actions/setup-go@v7`, `actions/setup-node@v7`, `actions/upload-artifact@v7`, `actions/download-artifact@v8`, and `softprops/action-gh-release@v3`). It focuses strictly on the VS Code extension (`.vsix`) and never blocks Release publication on standalone server binaries:

1. **`test` (`ubuntu-latest` + `windows-latest` matrix)**:
   - Runs `cd server && go vet ./... && go test -race -v ./...`.
   - Runs `npm ci && npm run check` (TypeScript typecheck + esbuild bundle).
2. **`package` (`ubuntu-latest`)**:
   - Resolves the version from `v*` tags or `package.json` and cross-compiles Windows `amd64` `bin/autoit-lsp.exe` (injecting `-X main.version=${VERSION}`).
   - Runs `npm run build` and `npx @vscode/vsce package --out autoit-lsp-go-${VERSION}.vsix`, verifying the VSIX contains `extension/bin/autoit-lsp.exe`, `extension/dist/extension.js`, `extension/package.nls.json`, `extension/package.nls.zh-cn.json`, `extension/l10n/bundle.l10n.json`, `extension/l10n/bundle.l10n.zh-cn.json`, `extension/LICENSE` (or `LICENSE.txt`), and `extension/NOTICE`, while excluding `extension/test/`, `extension/docs/`, `extension/server-bins/`, and `extension/.github/` (`.vscodeignore` also excludes `README.zh-CN.md`, `CHANGELOG.zh-CN.md`, and `release-body.md`).
   - Uploads the `.vsix` workflow artifact (`autoit-lsp-go-vsix`).
3. **`e2e-windows-vsix` (`windows-latest`)**:
   - Downloads and unpacks the `.vsix`, running three binary smoke tests against `autoit-lsp.exe`: `--version`, `--stdio` LSP JSON-RPC handshake (`initialize` → `shutdown` → `exit`), and `--dap` DAP `Content-Length` handshake (`initialize` checking `success: true`, `supportsConditionalBreakpoints: true`, and the `initialized` event, followed by clean `disconnect`).
   - Runs `npm run test:e2e:vsix -- --vsix "${VSIX_PATH}"` executing all **14** real VS Code E2E tests.
4. **`release` (`refs/tags/v*` only, `permissions: contents: write, actions: write`)**:
   - As soon as `package` and `e2e-windows-vsix` pass, checks out the repository (`fetch-depth: 0`), downloads `autoit-lsp-go-vsix` into `release-artifacts/`, restores the real annotated tag object via `git fetch --no-tags --force origin "+refs/tags/${GITHUB_REF_NAME}:refs/tags/${GITHUB_REF_NAME}"` whenever `actions/checkout` overwrites the local tag ref with a lightweight commit ref (verifying it resolves to `GITHUB_SHA`, stripping PGP/SSH signatures, and falling back to `gh api` with `GH_TOKEN` if `origin` is unavailable), and composes `release-body.md` from the annotated tag's concise bilingual highlights (falling back to the matching `## [${VERSION}]` section in `CHANGELOG.md` only for lightweight or single-line tags). It then automatically appends direct links to `CHANGELOG.md (English)` and `CHANGELOG.zh-CN.md (简体中文)` (unless already linked) followed by a **Release Assets** table.
   - Runs `node .github/scripts/update-release-checksums.mjs --file release-body.md --init-markers --platform vsix --asset <vsix>` to append `## Checksums (SHA-256)` with the VSIX SHA-256 table and pre-seeded empty marker blocks for `windows`, `linux`, and `macos`.
   - Immediately publishes the GitHub Release via `softprops/action-gh-release@v3` attaching `autoit-lsp-go-${VERSION}.vsix`, `release-body.md`, and auto-generated release notes.
   - Immediately dispatches all 3 per-platform standalone server workflows via `gh workflow run <workflow> --repo "${GITHUB_REPOSITORY}" --ref "${TAG}" -f "tag=${TAG}"` using the built-in `GITHUB_TOKEN` (zero custom PATs, zero polling, guaranteed post-Release execution, with up to 3 dispatch attempts per workflow).

### 9.2 Per-Platform Standalone Server Workflows (`workflow_dispatch`)

Each target OS has its own isolated workflow on `ubuntu-latest` (`permissions: contents: write`, per-platform `concurrency` group without `cancel-in-progress`, using Go `1.27`, `actions/checkout@v7`, `actions/setup-go@v7`, and `actions/upload-artifact@v7`), producing bare executables directly without archive wrapping:

| Workflow | Bare Executables | Verification | Workflow Artifact |
| :--- | :--- | :--- | :--- |
| `.github/workflows/build-server-windows.yml` (`Build Standalone Server (Windows)`) | `autoit-lsp-<version>-windows-amd64.exe`, `autoit-lsp-<version>-windows-arm64.exe` | Valid PE (`MZ`) headers | `autoit-lsp-server-windows` |
| `.github/workflows/build-server-linux.yml` (`Build Standalone Server (Linux)`) | `autoit-lsp-<version>-linux-amd64`, `autoit-lsp-<version>-linux-arm64` | Valid ELF headers + `linux-amd64 --version` == `autoit-lsp <version>` smoke test | `autoit-lsp-server-linux` |
| `.github/workflows/build-server-macos.yml` (`Build Standalone Server (macOS)`) | `autoit-lsp-<version>-darwin-amd64`, `autoit-lsp-<version>-darwin-arm64` | Valid 64-bit Mach-O headers | `autoit-lsp-server-macos` |

Trigger modes (`on: workflow_dispatch` with optional `tag` input):
- **Release attach mode (`tag` = `v*`, auto-dispatched by `build-vsix.yml` or invoked manually to rebuild/re-attach a single platform)**: Checks out `refs/tags/<tag>`, confirms the GitHub Release exists, uploads the platform's bare executables via `gh release upload "${TAG}" ... --clobber`, and updates its inline SHA-256 block in the Release body via `.github/scripts/update-release-checksums.mjs`.
- **Artifact-only mode (empty `tag` on a branch)**: Cross-compiles, verifies, and uploads the workflow artifact only, without touching any GitHub Release.

### 9.3 Inline Release Checksums (`.github/scripts/update-release-checksums.mjs`)

Instead of a separate checksum asset file, SHA-256 digests are written directly into a `## Checksums (SHA-256)` section of the GitHub Release body as per-platform GFM tables (`| File | SHA-256 |`), each wrapped outside the table by HTML comment markers:

- `<!-- sha256:vsix -->` ... `<!-- /sha256:vsix -->` (`### VS Code Extension (VSIX)`)
- `<!-- sha256:windows -->` ... `<!-- /sha256:windows -->` (`### Standalone Server (Windows)`)
- `<!-- sha256:linux -->` ... `<!-- /sha256:linux -->` (`### Standalone Server (Linux)`)
- `<!-- sha256:macos -->` ... `<!-- /sha256:macos -->` (`### Standalone Server (macOS)`)

`.github/scripts/update-release-checksums.mjs` uses pure Node.js built-ins (zero external dependencies) with compare-and-retry, per-platform initial stagger, and settle jitter: it reads the current Release body (`gh release view --json body`), splices only the target platform's marker block while asserting all surrounding release notes and sibling blocks stay verbatim, writes back via `gh release edit --notes-file`, and re-reads to verify no concurrent platform update clobbered its block. It also supports `--file <path>` mode (with `--init-markers`) for seeding `release-body.md` and offline unit testing.

---

## 10. License & Contributing Notes

- Original code, build scripts, tests, and documentation in this repository are licensed under the [MIT + NO CLAUDE License (MITNC-1.0)](../LICENSE) (`LicenseRef-MITNC-1.0`).
- When refreshing the built-in dataset (`builtins.json.gz`) or maintaining syntax/snippet assets, preserve the third-party copyright notices and MIT license boundaries for `loganch/AutoIt-VSCode` documented in [NOTICE](../NOTICE).
