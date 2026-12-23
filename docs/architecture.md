# Architecture & Technical Design

**English** | [简体中文](./architecture.zh-CN.md)

[← Back to README](../README.md) · [Standalone LSP](./standalone-lsp.md) · [Configuration](./configuration.md) · **Architecture** · [Development](./development.md) · [Changelog](../CHANGELOG.md)

This document is for developers and power users who want to understand how **AutoIt LSP (Go)** works under the hood. It covers the two-process architecture between the VS Code client and the standalone Go server, the lexer/parser and indexing engine, real-time `AU3Check` diagnostics, and the internals of the single-binary `--dap` interactive debugger (including Function CodeLens, quick breakpoint commands, and single-function debugging). For running the standalone `autoit-lsp` binary directly in other LSP-capable editors or writing third-party editor plugins, see the [Standalone LSP Server & Editor Integration Guide](./standalone-lsp.md).

---

## 1. Overall Architecture Overview

AutoIt LSP (Go) uses a **thin VS Code client + standalone single-binary Go 1.27 server (`autoit-lsp.exe`)** two-process architecture. By default (`--stdio`) the binary runs as an LSP 3.17 language server; passing `--dap` switches it into a DAP 1.x interactive debug adapter. Both modes communicate over `stdin`/`stdout` using standard `Content-Length` framing:

```text
+------------------------------------------------------+
|            VS Code Extension Host (Node.js)          |
|  client/src/                                         |
|  - extension.ts     On-demand activation, LSP client |
|                     & read-only virtual documents    |
|  - debug.ts         DAP wiring, Function CodeLens,   |
|                     quick breakpoints & smart F5     |
|  - config.ts        Settings, path vars & detection  |
|  - commands.ts      Run/Compile/Build/Tidy/Help cmds |
|  - processRunner.ts Subprocess exec, decoding & kill |
|  - formatter.ts     Temp-file Tidy formatting        |
+-------------+---------------------------+------------+
              | stdio (LSP 3.17)          | stdio (DAP 1.x, --dap)
              v                           v
+------------------------------------------------------+
|        Standalone Go Binary: autoit-lsp.exe          |
|  server/cmd/autoit-lsp + server/internal/            |
|  - protocol/   Content-Length framing, concurrency   |
|  - lexer/      AutoIt3 tokenizer & UTF-16 line index |
|  - parser/     Fault-tolerant AST, scopes & calls    |
|  - workspace/  Scanner, stdlib index & include graph |
|  - builtins/   Embedded docs, constants & stub doc   |
|  - au3check/   Throttled live diagnostics & tracking |
|  - server/     LSP handlers, Quick Fix & scheduler   |
|  - dap/        Source instrumentation, single-func   |
|                harness, embedded runtime, Named Pipe |
|                IPC & #RequireAdmin/UAC handoff       |
+------------------------------------------------------+
```

The primary design goal is to offload all CPU-intensive and I/O-intensive language analysis (lexing, parsing, workspace indexing, reference graph queries, and external `AU3Check` orchestration) completely out of the VS Code Extension Host so the editor stays responsive even on large projects.

---

## 2. VS Code Client Layer (`client/src/`)

- **On-demand activation & minimal watchers**: `activationEvents` in `package.json` is an empty array, relying on VS Code's implicit activation so the extension loads only when an `.au3` file is opened or an AutoIt command is invoked. File watching is strictly scoped to `**/*.au3`, avoiding `.a3x` build outputs and unrelated output channels.
- **Server binary resolution** (`extension.ts`):
  1. If `autoit.lsp.path` is configured, use the user-specified override first.
  2. On Windows, search `bin/autoit-lsp-${process.arch}.exe` followed by `bin/autoit-lsp.exe`.
  3. On non-Windows development hosts, fall back to `bin/autoit-lsp-${process.platform}-${process.arch}`, `bin/autoit-lsp-${process.arch}`, and `bin/autoit-lsp`.
- **Asynchronous environment detection & configuration resolution** (`config.ts`):
  - On Windows, asynchronously queries the Registry (`HKLM\SOFTWARE\AutoIt v3\AutoIt` / `WOW6432Node`), common installation paths, `HKCU\Software\AutoIt v3\AutoIt\Include` user include directories, and the active console code page (`chcp.com`), caching results in-process so extension activation never blocks.
  - Expands `${workspaceFolder}`, `${workspaceFolderBasename}`, `${home}`, `${cwd}`, and `${env:VAR}` across path settings.
  - Listens for configuration and workspace-folder changes, pushing updates live to the Go LSP via `workspace/didChangeConfiguration`, and automatically restarts the language server when `autoit.lsp.path` changes.
- **Windows toolchain & document formatting** (`commands.ts`, `processRunner.ts`, `formatter.ts`):
  - Manages Run, Compile, Build, Check Syntax, Tidy, Help, Au3Info, and Koda commands; on Windows, terminates scripts along with their full child process tree using `taskkill /PID <pid> /T /F`.
  - Document formatting (`AutoItFormatterController`) dynamically registers only on Windows when both `AutoIt3.exe` and `AutoIt3Wrapper.au3` are available. It writes a temporary copy, runs `/Tidy` (with a 15-second timeout, cancellation support, Windows process-tree termination via `taskkill /T /F` before temp-directory cleanup, and a `1 MiB` stdout/stderr capture cap), and applies the formatted output as a standard editor edit without mutating unsaved files on disk.
- **Read-only built-in virtual document provider (`autoit-builtin:`)** (`extension.ts`, `commands.ts`):
  - Registers `vscode.workspace.registerTextDocumentContentProvider("autoit-builtin", ...)` with an `onDidChange` emitter to serve `autoit-builtin:///builtins.au3`. Content is fetched from the Go server through the custom LSP request `autoit/virtualDocument` (`{ uri }` → `{ content }`).
  - If the language server is starting or restarting, the provider awaits the in-flight startup (honoring cancellation tokens) and fires `onDidChange` after restart to refresh open virtual documents. When the server is unavailable, it returns a localized AutoIt comment placeholder instead of throwing an unhandled error.
  - The `LanguageClient` `documentSelector` is restricted to `file` and `untitled` (TextMate syntax highlighting still applies to the `.au3` extension so `F12` and `Alt+F12` render properly without spawning diagnostics), and `commands.ts` guards against `scheme !== "file"` so virtual documents cannot be launched as local scripts.
