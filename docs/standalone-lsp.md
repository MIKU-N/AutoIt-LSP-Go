# Standalone LSP Server & Editor Integration Guide

**English** | [简体中文](./standalone-lsp.zh-CN.md)

[← Back to README](../README.md) · **Standalone LSP** · [Configuration](./configuration.md) · [Architecture](./architecture.md) · [Development](./development.md) · [Changelog](../CHANGELOG.md)

This guide explains how to download, configure, and run the standalone **`autoit-lsp`** Go binary outside Visual Studio Code — whether you want to connect it directly to an LSP-capable editor (Neovim, Helix, Emacs, Sublime Text, Zed, and others) or build your own editor plugin on top of it.

---

## 1. Overview & Platform Capabilities

`autoit-lsp` is compiled as a **single static Go 1.27 executable** (`CGO_ENABLED=0`) with **zero VS Code, Node.js, or external shared-library dependencies**. Both the compressed AutoIt3 documentation dataset (3,500+ native functions, standard UDFs, WinAPIEx signatures, 5,300+ hover entries, and expanded offline official constants) and the pure-AutoIt3 debug runtime are embedded directly inside the binary at compile time.

By default, the binary speaks standard **LSP 3.17** over `stdin`/`stdout` (`--stdio`). The same binary also includes a **DAP 1.x** interactive debug adapter mode (`--dap`) for Windows debugging.

| Capability | Windows | Linux / macOS | Notes |
| :--- | :---: | :---: | :--- |
| Completion, Auto-`#include` & Quick Fix (`Ctrl+.`) | ✓ | ✓ | Uses embedded docs + local `Include/*.au3` stdlib if configured |
| Hover, Signature Help, Symbols & Folding | ✓ | ✓ | Fully cross-platform, UTF-16 position encoding |
| Go to Definition, References & Safe Rename | ✓ | ✓ | Scope-aware local vs. global analysis, cross-file `#include` graph |
| Local AutoIt3 `Include/*.au3` Stdlib Indexing | ✓ (Auto) | ✓ (Manual `aiPath`) | Auto-detected via Registry on Windows; copy `Include/` and set `aiPath` on Linux/macOS |
| Built-in Parser Syntax Diagnostics | ✓ | ✓ | Automatic fallback (`source: "autoit-lsp"`) when `AU3Check.exe` is unavailable |
| Live `AU3Check.exe` Diagnostics | ✓ | Windows only | Auto-detected via Registry on Windows, or set `checkPath` explicitly |
| Interactive Debugging (`--dap` mode) | ✓ | Protocol only | DAP stdio handshake runs cross-platform; executing/debugging scripts requires local `AutoIt3.exe` on Windows |
| Tidy Formatting & External AutoIt3 Tools | Client-side | Client-side | Not exposed over LSP; standalone editors/plugins can invoke `AutoIt3.exe` / `Tidy` directly on Windows |

---

## 2. Getting the Standalone Binary

### 2.1 Download Pre-Built Bare Executables (GitHub Releases)

Each release on [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) publishes standalone **`autoit-lsp` bare executables** directly — no `.zip` or `.tar.gz` extraction is required, and no separate `SHA256SUMS.txt` file is used:

| Platform | Architecture | Release Asset Filename |
| :--- | :--- | :--- |
| Windows | x64 (`amd64`) | `autoit-lsp-<version>-windows-amd64.exe` |
| Windows | ARM64 (`arm64`) | `autoit-lsp-<version>-windows-arm64.exe` |
| Linux | x64 (`amd64`) | `autoit-lsp-<version>-linux-amd64` |
| Linux | ARM64 (`arm64`) | `autoit-lsp-<version>-linux-arm64` |
| macOS | Intel (`amd64`) | `autoit-lsp-<version>-darwin-amd64` |
| macOS | Apple Silicon (`arm64`) | `autoit-lsp-<version>-darwin-arm64` |

### 2.2 Verifying SHA-256 Checksums & Installing onto `PATH`

SHA-256 checksums for every platform are published inline in the GitHub Release notes under **`## Checksums (SHA-256)`** (sections `### Standalone Server (Windows)`, `### Standalone Server (Linux)`, and `### Standalone Server (macOS)`).

Verify the downloaded binary against the digest shown in the Release notes, mark it executable on Linux/macOS, and place it on your `PATH` as `autoit-lsp` (or `autoit-lsp.exe` on Windows):

**Linux (bash):**

```bash
# 1. Verify SHA-256 against the GitHub Release notes table
sha256sum autoit-lsp-0.2.3-linux-amd64

# 2. Mark executable and install onto PATH
chmod +x autoit-lsp-0.2.3-linux-amd64
mkdir -p ~/.local/bin
mv autoit-lsp-0.2.3-linux-amd64 ~/.local/bin/autoit-lsp

# 3. Smoke-test
autoit-lsp --version
```

**macOS (zsh / bash):**

