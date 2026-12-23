# AutoIt LSP (Go)

**English** | [简体中文](./README.zh-CN.md)

[![GitHub Release](https://img.shields.io/github/v/release/MIKU-N/AutoIt-LSP-Go)](https://github.com/MIKU-N/AutoIt-LSP-Go/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/MIKU-N/AutoIt-LSP-Go/build-vsix.yml?branch=main&label=CI)](https://github.com/MIKU-N/AutoIt-LSP-Go/actions/workflows/build-vsix.yml)
[![VS Code](https://img.shields.io/badge/VS%20Code-%5E1.107.0-007ACC)](https://code.visualstudio.com/)
[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Node.js](https://img.shields.io/badge/Node.js-26%20LTS-5FA04E?logo=nodedotjs&logoColor=white)](https://nodejs.org/)
[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-blue)](./LICENSE)

An AutoIt3 LSP extension for VS Code, implemented in Go. Powered by a standalone Go binary (`autoit-lsp.exe`), it keeps VS Code fast and responsive on large workspaces while providing accurate IntelliSense, automatic `#include` management, cross-file navigation, real-time `AU3Check` diagnostics, interactive Windows debugging (`--dap`), and classic Windows AutoIt3 tools.

**Quick Links:** [Installation](#installation) | [Quick Start](#quick-start) | [Features](#features) | [Platform Support](#platform-support) | [Standalone LSP Server](#standalone-lsp-server) | [Configuration](#configuration) | [Keyboard Shortcuts](#keyboard-shortcuts) | [Troubleshooting](#troubleshooting) | [Documentation](#documentation) | [License](#license)

---

## Installation

1. Download the latest `autoit-lsp-go-<version>.vsix` from [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases).
2. In Visual Studio Code, press `Ctrl+Shift+X` to open the Extensions view, click `...` in the top-right corner, and choose **Install from VSIX...** (or install from the terminal):

   ```bash
   code --install-extension autoit-lsp-go-0.2.3.vsix
   ```

3. Open any `.au3` file — the extension activates automatically on demand.

**Standalone Server Executables (Optional):**

[GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) also attaches standalone `autoit-lsp` bare executables directly (no archive extraction required) for Windows (`autoit-lsp-<version>-windows-{amd64,arm64}.exe`), Linux (`autoit-lsp-<version>-linux-{amd64,arm64}`), and macOS (`autoit-lsp-<version>-darwin-{amd64,arm64}`), with SHA-256 checksums listed inline in the GitHub Release notes (`## Checksums (SHA-256)`). Download the binary matching your platform (and run `chmod +x` on Linux/macOS) if you want to run `autoit-lsp` standalone (`--stdio` LSP or `--dap` debugger) or point `autoit.lsp.path` to a custom native binary. See [Standalone LSP Server](#standalone-lsp-server) for a quick overview, or the [Standalone LSP Server & Editor Integration Guide](./docs/standalone-lsp.md) for setup in other editors and custom plugins.

**Prerequisites:**

- **Visual Studio Code** `1.107.0` or later
- **[AutoIt3](https://www.autoitscript.com/site/autoit/downloads/)** installed on Windows (auto-detected from the default install directory and Windows Registry)
- **[SciTE4AutoIt3](https://www.autoitscript.com/site/autoit-script-editor/downloads/)** (full install, optional) for Compile, Build, Tidy formatting, and Koda Form Designer

---

## Quick Start

1. **Install AutoIt3** (if not already installed on Windows)
2. **Open an AutoIt script** (`.au3` file) in VS Code
3. **Press `F5`** to run your script right away — or set a breakpoint (click the editor gutter, press `F9`, or click **`Breakpoint`** above any `Func`) and press **`F5`** to start interactive debugging on Windows, or click **`Debug Func`** above any function to debug that function directly
4. **Press `F12`** on any function, constant, or macro to jump to its definition, or **`F1`** to open AutoIt3 Help

For non-default AutoIt3 installations, set `autoit.aiPath` in VS Code Settings:

- Open Settings (`Ctrl+,`) and search for `autoit.aiPath`
- Set it to your `AutoIt3.exe` path or your AutoIt3 installation directory

---

## Features

### Fast, Lightweight Go Language Server

Code analysis, workspace indexing, and diagnostics run in an independent Go process instead of VS Code's UI thread. The extension activates only when you open `.au3` files or invoke an AutoIt command, and automatically skips backup folders and build outputs so large projects stay smooth without startup CPU spikes.

### IntelliSense, Auto-`#include` & Quick Fix

- Smart completions, hover documentation, and live parameter signature hints for 3,500+ native AutoIt3 functions, standard UDFs, WinAPIEx functions, macros, keywords, directives, and `Send()` key names.
- **Automatic standard library indexing**: Automatically scans your local AutoIt3 `Include\*.au3` headers in the background, paired with an expanded built-in offline database of common official constants (`GUIConstantsEx.au3`, `AutoItConstants.au3`, `ColorConstants.au3`, `ButtonConstants.au3`, `WindowsConstants.au3`, and more).
- **Smart auto-`#include` insertion**: Accepting an official UDF or global constant completion (such as `$GUI_EVENT_CLOSE` or `_ArrayDisplay`) automatically inserts the missing `#include <...>` line — appended to your existing `#include` block, or placed cleanly below top file comments, `#AutoIt3Wrapper` blocks, `#RequireAdmin`, `#NoTrayIcon`, and `#pragma` directives.
- **One-click Quick Fix (`Ctrl+.`)**: Already typed an official constant or UDF without its header? Place your cursor on the symbol and press `Ctrl+.` to run **Add `#include <...>`**.

### Go to Definition, Find References & Safe Rename

- **Go to Definition (`F12`) & Peek Definition (`Alt+F12`)**:
  - Jump across `#include` paths, project functions, variables, and sibling modules that share a main entry script.
  - Jump directly into your locally installed AutoIt3 `Include\*.au3` source files for official UDFs and official global constants — even before `#include` is added to the current script.
  - Jump to native C++ built-in functions (`MsgBox`, `StringSplit`, ...), native macros (`@error`, `@ScriptDir`, ...), and offline UDF/constant fallbacks in a built-in read-only declaration view complete with docs and online AutoIt reference links.
- **Scope-aware References (`Shift+F12`) & Rename (`F2`)**: Distinguishes local variables inside functions from global variables so renaming never corrupts unrelated functions, and blocks accidental renames of built-in keywords, macros, or functions.
- **Unicode & AutoIt syntax fidelity**: Accurate highlights, jumps, and diagnostic spans even around CJK/Unicode comments and strings, nested `#cs ... #ce` block comments, and `_` line continuations.

### Symbol Navigation & Code Folding

- Navigate functions, parameters, variables, constants, enums, Maps, and `#Region` blocks in the current file (`Ctrl+Shift+O`) or across your entire workspace.
- Clickable `#include` links (`Ctrl+Click` or `Alt+I`) and clean folding for blocks, `#Region` sections, and `#cs ... #ce` comments.

### Real-Time Diagnostics & Error Checking

- Runs native `AU3Check.exe` in the background as you type on Windows (no flashing console windows, no need to save first) and underlines the full offending symbol in the **Problems** tab.
- Respects `#AutoIt3Wrapper_Run_AU3Check` and `#AutoIt3Wrapper_AU3Check_Parameters`, tracks cross-file errors cleanly without stale squiggles, and gracefully falls back to built-in syntax checks when `AU3Check.exe` is not installed.

### Map Variable Intelligence

Scope-aware and cross-file key completions for AutoIt Map variables:

```autoit
Local $mUser[]
$mUser.name = "John"
$mUser.age = 30

; Type $mUser. to see completions: name, age
```

### Interactive Debugging (Windows)

Debug AutoIt3 scripts right inside VS Code with the built-in Go-native Debug Adapter (`autoit-lsp.exe --dap`) — no external debugger plugins or open TCP ports required:

- **Function CodeLens & single-function debugging**: Inline **`Debug Func`** and **`Breakpoint`** / **`Remove Breakpoint`** CodeLens actions appear directly above every `Func` declaration (controlled by `autoit.debug.enableCodeLens`). Click **`Debug Func`** (or run **AutoIt: Debug Function** from the context menu or Command Palette, or set `entryFunction` / `entryArgs` in `launch.json`) to debug a single function directly — top-level imperative statements in the entry script are skipped while directives, `Opt(...)`, declarations, and all `Func` definitions remain intact, parameterized functions prompt for arguments, the debugger auto-pauses on the function's first executable line, and its return value, `@error`, and `@extended` are printed to the Debug Console.
- **Quick breakpoints & stepping**: Toggle line breakpoints via `F9`, the editor gutter, the one-click **`Breakpoint`** CodeLens above a function, or the editor context menu / Command Palette (**AutoIt: Toggle Breakpoint**, **AutoIt: Add Conditional Breakpoint**). Supports line, conditional, hit-count, and `{expr}` logpoint breakpoints, plus **Step Over** (`F10`), **Step In** (`F11`), **Step Out** (`Shift+F11`), **Pause**, and **Continue** (`F5`).
- **Call stack, variables & live editing**: Inspect the live call stack and browse **Locals** and **Globals** (including expandable multi-dimensional Arrays and Maps). Evaluate AutoIt expressions in **Watch**, editor **Hover**, or the **Debug Console**, and modify variable values on the fly while paused.
- **Smart `F5` workflow**: When no breakpoints are set, `F5` runs your script directly at full speed (preserving classic SciTE workflow); as soon as you set any breakpoint, `F5` automatically starts the debugger; while paused, `F5` continues. You can also start debugging anytime from VS Code's **Run and Debug** panel, the editor Run dropdown, the editor right-click menu, or the **AutoIt: Debug Script** / **AutoIt: Debug Function** commands.
- **Seamless `#RequireAdmin` & UAC self-elevation handoff**: Scripts using `#RequireAdmin`, `"runAsAdmin": true`, or dynamic `ShellExecute(..., "runas")` self-elevation won't lose their debug session when elevating to Administrator — breakpoints, stepping, variable inspection, and `ConsoleWrite` output stay alive across the UAC handoff, with cooperative stop when ending the session.

See the [Configuration & Commands Reference](./docs/configuration.md) for all 15 `launch.json` attributes and recipes, and [Architecture & Technical Design](./docs/architecture.md) for source instrumentation, single-function debugging, Named Pipe IPC, and UAC handoff internals.

### Script Execution, Formatting & Integrated Tools

- Run scripts (`F5` when no breakpoints are set), debug scripts or single functions (**AutoIt: Debug Script**, **AutoIt: Debug Function**, `Debug Func` CodeLens, or `F5` with breakpoints), terminate running scripts and child processes (`Ctrl+Break`), check syntax (`Ctrl+F5`), build (`F7`), and compile (`Ctrl+F7`).
- Format code with **Tidy** (`Ctrl+T`) or VS Code's standard **Format Document** (`Shift+Alt+F` / Format on Save) on Windows.
- Launch **AutoIt3 Help** (`F1`), **Au3Info** (`Ctrl+F6`), and **Koda Form Designer** (`Alt+M`), open `#include` files (`Alt+I`), and insert standard `#FUNCTION#` headers (`Ctrl+Alt+H`).
- Separate output panels per script with automatic console code page detection so non-ASCII output renders without garbled text.

### Multi-Language Support (i18n)

Settings descriptions, command titles, context menus, status messages, and runtime notifications automatically follow your VS Code display language, using standard VS Code i18n/l10n (`package.nls*.json` and `l10n/` bundles) so additional locales can be added easily.

---

## Platform Support

| Feature | Windows | macOS / Linux |
| :--- | :---: | :---: |
| Syntax Highlighting & Snippets | ✓ | ✓ |
| IntelliSense, Auto-`#include` & Quick Fix | ✓ | ✓ |
| Go to Definition, References & Safe Rename | ✓ | ✓ |
| Symbol Navigation, Folding & `#include` Links | ✓ | ✓ |
| Built-in Syntax Diagnostics | ✓ | ✓ |
| **Live `AU3Check` Diagnostics** | ✓ | **Windows only** |
| **Interactive Debugging (requires local `AutoIt3.exe`)** | ✓ | **Windows only** |
| **Run / Compile / Build Scripts** | ✓ | **Windows only** |
| **Code Formatting (`Tidy`) & AutoIt Tools** | ✓ | **Windows only** |

> **Note:** AutoIt3 itself is a Windows automation language. Full editing intelligence works cross-platform, while interactive debugging (requiring local `AutoIt3.exe`), script execution, `AU3Check`, Tidy, and native AutoIt tools require Windows.

---

## Standalone LSP Server

Don't use VS Code? You can use **`autoit-lsp`** independently as a standalone AutoIt3 Language Server (LSP 3.17) in any LSP-capable editor — such as **Neovim**, **Helix**, **Emacs**, **Sublime Text**, or **Zed** — or wrap it to build your own editor plugin.

- **Zero VS Code or Node.js dependency**: Ships as a single static Go binary (`CGO_ENABLED=0`) with the built-in AutoIt3 documentation database and DAP runtime embedded inside.
- **Direct bare binaries for all major platforms**: Download ready-to-run executables for Windows, Linux, and macOS (`amd64` and `arm64`) directly from [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) with inline SHA-256 checksums — no archive extraction required — or compile from source with Go `1.27+`.
- **Standard stdio LSP out of the box**: Start `autoit-lsp` (or `autoit-lsp --stdio`) for `.au3` files (language ID `autoit`) to get smart completions with auto-`#include`, hover docs, signature help, Go to Definition, Find References, safe Rename, document/workspace symbols, folding, clickable `#include` links, `Add #include` Quick Fixes, and diagnostics (live `AU3Check.exe` on Windows; built-in syntax checks cross-platform).
- **Built for easy plugin authoring**: Pass settings through standard LSP `initializationOptions` or `workspace/didChangeConfiguration` (`{ "autoit": { ... } }`), optionally wire the `autoit/virtualDocument` request for built-in function/macro Go to Definition (`autoit-builtin:///builtins.au3`), invoke `--dap` for Windows interactive debugging, and reuse the repository's MIT-licensed TextMate grammars (`syntaxes/`) and snippets (`snippets/`).

> **Full Guide:** For download & SHA-256 verification steps, CLI flags, supported LSP capabilities, JSON settings, ready-to-use configs for Neovim, Helix, Emacs, Sublime Text, Zed, and generic LSP clients, plus a step-by-step plugin authoring checklist, see the **[Standalone LSP Server & Editor Integration Guide](./docs/standalone-lsp.md)**.

---

## Configuration

### Essential Settings

If AutoIt3 is installed in its default location on Windows, the extension works out of the box. Open Settings (`Ctrl+,`) and search for `autoit` to customize any option:

| Setting | Description | Default |
| :--- | :--- | :--- |
| `autoit.aiPath` | Path to `AutoIt3.exe` or the AutoIt3 install folder | `C:\Program Files (x86)\AutoIt3\AutoIt3.exe` |
| `autoit.includePaths` | Additional `#include` search directories | `[]` |
| `autoit.entryPoints` | Main entry `.au3` scripts for sibling-module symbol lookup | `[]` |
| `autoit.diagnostics.onType` | Run debounced diagnostics while typing | `true` |
| `autoit.completion.autoInsertInclude` | Auto-insert missing `#include <...>` on UDF/constant completion | `true` |
| `autoit.debug.enableCodeLens` | Show inline `Debug Func` and `Breakpoint` CodeLens above `Func` definitions | `true` |
| `autoit.outputCodePage` | Output encoding (`auto`, `utf8`, `gbk`, `cp1252`, etc.) | `"auto"` |

Example `settings.json`:

```jsonc
{
  "autoit.aiPath": "D:\\Tools\\AutoIt3",
  "autoit.includePaths": ["${workspaceFolder}\\include"],
  "autoit.entryPoints": ["${workspaceFolder}\\main.au3"],
  "autoit.diagnostics.onType": true
}
```

For all **26 `autoit.*` settings**, all **15 `launch.json` debug attributes**, path variables (`${workspaceFolder}`, `${home}`, `${env:VAR}`), and scenario recipes, see the [Configuration & Commands Reference](./docs/configuration.md).

---

## Keyboard Shortcuts

### Script Execution, Debugging & Building

| Shortcut | Command | Platform |
| :--- | :--- | :--- |
| `F5` | Smart Run / Debug: Run Script (no breakpoints) / Start Debugging (breakpoints set) / Continue (paused) | Windows |
| Command Palette / Editor Run Menu / Right-Click | `AutoIt: Debug Script` | Windows |
| CodeLens / Context Menu / Command Palette | `AutoIt: Debug Function` (debug a single `Func` with optional arguments) | Windows |
| `F9` / CodeLens / Context Menu / Command Palette | `AutoIt: Toggle Breakpoint` / `AutoIt: Add Conditional Breakpoint` | Cross-platform |
| `Ctrl+Break` | Kill Running Script | Cross-platform |
| `Ctrl+F5` | Check Syntax (`AU3Check`) | Windows |
| `F7` | Build Script (`AutoIt3Wrapper`) | Windows |
| `Ctrl+F7` | Compile Script (`AutoIt3Wrapper`) | Windows |

> **Tip:** Standard VS Code debugging shortcuts — `F9` (Toggle Breakpoint), `F10` (Step Over), `F11` (Step In), `Shift+F11` (Step Out), `F6` (Pause), and `Shift+F5` (Stop) — work automatically during AutoIt debug sessions.

### Navigation, Editing & Formatting

| Shortcut | Command | Platform |
| :--- | :--- | :--- |
| `F12` | Go to Definition (project, `Include\*.au3`, or built-in view) | Cross-platform |
| `Alt+F12` | Peek Definition | Cross-platform |
| `Shift+F12` | Find All References | Cross-platform |
| `F2` | Rename Symbol | Cross-platform |
| `Ctrl+.` | Quick Fix (`Add #include <...>`) | Cross-platform |
| `Ctrl+Shift+O` | Go to Symbol in File | Cross-platform |
| `Alt+I` | Open Include File (or `Ctrl+Click` path) | Cross-platform |
| `Ctrl+T` | Tidy Format | Windows |
| `Shift+Alt+F` | Format Document (via Tidy) | Windows |
| `Ctrl+Alt+H` | Insert Function Header | Cross-platform |

### Tools & Language Server

| Shortcut | Command | Platform |
| :--- | :--- | :--- |
| `F1` | Open AutoIt3 Help | Windows |
| `Ctrl+F6` | Launch Au3Info | Windows |
| `Alt+M` | Launch Koda Form Designer | Windows |
| Command Palette (`Ctrl+Shift+P`) | `AutoIt: Restart AutoIt Go LSP Server` | Cross-platform |

---

## Troubleshooting

### `AutoIt3.exe` not found

Point `autoit.aiPath` to your `AutoIt3.exe` or installation folder:

```json
{
  "autoit.aiPath": "C:\\Program Files (x86)\\AutoIt3\\AutoIt3.exe"
}
```

### Compile, Build, Tidy, or Koda commands do not work

These tools are provided by the full [SciTE4AutoIt3](https://www.autoitscript.com/site/autoit-script-editor/downloads/) package (`AutoIt3Wrapper.au3` and `Koda`). Install SciTE4AutoIt3 or configure `autoit.wrapperPath` / `autoit.kodaPath`.

### Live `AU3Check` diagnostics are not appearing

Make sure you are on Windows, `AU3Check.exe` exists alongside `AutoIt3.exe` (or set `autoit.checkPath`), and both `autoit.enableDiagnostics` and `autoit.diagnostics.onType` are enabled.

### Garbled text in the Output panel

Default `"auto"` mode detects your Windows console code page automatically. If a script uses a different encoding, set `autoit.outputCodePage` explicitly (for example, `"utf8"`, `"gbk"`, or `"cp1252"`).

### Custom UDFs or sibling modules are not resolved

Add custom UDF folders to `autoit.includePaths`. If multiple script modules are tied together by a single entry script without directly `#include`-ing each other, add that entry script to `autoit.entryPoints`.

### Debugger times out or cannot force-kill an elevated script

When debugging scripts that trigger a Windows UAC prompt (`#RequireAdmin`, `"runAsAdmin": true`, or `ShellExecute(..., "runas")`), confirm the UAC dialog within `elevationTimeoutMs` (default `60000` ms). Stopping the debugger sends a cooperative terminate signal over the Named Pipe first; if an elevated script is hung in a blocking native call and ignores cooperative stop, Windows UAC prevents a non-elevated VS Code process from force-killing it, so close the elevated `AutoIt3.exe` process from an elevated terminal or Task Manager.

---

## Documentation

Detailed references and contributor guides live in `docs/`:

- [Standalone LSP Server & Editor Integration Guide (`docs/standalone-lsp.md`)](./docs/standalone-lsp.md) — Using the standalone `autoit-lsp` binary in Neovim, Helix, Emacs, Sublime Text, Zed, or any LSP client, plus a guide to building custom editor plugins
- [Configuration & Commands Reference (`docs/configuration.md`)](./docs/configuration.md) — All 26 `autoit.*` settings, all 15 `launch.json` debug attributes, path variables, all 16 commands, and configuration recipes
- [Architecture & Technical Design (`docs/architecture.md`)](./docs/architecture.md) — Two-process design, lexer/parser, workspace & stdlib indexing, virtual built-in stub, live `AU3Check` pipeline, and `--dap` interactive debugger internals (including single-function debugging)
- [Development, Building & Testing (`docs/development.md`)](./docs/development.md) — Building Go + TypeScript from source, unit & VSIX E2E tests, `--dap` testing & CI smoke tests, adding new locales, refreshing built-in docs, and CI/CD
- [Changelog (`CHANGELOG.md`)](./CHANGELOG.md) — Version history and release notes
- [Report Issues / Feedback](https://github.com/MIKU-N/AutoIt-LSP-Go/issues)

---

## License

### Project License (`MITNC-1.0`)

Original code, scripts, and documentation of **AutoIt-LSP-Go** (`Copyright (c) 2026 Rain (MIKU-N)`) are licensed under the [**MIT + NO CLAUDE License (MITNC-1.0)**](./LICENSE) (SPDX custom identifier: `LicenseRef-MITNC-1.0`, [canonical text](https://github.com/the-shop/mitnc/blob/main/LICENSE)).

- For general individuals, developers, and companies, rights match the familiar MIT terms — you may freely use, copy, modify, distribute, and use this project commercially.
- The sole restriction expressly excludes **Anthropic, PBC** and its affiliates, agents, crawlers, training/evaluation pipelines, products, and internal research models from accessing, scraping, training on, or using original works of this repository (including an express text and data mining opt-out).
- Because it excludes a named entity, `MITNC-1.0` is a **Source-Available** MIT-derived custom license rather than an OSI-approved open-source license.

### Third-Party Attribution & License Boundaries

`MITNC-1.0` applies solely to original works authored for `AutoIt-LSP-Go` and does not relicense any third-party assets or upstream dependencies:

- Bundled AutoIt3 syntax grammars (`syntaxes/`), code snippets (`snippets/`), extension icon (`img/ai_icon.png`), and static built-in function/UDF/constant documentation data are reused or derived from [loganch/AutoIt-VSCode](https://github.com/loganch/AutoIt-VSCode) (`Copyright (c) 2018 Logan Hampton`) and remain licensed under the **MIT License**.
- External Go and Node.js dependencies remain under their respective upstream open-source licenses.

See [NOTICE](./NOTICE) for full third-party notices and exact license boundaries.

---

**Quick Links:** [Installation](#installation) | [Quick Start](#quick-start) | [Features](#features) | [Platform Support](#platform-support) | [Standalone LSP Server](#standalone-lsp-server) | [Configuration](#configuration) | [Keyboard Shortcuts](#keyboard-shortcuts) | [Troubleshooting](#troubleshooting) | [Documentation](#documentation) | [License](#license)
