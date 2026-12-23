# Configuration & Commands Reference

**English** | [简体中文](./configuration.zh-CN.md)

[← Back to README](../README.md) · [Standalone LSP](./standalone-lsp.md) · **Configuration** · [Architecture](./architecture.md) · [Development](./development.md) · [Changelog](../CHANGELOG.md)

This reference documents all **26 `autoit.*` settings**, path variable expansion rules, all **16 registered commands & shortcuts** (including Function CodeLens and quick breakpoint commands), all **15 interactive debugging (`launch.json`) attributes**, and common configuration recipes for **AutoIt LSP (Go)**. If you are running the standalone `autoit-lsp` binary outside VS Code (Neovim, Helix, Emacs, Sublime Text, Zed, or a custom editor plugin), see the [Standalone LSP Server & Editor Integration Guide](./standalone-lsp.md) for the exact LSP JSON configuration schema and standalone caveats (such as pre-expanded paths).

> **Multi-Language UI (i18n / l10n)**: The extension ships with standard VS Code two-layer localization (`package.nls*.json` and `l10n/bundle.l10n*.json`). Setting descriptions, command titles, context menus, Function CodeLens labels, and runtime messages automatically match your VS Code display language (English default and Simplified Chinese `zh-cn` built in, with easy extensibility for additional locales).

---

## 1. Path Variable Expansion Rules

All path settings (`autoit.aiPath`, `autoit.wrapperPath`, `autoit.checkPath`, `autoit.helpPath`, `autoit.infoPath`, `autoit.kodaPath`, `autoit.includePaths`, `autoit.entryPoints`, `autoit.lsp.path`) support the following placeholders:

| Variable | Expansion Behavior |
| :--- | :--- |
| `${workspaceFolder}` | Root path of the workspace folder owning the active editor (or the first workspace folder if no editor is active) |
| `${workspaceFolderBasename}` | Folder name of the resolved workspace root above |
| `${home}` | Current user's home directory (`os.homedir()`, falling back to `USERPROFILE`, then `HOME`) |
| `${cwd}` | Current process working directory |
| `${env:VAR}` | Value of environment variable `VAR` (expands to an empty string if unset) |

---

## 2. Complete Settings Reference (26 Settings)

### 2.1 AutoIt3 Toolchain Paths