- **Interactive debugger wiring, Function CodeLens & quick breakpoints (`debug.ts`, `extension.ts`)**:
  - `AutoItDebugAdapterDescriptorFactory` reuses `resolveServerBinary` exported from `extension.ts` to spawn the exact same `autoit-lsp.exe` / `autoit-lsp` binary with `["--dap"]`, requiring zero extra binaries.
  - `AutoItDebugConfigurationProvider` supplies two starter `launch.json` templates, shows a localized warning and cancels launch on non-Windows platforms, supports zero-config debugging without a `launch.json`, auto-saves dirty `.au3` documents prior to launch, inherits resolved `aiPath`, `includePaths`, `outputCodePage`, and entry-script `cwd` when omitted, and trims/forwards `entryFunction` and `entryArgs`.
  - **Function CodeLens (`AutoItDebugCodeLensProvider`)**: Registered for `{ scheme: 'file', language: 'autoit' }`, controlled by `autoit.debug.enableCodeLens` (default `true`), and refreshed whenever that setting or `vscode.debug.onDidChangeBreakpoints` changes. Its built-in `parseAutoItFunctions` parser skips `;` line comments and nested `#cs`/`#comments-start`..`#ce`/`#comments-end` block comments, handles `Func`, `Volatile Func`, `Func Volatile`, and `_` continued parameter lines, and locates each function's first executable body line (`firstExecLine`). Above each function it displays two localized inline actions:
    1. `$(debug-alt) Debug Func` → runs `autoit.debugFunction`;
    2. `$(debug-breakpoint) Breakpoint` (or `$(debug-breakpoint-disabled) Remove Breakpoint` when a breakpoint already exists on `firstExecLine`) → runs the internal CodeLens-only command `autoit.toggleFunctionBreakpoint`.
  - **Smart `F5`, single-function debugging & quick breakpoint commands**: Tracks `vscode.debug.onDidChangeBreakpoints` to maintain the `autoit.hasBreakpoints` context key for smart `F5` routing, and registers `autoit.debugScript`, `autoit.debugFunction` (supports CodeLens invocation, auto-detects the enclosing `Func` at the cursor, or opens a QuickPick of functions in the current file; launches immediately for 0-parameter functions or opens an InputBox displaying the signature and pre-filling defaults when all parameters have default values, launching with `entryFunction` + `entryArgs`), `autoit.toggleBreakpoint` (toggles a `SourceBreakpoint` on the active editor line), `autoit.addConditionalBreakpoint` (prompts for an AutoIt condition expression and cleanly replaces any existing breakpoint on that line), and the CodeLens-only `autoit.toggleFunctionBreakpoint`.
- **Standard two-layer internationalization (i18n / l10n)**:
  - Extension manifest metadata, setting descriptions, command titles, debugger launch descriptions, and menus are localized via `package.nls.json` / `package.nls.<locale>.json`. Runtime dialogs, warnings/errors, CodeLens labels, status messages, and action labels use `"l10n": "./l10n"` in `package.json` (`l10n` = Localization, lowercase `l`) and `vscode.l10n.t(...)` backed by `l10n/bundle.l10n*.json`.
  - Output-panel protocol lines matched by the `vscode-autoit-output` grammar, internal `[client]` debug logs, and generated `#FUNCTION#` header templates are intentionally kept in English for grammar and AutoIt community compatibility.

---

## 3. JSON-RPC Transport & Concurrency Scheduling (`server/internal/protocol/`)

- **Standard framed transport**: `Conn` reads and writes `Content-Length` frames with 64 KiB buffering and enforces a 64 MiB per-message limit to guard against malformed input causing out-of-memory conditions.
- **Ordered notifications + bounded concurrent requests**:
  - All **Notifications** (`textDocument/didOpen`, `didChange`, `didSave`, `didClose`, `didChangeConfiguration`, etc.) are processed **strictly serially** on the read loop to preserve causal ordering of incremental edits and state updates.
  - All **Requests** (completion, hover, definition, references, rename, etc.) execute **concurrently** in cancellable goroutines gated by a 64-slot concurrency semaphore (`Conn.reqSem`, acquired inside the goroutine so the serial read/`$/cancelRequest` loop never blocks). Handlers check `ctx.Err()` across heavy loops, and `Conn` re-checks `reqCtx.Err()` right before marshaling so cancelled requests return `-32800` (`RequestCancelled`) without marshaling large payloads.
- **Default LSP soft memory limit**: In LSP mode (`--stdio`, not `--version` or `--dap`), `main.go` applies a default Go soft memory limit of `512 MiB` via `debug.SetMemoryLimit(512 << 20)` whenever `GOMEMLIMIT` is unset or empty, while honoring any explicit `GOMEMLIMIT` override (such as `GOMEMLIMIT=off`).
- **Incremental text sync**: Advertises `PositionEncoding: "utf-16"` and `TextDocumentSyncKind.Incremental`, applying partial edits strictly by UTF-16 code-unit ranges.
- **Structured server logging (`window/logMessage`)**: While an LSP connection is attached, `Server.logAt` emits standard `window/logMessage` notifications (`MessageTypeError = 1`, `MessageTypeWarning = 2`, `MessageTypeInfo = 3`, `MessageTypeLog = 4`, and LSP 3.18 `MessageTypeDebug = 5`) so `vscode-languageclient@12.0.0`'s `LogOutputChannel` renders accurate `[error]`/`[warning]`/`[info]`/`[debug]` levels without duplicate timestamps/tags and without routing `INFO`/`WARN`/`DEBUG` lines through `stderr` (which the client maps to `[error]`). Logs write to `s.logger` only when `--log-file` is enabled (`Options.LogToFile`), when disconnected (`conn == nil`), or if an error notification fails to send (fatal transport errors in `main.go` remain on `stderr`).

---

## 4. Lexical Analysis & Fault-Tolerant Parsing (`server/internal/lexer/`, `server/internal/parser/`)

