# Changelog

All notable changes to **AutoIt LSP (Go)** will be documented in this file.

## [0.1.0] - 2026-12-18

### Added
- **Standalone Go Language Server (`autoit-lsp.exe`)**:
  - Self-contained LSP 3.17 JSON-RPC stdio server with per-request cancellation (`$/cancelRequest`) and concurrent request handling.
  - Full AutoIt3 lexer and fault-tolerant structural parser supporting UTF-16 LSP positions, nested `#cs`/`#ce` comment blocks, `_` line continuations, doubled-quote string escapes, `Volatile Func`, complex variable declarations (`Global`/`Local`/`Static`/`Dim`/`Const`/`Enum`), and Map key accesses.
  - Controlled background workspace indexer with `maxFiles` cap, `exclude` globs, and incremental updates to eliminate startup CPU storms.
  - Bidirectional `#include` dependency graph and workspace fallback for Go to Definition, Find References, Rename, Document Symbols, Workspace Symbols, Document Links, and Folding Ranges.
  - Embedded static AutoIt3 built-in dataset (`builtins.json.gz`) covering built-in functions, UDFs, WinAPIEx, macros, keywords, constants, and wrapper/AU3Check/Au3Stripper directives with `requiredInclude` metadata for Hover, Signature Help, and Completion (with automatic `#include` insertion).
  - Real-time debounced `AU3Check.exe` diagnostics over temporary files with concurrency throttling and token-range span expansion.
- **Thin VS Code Extension Client**:
  - Clean stdio `LanguageClient` integration with implicit activation (no unintended activation on non-AutoIt output channels or `.a3x` watchers).
  - Windows AutoIt3 workflow commands (`Run`, `Compile`, `Build`, `Check`, `Tidy`, `Help`, `Au3Info`, `Koda`, `Open Include`, `Insert Header`, `Kill Script`, `Restart LSP Server`) and fixed Windows Tidy document formatting.
- **CI/CD**:
  - GitHub Actions workflow (`build-vsix.yml`) running Go & TypeScript checks on Ubuntu and Windows, cross-compiling `bin/autoit-lsp.exe`, packaging and verifying `.vsix`, and publishing GitHub Releases on `v*` tags.