| Setting | Type | Default | Description & Behavior |
| :--- | :--- | :--- | :--- |
| `autoit.aiPath` | `string` | `"C:\\Program Files (x86)\\AutoIt3\\AutoIt3.exe"` | Full path to `AutoIt3.exe` or the AutoIt3 installation directory (trailing `\` optional). If left empty or the default path does not exist on Windows, the extension automatically queries the Registry (`HKLM\SOFTWARE\AutoIt v3\AutoIt` / `WOW6432Node`) and common installation directories. |
| `autoit.wrapperPath` | `string` | `""` | Path to `AutoIt3Wrapper.au3`. When empty, automatically derived as `SciTE\AutoIt3Wrapper\AutoIt3Wrapper.au3` relative to `autoit.aiPath`. Required for **Compile**, **Build**, **Tidy**, and VS Code document formatting (typically installed with SciTE4AutoIt3). |
| `autoit.checkPath` | `string` | `""` | Path to `AU3Check.exe`. When empty, derived as `AU3Check.exe` next to `autoit.aiPath`; the Go LSP server also auto-detects it via the Windows Registry. |
| `autoit.helpPath` | `string` | `""` | Path to `AutoIt3Help.exe`. When empty, derived as `AutoIt3Help.exe` next to `autoit.aiPath`. |
| `autoit.infoPath` | `string` | `""` | Path to `Au3Info.exe`. When empty, derived as `Au3Info.exe` next to `autoit.aiPath`. |
| `autoit.kodaPath` | `string` | `""` | Path to Koda Form Designer (`FD.exe`). When empty, derived as `SciTE\Koda\FD.exe` relative to `autoit.aiPath`. |

> **Tip**: All 5 optional tool paths above also accept a directory path (the default executable/script name is appended automatically) or a relative path (paths starting with `./`, `../`, `.\`, or `..\` resolve against the workspace root; others resolve against the AutoIt3 installation directory).

### 2.2 `#include` Search & Module Dependencies

| Setting | Type | Default | Description & Behavior |
| :--- | :--- | :--- | :--- |
| `autoit.includePaths` | `string[]` | `[]` | Additional custom `#include` search directories. Supports variable expansion; relative paths check the workspace root first and fall back to the AutoIt3 install folder. Merged and deduplicated with `HKCU\Software\AutoIt v3\AutoIt\Include` and the standard `Include` directory (the Go server also automatically indexes official UDFs and global constants from your local `Include\*.au3` headers in the background). |
| `autoit.entryPoints` | `string[]` | `[]` | Optional main entry `.au3` script paths (supports variables and workspace-relative paths). When a project splits logic across sibling modules that do not directly `#include` each other but share a common entry script, setting this option enables accurate cross-sibling navigation, variable hover, and Map key completions. If unset, the server also searches reverse `#include` chains automatically for top-level entry scripts. |

### 2.3 Syntax Checking & Real-Time Diagnostics

| Setting | Type | Default | Description & Behavior |
| :--- | :--- | :--- | :--- |
| `autoit.enableDiagnostics` | `boolean` | `true` | Master toggle for diagnostics (both Windows `AU3Check.exe` and built-in parser checks). Disabling cancels all running checks immediately and clears existing diagnostics. |
| `autoit.diagnostics.onType` | `boolean` | `true` | Run debounced diagnostics while typing (uses isolated temp-file `AU3Check.exe` on Windows, or built-in parser syntax checks off Windows / when `AU3Check.exe` is unavailable). When disabled, diagnostics run only on open, save, config change, or dependency change. |
| `autoit.diagnostics.debounceMs` | `number` | `400` | Debounce delay in milliseconds before running on-type diagnostics (minimum `100`; lower values are clamped to `100`). |
| `autoit.diagnostics.maxConcurrent` | `number` | `2` | Maximum number of concurrent `AU3Check.exe` processes (range `1`–`8`; out-of-range values are clamped). |

> **Script directive support**: Placing `#AutoIt3Wrapper_Run_AU3Check=n` (`no`, `0`, or `false`) at the top of a `.au3` file skips `AU3Check` for that file. `#AutoIt3Wrapper_AU3Check_Parameters=-d -w 1 ...` is automatically parsed through a safe flag allowlist (`-q`, `-d`, `-w`, `-w-`, `-v`, `-U`, `-I`) and passed to `AU3Check.exe`.

### 2.4 Workspace Indexing & IntelliSense

| Setting | Type | Default | Description & Behavior |
| :--- | :--- | :--- | :--- |
| `autoit.workspace.enableBackgroundIndex` | `boolean` | `true` | Enables asynchronous background scanning of workspace `.au3` files after the Go LSP server starts, powering cross-file Go to Definition, Find References, Workspace Symbols, and Rename. |
| `autoit.workspace.maxFiles` | `number` | `2000` | Maximum number of `.au3` files indexed across background scanning and watched-file events (minimum `0`). Set to `0` for **unlimited** indexing; lower this value on huge repositories to reduce scan and memory overhead. |
| `autoit.workspace.exclude` | `string[]` | `["**/node_modules/**", "**/.git/**", "**/BackUp/**", "**/_old*.au3", "**/dist/**", "**/build/**"]` | Glob patterns excluded from workspace scanning, watched-file indexing, and on-close disk restoration. The server also applies workspace root `.gitignore` rules automatically and always ignores non-`.au3` files such as `.a3x`. |
| `autoit.definition.fallbackToWorkspace` | `boolean` | `true` | Fall back to workspace-wide symbol tables when a symbol is not found in the current file, forward `#include` chain, or sibling modules. **Controls both Go to Definition and Hover for user functions/variables.** If still unmatched in user code, official UDFs/constants jump to local `Include\*.au3` sources (or offline read-only built-in stubs), while native built-in functions and macros jump to the read-only built-in declaration view. |
| `autoit.completion.autoInsertInclude` | `boolean` | `true` | When accepting an official UDF or official `$` global constant completion (from local `Include\*.au3` stdlib or expanded offline built-in constants), automatically inserts the missing `#include <...>` line if neither the current file nor its forward `#include` chain includes it (appended after existing `#include` lines, or placed cleanly below leading comments, `#AutoIt3Wrapper`, `#RequireAdmin`, `#NoTrayIcon`, and `#pragma` blocks). For already-typed symbols, press `Ctrl+.` to invoke the `Add #include <...>` Quick Fix. |

### 2.5 Language Server, Output, Debugging & Workflow

| Setting | Type | Default | Description & Behavior |
| :--- | :--- | :--- | :--- |
| `autoit.lsp.path` | `string` | `""` | Custom path override for the `autoit-lsp.exe` (or `autoit-lsp` off Windows) server binary. Supports path variable expansion; changing this setting restarts the language server automatically. |
| `autoit.lsp.logLevel` | `string` | `"info"` | Go LSP server logging verbosity: `error` (errors only), `warn` (warnings & errors), `info` (general info), or `debug` (verbose troubleshooting logs). Takes effect live in the `AutoIt LSP (Go)` output channel. |
| `autoit.outputCodePage` | `string` | `"auto"` | Character encoding used to decode AutoIt3 / `AU3Check` subprocess output. `"auto"` detects the Windows console code page on the client (decoded via `iconv-lite`) and checks UTF-8/BOM before falling back to Windows ANSI (`GetACP`) on the Go server; you can also specify `utf8`, `gbk`, `cp936`, `gb18030`, `big5`, `cp950`, `cp1252`, or numeric code pages (e.g., `936`, `65001`). |
| `autoit.multiOutput` | `boolean` | `true` | Create a separate output panel (`AutoIt: <filename>`) per running AutoIt script. When `false`, all scripts share a single `AutoIt` output panel. |
| `autoit.clearOutput` | `boolean` | `true` | Clear the corresponding output panel before running a script or AutoIt tool command. |
| `autoit.consoleParams` | `string` | `""` | Extra command-line parameters passed to scripts when using **Run Script** (`F5`). Supports single- or double-quoted arguments containing spaces; forwarded via `/UserParams` when `AutoIt3Wrapper.au3` is present, or passed directly to `AutoIt3.exe` otherwise. |
| `autoit.UDFCreator` | `string` | `"Your Name"` | Author name populated in the `Author` field by **Insert Function Header** (`Ctrl+Alt+H`). Falls back to the current OS username when blank (and to `Your Name` if unavailable). |
| `autoit.syncIncludePathsToRegistry` | `boolean` | `false` | **Windows only**: When enabled, synchronizes changes to `autoit.includePaths` into `HKCU\Software\AutoIt v3\AutoIt\Include` so SciTE and standalone AutoIt tools can resolve the same directories. |
| `autoit.debug.enableCodeLens` | `boolean` | `true` | Show inline **Debug Func** and **Breakpoint** / **Remove Breakpoint** CodeLens actions above `Func` / `Volatile Func` declarations in `.au3` files; refreshes automatically when this setting or breakpoints change. |

---

## 3. Commands, Shortcuts & Formatting

### 3.1 Commands & Default Keyboard Shortcuts (16 Registered Commands)

| Command ID | Command Title | Default Shortcut | Platform | Description |
| :--- | :--- | :--- | :--- | :--- |
| `autoit.runScript` | `AutoIt: Run Script` | `F5` (when no breakpoints & not debugging) | Windows | Saves and runs the active script (prefers `AutoIt3Wrapper.au3`, falling back to `AutoIt3.exe /ErrorStdOut`). Active on `F5` only when `!inDebugMode && !autoit.hasBreakpoints` |
| `autoit.debugScript` | `AutoIt: Debug Script` | None (`F5` auto-starts debugging when breakpoints exist) | Windows | Saves the active `.au3` script and starts an interactive debug session via the built-in Go DAP adapter (`autoit-lsp.exe --dap`); available in Command Palette, editor context menu, and editor Run dropdown |
| `autoit.debugFunction` | `AutoIt: Debug Function` | None (CodeLens `Debug Func` / Context Menu / Command Palette) | Windows | Directly debugs a single `Func` (skipping top-level imperative statements in the entry script and auto-pausing on the function's first executable line). Targets the clicked CodeLens function, auto-detects the enclosing `Func` at the cursor, or shows a QuickPick of functions in the file; prompts for AutoIt argument expressions when parameterized (pre-filling defaults if all parameters have defaults), or launches immediately for 0-parameter functions |
| `autoit.toggleBreakpoint` | `AutoIt: Toggle Breakpoint` | None (Context Menu / Command Palette; VS Code `F9` also works) | Cross-platform | Quickly adds or removes a `SourceBreakpoint` on the active `.au3` editor's current line |
| `autoit.addConditionalBreakpoint` | `AutoIt: Add Conditional Breakpoint` | None (Context Menu / Command Palette) | Cross-platform | Prompts for an AutoIt condition expression (e.g., `$i > 10`) on the current line and sets a conditional breakpoint (pre-filling any existing condition and cleanly replacing existing breakpoints on that line) |
| `autoit.build` | `AutoIt: Build` | `F7` | Windows | Silently builds the active script via `AutoIt3Wrapper.au3 /NoStatus` (requires SciTE4AutoIt3) |
| `autoit.compile` | `AutoIt: Compile` | `Ctrl+F7` | Windows | Opens the `AutoIt3Wrapper.au3 /ShowGui` compilation dialog (requires SciTE4AutoIt3) |
| `autoit.check` | `AutoIt: Check Syntax (AU3Check)` | `Ctrl+F5` | Windows | Runs a full syntax check on the active script and displays results in the Output panel (prefers Wrapper, falls back to `AU3Check.exe`) |
| `autoit.tidy` | `AutoIt: Tidy` | `Ctrl+T` | Windows | Formats the saved script in place using `AutoIt3Wrapper.au3 /Tidy` (requires SciTE4AutoIt3) |
| `autoit.help` | `AutoIt: Help` | `F1` | Windows | Opens `AutoIt3Help.exe`, jumping directly to the keyword or function under the cursor |
| `autoit.au3Info` | `AutoIt: Au3Info` | `Ctrl+F6` | Windows | Launches the standalone `Au3Info.exe` window inspection tool |
| `autoit.koda` | `AutoIt: Koda Form Designer` | `Alt+M` | Windows | Launches the standalone Koda GUI designer (`FD.exe`) |
| `autoit.openInclude` | `AutoIt: Open Include File` | `Alt+I` | Cross-platform | Opens the `#include` file referenced on the current line (you can also `Ctrl+Click` `#include` paths directly) |
| `autoit.insertHeader` | `AutoIt: Insert Function Header` | `Ctrl+Alt+H` | Cross-platform | Inserts a standard `#FUNCTION#` (or `#INTERNAL_USE_ONLY#` for `__`-prefixed functions) header above a `Func` / `Volatile Func` definition, handling `_`-continued parameter lines |
| `autoit.killScript` | `AutoIt: Kill Running Script` | `Ctrl+Break` | Cross-platform | Terminates the running script process (including its entire child process tree on Windows) |
| `autoit.restartServer` | `AutoIt: Restart AutoIt Go LSP Server` | None (Command Palette) | Cross-platform | Stops and restarts the Go language server while re-detecting local AutoIt3 environment and settings |

> **Note**: The extension also registers one internal CodeLens-only command, `autoit.toggleFunctionBreakpoint`, invoked when clicking the inline `Breakpoint` / `Remove Breakpoint` CodeLens above a function. It is intentionally omitted from the Command Palette to keep the palette uncluttered.

### 3.2 Smart `F5` Context Rules (`autoit.hasBreakpoints`) & Function CodeLens

To combine classic SciTE one-key script execution with modern VS Code breakpoint debugging, the extension maintains a custom context key `autoit.hasBreakpoints` via `vscode.debug.onDidChangeBreakpoints` and scopes `autoit.runScript`'s `F5` binding to:

```text
editorTextFocus && editorLangId == autoit && !inDebugMode && !autoit.hasBreakpoints
```

Resulting `F5` behavior:

1. **No breakpoints set & not currently debugging**: Pressing `F5` runs `autoit.runScript` directly with zero instrumentation overhead.
2. **Any breakpoint set (`autoit.hasBreakpoints == true`)**: `autoit.runScript` yields `F5` to VS Code's built-in **Start Debugging**, automatically launching the `type: "autoit"` debugger.
3. **Already in a debug session (`inDebugMode == true`)**: Pressing `F5` executes VS Code's standard **Continue**.

In addition, when `autoit.debug.enableCodeLens` is enabled (default `true`), two inline actions appear above every `Func` declaration:

- **`$(debug-alt) Debug Func`**: Launches single-function debugging (`entryFunction`) for that function. If the function takes parameters, an InputBox shows the full signature so you can enter AutoIt argument expressions (e.g., `1, "hello"`), pre-filling defaults automatically if all parameters have defaults; 0-parameter functions launch straight away and pause on their first executable line.
- **`$(debug-breakpoint) Breakpoint` / `$(debug-breakpoint-disabled) Remove Breakpoint`**: One-click toggle for a breakpoint on the function's first executable body line, staying in sync with VS Code's breakpoint state.

### 3.3 Editor Context Menu, Run Dropdown & Standard Formatting

- **Editor context menu**: Right-clicking inside a `.au3` editor exposes two neatly grouped sections:
  - General tools (`autoit` group): **Run Script**, **Check Syntax (AU3Check)**, **Tidy**, **Open Include File**, **Insert Function Header**.
  - Debugging & breakpoints (`autoit_debug` group): **Debug Script**, **Debug Function**, **Toggle Breakpoint**, **Add Conditional Breakpoint**.
- **Editor title Run menu (`editor/title/run`)**: Provides quick access to **Run Script** and **Debug Script** in the top-right editor action bar.
- **Standard VS Code language & debug actions**: Alongside the 16 extension commands, standard shortcuts work seamlessly — **Toggle Breakpoint (`F9`)**, **Go to Definition (`F12`)**, **Peek Definition (`Alt+F12`)**, **Find All References (`Shift+F12`)**, **Rename Symbol (`F2`)**, **Quick Fix (`Ctrl+.`, e.g., `Add #include <...>`)**, and **Go to Symbol in File (`Ctrl+Shift+O`)**.
- **Standard VS Code Format Document (`Shift+Alt+F` / Format on Save)**: Automatically registered on Windows whenever valid `AutoIt3.exe` and `AutoIt3Wrapper.au3` paths are detected, invoking Tidy over a temporary file and applying standard undoable document edits (working on unsaved buffers too).

---

## 4. Interactive Debugging Configuration (`launch.json`)

Interactive debugging is powered by `autoit-lsp.exe --dap` and **requires Windows with a local `AutoIt3.exe` installation** (attempting to debug on non-Windows platforms displays a localized warning and aborts cleanly). The extension contributes `contributes.breakpoints` (`autoit`) and the `type: "autoit"` debugger (`request: "launch"` only).

### 4.1 Zero-Config Launch, Single-Function Debugging & Defaults

You can debug without creating `.vscode/launch.json`: click the editor gutter to set a breakpoint and press `F5`, click the inline **`Debug Func`** CodeLens above any `Func`, or run **AutoIt: Debug Script** / **AutoIt: Debug Function**. The extension automatically:

1. Saves any modified `.au3` file prior to launch (prompting you to save first if the buffer is untitled).
2. Fills in `aiPath`, `includePaths`, and `outputCodePage` from your resolved extension settings when omitted from `launch.json`.
3. Defaults `cwd` to the entry script's directory.

Clicking **create a launch.json file** in the Run and Debug view and selecting **AutoIt3 Debugger** generates two ready-to-use templates: **AutoIt: Debug Current Script** and **AutoIt: Debug Current Script (Administrator)**.

### 4.2 Complete `type: "autoit"` Launch Attributes (15 Attributes)

`program`, `cwd`, `aiPath`, and `includePaths` all support standard VS Code variables (`${file}`, `${fileDirname}`, `${workspaceFolder}`) as well as the extension path variables in Section 1 (`${home}`, `${cwd}`, `${env:VAR}`).

| Attribute | Type | Default | Required | Description & Behavior |
| :--- | :--- | :--- | :---: | :--- |
| `program` | `string` | `"${file}"` | Yes | Entry AutoIt3 (`.au3`) script path to debug; relative paths resolve against the workspace root. |
| `args` | `string[]` | `[]` | No | Command-line arguments passed to the debugged AutoIt3 script (`$CmdLine` / `$CmdLineRaw`). |
| `entryFunction` | `string` | None (omitted) | No | Optional AutoIt `Func` name to debug directly (case-insensitive; searched in the entry script first, then instrumented user `#include` files). Skips top-level imperative statements and top-level control-flow blocks in the entry script (keeping directives, top-level declarations, `Opt(...)`/`AutoItSetOption(...)`, and all `Func` definitions), calls `<entryFunction>(<entryArgs>)`, automatically pauses once on its first executable line, and prints the return value, `@error`, and `@extended` to the Debug Console. |
| `entryArgs` | `string` | None (omitted) | No | Optional comma-separated AutoIt argument expression string passed to `entryFunction` (e.g., `1, "hello"` or `@ScriptDir & "\test.txt", True`). `@ScriptDir`, `@ScriptFullPath`, and `@ScriptName` inside `entryArgs` are automatically rewritten to the original entry script's paths/name. |
| `cwd` | `string` | `"${fileDirname}"` | No | Working directory for the debugged script; defaults to the directory containing `program`. |
| `aiPath` | `string` | Inherits `autoit.aiPath` | No | Optional path to `AutoIt3.exe` or the AutoIt3 install directory; defaults to the resolved `autoit.aiPath` (with Windows Registry auto-detection). |
| `useX64` | `"auto" \| boolean` | `"auto"` | No | Selects `AutoIt3.exe` vs `AutoIt3_x64.exe`: `"auto"` follows `#AutoIt3Wrapper_UseX64=y/n`, `true` forces 64-bit, `false` forces 32-bit. |
| `includePaths` | `string[]` | Inherits `autoit.includePaths` | No | Additional `#include` search directories used during source instrumentation; inherits `autoit.includePaths` when omitted. |
| `stopOnEntry` | `boolean` | `false` | No | When `true`, automatically pauses before executing the first executable statement of the script. |
| `justMyCode` | `boolean` | `true` | No | When `true`, skips instrumenting and stepping into AutoIt3 standard library headers under `Include\`, debugging only user code; set `false` to step into standard library UDFs. |
| `runAsAdmin` | `boolean` | `false` | No | When `true`, launches the shadowed script directly with Administrator elevation via Win32 `ShellExecuteW("runas")` (triggers a Windows UAC prompt). |
| `expectElevation` | `boolean` | `false` | No | Keeps the debug session alive waiting for an elevated process to connect if the initial process exits before connecting (common during UAC self-elevation). **Automatically enabled when `#RequireAdmin` is detected in the entry script or its `#include`s.** |
| `followElevation` | `boolean` | `true` | No | Tracks dynamic `ShellExecute(..., "runas")` and `ShellExecuteWait(..., "runas")` self-elevation calls at runtime and hands off the debug session and breakpoints seamlessly to the elevated process. |
| `elevationTimeoutMs` | `number` | `60000` | No | Maximum wait time in milliseconds for UAC approval and elevated process reconnection (minimum `5000`); cleanly ends the session with guidance on timeout or UAC cancel. |
| `outputCodePage` | `string` | Inherits `autoit.outputCodePage` | No | Character encoding used to decode `AutoIt3.exe` stdout/stderr (such as `/ErrorStdOut` syntax or runtime errors, e.g., `auto`, `utf8`, `gbk`, `cp936`); inherits `autoit.outputCodePage` when omitted. (Note: `ConsoleWrite` and `ConsoleWriteError` are mirrored as pure UTF-8 over the Named Pipe regardless of console code page.) |

### 4.3 Common `launch.json` Recipes

#### Recipe A: Debug Current Script (Standard)

```json
{
  "version": "0.2.0",
  "configurations": [
    {
      "type": "autoit",
      "request": "launch",
      "name": "AutoIt: Debug Current Script",
      "program": "${file}",
      "cwd": "${fileDirname}",
      "stopOnEntry": false,
      "justMyCode": true
    }
  ]
}
```

#### Recipe B: Specific Entry Script, Forced x64 & CLI Arguments

```json
{
  "version": "0.2.0",
  "configurations": [
    {
      "type": "autoit",
      "request": "launch",
      "name": "AutoIt: Debug Main (x64 + Args)",
      "program": "${workspaceFolder}\\src\\main.au3",
      "cwd": "${workspaceFolder}",
      "useX64": true,
      "args": ["--mode", "test", "C:\\Data\\input.txt"],
      "includePaths": ["${workspaceFolder}\\include"],
      "stopOnEntry": true
    }
  ]
}
```

#### Recipe C: Administrator Launch (`runAsAdmin`) / `#RequireAdmin` & Dynamic UAC Elevation

```json
{
  "version": "0.2.0",
  "configurations": [
    {
      "type": "autoit",
      "request": "launch",
      "name": "AutoIt: Debug Current Script (Administrator)",
      "program": "${file}",
      "cwd": "${fileDirname}",
      "runAsAdmin": true,
      "elevationTimeoutMs": 60000
    },
    {
      "type": "autoit",
      "request": "launch",
      "name": "AutoIt: Debug Self-Elevating Script",
      "program": "${file}",
      "cwd": "${fileDirname}",
      "expectElevation": true,
      "followElevation": true,
      "elevationTimeoutMs": 90000
    }
  ]
}
```

> **Tip**: Scripts containing `#RequireAdmin` automatically trigger elevation handoff even under a standard configuration (no need to manually enable `runAsAdmin` or `expectElevation`). Use `"expectElevation": true` explicitly when a script performs custom startup self-elevation logic.

#### Recipe D: Single-Function Debugging (`entryFunction` + `entryArgs`)

Ideal for iterating on a specific parsing or helper function without running the script's top-level GUI loop or initialization side effects:

```json
{
  "version": "0.2.0",
  "configurations": [
    {
      "type": "autoit",
      "request": "launch",
      "name": "AutoIt: Debug ParseConfig()",
      "program": "${workspaceFolder}\\src\\main.au3",
      "cwd": "${workspaceFolder}",
      "entryFunction": "_ParseConfig",
      "entryArgs": "@ScriptDir & \"\\config.ini\", True"
    }
  ]
}
```

> **Tip**: For quick ad-hoc single-function runs, you don't need a `launch.json` entry — click the **`Debug Func`** CodeLens above any `Func` declaration (or right-click and choose **AutoIt: Debug Function**) to prompt for arguments and start immediately.

---

## 5. Common Scenario Recipes (`settings.json`)

### 5.1 Portable or Non-Default AutoIt3 Installation

```json
{
  "autoit.aiPath": "D:\\Tools\\AutoIt3",
  "autoit.includePaths": [
    "${workspaceFolder}\\include",
    "D:\\Shared\\AutoIt-UDFs"
  ]
}
```

### 5.2 Modular Multi-File Projects (Sibling Modules Without Direct `#include`)

```json
{
  "autoit.entryPoints": [
    "${workspaceFolder}\\src\\main.au3"
  ],
  "autoit.UDFCreator": "Your Name"
}
```

### 5.3 Large Repositories (Reduce Background Load / Disable On-Type Diagnostics)

```json
{
  "autoit.workspace.maxFiles": 1000,
  "autoit.workspace.exclude": [
    "**/node_modules/**",
    "**/.git/**",
    "**/BackUp/**",
    "**/_old*.au3",
    "**/dist/**",
    "**/build/**",
    "**/vendor/**"
  ],
  "autoit.diagnostics.onType": false,
  "autoit.diagnostics.maxConcurrent": 1
}
```

> **Memory tuning (`GOMEMLIMIT`)**: In LSP mode (`--stdio`), `autoit-lsp` automatically applies a default `512 MiB` Go soft memory limit when `GOMEMLIMIT` is unset. For unusually large workspaces or custom memory budgets, set the `GOMEMLIMIT` environment variable before starting VS Code (for example, `GOMEMLIMIT=1GiB` or `GOMEMLIMIT=off`).

### 5.4 Fixing Non-ASCII / CJK Garbled Output in Output Panel or Diagnostics

Most Windows systems work cleanly out of the box with the default `"auto"` mode. If legacy scripts or custom terminal configurations produce garbled non-ASCII output, specify the encoding explicitly:

```json
{
  "autoit.outputCodePage": "gbk"
}
```

If your script explicitly writes UTF-8 output, set `"utf8"` instead.

### 5.5 Hiding Inline Function CodeLens Actions

If you prefer a minimalist editor view (managing debugging and breakpoints solely via the editor gutter, context menu, or Command Palette), disable inline Function CodeLens:

```json
{
  "autoit.debug.enableCodeLens": false
}
```