### 4.1 Lexer (`lexer`)
- **Panic-free single-pass scanner**: Safely recovers from unclosed strings, incomplete statements, and unexpected characters, emitting non-fatal `LexError` diagnostics.
- **UTF-8 BOM & UTF-16 line/column indexing**: `LineIndex` automatically skips leading UTF-8 BOM bytes and converts between byte offsets and LSP's 0-based UTF-16 line/character coordinates so highlights, jumps, and squiggles stay accurate after CJK comments, Unicode strings, and astral-plane emoji.
- **Full AutoIt3 syntax coverage**:
  - Nested `#cs ... #ce` and `#comments-start ... #comments-end` block comments, producing comment folding ranges directly.
  - Transparent `_` line-continuation joining at the lexical level while preserving each token's exact physical source range.
  - Doubled-quote string escapes (`""` / `''`), hex and scientific-notation literals, selective case-insensitive lowercasing (caching `Lower` only for identifiers, variables, macros, directives, and `#include` paths while skipping unused lowercasing on strings, numbers, and comments), and capped/trimmed slice allocations (`shrinkSlice`) to minimize live heap overhead.

### 4.2 Fault-Tolerant Structural Parser (`parser`)
- **Structure & symbol extraction**: Scans logical statements in a single pass to extract `#include` / `#include-once`, `Func` / `Volatile Func` (with `ByRef`/`Const`/default parameters and preceding `;` comment blocks or `#FUNCTION#` doc headers), variable declarations (`Global`, `Local`, `Static`, `Dim`, `Const`, `Enum`, Map `$m[]`, and implicit assignments), Map key accesses (`$m.key`, `$m["key"]`, `$m['key']`), `#Region ... #EndRegion`, folding blocks (`Func`, `If`, `For`, `While`, `Do`, `Switch`, `Select`, `With`, `#Region`, `#cs`), `Opt("MustDeclareVars", ...)`, call sites, and non-declaration symbol references (`References`).
- **Compacted non-open documents (`(*Document).Compact()`)**: Open editor buffers retain full lexed/parsed data (`Lines`, `Tokens`, `Comments`, `FoldBlocks`, `Regions`, `SyntaxErrors`), while non-open background, closed, and external documents are compacted to strip open-editor-only structures and clone/intern all retained strings so raw source buffers are garbage-collected immediately.
- **Query helpers**:
  - `TokenAt(line, char)`: Binary search over sorted tokens, also matching cursors positioned immediately after an identifier.
  - `EnclosingFunction(line)`: Binary search locating the function scope enclosing the cursor.
  - `CallContextAt(line, char)`: Operates over `_`-joined logical token streams to identify the innermost target function and active parameter index across nested calls, parenthesized groups, and array subscripts for Signature Help.

---

## 5. Workspace Indexing & Bidirectional `#include` Graph (`server/internal/workspace/`)

### 5.1 Zero-CPU-Storm Background Scanning
- After receiving `initialized` with `autoit.workspace.enableBackgroundIndex` enabled, spawns a bounded background worker pool (`min(runtime.NumCPU(), 4)`).
- Scans `.au3` files only (naturally skipping `.a3x` binaries) with three layers of filtering:
  1. Built-in ignored folders/files: `.git`, `node_modules`, `BackUp`, `dist`, `build`, `_old*.au3`.
  2. Workspace root `.gitignore` rules (supporting `!` negation and directory anchoring).
  3. User-configured `autoit.workspace.exclude` glob patterns.
- Protected by `autoit.workspace.maxFiles` (default `2000`; `0` disables the cap), halting traversal immediately once the limit is reached or the context is cancelled.
- **Watched-file filtering & pruning**: `workspace/didChangeWatchedFiles` events route through `Workspace.IndexWatchedFile`, enforcing workspace root membership, `.au3` extension, default exclusions (`BackUp/`, `_old*.au3`, `dist/`, `build/`, `.git/`, `node_modules/`), `.gitignore`, `autoit.workspace.exclude`, and `autoit.workspace.maxFiles`. Deleting a directory removes all non-open child URIs via prefix pruning (`RemoveURI` + `IncludeGraph.RemoveByPrefix`), and `UpdateConfig` prunes non-open documents outside remaining roots or matching updated exclusions.

### 5.2 In-Memory Overlay, Compacted Storage & O(1) Inverted Indexes
- **Open-document overlay**: Documents open in the editor live in `openDocs`, incrementally reparsed on `didOpen`/`didChange` (with shrinking-edit string detachment in `ApplyContentChanges`) and shadowing on-disk index entries so background scans never overwrite unsaved buffers. On `didClose`, if the file belongs to the workspace, passes exclusion/`maxFiles` checks, and exists on disk, a compacted on-disk index entry is automatically restored.
- **Compacted inverted index tables**: Maintains `funcIndex` (function name → document → declarations), `varIndex` (variable name → document → declarations), and `refIndex` (symbol name → document → non-declaration references) with `strings.Clone`d outer map keys (preventing old file buffers from being pinned) for O(1) key lookups. Non-open documents are compacted via `(*parser.Document).Compact()` with duplicate `doc.References` cleared after `refIndex` insertion, and `AllFunctions()` serves function completion directly from `funcIndex`. Disk I/O and parsing run outside locks, with `graphOpMu` serializing `IncludeGraph` updates against `RemoveURI`.

### 5.3 Bidirectional `#include` Dependency Graph & Path Resolution
- **`IncludeGraph`**: Thread-safely maintains both `imports` (forward edges) and `importedBy` (reverse edges) with strict symmetry and cycle-safe BFS traversals:
  - `DownwardClosure`: All files directly or transitively `#include`d by the current file.
  - `ReverseClosure`: All upstream entry files directly or transitively including the current file.
  - `RelatedFiles(uri, entryPoints)`: Computes the current file's forward closure plus sibling modules — prioritizing `autoit.entryPoints` that reach the current file, or falling back to zero-in-degree top-level entry scripts in the reverse closure (or all reverse dependents in pure cycles) and expanding downward.
- **`#include` lookup rules** (matching AutoIt3 semantics):
  - Absolute paths are verified directly.
  - `#include <...>` (library form): Searches `IncludeDirs` first (Registry-detected standard `Include` → `HKCU` user Include → `autoit.includePaths`), then falls back to the current file's directory.
  - `#include "..."` / `'...'` (relative form): Searches the current file's directory first, then falls back to `IncludeDirs`.