```bash
# 1. Verify SHA-256 against the GitHub Release notes table
shasum -a 256 autoit-lsp-0.2.3-darwin-arm64

# 2. Mark executable (if downloaded via browser, remove quarantine attribute if prompted)
chmod +x autoit-lsp-0.2.3-darwin-arm64
mkdir -p ~/.local/bin
mv autoit-lsp-0.2.3-darwin-arm64 ~/.local/bin/autoit-lsp

# 3. Smoke-test
autoit-lsp --version
```

**Windows (PowerShell):**

```powershell
# 1. Verify SHA-256 against the GitHub Release notes table
Get-FileHash .\autoit-lsp-0.2.3-windows-amd64.exe -Algorithm SHA256

# 2. Copy to a directory on your PATH (for example %LOCALAPPDATA%\Programs\autoit-lsp)
$dest = "$env:LOCALAPPDATA\Programs\autoit-lsp"
New-Item -ItemType Directory -Force -Path $dest | Out-Null
Move-Item .\autoit-lsp-0.2.3-windows-amd64.exe "$dest\autoit-lsp.exe"

# 3. Add $dest to your user PATH (if not already present), open a new shell, and smoke-test
autoit-lsp.exe --version
```

> **Note**: All editor configuration snippets in Section 6 assume `autoit-lsp` (or `autoit-lsp.exe` on Windows) is on your `PATH`. If you keep the binary elsewhere, replace `"autoit-lsp"` with the full executable path.

### 2.3 Building from Source

Requires **Go `1.27+`** (see `server/go.mod`; the sole external Go module dependency is `golang.org/x/sys`).

**Quick native build for your current OS/architecture:**

```bash
cd server
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ../bin/autoit-lsp ./cmd/autoit-lsp
```

*(Append `.exe` to the output path on Windows, e.g., `-o ../bin/autoit-lsp.exe`.)*

**Exact CI cross-compile release build command:**

```bash
cd server
GOOS=<windows|linux|darwin> GOARCH=<amd64|arm64> CGO_ENABLED=0 go build \
  -trimpath \
  -ldflags="-s -w -X main.version=<version>" \
  -o <output-path> \
  ./cmd/autoit-lsp
```

*(Append `.exe` to `<output-path>` when `GOOS=windows`.)*

---

## 3. CLI Invocation, Flags, Transport & Runtime Behavior

### 3.1 Command-Line Flags

`autoit-lsp` uses Go's standard `flag` parser and accepts both `--flag` and `-flag` syntax. Below are **all 4 supported flags** (there are no `--tcp`, `--port`, or `--socket` flags):

| Flag | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `--version` | `bool` | `false` | Prints `autoit-lsp <version>` to `stdout` and exits with code `0`. |
| `--stdio` | `bool` | `false` | Explicitly requests LSP mode over stdio. This is a no-op compatibility flag because stdio LSP is already the default mode (`autoit-lsp` and `autoit-lsp --stdio` behave identically). |
| `--dap` | `bool` | `false` | Runs the bundled **Debug Adapter Protocol (DAP 1.x)** interactive debugger over stdio instead of LSP. Can be combined with `--log-file`. |
| `--log-file <path>` | `string` | `""` | Appends timestamped logs (`[autoit-lsp] `) to `<path>` (`0644`, `O_CREATE\|O_WRONLY\|O_APPEND`). If the file cannot be opened, writes a warning to `stderr` and falls back to `stderr`. |

### 3.2 Transport, Logging, Signals, Exit Codes & Memory Limit

- **Transport**: **stdio only** (`stdin` / `stdout`), using standard JSON-RPC 2.0 / DAP `Content-Length: <n>\r\n\r\n<json>` framing with 64 KiB buffered I/O and a `64 MiB` maximum single-message size.
- **Logging & `stderr` behavior**:
  - While an LSP connection is active, server logs (filtered by `autoit.lsp.logLevel`) are sent as standard LSP `window/logMessage` notifications (`Error=1`, `Warning=2`, `Info=3`, `Log=4`, and LSP 3.18 `Debug=5`).
  - `stderr` is intentionally kept quiet for `INFO`, `WARN`, and `DEBUG` messages during an active LSP session so clients do not misclassify normal logs as errors.
  - Logs are written to the Go logger (`--log-file` or `stderr`) only when `--log-file` is configured, when no LSP connection is attached, if sending an `ERROR` notification fails, or on fatal transport errors.
- **Signals & exit codes**:
  - Handles `SIGINT` and `SIGTERM` cleanly.
  - Exits `0` on `--version`, clean LSP `shutdown` followed by `exit`, or clean DAP disconnect/EOF.
  - Exits `1` on LSP `exit` received without a preceding `shutdown`, or on fatal transport errors.
  - Exits `2` on invalid or unknown CLI flags.
- **Default soft memory limit (`GOMEMLIMIT`)**:
  - In LSP mode (`--stdio`, excluding `--version` and `--dap`), `autoit-lsp` sets a default Go soft memory limit of **`512 MiB`** via `debug.SetMemoryLimit` whenever the `GOMEMLIMIT` environment variable is unset or empty.
  - To customize or disable the limit for unusually large workspaces, set `GOMEMLIMIT` in the spawned server environment (for example, `GOMEMLIMIT=1GiB` or `GOMEMLIMIT=off`).