- **Bounded lazy external header loading**: Parses and indexes out-of-workspace `#include` headers on demand along `#include` chains (server call depth 4; `Workspace` default 8, max 16) with single-flight deduplication, a 5-second unresolved-include retry cooldown (invalidated on filesystem changes), local-variable reference filtering for external files, and a bounded LRU cache (`128` non-open external docs, protecting active open documents' include closures) so long-running sessions never grow unboundedly.
- **Zero-subprocess Windows Registry access** (`registry_windows.go`): Uses `golang.org/x/sys/windows/registry` to call Win32 APIs directly for `InstallDir`, `AU3Check.exe`, `Include`, and `HKCU` user include paths, cached once with zero subprocess overhead.

### 5.4 Local AutoIt3 Standard Library Indexer (`StdlibIndex` / `stdlib.go`)
- **Non-blocking background scan**: Resolves `AutoIt3\Include\` from `autoit.aiPath` (with Windows Registry and default-directory fallbacks) and asynchronously scans its `.au3` headers on `initialized` and whenever `aiPath` or the standard library path changes using a bounded worker pool (`min(runtime.NumCPU(), 4)`). Completely isolated from mutable user workspace `docs`, workspace symbol search, and rename.
- **Public symbol extraction & canonical header ranking**: Extracts public `Global Const` / `Global Enum` constants and public UDF / WinAPIEx `Func` declarations (skipping internal `__*` / `$__*` symbols), cloning all extracted strings via `strings.Clone` so scanned raw stdlib file buffers are released immediately, and recording canonical header names, real file URIs, declaration `SelectionRange`s, signatures, and doc comments. Duplicate symbols are ranked deterministically toward canonical public headers (e.g., `GUIConstantsEx.au3` over deprecated `GUIConstants.au3`, specific `*Constants.au3` over umbrella `Constants.au3`, and stem-matching headers for UDFs).
- **Concurrency-safe query API**: Exposes `StdlibFunction`, `StdlibConstant`, `AllStdlibFunctions`, `AllStdlibConstants`, `ResolveStdlibHeader`, `ScanStdlib`, and `EnsureStdlibIndexed` on `Workspace` for completion, hover, signature help, Go to Definition, and Quick Fix.

---

## 6. Language Intelligence & Built-in Datasets (`server/internal/server/`, `server/internal/builtins/`)

### 6.1 Supported LSP Capabilities
- **Go to Definition (`textDocument/definition`)**:
  - On `#include` lines, jumps straight to line 0 of the target file.
  - **Variable / constant lookup order**: Explicit function params/locals → current-file globals → forward `#include` chain globals → shared-entry sibling globals → implicit function locals → global workspace fallback (controlled by `autoit.definition.fallbackToWorkspace`) → local `StdlibIndex` official constants (jumps directly to real `Include\*.au3` lines even before `#include` is added) → on-demand local header lookup for `builtins` constants with `RequiredInclude` → read-only virtual stub `autoit-builtin:///builtins.au3`.
  - **Function lookup order**: Current file → forward `#include` chain → sibling modules → global workspace fallback → local `StdlibIndex` official UDFs (real `Include\*.au3` `Func` lines) → on-demand local header lookup for `builtins` UDFs with `RequiredInclude` → read-only virtual stub `autoit-builtin:///builtins.au3` (covering native C++ built-ins such as `MsgBox`, `StringSplit`, and offline UDF fallbacks).
  - **Macros (`@ScriptDir`, `@error`, etc.)**: Jumps directly to the exact `@Macro` declaration span in `autoit-builtin:///builtins.au3`.
- **Find References (`textDocument/references`) & Rename (`prepareRename` / `rename`)**:
  - Recognizes function-local variables (scoping search and rename strictly to the enclosing function without touching globals or other functions).
  - For global variables, excludes identically named variables shadowed by explicit `Local`/parameter declarations in other functions.
  - Blocks renaming AutoIt3 keywords, built-in functions/UDFs, built-in constants, macros, directives, `#include` paths, and `autoit-builtin:` virtual documents, while validating/prefixing `$` for variable renames.
- **Hover / Signature Help / Completion (`completionItem/resolve`)**:
  - Trigger characters: `.`, `$`, `#`, `@`, dispatching contextually to Map keys (`$map.`), directives (`#`), macros (`@`), variables & official constants (`$`), `Send()` key names inside strings (`{...`), and general functions/keywords (querying `Workspace.AllFunctions()` directly instead of scanning all workspace symbols). Completion, hover, and signature help merge local `StdlibIndex` entries with static `builtins` (deduplicated case-insensitively), and `completionItem/resolve` (`ResolveProvider: true`) lazily loads heavy Markdown documentation for stdlib and built-in items to keep completion payloads compact.
  - When accepting an official UDF or official global constant with `autoit.completion.autoInsertInclude` enabled, computes the file's `#include` insertion anchor once per request (`computeIncludeInsertAnchor` / `includeEditBuilder`) and checks both direct includes and transitive `IncludeGraph` headers to prevent duplicates. If missing, emits `AdditionalTextEdits` to insert `#include <...>` after existing `#include`/`#include-once` lines, or cleanly below leading `;`/`#cs..#ce` comments, top `#Region` wrapper blocks, `#AutoIt3Wrapper_*`, `#RequireAdmin`, `#NoTrayIcon`, and `#pragma` directives.
  - Hover displays user function doc headers, variable declaration locations (respecting `autoit.definition.fallbackToWorkspace`), observed Map keys, or local stdlib / built-in docs with required headers.
- **Code Action / Quick Fix (`textDocument/codeAction`, `handlers_actions.go`)**:
  - Advertises `codeActionProvider` (`codeActionKinds: ["quickfix"]`).
  - Inspects symbols at the cursor/selection and overlapping diagnostics: when an already-typed official global constant or UDF (from `StdlibIndex` or `builtins`) lacks its required header, offers a preferred Quick Fix `Add #include <Header.au3>` (`IsPreferred: true`) reusing the same smart insertion logic.
- **Document Symbol / Workspace Symbol / Document Link / Folding Range**:
  - Hierarchical Document Symbols for functions (with params, locals, local Map keys), script-level variables/constants/enums/Maps, and `#Region` blocks.
  - Fuzzy-scored Workspace Symbols (exact, prefix, substring, subsequence tiers; top 200 by default).
  - Clickable `DocumentLink`s on `#include` paths and precise `FoldingRange`s for code blocks, `#Region`s, and `#cs..#ce` comments.

### 6.2 Static Dataset, Offline Official Constants & Read-Only Virtual Stub (`builtins`)
- **Compile-time embedded dataset (`builtins.json.gz`)**: Embedded via `//go:embed data/builtins.json.gz`, decompressed lazily once with `sync.Once` into immutable, concurrency-safe lowercase hash maps. The base dataset (`v1`, ~570 KB compressed) includes:
  - **3,503** callable function signatures (native functions, standard UDFs, WinAPIEx — **3,100** with `requiredInclude`)
  - **5,366** hover documentation entries (functions, UDFs, macros, keywords, constants, directives)
  - **5,456** static completion items (**4,767** with `requiredInclude`, including **24** snippets)
  - Base reference data is derived from `loganch/AutoIt-VSCode` (MIT License; see [NOTICE](../NOTICE)) and can be regenerated via `scripts/export-builtins.mjs`.
- **Expanded offline official constants (`extra_constants.go`)**: Non-destructively merged into `Registry` on load without overriding existing entries, covering everyday constants from `GUIConstantsEx.au3`, `AutoItConstants.au3`, `ColorConstants.au3`, `ButtonConstants.au3`, and `WindowsConstants.au3` (`$GUI_EVENT_CLOSE`, `$GUI_SHOW`, `$GUI_HIDE`, `$GUI_DOCKALL`, `$STDOUT_CHILD`, `$UBOUND_ROWS`, `$OPT_COORDSRELATIVE`, `$COLOR_RED`, `$BS_PUSHBUTTON`, etc.) so offline and non-Windows environments get reliable completions, auto-`#include`, Quick Fixes, and Go to Definition.
- **Read-only built-in declaration stub (`stub.go`, `autoit-builtin:///builtins.au3`)**:
  - Deterministically synthesizes a syntax-error-free read-only `.au3` declaration file partitioned into native built-in functions (`Func ...` / `EndFunc`), native macros (`@Macro`), built-in constants (`Global Const $...`), and offline UDF fallbacks with doc comments and official online doc URLs (`functions/<Name>.htm`, `libfunctions/<Name>.htm`, `macros.htm`), precomputing exact 0-based UTF-16 `StubRange`s.
  - Served to the client via custom LSP request `autoit/virtualDocument` (`{ "uri": "autoit-builtin:///builtins.au3" }` → `{ "content": "..." }`).
  - **Safety guards**: The server explicitly intercepts `autoit-builtin:` URIs in `didOpen`/`didChange`/`didSave`/`diagnostics.go`, `codeAction`, and `prepareRename`/`rename` so virtual stubs never trigger `AU3Check` or diagnostics, never pollute mutable workspace indexes, and cannot be renamed.

---

## 7. Upgraded Real-Time `AU3Check` Diagnostics (`server/internal/au3check/`, `server/internal/server/diagnostics.go`)

Real-time diagnostics eliminate the lag, false positives, garbled encodings, and stale squiggles typical of traditional AutoIt extensions:

1. **Debouncing & concurrency throttling**:
   - Debounces `didChange` checks by `autoit.diagnostics.debounceMs` (default `400ms`), while triggering immediately on open, save, configuration change, and reverse-dependency updates.
   - Tracks a server-wide monotonically increasing diagnostic generation (`nextDiagGen` → `diagGen`, cleanly deleted on close, directory/file deletion, clear-all, and shutdown) and a `Runner`-level single-flight cancellation handle so newer edits immediately cancel obsolete `AU3Check` processes.
   - Caps concurrent `AU3Check.exe` processes via a global semaphore (`autoit.diagnostics.maxConcurrent`, default `2`, max `8`), applies a default 15-second per-run timeout, caps captured stdout+stderr at `8 MiB` with a `3s` `cmd.WaitDelay` to prevent runaway output or lingering child pipes from blocking cleanup, and launches with `CREATE_NO_WINDOW` on Windows to prevent flashing console windows.
2. **Temporary-file checking for unsaved buffers**:
   - When `autoit.diagnostics.onType` is enabled, debounced checks run as you type: on Windows, unsaved or untitled buffers are written to an isolated temporary directory as a `.au3` copy with the original file's folder passed as the first `-I` argument so relative `#include "..."` directives resolve cleanly; reported paths are mapped back to the original file and the temp directory is cleaned up afterward. When `AU3Check.exe` is unavailable (or off Windows), the same setting controls live built-in parser diagnostics.
3. **Directive awareness & argument allowlist**:
   - Skips files containing `#AutoIt3Wrapper_Run_AU3Check=n` (`no`/`0`/`false`), as well as `BackUp/` folders and `_old*.au3` backups.
   - Parses `#AutoIt3Wrapper_AU3Check_Parameters` through a strict flag allowlist (`-q`, `-d`, `-w`, `-w-`, `-v`, `-U`, `-I`) and spawns executables directly via `exec.CommandContext` without a shell, preventing command injection.
4. **AST token-span expansion & substring-safe parsing**:
   - Raw `AU3Check.exe` output reports only a single `(line, col)` point. Using parsed ASTs (or ephemeral on-demand lexing up to `4 MiB` for compacted/unindexed `#include` files so non-open tokens never stay in RAM), the server expands single points to full token spans (stepping back from a call's `(` to the function identifier when appropriate) so editor squiggles cover the entire offending symbol, while cloning parsed path/message strings in `ParseOutput` and `OwnerTracker` so full `AU3Check` output buffers are never pinned.
5. **Multi-owner diagnostic tracking (`OwnerTracker`) & reverse re-checking**:
   - Checking `main.au3` may also emit errors located in an included header `lib.au3`. `OwnerTracker` tracks bidirectional `(owner → file → diagnostics)` ownership and deduplicates merged entries: closing or fixing `main.au3` clears only its own diagnostics without erasing diagnostics owned by another open script, and leaves zero ghost squiggles behind.
   - When an included file is saved or modified externally, the server follows `IncludeGraph.ReverseClosure` to re-check all affected open entry scripts automatically (with a 2-second `recentSaves` echo filter avoiding duplicate reverse re-checks right after `textDocument/didSave`).
6. **Encoding decoding & graceful fallback**:
   - On Windows, auto-detects UTF-8 / BOM and falls back to native `kernel32.dll` `GetACP` + `MultiByteToWideChar` decoding (or the explicit `autoit.outputCodePage` setting).
   - Off Windows or when `AU3Check.exe` is not found, seamlessly falls back to built-in lexer/parser structural diagnostics (`source: "autoit-lsp"`) without noisy error popups.

---

## 8. Interactive Debugger (`--dap`) Architecture (`server/internal/dap/`)

Because the AutoIt3 interpreter provides no native remote debugging protocol, **AutoIt LSP (Go)** implements a **source instrumentation + single-function debug harness + embedded pure-AutoIt3 runtime + Win32 Named Pipe IPC + UAC elevation handoff** architecture inside the same `autoit-lsp.exe --dap` binary.

```text
VS Code Debug UI (incl. Function CodeLens & quick breakpoint commands)
   │ stdio (DAP 1.x / Content-Length)
   ▼
autoit-lsp.exe --dap (server/internal/dap/)
   ├─ instrument.go + sourcemap.go  ──► ShadowDir (%ProgramData% / Temp, UTF-8 BOM, cross-user ACL)
   │   (incl. entryFunction harness)     f1_main.au3, f2_lib.au3, __au3dap_runtime.au3
   ├─ proc_windows.go               ──► AutoIt3.exe / AutoIt3_x64.exe (/ErrorStdOut)
   │                                    or ShellExecuteW("runas")
   └─ ipc_windows.go (Named Pipe)   ◄──► \\.\pipe\autoit-dap-<token> (UTF-8 NDJSON)
      Protected DACL: SY/BA/current user (GA) + AU (GRGW), PIPE_REJECT_REMOTE_CLIENTS
      Seamless handoff: process A ──► elevated / cross-user process B
```

### 8.1 Single-Binary `--dap` Mode & DAP Session State Machine (`protocol.go`, `session.go`, `proc_*.go`)

- **Protocol reuse & zero extra binaries**: `server/cmd/autoit-lsp/main.go` exposes `--dap` (sharing `--log-file` and signal handling). `dap.Conn` reuses `ReadFrame` / `WriteFrame` from `server/internal/protocol` with thread-safe, monotonically increasing `seq` numbering for DAP 1.x requests, responses, and events.
- **Capabilities & non-blocking launch**:
  - The `initialize` response advertises `supportsConfigurationDoneRequest`, `supportsConditionalBreakpoints`, `supportsHitConditionalBreakpoints`, `supportsLogPoints`, `supportsEvaluateForHovers`, `supportsSetVariable`, and `supportsTerminateRequest`, immediately followed by the `initialized` event.
  - `launch` instruments sources, starts the target process, and **returns its response immediately** (never blocking until script exit) so VS Code can promptly send `setBreakpoints` and `configurationDone`. For breakpoints set prior to `launch`, the session preserves assigned breakpoint IDs and emits DAP `breakpoint` (`reason: "changed"`) events once `SourceMap` resolution completes.
- **Full debug lifecycle**:
  - Single-threaded model (AutoIt thread `id=1`); supports live breakpoint updates and snaps lines to the nearest executable statement via `SourceMap.NearestExecutableLine`.
  - `stackTrace`, `scopes` (`Locals` / `Globals`), `variables` (with dynamically allocated `variablesReference` handles cleared on resume, supporting nested multi-dimensional Arrays and Maps), `evaluate` (Watch, Hover, and Debug Console), and `setVariable` communicate asynchronously with the runtime via `reqId`.
  - `proc_windows.go` selects `AutoIt3.exe` or `AutoIt3_x64.exe` from `aiPath` (with Windows Registry fallback), `useX64` (`"auto" | true | false`), and `#AutoIt3Wrapper_UseX64=y/n`. Normal launches use `CREATE_NO_WINDOW` and `/ErrorStdOut`, decoding output via `au3check.DecodeOutput` and remapping error lines with `SourceMap.RemapErrorLine`; `runAsAdmin: true` launches directly via `shell32.dll`'s `ShellExecuteW("runas")`.

### 8.2 Token/Statement-Aware Source Instrumentation & Source Map (`instrument.go`, `sourcemap.go`)

- **Recursive `#include` shadow directory, cross-user ACL & UTF-8 BOM**:
  - The two-pass instrumenter reuses `lexer.Lex`, `parser.Parse`, and `workspace.ResolveInclude`/`CanonicalPath` to walk `#include` dependencies recursively (safely handling cycles) and emit `f1_<name>.au3`, `f2_<name>.au3`, etc., into a dedicated per-session `ShadowDir`. When elevation tracking is enabled (`followElevation`, `runAsAdmin`, `expectElevation`, or `#RequireAdmin`), `createShadowDir` on Windows prefers `%ProgramData%\autoit-dap-*` (falling back to `os.MkdirTemp`) and applies a protected inheritable DACL (`D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;<userSID>)(A;OICI;GRGX;;;AU)`) via `windows.SetNamedSecurityInfo` before writing files so cross-user elevated or non-admin processes can read shadowed scripts without traversing User A's private profile.
  - Respects `justMyCode: true` by skipping AutoIt3 standard library `Include\` files while preserving original `#include <...>` and `#include-once` semantics — still shadowing user `#include` files (including those resolved via `HKCU` `UserIncludeDirs`) so a different user never fails looking up User A's `HKCU` includes — and scans entry and included files for `#RequireAdmin` and `#AutoIt3Wrapper_UseX64`.
  - Transparently decodes UTF-8, UTF-16LE, and UTF-16BE source inputs and writes **all shadowed `.au3` files and `__au3dap_runtime.au3` with a UTF-8 BOM (`0xEF 0xBB 0xBF`)** so `AutoIt3.exe` parses Unicode strings accurately.
- **Semantic fidelity & control-flow safety**:
  - **Macro rewriting (strictly outside strings/comments)**: Rewrites `@ScriptDir`, `@ScriptFullPath`, and `@ScriptName` to the original entry script's paths/name and `@ScriptLineNumber` to the original 1-based line literal so running from `ShadowDir` never alters script behavior.
  - **Syntax-preserving hooks**: Handles `_` line continuations and nested `#cs..#ce` block comments via the token stream; expands single-line `If <cond> Then <stmt>` (including nested single-line `If` and `If ... Then Return`) into multi-line `If ... EndIf` blocks before instrumenting; never inserts pause hooks before directives, `Func` headers, `ElseIf`/`Else`/`EndIf`, `Case`/`EndSwitch`/`EndSelect`, `Next`/`WEnd`/`EndWith`, or between `Switch`/`Select` and the first `Case`.
  - **Lossless `@error` / `@extended` preservation**: Every pause hook and every rewritten `Return <expr>`, bare `Return`, or implicit `EndFunc` captures and restores `@error` and `@extended` via `SetError`.
  - **`Opt("MustDeclareVars", 1)` & 4095-char line safety**: All synthetic temporary variables (`$__au3dap_e`, `$__au3dap_x`, `$__au3dap_i`, `$__au3dap_rv`, `$__au3dap_ln`) are explicitly declared (`Local` inside functions, `Global` at top level), and long variable tables are automatically chunked well below AutoIt3's 4095-character line limit.
- **In-scope local variable access (`Eval` / `Execute` / `Assign`)**:
  - Because AutoIt3 functions cannot inspect a caller's local variables, the instrumenter injects an in-scope pause dispatch loop `While __au3dap_Wait(...)` inside each function (and top-level scope):
    - `Op=1`: Evaluates local variables via `Eval` guarded by `IsDeclared(...) = -1` (safely handling not-yet-reached declarations and `ByRef` globals);
    - `Op=2`: Evaluates `Execute($__au3dap_Arg)` directly inside the paused scope for Watch, Hover, Debug Console, conditional breakpoints, and `{expr}` logpoints;
    - `Op=3`: Executes `Assign($__au3dap_Arg, Execute($__au3dap_Arg2), 4)` for live variable modification (`setVariable`).
- **Bidirectional `SourceMap`**: Maps shadowed lines back to original files/lines, supplying `LookupOriginal`, `NearestExecutableLine` (binary-search forward snapping over sorted executable line arrays), and `RemapErrorLine` (remapping `/ErrorStdOut` error formats back to original paths and 1-based line numbers).

### 8.3 Single-Function Debugging (`entryFunction` / `entryArgs`) Harness & Auto-Pause

To enable debugging any individual helper function via the inline `Debug Func` CodeLens or `launch.json` without executing a script's main GUI loop or startup side effects, the instrumenter and DAP session collaborate as follows:

- **Target function resolution**: When `LaunchRequestArguments.EntryFunction` (`entryFunction`) is non-empty, `instrument.go` searches case-insensitively in the entry file first and then in instrumented user `#include` files (matching `Func`, `Volatile Func`, and `Func Volatile` while skipping `;` and nested `#cs..#ce` comments). If no match is found, it fails immediately with `entryFunction "<name>" not found`.
- **Selective top-level skipping (entry file only)**: In the **entry file**, the instrumenter keeps all directives (`#include`, `#include-once`, `#RequireAdmin`, `#NoTrayIcon`, `#pragma`, `#AutoIt3Wrapper_*`, `#Region`/`#EndRegion`), all top-level variable declarations (`Global`, `Local`, `Static`, `Dim`, `Const`, `Enum`), `Opt(...)` / `AutoItSetOption(...)` calls (e.g., `Opt("MustDeclareVars", 1)`), and all instrumented `Func ... EndFunc` definitions, while **skipping top-level imperative statements and top-level control-flow blocks** (`While`, `For`, `If`, `Do`, `Switch`, `Select`, `With`, including declarations nested inside skipped blocks). Included files remain intact.
- **Generated entry harness**: Appends an `Opt("MustDeclareVars", 1)`-safe entry harness to the shadowed entry file that executes `$__au3dap_rv = <FuncName>(<EntryArgs>)` (applying `@ScriptDir`/`@ScriptFullPath`/`@ScriptName` macro rewriting inside `entryArgs` as well), captures `@error` and `@extended`, formats the return value with `__au3dap_FormatVal`, and prints `[AutoIt DAP] <FuncName> returned (<Type>): <Value> (@error=<e>, @extended=<x>)` via `__au3dap_ConsoleWrite`.
- **One-shot auto-pause at `EntryFunctionLine` (`session.go`)**: `InstrumentPlan` records `EntryFunctionName`, `EntryFunctionFileID`, and `EntryFunctionLine` (the 1-based original line of the first executable instrumented statement inside `<FuncName>`, or `0` if empty). On launch, the session prints `[AutoIt DAP] Debugging function <FuncName>(<EntryArgs>)...` to the Debug Console. When `EntryFunctionLine > 0` (and `!noDebug`), if the user has not already set a breakpoint at `(EntryFunctionFileID, EntryFunctionLine)`, the session injects a **one-shot internal breakpoint**, emits `stopped` (`reason: "entry"`) upon reaching that line, and immediately clears the internal breakpoint via serialized `setBreakpoints` so subsequent recursive or looped calls do not unexpectedly re-break. If the user already placed a breakpoint on that line, the user breakpoint is kept intact and reports `reason: "breakpoint"`. This mechanism stays fully intact across UAC elevation handoffs.

### 8.4 Embedded Pure-AutoIt3 Debug Runtime (`runtime/au3dap_runtime.au3`, `runtime_embed.go`)

- Embedded into `autoit-lsp.exe` via `//go:embed` and materialized at launch to `ShadowDir/__au3dap_runtime.au3`.
- 100% pure AutoIt3 using `#include-once` and the `$__au3dap_*` namespace, fully compatible with `Opt("MustDeclareVars", 1)` (every parameter and `Local` variable in runtime functions invoking `IsDeclared`/`Eval`/`Execute`/`Assign` is strictly prefixed with `$__au3dap_` so user globals are never shadowed). Never calls `TCPStartup`/`TCPShutdown` and never registers `ObjEvent`, preventing interference with user networking or COM error handlers.
- Implements a Win32 Named Pipe client via `kernel32.dll` (`WaitNamedPipeW`, `CreateFileW`, `ReadFile`, `WriteFile`, `PeekNamedPipe`, `CloseHandle`) speaking UTF-8 NDJSON (`StringToBinary`/`BinaryToString` flag `4`), using raw uppercase hex `"0A"` odd-offset byte scanning so framing is immune to CP936/CP932/CP949 DBCS byte skew, paired with a pure-AutoIt3 JSON encoder/decoder (supporting `\uXXXX`).
- Provides re-entrancy protection (`$__au3dap_InHook` + call-depth guards), stepping state machine (`continue`/`next`/`stepIn`/`stepOut`/`entry`/`pause`), non-blocking `PeekNamedPipe` polling inside tight loops (keeping `pause`, live `setBreakpoints`, and `terminate` responsive), hit-count/conditional/logpoint evaluation, `OnAutoItExitRegister("__au3dap_OnExit")` exit notifications, and safe value formatters for primitives, multi-dimensional Arrays, Maps (using dedicated `$__au3dap_MapExpTmp` for nested Map expansion), `DllStruct`, `Binary`, `Ptr`/`HWnd`, `Func`, and `Obj`.

### 8.5 Win32 Named Pipe IPC & Zero-Port-Conflict Security Model (`ipc.go`, `ipc_windows.go`, `ipc_other.go`)

- **Zero TCP port conflicts**: On Windows, listens on an overlapped Win32 Named Pipe `\\.\pipe\autoit-dap-<token>` (`PIPE_ACCESS_DUPLEX | FILE_FLAG_OVERLAPPED`, `FILE_FLAG_FIRST_PIPE_INSTANCE`, `PIPE_REJECT_REMOTE_CLIENTS`, `PIPE_UNLIMITED_INSTANCES`), avoiding port collisions and Windows Defender Firewall prompts while supporting sequential and overlapping multi-connections for elevation handoff. An `acceptMu` `sync.RWMutex` guards Win32 event handle and security descriptor lifetimes across `Accept()` and `Close()`.
- **Cross-integrity / cross-user DACL + session token validation**: Constructs a protected DACL via `windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;<userSID>)(A;;GRGW;;;AU)")` granting full access to `SYSTEM` (`SY`), `BUILTIN\Administrators` (`BA`), and the current user SID, plus client-only read/write (`GRGW`) to `Authenticated Users` (`AU`) — enabling High-integrity elevated processes (including Over-the-Shoulder UAC administrator accounts) and non-admin cross-user processes (`"runasuser"` / `RunAs`) to connect locally to the Medium-integrity Go DAP server. Local-only isolation and per-session authentication are enforced by `PIPE_REJECT_REMOTE_CLIENTS`, `FILE_FLAG_FIRST_PIPE_INSTANCE`, the 128-bit cryptographic random pipe name, and constant-time `sessionToken` verification in the opening `hello` frame (which also reports `"user": @UserName`).
- **Cross-platform testability**: Non-Windows builds (`ipc_other.go`) implement the identical `IPCServer` interface over Unix domain sockets (falling back to loopback TCP), allowing the full DAP lifecycle, single-function auto-pause, and elevation-handoff test suite to run reliably on Linux CI.

### 8.6 `#RequireAdmin`, Dynamic Elevation Handoff, `ConsoleWrite` Mirroring & Windows UAC Boundary

- **`#RequireAdmin` & initial elevation handoff**: If initial process A exits before sending `hello` and `HasRequireAdmin || expectElevation || runAsAdmin` holds, the session stays alive, prints a waiting notice to the Debug Console, and waits up to `elevationTimeoutMs` (default `60000` ms) for elevated process B to connect with the same `sessionToken`, immediately re-syncing all breakpoints and configuration.
- **Dynamic `ShellExecute("runas" / "runasuser")` & `RunAs`/`RunAsWait` cross-user handoff**: With `followElevation` enabled (default `true`), the instrumenter rewrites direct calls to `ShellExecute`, `ShellExecuteWait`, `RunAs`, and `RunAsWait` into `__au3dap_ShellExecute`, `__au3dap_ShellExecuteWait`, `__au3dap_RunAs`, and `__au3dap_RunAsWait` (ignoring `$obj.*` method calls). When `"runas"`, `"runasuser"`, or `RunAs`/`RunAsWait` targets the original entry script (matching full paths with `/` or `\` normalization, `@ScriptName` / `.\@ScriptName` with matching or empty `WorkingDir`, `/AutoIt3ExecuteScript`, and quoted/unquoted paths), the runtime sends `{"type":"elevating"}` over the pipe and redirects the target to `$__au3dap_ShadowEntry`; if the launch call fails (e.g., UAC cancelled or denied), it immediately sends `{"type":"elevate_failed","pid":@AutoItPID,"error":@error}` (preserving `@error`/`@extended`) so the session cancels the elevation timer right away instead of waiting 60 seconds. The pipe client allows a `15000ms` retry window for slower cross-user profile loads; once process B connects (including overlapping-connection scenarios before process A exits), the server atomically switches the active connection, tracks `activeUser` from `hello`'s `"user": @UserName` to log cross-user handoffs clearly, and re-syncs breakpoints.
- **`ConsoleWrite` / `ConsoleWriteError` mirroring**: Direct calls are wrapped as `__au3dap_ConsoleWrite` / `__au3dap_ConsoleWriteError`, forwarding output **exclusively over the Named Pipe as UTF-8** while connected (falling back to the native function if disconnected), returning the original character count and preserving `@error`/`@extended`. This prevents duplicate output on normal process A while ensuring detached elevated process B still streams all `ConsoleWrite` output to VS Code's Debug Console, alongside `/ErrorStdOut` errors remapped via `SourceMap.RemapErrorLine`.
- **Windows UAC boundary & cooperative termination**: On `terminate` or `disconnect`, the server first sends `{"cmd":"terminate"}` to the active connection (including an elevated High-integrity process B) with a 2-second grace window so elevated scripts exit cleanly without requiring Administrator privileges in VS Code. If unresponsive, it falls back to `taskkill /PID <pid> /T /F`, emits clear guidance if `OpenProcess(PROCESS_TERMINATE)` returns `ERROR_ACCESS_DENIED` (the Windows UAC/UIPI boundary preventing a Medium-integrity process from force-killing a hung High-integrity process), cleans up `ShadowDir`, and emits `terminated`.