---

## 4. LSP 3.17 Protocol Contract & Capabilities

### 4.1 Core Protocol Expectations

| Aspect | Contract |
| :--- | :--- |
| **`serverInfo`** | `{ "name": "autoit-lsp", "version": "<version>" }` |
| **Position encoding** | `"utf-16"` (0-based UTF-16 code units; leading UTF-8 BOM is stripped automatically) |
| **Document sync** | `openClose: true`, `change: 2` (`Incremental`; also accepts full-text changes with omitted `range`), `save: { includeText: true }` |
| **Language ID & extensions** | Official `languageId` is **`"autoit"`** for **`.au3`** files. Open buffers are accepted regardless of `languageId` (while ignoring `autoit-builtin:` virtual URIs), whereas workspace scanning, watched files (`**/*.au3`), and stdlib scanning strictly index `.au3` files only (skipping `.a3x` and non-`.au3` files). |
| **Workspace roots** | Resolved in `initialize` in priority order: `workspaceFolders` → `rootUri` → `rootPath`. Supports live `workspace/didChangeWorkspaceFolders` and `workspace/didChangeWatchedFiles` (`**/*.au3`). |
| **URI handling** | Supports Windows drive URIs (`file:///C:/...`, `file:///c%3A/...`), UNC URIs (`file://server/share/...`), percent-encoded UTF-8/spaces, POSIX `file:///...`, and `untitled:...`. |
| **Concurrency & cancellation** | Notifications execute serially on the read loop to preserve edit causality; requests execute concurrently (up to 64 in flight) with immediate `$/cancelRequest` (`-32800`). Unknown notifications (such as `$/setTrace`) are ignored; unknown requests return `-32601`. |

### 4.2 Supported Standard LSP Features

| LSP Method | Server Capability | Behavior |
| :--- | :--- | :--- |
| `textDocument/completion` & `completionItem/resolve` | `triggerCharacters: [".", "$", "#", "@"]`, `resolveProvider: true` | Project/included/sibling/workspace functions & variables, Map keys (`$m.`), local `Include/*.au3` stdlib, 3,500+ embedded builtins/UDFs/WinAPIEx/macros/keywords/directives/`Send()` `{keys}`, lazy Markdown docs via `completionItem/resolve`, and `additionalTextEdits` auto-`#include`. |
| `textDocument/hover` | `hoverProvider: true` | Markdown hover for `#include` resolution, user variables/Map keys/functions, local stdlib symbols, and embedded builtins/macros/directives/constants. |
| `textDocument/signatureHelp` | `triggerCharacters: ["(", ","]`, `retriggerCharacters: [","]` | Active parameter tracking across nested calls, parenthesized expressions, and `_` line continuations. |
| `textDocument/definition` | `definitionProvider: true` | Jumps to `#include` targets, scoped user symbols, sibling modules, optional workspace fallback, local `Include/*.au3` headers, and the virtual read-only stub `autoit-builtin:///builtins.au3` for native C++ functions, macros, and offline UDF/constant fallbacks. |
| `textDocument/references` | `referencesProvider: true` | Scope-aware local vs. global variable references and workspace-wide function references. |
| `textDocument/documentSymbol` | `documentSymbolProvider: true` | Hierarchical `DocumentSymbol[]` for functions (with parameters & locals), globals/constants/enums/Maps (with Map keys), and `#Region` blocks. |
| `workspace/symbol` | `workspaceSymbolProvider: true` | Fuzzy-ranked search across workspace functions and globals (up to `200` results). |
| `textDocument/codeAction` | `codeActionKinds: ["quickfix"]` | Preferred Quick Fix (`Add #include <Header.au3>`) returning a `WorkspaceEdit` when an official UDF or constant lacks its required header. |
| `textDocument/documentLink` | `documentLinkProvider: {}` | Clickable resolved `#include` file targets with path tooltips. |
| `textDocument/foldingRange` | `foldingRangeProvider: true` | Control blocks (`Func`, `If`, `For`, `While`, `Do`, `Switch`, `Select`, `With`), `#Region` (`region`), and `#cs ... #ce` (`comment`). |
| `textDocument/prepareRename` & `textDocument/rename` | `renameProvider: { prepareProvider: true }` | Scope-aware `WorkspaceEdit`; blocks renaming keywords, macros, directives, built-in symbols, `#include` paths, and `autoit-builtin:` virtual docs; preserves `$` prefix for variables. |
| `textDocument/publishDiagnostics` | Server → Client notification | Live `AU3Check.exe` on Windows (`source: "AU3Check"`, respecting `#AutoIt3Wrapper_Run_AU3Check` & `#AutoIt3Wrapper_AU3Check_Parameters`, dirty temp-file checking, multi-owner cross-file tracking), automatically falling back to built-in parser syntax diagnostics (`source: "autoit-lsp"`) on Linux/macOS or when `AU3Check.exe` is unavailable. |

### 4.3 Custom LSP Extension (`autoit/virtualDocument`)

`autoit-lsp` exposes **exactly one custom LSP request**, with **no custom notifications** and **no `workspace/executeCommand` commands**:

- **Method**: `autoit/virtualDocument`
- **Request Params**:

  ```json
  {
    "uri": "autoit-builtin:///builtins.au3"
  }
  ```

- **Response Result**:

  ```json
  {
    "content": "; AutoIt3 Built-in Declarations (read-only)..."
  }
  ```

  *(Returns JSON-RPC error `-32602` for unknown URIs.)*

**Why this matters for editors and plugin authors:**

When you invoke `textDocument/definition` on a native C++ function (`MsgBox`), a macro (`@error`, `@ScriptDir`), or an offline official UDF/constant fallback without local `Include/*.au3` headers, the server returns a `Location` pointing to `autoit-builtin:///builtins.au3` (URI scheme `autoit-builtin`).

- Editors/plugins that register a read-only virtual buffer handler for `autoit-builtin:` URIs calling `autoit/virtualDocument` unlock full Go to Definition on native built-ins and macros.
- Editors that do not handle custom URI schemes still get full Go to Definition for all workspace files and locally installed `Include/*.au3` headers.
- Clients should **not** send `textDocument/didOpen`, `didChange`, or `didSave` for `autoit-builtin:` buffers (the server also ignores them safely as a defense-in-depth guard).

### 4.4 Capabilities Not Implemented in `autoit-lsp`

To keep expectations clear for standalone users and plugin authors, the following LSP methods are **not** implemented in `autoit-lsp`:

- `textDocument/formatting` / `textDocument/rangeFormatting` *(in VS Code, document formatting runs SciTE4AutoIt3's `Tidy` client-side on Windows)*
- `textDocument/semanticTokens/*`
- `textDocument/inlayHint`
- `textDocument/codeLens` *(in VS Code, Function CodeLens for debugging is implemented client-side)*
- `textDocument/typeDefinition`, `textDocument/implementation`, `textDocument/documentHighlight`, `textDocument/callHierarchy/*`
- `workspace/executeCommand`

---

## 5. Configuration via LSP

### 5.1 Configuration Delivery & JSON Shape

Configuration is **push-based**: deliver settings in `initialize` (`params.initializationOptions`) and/or push updates via `workspace/didChangeConfiguration` (`params.settings`). The server does **not** issue `workspace/configuration` pull requests.

Two JSON shapes are accepted:

1. **Nested under `"autoit"` (recommended, matches the VS Code client)**:
   ```json
   {
     "autoit": {
       "aiPath": "C:\\Program Files (x86)\\AutoIt3",
       "includePaths": ["C:\\Projects\\MyApp\\include"],
       "enableDiagnostics": true
     }
   }
   ```
2. **Flat top-level object fallback**:
   ```json
   {
     "aiPath": "C:\\Program Files (x86)\\AutoIt3",
     "includePaths": ["C:\\Projects\\MyApp\\include"],
     "enableDiagnostics": true
   }
   ```
   *(Recognized whenever at least one known setting key is present at the top level.)*

Partial payloads merge onto the current/default settings while honoring explicit `false` and `[]` values.

### 5.2 Complete Standalone LSP Settings Reference

Below are all **15 active settings** consumed by `autoit-lsp` (inside the `"autoit"` object):

| JSON Path | Type | Default | Description & Standalone Behavior |
| :--- | :--- | :--- | :--- |
| `aiPath` | `string` | `""` | Path to `AutoIt3.exe`, an AutoIt3 install folder, or an `Include` directory directly. Used to locate local `Include/*.au3` headers for stdlib indexing. Works on Linux/macOS too if pointed at a copied/mounted AutoIt3 `Include` directory. |
| `checkPath` | `string` | `""` | Explicit path to `AU3Check.exe` (or executable name on `PATH`) for Windows live diagnostics. See Section 5.3 for the standalone derivation caveat. |
| `includePaths` | `string[]` | `[]` | Extra `#include` search directories (merged with detected standard `Include` and Windows `HKCU` user include directories). |
| `entryPoints` | `string[]` | `[]` | Main entry `.au3` file paths (or `file://` URIs) used to connect sibling modules that do not directly `#include` each other. |
| `enableDiagnostics` | `boolean` | `true` | Master toggle for diagnostics (both `AU3Check.exe` and built-in parser checks). |
| `diagnostics.onType` | `boolean` | `true` | Run debounced diagnostics on `textDocument/didChange` (instead of only on open/save/config/dependency changes). |
| `diagnostics.debounceMs` | `number` | `400` | Debounce delay in milliseconds for on-type diagnostics (values `<= 0` reset to `400`). |
| `diagnostics.maxConcurrent` | `number` | `2` | Maximum concurrent `AU3Check.exe` processes (clamped to `1`–`8`). |
| `workspace.enableBackgroundIndex` | `boolean` | `true` | Asynchronously scan workspace `.au3` files after `initialized` (`min(NumCPU, 4)` workers). |
| `workspace.maxFiles` | `number` | `2000` | Maximum `.au3` files indexed (`0` = unlimited; negative values reset to `2000`). |
| `workspace.exclude` | `string[]` | `["**/node_modules/**", "**/.git/**", "**/BackUp/**", "**/_old*.au3", "**/dist/**", "**/build/**"]` | Extra exclude globs merged with built-in exclusions and workspace root `.gitignore`. |
| `definition.fallbackToWorkspace` | `boolean` | `true` | Fall back to workspace-wide symbol tables for Go to Definition and user-symbol Hover when a symbol is not in the active file, `#include` chain, or sibling modules. |
| `completion.autoInsertInclude` | `boolean` | `true` | Emit `additionalTextEdits` to auto-insert missing `#include <...>` statements when accepting official UDF or global constant completions. |
| `lsp.logLevel` | `string` | `"info"` | Server logging verbosity: `"error"`, `"warn"` (or `"warning"`), `"info"`, or `"debug"`. |
| `outputCodePage` | `string` | `"auto"` | Encoding used to decode `AU3Check.exe` output on Windows (`"auto"` tries UTF-8/BOM then Win32 `GetACP`; or `"utf8"`, `"gbk"`, `"cp936"`, `"cp1252"`, numeric code page). |

> **Note**: For VS Code schema parity, the server also accepts `wrapperPath`, `helpPath`, `infoPath`, and `kodaPath` in the JSON payload without error, but does not execute those external tools. VS Code client-only settings (`autoit.lsp.path`, `autoit.multiOutput`, `autoit.clearOutput`, `autoit.consoleParams`, `autoit.UDFCreator`, `autoit.syncIncludePathsToRegistry`, `autoit.debug.enableCodeLens`) are not part of the Go LSP payload. For the full VS Code extension settings and `launch.json` attributes, see the [Configuration & Commands Reference](./configuration.md).

### 5.3 Critical Caveats for Standalone Users

1. **No path-variable expansion in `autoit-lsp`**: Unlike the VS Code extension client, the standalone Go binary does **not** expand `${workspaceFolder}`, `${home}`, `${cwd}`, or `${env:VAR}`. Always pass already-resolved paths (absolute paths recommended) in your editor config or expand variables in your plugin before sending settings.
2. **`checkPath` is not auto-derived from `aiPath`**: On Windows, if AutoIt3 is installed normally, `autoit-lsp` automatically discovers both `Include\` and `AU3Check.exe` via the Windows Registry (`HKLM\SOFTWARE\AutoIt v3\AutoIt` / `WOW6432Node`) and default directories (`C:\Program Files (x86)\AutoIt3`, `C:\Program Files\AutoIt3`, `C:\AutoIt3`). However, if you use a **portable or non-default Windows installation**, setting only `aiPath` enables local stdlib indexing but does **not** automatically derive `checkPath` — set **both** `aiPath` and `checkPath` explicitly.
3. **Unlocking full stdlib support on Linux / macOS**: `DetectAutoItInstall()` is a no-op off Windows. Full editing intelligence and built-in syntax diagnostics work out of the box with zero Windows tools, and you can additionally copy AutoIt3's `Include/` folder onto your machine and point `aiPath` directly at that directory to enable local stdlib completions and header Go to Definition.

### 5.4 Complete `initializationOptions` JSON Example

**Windows (portable/custom AutoIt3 installation):**

```json
{
  "autoit": {
    "aiPath": "D:\\Tools\\AutoIt3",
    "checkPath": "D:\\Tools\\AutoIt3\\AU3Check.exe",
    "includePaths": ["D:\\Projects\\MyApp\\include"],
    "entryPoints": ["D:\\Projects\\MyApp\\src\\main.au3"],
    "enableDiagnostics": true,
    "diagnostics": {
      "onType": true,
      "debounceMs": 400,
      "maxConcurrent": 2
    },
    "workspace": {
      "enableBackgroundIndex": true,
      "maxFiles": 2000,
      "exclude": [
        "**/node_modules/**",
        "**/.git/**",
        "**/BackUp/**",
        "**/_old*.au3",
        "**/dist/**",
        "**/build/**"
      ]
    },
    "definition": {
      "fallbackToWorkspace": true
    },
    "completion": {
      "autoInsertInclude": true
    },
    "lsp": {
      "logLevel": "info"
    },
    "outputCodePage": "auto"
  }
}
```

**Linux / macOS (with optional copied `Include/` directory):**

```json
{
  "autoit": {
    "aiPath": "/home/user/autoit-include/Include",
    "includePaths": ["/home/user/projects/my-app/include"],
    "enableDiagnostics": true,
    "completion": {
      "autoInsertInclude": true
    },
    "lsp": {
      "logLevel": "info"
    }
  }
}
```

---

## 6. Editor Configuration Examples

All snippets below invoke `autoit-lsp --stdio` with language ID `autoit` for `.au3` files and pass the real `{ "autoit": { ... } }` configuration structure. Replace `"autoit-lsp"` with the full path (for example `"C:\\Tools\\autoit-lsp.exe"`) if the binary is not on your `PATH`.

### 6.1 Neovim (`vim.lsp.config` for Neovim 0.11+ & `vim.lsp.start` Fallback)

First, map `.au3` files to the `autoit` filetype, then configure the server using Neovim 0.11+'s built-in `vim.lsp.config`:

```lua
-- 1. Register `.au3` -> `autoit` filetype
vim.filetype.add({
  extension = {
    au3 = "autoit",
  },
})

-- 2. Configure and enable autoit-lsp (Neovim 0.11+)
local autoit_settings = {
  autoit = {
    -- Optional on default Windows installs; set resolved paths for portable installs or Linux/macOS Include/
    -- aiPath = "D:\\Tools\\AutoIt3",
    -- checkPath = "D:\\Tools\\AutoIt3\\AU3Check.exe",
    enableDiagnostics = true,
    outputCodePage = "auto",
    completion = {
      autoInsertInclude = true,
    },
    lsp = {
      logLevel = "info",
    },
  },
}

vim.lsp.config("autoit_lsp", {
  cmd = { "autoit-lsp", "--stdio" },
  filetypes = { "autoit" },
  root_markers = { ".git" },
  init_options = autoit_settings,
  settings = autoit_settings,
})

vim.lsp.enable("autoit_lsp")
```

> **Tip (Neovim 0.10 or zero-plugin setup)**: On Neovim 0.10 (without `vim.lsp.config`), attach directly in a `FileType` autocmd using `vim.lsp.start({ name = "autoit_lsp", cmd = { "autoit-lsp", "--stdio" }, root_dir = vim.fs.root(0, { ".git" }) or vim.fn.getcwd(), init_options = autoit_settings, settings = autoit_settings })`.

> **Tip (Unlocking Go to Definition on built-ins like `MsgBox` / `@error`)**: Add a `BufReadCmd` handler for `autoit-builtin://*` that queries `autoit/virtualDocument` so jumping to built-in functions and macros opens the read-only declaration buffer:
>
> ```lua
> vim.api.nvim_create_autocmd("BufReadCmd", {
>   pattern = "autoit-builtin://*",
>   callback = function(args)
>     local client = vim.lsp.get_clients({ name = "autoit_lsp" })[1]
>     if not client then
>       return
>     end
>     local res = client:request_sync("autoit/virtualDocument", { uri = args.match }, 3000, args.buf)
>     if res and res.result and res.result.content then
>       local lines = vim.split(res.result.content, "\n", { plain = true })
>       vim.bo[args.buf].buftype = "nofile"
>       vim.bo[args.buf].swapfile = false
>       vim.bo[args.buf].modifiable = true
>       vim.api.nvim_buf_set_lines(args.buf, 0, -1, false, lines)
>       vim.bo[args.buf].filetype = "autoit"
>       vim.bo[args.buf].readonly = true
>       vim.bo[args.buf].modifiable = false
>     end
>   end,
> })
> ```

### 6.2 Helix (`languages.toml`)

Add the following to `~/.config/helix/languages.toml` (or `%AppData%\helix\languages.toml` on Windows):

```toml
[language-server.autoit-lsp]
command = "autoit-lsp"
args = ["--stdio"]

[language-server.autoit-lsp.config.autoit]
enableDiagnostics = true
outputCodePage = "auto"
# Optional: set resolved paths for portable Windows installs or copied Include/ on Linux/macOS
# aiPath = "D:\\Tools\\AutoIt3"
# checkPath = "D:\\Tools\\AutoIt3\\AU3Check.exe"

[language-server.autoit-lsp.config.autoit.completion]
autoInsertInclude = true

[language-server.autoit-lsp.config.autoit.lsp]
logLevel = "info"

[[language]]
name = "autoit"
scope = "source.autoit"
file-types = ["au3"]
comment-token = ";"
roots = [".git"]
language-servers = ["autoit-lsp"]
```

### 6.3 Emacs (`eglot` & `lsp-mode`)

Emacs does not ship with a built-in AutoIt major mode. If you do not already use an AutoIt major mode package, define a lightweight `autoit-mode` for `.au3` files first:

```elisp
(define-derived-mode autoit-mode prog-mode "AutoIt"
  "Minimal major mode for AutoIt3 (.au3) scripts."
  (setq-local comment-start "; "))
(add-to-list 'auto-mode-alist '("\\.au3\\'" . autoit-mode))
```

**Option A: Built-in `eglot` (Emacs 29+):**

```elisp
(with-eval-after-load 'eglot
  (add-to-list
   'eglot-server-programs
   '((autoit-mode :language-id "autoit")
     . ("autoit-lsp" "--stdio"
        :initializationOptions
        (:autoit (:enableDiagnostics t
                  :outputCodePage "auto"
                  :completion (:autoInsertInclude t)
                  :lsp (:logLevel "info")))))))

(add-hook 'autoit-mode-hook #'eglot-ensure)
```

**Option B: `lsp-mode`:**

```elisp
(with-eval-after-load 'lsp-mode
  (add-to-list 'lsp-language-id-configuration '(autoit-mode . "autoit"))
  (lsp-register-client
   (make-lsp-client
    :new-connection (lsp-stdio-connection '("autoit-lsp" "--stdio"))
    :activation-fn (lsp-activate-on "autoit")
    :server-id 'autoit-lsp
    :initialization-options
    (lambda ()
      '(:autoit (:enableDiagnostics t
                 :outputCodePage "auto"
                 :completion (:autoInsertInclude t)
                 :lsp (:logLevel "info")))))))

(add-hook 'autoit-mode-hook #'lsp-deferred)
```

> **Note**: In Emacs JSON serialization, use `t` for JSON `true`, `:json-false` for JSON `false`, and `[]` for empty JSON arrays (for example, `:includePaths []`).

### 6.4 Sublime Text (`LSP` Package)

Install the Sublime Text **LSP** package and an AutoIt syntax definition providing scope `source.autoit` (for example, reusing `syntaxes/autoit.tmLanguage.json` from this repository), then open **Preferences → Package Settings → LSP → Settings** (`LSP.sublime-settings`) and add:

```json
{
  "clients": {
    "autoit-lsp": {
      "enabled": true,
      "command": ["autoit-lsp", "--stdio"],
      "selector": "source.autoit",
      "initializationOptions": {
        "autoit": {
          "enableDiagnostics": true,
          "outputCodePage": "auto",
          "completion": {
            "autoInsertInclude": true
          },
          "lsp": {
            "logLevel": "info"
          }
        }
      },
      "settings": {
        "autoit": {
          "enableDiagnostics": true,
          "outputCodePage": "auto",
          "completion": {
            "autoInsertInclude": true
          },
          "lsp": {
            "logLevel": "info"
          }
        }
      }
    }
  }
}
```

### 6.5 Zed & Generic LSP Clients

**Zed**:

Zed loads third-party language servers through a lightweight Zed extension (`extension.toml` + `zed_extension_api::Extension`) that registers the `autoit` language for `.au3` files and implements:
- `language_server_command` → returns `"autoit-lsp"` (found on `PATH` or downloaded from GitHub Releases) with args `["--stdio"]`.
- `language_server_initialization_options` → forwards the user's `lsp.autoit-lsp.initialization_options` from Zed's `settings.json`, for example:

```json
{
  "lsp": {
    "autoit-lsp": {
      "initialization_options": {
        "autoit": {
          "enableDiagnostics": true,
          "outputCodePage": "auto",
          "completion": {
            "autoInsertInclude": true
          },
          "lsp": {
            "logLevel": "info"
          }
        }
      }
    }
  }
}
```

**Generic LSP Client Quick-Reference (Kakoune `kak-lsp`, `coc.nvim`, `vim-lsp`, Kate, Lapce, JetBrains, etc.):**

| Parameter | Value |
| :--- | :--- |
| **Executable** | `autoit-lsp` (`autoit-lsp.exe` on Windows) |
| **Arguments** | `["--stdio"]` (or `[]`) |
| **Transport** | `stdio` (`Content-Length` JSON-RPC 2.0) |
| **Language ID** | `autoit` |
| **File extensions / watch glob** | `.au3` / `**/*.au3` |
| **Init / Config payload** | `{ "autoit": { ... } }` via `initializationOptions` and/or `workspace/didChangeConfiguration` |
| **Optional virtual doc request** | `autoit/virtualDocument` with `{ "uri": "autoit-builtin:///builtins.au3" }` |

---

## 7. Building Your Own Editor Plugin

If you are building a dedicated AutoIt3 integration for another editor or IDE, you can reuse `autoit-lsp` as the entire language intelligence (and optional Windows debugging) backend with a thin client wrapper:

### 7.1 Minimal Integration Checklist

1. **Binary Discovery, Optional Auto-Download & SHA-256 Verification**:
   - Let users configure a custom binary path override first, then check `PATH` for `autoit-lsp` / `autoit-lsp.exe`.
   - If your plugin downloads binaries automatically from [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases), map `(os, arch)` directly to the bare executable name in Section 2.1, verify its SHA-256 hash against the inline `## Checksums (SHA-256)` table in the Release body, and apply executable permissions (`0755`) on Linux/macOS.
2. **Spawning & Lifecycle Management**:
   - Spawn `autoit-lsp` with `["--stdio"]` (or no arguments) over stdio, inheriting `process.env` so users can tune `GOMEMLIMIT` if desired.
   - Follow standard LSP `shutdown` → `exit` on close (expect exit code `0`), and expose a **Restart Language Server** action to recover or pick up binary/AutoIt3 path changes cleanly.
3. **Language Registration, Workspace Roots & File Watching**:
   - Associate `.au3` files with `languageId: "autoit"` and restrict LSP document sync to real/untitled files (excluding `autoit-builtin:` virtual documents).
   - Send `workspaceFolders` (or `rootUri`) during `initialize`, forward `workspace/didChangeWorkspaceFolders`, and watch `**/*.au3` forwarding `workspace/didChangeWatchedFiles` so background indexes and reverse `#include` diagnostics stay up to date.
4. **Configuration Resolution & Push Updates**:
   - Expand any editor-specific path variables (such as `${workspaceFolder}`, `${home}`, `${env:VAR}`) **client-side** before sending `initializationOptions: { "autoit": { ... } }`.
   - On Windows, if a user supplies a custom `aiPath` without setting `checkPath`, mirror the official VS Code client by checking for `AU3Check.exe` alongside `aiPath` and populating `checkPath` automatically.
   - Whenever user settings change, push the updated `{ "autoit": { ... } }` object via `workspace/didChangeConfiguration`.
5. **Supporting `autoit-builtin:` Go to Definition**:
   - Register a read-only document/buffer provider for URI scheme `autoit-builtin` that calls the custom LSP request `autoit/virtualDocument` (`{ "uri": uri }`) and renders the returned `{ "content": "..." }` with AutoIt syntax highlighting.
   - Guard editor run/debug/save commands so virtual `autoit-builtin:` buffers cannot be executed as local scripts.
6. **Reusing Grammars, Snippets & Bundled `--dap` Debugging**:
   - **Syntax highlighting & snippets**: This repository includes reusable AutoIt3 TextMate grammar and snippet files derived from `loganch/AutoIt-VSCode` (licensed under the **MIT License**; see [NOTICE](../NOTICE)):
     - `syntaxes/autoit.tmLanguage.json` (scope `source.autoit`)
     - `syntaxes/autoit-language-configuration.json` (comments, brackets, folding rules)
     - `snippets/autoit.json` and `snippets/abbreviations.json`
   - **Optional interactive Windows debugging (DAP 1.x)**: Any DAP-capable editor (Neovim `nvim-dap`, Emacs `dap-mode` / `dape`, Helix, Sublime `Debugger`, etc.) can spawn the **exact same binary** with `["--dap"]` over stdio. It supports 7 DAP capabilities (`supportsConfigurationDoneRequest`, `supportsConditionalBreakpoints`, `supportsHitConditionalBreakpoints`, `supportsLogPoints`, `supportsEvaluateForHovers`, `supportsSetVariable`, `supportsTerminateRequest`) and 15 `launch` attributes (including `entryFunction` single-function debugging and `#RequireAdmin` / UAC elevation handoff). See [Configuration & Commands Reference](./configuration.md) and [Architecture & Technical Design](./architecture.md) for the complete DAP launch schema and internals.
   - **Optional Windows formatting & script tools**: Because `autoit-lsp` does not implement `textDocument/formatting`, plugins that want formatting or run/compile commands on Windows can invoke `AutoIt3.exe` and SciTE4AutoIt3's `AutoIt3Wrapper.au3` (`/Tidy`, `/NoStatus`, `/ShowGui`) directly client-side (see `client/src/commands.ts` and `client/src/formatter.ts` for reference).
7. **Troubleshooting & Diagnostics Logging**:
   - Surface LSP `window/logMessage` notifications in your editor's LSP log panel.
   - For deep troubleshooting, set `autoit.lsp.logLevel` to `"debug"` and/or launch the server with `--log-file /path/to/autoit-lsp.log` (remembering that `stderr` stays silent for normal logs during an active LSP session).
   - For quick binary health checks in CI or plugin diagnostics, verify `autoit-lsp --version` prints `autoit-lsp <version>` and exits `0`.

> **Licensing Reminder**: Original code, binaries, and documentation of **AutoIt-LSP-Go** are licensed under **MIT + NO CLAUDE License (MITNC-1.0)** ([LICENSE](../LICENSE)), while the third-party TextMate grammars, snippets, and base static documentation dataset from `loganch/AutoIt-VSCode` remain under the **MIT License** ([NOTICE](../NOTICE)). Preserve both notices when redistributing binaries or static assets in a third-party plugin.

---

## 8. Related Documentation

- [README](../README.md) — Overview, VS Code installation, feature highlights, and quick start
- [Configuration & Commands Reference](./configuration.md) — All 26 VS Code `autoit.*` settings, all 15 `--dap` `launch.json` attributes, commands, and recipes
- [Architecture & Technical Design](./architecture.md) — Lexer/parser, workspace & stdlib indexing, virtual built-in stub, `AU3Check` pipeline, and `--dap` debugger internals
- [Development, Building & Testing Guide](./development.md) — Building from source, running Go unit tests & VSIX E2E tests, and GitHub Actions CI/CD release workflows
- [Changelog](../CHANGELOG.md) — Version history and release notes
- [LICENSE](../LICENSE) & [NOTICE](../NOTICE) — Project license (`MITNC-1.0`) and third-party attributions (`MIT`)
