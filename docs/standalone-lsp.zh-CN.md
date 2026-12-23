# 独立 LSP 服务器与编辑器集成指南

**简体中文** | [English](./standalone-lsp.md)

[← 返回首页](../README.zh-CN.md) · **独立 LSP** · [配置与命令](./configuration.zh-CN.md) · [系统架构](./architecture.zh-CN.md) · [开发与测试](./development.zh-CN.md) · [更新日志](../CHANGELOG.zh-CN.md)

本文档介绍如何在 Visual Studio Code 之外独立下载、配置并运行 **`autoit-lsp`** Go 语言服务器——无论你是想将其直接接入任意支持 LSP 协议的编辑器（如 Neovim、Helix、Emacs、Sublime Text、Zed 等），还是打算基于它开发自己的编辑器插件。

---

## 1. 概述与平台能力

`autoit-lsp` 编译为**单个静态 Go 1.27 可执行文件**（`CGO_ENABLED=0`），**零 VS Code、零 Node.js、零外部动态库依赖**。压缩后的 AutoIt3 内置文档数据集（3,500+ 原生函数、标准 UDF、WinAPIEx 签名、5,300+ 悬停词条与扩展离线官方常量）以及纯 AutoIt3 调试运行时均在编译期直接嵌入可执行文件内部。

默认情况下，该二进制通过 `stdin`/`stdout` 提供标准 **LSP 3.17** 服务（`--stdio`）。同一个二进制还内置了面向 Windows 调试的 **DAP 1.x** 交互式调试适配器模式（`--dap`）。

| 能力 | Windows | Linux / macOS | 说明 |
| :--- | :---: | :---: | :--- |
| 智能补全、自动 `#include` 与快速修复（`Ctrl+.`） | ✓ | ✓ | 结合内置离线数据与已配置的本机 `Include/*.au3` 标准库 |
| 悬停文档、参数签名、符号大纲与代码折叠 | ✓ | ✓ | 完全跨平台，采用 UTF-16 位置编码 |
| 转到定义、查找引用与安全重命名 | ✓ | ✓ | 区分局部/全局作用域与跨文件 `#include` 依赖图 |
| 本机 AutoIt3 `Include/*.au3` 标准库索引 | ✓（自动） | ✓（手动 `aiPath`） | Windows 自动查注册表探测；Linux/macOS 可复制 `Include/` 目录并配置 `aiPath` |
| 内置解析器语法诊断 | ✓ | ✓ | 当 `AU3Check.exe` 不可用时自动降级启用（`source: "autoit-lsp"`） |
| 实时 `AU3Check.exe` 诊断 | ✓ | 仅 Windows | Windows 自动查注册表探测，也可显式指定 `checkPath` |
| 交互式调试（`--dap` 模式） | ✓ | 仅协议握手 | DAP stdio 握手跨平台可用；实际运行与调试脚本需 Windows 本机 `AutoIt3.exe` |
| Tidy 格式化与外部 AutoIt3 工具 | 客户端实现 | 客户端实现 | 不通过 LSP 暴露；独立编辑器或插件可在 Windows 上直接调用 `AutoIt3.exe` / `Tidy` |

---

## 2. 获取独立可执行文件

### 2.1 从 GitHub Releases 下载预编译裸可执行文件

[GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) 的每个版本均直接附带独立的 **`autoit-lsp` 裸可执行文件**——无需解压 `.zip` 或 `.tar.gz` 压缩包，也不额外附带 `SHA256SUMS.txt` 文件：

| 平台 | 架构 | Release 资产文件名 |
| :--- | :--- | :--- |
| Windows | x64（`amd64`） | `autoit-lsp-<version>-windows-amd64.exe` |
| Windows | ARM64（`arm64`） | `autoit-lsp-<version>-windows-arm64.exe` |
| Linux | x64（`amd64`） | `autoit-lsp-<version>-linux-amd64` |
| Linux | ARM64（`arm64`） | `autoit-lsp-<version>-linux-arm64` |
| macOS | Intel（`amd64`） | `autoit-lsp-<version>-darwin-amd64` |
| macOS | Apple Silicon（`arm64`） | `autoit-lsp-<version>-darwin-arm64` |

### 2.2 校验 SHA-256 与配置 `PATH`

各平台可执行文件的 SHA-256 校验值直接内联列在 GitHub Release 正文的 **`## Checksums (SHA-256)`** 章节下（分节为 `### Standalone Server (Windows)`、`### Standalone Server (Linux)` 与 `### Standalone Server (macOS)`）。

下载后请核对 Release 正文中的 SHA-256 摘要，在 Linux/macOS 上赋予可执行权限，并放入 `PATH` 命名为 `autoit-lsp`（Windows 为 `autoit-lsp.exe`）：

**Linux（bash）：**

```bash
# 1. 对照 GitHub Release 正文表格校验 SHA-256
sha256sum autoit-lsp-0.2.3-linux-amd64

# 2. 赋予执行权限并安装到 PATH
chmod +x autoit-lsp-0.2.3-linux-amd64
mkdir -p ~/.local/bin
mv autoit-lsp-0.2.3-linux-amd64 ~/.local/bin/autoit-lsp

# 3. 冒烟验证
autoit-lsp --version
```

**macOS（zsh / bash）：**

```bash
# 1. 对照 GitHub Release 正文表格校验 SHA-256
shasum -a 256 autoit-lsp-0.2.3-darwin-arm64

# 2. 赋予执行权限（若经浏览器下载并触发系统隔离提示，可按需移除 quarantine 属性）
chmod +x autoit-lsp-0.2.3-darwin-arm64
mkdir -p ~/.local/bin
mv autoit-lsp-0.2.3-darwin-arm64 ~/.local/bin/autoit-lsp

# 3. 冒烟验证
autoit-lsp --version
```

**Windows（PowerShell）：**

```powershell
# 1. 对照 GitHub Release 正文表格校验 SHA-256
Get-FileHash .\autoit-lsp-0.2.3-windows-amd64.exe -Algorithm SHA256

# 2. 移动到 PATH 中的目录（例如 %LOCALAPPDATA%\Programs\autoit-lsp）
$dest = "$env:LOCALAPPDATA\Programs\autoit-lsp"
New-Item -ItemType Directory -Force -Path $dest | Out-Null
Move-Item .\autoit-lsp-0.2.3-windows-amd64.exe "$dest\autoit-lsp.exe"

# 3. 将 $dest 加入用户 PATH（若尚未加入），重开终端后验证
autoit-lsp.exe --version
```

> **说明**：第 6 节的所有编辑器配置示例均假设 `autoit-lsp`（Windows 上为 `autoit-lsp.exe`）已在系统 `PATH` 中。如果放在其他位置，请将示例中的 `"autoit-lsp"` 替换为完整的绝对路径。

### 2.3 从源码编译

需要 **Go `1.27+`**（参见 `server/go.mod`；唯一外部 Go 模块依赖为 `golang.org/x/sys`）。

**快速编译当前宿主平台的本地二进制：**

```bash
cd server
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ../bin/autoit-lsp ./cmd/autoit-lsp
```

*（在 Windows 上请为输出路径追加 `.exe`，例如 `-o ../bin/autoit-lsp.exe`。）*

**与 CI 发布流完全一致的交叉编译命令：**

```bash
cd server
GOOS=<windows|linux|darwin> GOARCH=<amd64|arm64> CGO_ENABLED=0 go build \
  -trimpath \
  -ldflags="-s -w -X main.version=<version>" \
  -o <output-path> \
  ./cmd/autoit-lsp
```

*（当 `GOOS=windows` 时，请为 `<output-path>` 追加 `.exe`。）*

---

## 3. 命令行参数、传输协议与运行时行为

### 3.1 命令行参数

`autoit-lsp` 使用 Go 标准 `flag` 解析器，同时兼容 `--flag` 与 `-flag` 两种写法。以下为**全部 4 个受支持的参数**（不存在 `--tcp`、`--port` 或 `--socket` 参数）：

| 参数 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `--version` | `bool` | `false` | 向 `stdout` 输出 `autoit-lsp <version>` 并以状态码 `0` 退出。 |
| `--stdio` | `bool` | `false` | 显式声明以 stdio 模式运行 LSP。由于 stdio LSP 本身就是默认模式，该参数为无副作用兼容开关（直接运行 `autoit-lsp` 与 `autoit-lsp --stdio` 完全等价）。 |
| `--dap` | `bool` | `false` | 切换为内置的 **Debug Adapter Protocol（DAP 1.x）** 交互式调试适配器并通过 stdio 通信，可与 `--log-file` 组合使用。 |
| `--log-file <path>` | `string` | `""` | 将带时间戳的日志（`[autoit-lsp] `）追加写入 `<path>`（权限 `0644`，`O_CREATE\|O_WRONLY\|O_APPEND`）。若文件打开失败，则向 `stderr` 输出警告并回退至 `stderr`。 |

### 3.2 传输协议、日志、信号、退出码与内存限制

- **传输方式**：**仅支持 stdio**（`stdin` / `stdout`），遵循标准 JSON-RPC 2.0 / DAP 的 `Content-Length: <n>\r\n\r\n<json>` 帧格式，内置 64 KiB 读写缓冲，单条消息最大限制为 `64 MiB`。
- **日志与 `stderr` 行为**：
  - 在 LSP 会话处于活跃连接状态时，服务端日志（按 `autoit.lsp.logLevel` 过滤）通过标准 LSP `window/logMessage` 通知发送（`Error=1`、`Warning=2`、`Info=3`、`Log=4` 以及 LSP 3.18 的 `Debug=5`）。
  - 活跃 LSP 会话期间刻意**不向 `stderr` 输出 `INFO`、`WARN`、`DEBUG` 日志**，防止客户端把常规日志误判为错误。
  - 仅当指定了 `--log-file`、尚未建立 LSP 连接、发送 `ERROR` 通知失败或发生致命传输错误时，才会写入 Go logger（`--log-file` 或 `stderr`）。
- **信号与退出码**：
  - 正确处理 `SIGINT` 与 `SIGTERM` 信号。
  - `--version`、规范的 LSP `shutdown` 后接 `exit`，或正常的 DAP 断开/EOF 时以退出码 `0` 退出。
  - 未先收到 `shutdown` 就收到 LSP `exit`，或发生致命传输错误时以退出码 `1` 退出。
  - 传入无效或未知命令行参数时以退出码 `2` 退出。
- **默认软内存上限（`GOMEMLIMIT`）**：
  - 在 LSP 模式（`--stdio`，不包含 `--version` 与 `--dap`）下，若环境变量 `GOMEMLIMIT` 未设置或为空，`autoit-lsp` 会通过 `debug.SetMemoryLimit` 自动应用 **`512 MiB`** 的 Go 软内存上限。
  - 针对超大工作区如需调整或关闭该上限，可在启动进程的环境里显式设置 `GOMEMLIMIT`（例如 `GOMEMLIMIT=1GiB` 或 `GOMEMLIMIT=off`）。

---

## 4. LSP 3.17 协议契约与能力清单

### 4.1 核心协议约定

| 维度 | 契约细节 |
| :--- | :--- |
| **`serverInfo`** | `{ "name": "autoit-lsp", "version": "<version>" }` |
| **位置编码** | `"utf-16"`（基于 0 的 UTF-16 代码单元；自动剥离文件头 UTF-8 BOM） |
| **文档同步** | `openClose: true`、`change: 2`（`Incremental`，同时也兼容不带 `range` 的全量文本变更）、`save: { includeText: true }` |
| **语言 ID 与扩展名** | 官方约定 `languageId` 为 **`"autoit"`**，文件扩展名为 **`.au3`**。服务端对已打开缓冲区接受任意 `languageId`（同时忽略 `autoit-builtin:` 虚拟 URI），而工作区扫描、文件监听（`**/*.au3`）与标准库扫描均严格只索引 `.au3` 文件（跳过 `.a3x` 及其他非 `.au3` 文件）。 |
| **工作区根目录** | `initialize` 按优先级解析：`workspaceFolders` → `rootUri` → `rootPath`。支持运行时动态处理 `workspace/didChangeWorkspaceFolders` 与 `workspace/didChangeWatchedFiles`（`**/*.au3`）。 |
| **URI 解析** | 兼容 Windows 盘符 URI（`file:///C:/...`、`file:///c%3A/...`）、UNC URI（`file://server/share/...`）、百分号编码的 UTF-8/空格、POSIX `file:///...` 以及 `untitled:...`。 |
| **并发与取消** | 所有通知在读取循环上严格串行执行以保证编辑因果顺序；所有请求在 64 路并发上限内并行执行，支持 `$/cancelRequest`（`-32800`）即时取消。未知通知（如 `$/setTrace`）静默忽略，未知请求返回 `-32601`。 |

### 4.2 支持的标准 LSP 功能

| LSP 方法 | 服务端能力声明 | 行为说明 |
| :--- | :--- | :--- |
| `textDocument/completion` 与 `completionItem/resolve` | `triggerCharacters: [".", "$", "#", "@"]`、`resolveProvider: true` | 覆盖工程/包含文件/兄弟模块/工作区函数与变量、Map 键（`$m.`）、本机 `Include/*.au3` 标准库、3,500+ 内置函数/UDF/WinAPIEx/宏/关键字/指令/`Send()` `{按键}`；通过 `completionItem/resolve` 延迟加载 Markdown 文档，并经 `additionalTextEdits` 自动补 `#include`。 |
| `textDocument/hover` | `hoverProvider: true` | 为 `#include` 路径解析、用户变量/Map 键/函数、本机标准库符号及内置函数/宏/指令/常量提供 Markdown 悬停说明。 |
| `textDocument/signatureHelp` | `triggerCharacters: ["(", ","]`、`retriggerCharacters: [","]` | 支持嵌套调用、分组括号及 `_` 跨行续行中的当前参数实时追踪。 |
| `textDocument/definition` | `definitionProvider: true` | 支持跳转 `#include` 目标文件、作用域感知的用户符号、兄弟模块、可选工作区回退、本机 `Include/*.au3` 头文件，以及面向原生 C++ 函数、宏与离线 UDF/常量回退的只读虚拟存根 `autoit-builtin:///builtins.au3`。 |
| `textDocument/references` | `referencesProvider: true` | 区分局部与全局变量作用域查找引用，以及跨工作区的函数引用查找。 |
| `textDocument/documentSymbol` | `documentSymbolProvider: true` | 输出层级化的 `DocumentSymbol[]`，包含函数（含参数与局部变量）、全局变量/常量/枚举/Map（含 Map 键）及 `#Region` 区域。 |
| `workspace/symbol` | `workspaceSymbolProvider: true` | 跨工作区函数与全局变量的模糊打分搜索（最多返回 `200` 条）。 |
| `textDocument/codeAction` | `codeActionKinds: ["quickfix"]` | 当已输入的官方 UDF 或常量缺少所需头文件时，提供首选快速修复（`Add #include <Header.au3>`）并返回 `WorkspaceEdit`。 |
| `textDocument/documentLink` | `documentLinkProvider: {}` | 为 `#include` 路径生成可点击的目标文件链接与路径提示。 |
| `textDocument/foldingRange` | `foldingRangeProvider: true` | 折叠控制块（`Func`、`If`、`For`、`While`、`Do`、`Switch`、`Select`、`With`）、`#Region`（`region`）与 `#cs ... #ce`（`comment`）。 |
| `textDocument/prepareRename` 与 `textDocument/rename` | `renameProvider: { prepareProvider: true }` | 生成作用域感知的 `WorkspaceEdit`；禁止重命名关键字、宏、编译指令、内置符号、`#include` 路径及 `autoit-builtin:` 虚拟文档；自动保留变量的 `$` 前缀。 |
| `textDocument/publishDiagnostics` | 服务端 → 客户端通知 | Windows 上运行实时 `AU3Check.exe`（`source: "AU3Check"`，兼容 `#AutoIt3Wrapper_Run_AU3Check` 与 `#AutoIt3Wrapper_AU3Check_Parameters`、未保存临时文件查错、跨文件多所有权追踪）；在 Linux/macOS 或未找到 `AU3Check.exe` 时自动降级为内置解析器语法诊断（`source: "autoit-lsp"`）。 |

### 4.3 自定义 LSP 扩展请求（`autoit/virtualDocument`）

`autoit-lsp` **仅暴露 1 个自定义 LSP 请求**，**没有自定义通知**，也**没有 `workspace/executeCommand` 命令**：

- **方法名**：`autoit/virtualDocument`
- **请求参数（Params）**：

  ```json
  {
    "uri": "autoit-builtin:///builtins.au3"
  }
  ```

- **响应结果（Result）**：

  ```json
  {
    "content": "; AutoIt3 Built-in Declarations (read-only)..."
  }
  ```

  *（传入未知 URI 时返回 JSON-RPC 错误 `-32602`。）*

**为什么这对编辑器与插件作者很重要：**

当你对原生 C++ 内置函数（如 `MsgBox`）、宏（如 `@error`、`@ScriptDir`）或离线环境下的官方 UDF/常量执行 `textDocument/definition` 时，服务端会返回指向 `autoit-builtin:///builtins.au3`（URI scheme 为 `autoit-builtin`）的 `Location`。

- 如果编辑器或插件为 `autoit-builtin:` 注册了只读虚拟文档处理器并调用 `autoit/virtualDocument`，即可直接跳转查看内置函数与宏的只读声明与在线文档链接。
- 即使编辑器未实现自定义 URI 处理器，工作区工程文件与本机 `Include/*.au3` 头文件的“转到定义”也完全正常工作。
- 客户端**不应**对 `autoit-builtin:` 缓冲区发送 `textDocument/didOpen`、`didChange` 或 `didSave`（服务端自身也会安全忽略它们作为纵深防线）。

### 4.4 `autoit-lsp` 未实现的 LSP 能力

为了便于独立用户与插件作者准确评估能力边界，以下 LSP 方法**未在 `autoit-lsp` 中实现**：

- `textDocument/formatting` / `textDocument/rangeFormatting` *（VS Code 扩展是在 Windows 客户端侧调用 SciTE4AutoIt3 的 `Tidy` 实现格式化）*
- `textDocument/semanticTokens/*`
- `textDocument/inlayHint`
- `textDocument/codeLens` *（VS Code 中的函数调试 CodeLens 是在客户端侧实现）*
- `textDocument/typeDefinition`、`textDocument/implementation`、`textDocument/documentHighlight`、`textDocument/callHierarchy/*`
- `workspace/executeCommand`

---

## 5. 通过 LSP 传递配置

### 5.1 配置传递方式与 JSON 结构

配置采用**推送模式（push-based）**：通过 `initialize`（`params.initializationOptions`）和/或 `workspace/didChangeConfiguration`（`params.settings`）传入。服务端**不会**主动发起 `workspace/configuration` 拉取请求。

服务端兼容两种 JSON 结构：

1. **嵌套在 `"autoit"` 键下（推荐，与 VS Code 客户端一致）**：
   ```json
   {
     "autoit": {
       "aiPath": "C:\\Program Files (x86)\\AutoIt3",
       "includePaths": ["C:\\Projects\\MyApp\\include"],
       "enableDiagnostics": true
     }
   }
   ```
2. **顶层扁平对象回退**：
   ```json
   {
     "aiPath": "C:\\Program Files (x86)\\AutoIt3",
     "includePaths": ["C:\\Projects\\MyApp\\include"],
     "enableDiagnostics": true
   }
   ```
   *（只要顶层包含至少一个已知配置键即自动识别。）*

部分字段负载会合并到当前/默认配置之上，同时准确保留显式传入的 `false` 与 `[]`。

### 5.2 独立 LSP 服务端配置项参考

以下为 `autoit-lsp` 实际读取的全部 **15 项有效配置**（位于 `"autoit"` 对象内）：

| JSON 路径 | 类型 | 默认值 | 说明与独立运行行为 |
| :--- | :--- | :--- | :--- |
| `aiPath` | `string` | `""` | `AutoIt3.exe` 路径、AutoIt3 安装目录或直接指向 `Include` 目录，用于定位本机 `Include/*.au3` 头文件建立标准库索引。在 Linux/macOS 上指向复制或挂载的 `Include` 目录同样生效。 |
| `checkPath` | `string` | `""` | Windows 实时诊断使用的 `AU3Check.exe` 显式路径（或 `PATH` 中的可执行文件名）。独立使用时的推导注意事项见第 5.3 节。 |
| `includePaths` | `string[]` | `[]` | 额外的 `#include` 搜索目录列表（会与探测到的标准 `Include` 目录及 Windows `HKCU` 用户 Include 目录合并）。 |
| `entryPoints` | `string[]` | `[]` | 主入口 `.au3` 脚本路径（或 `file://` URI），用于串联未直接互相 `#include` 的兄弟模块。 |
| `enableDiagnostics` | `boolean` | `true` | 诊断总开关（同时控制 `AU3Check.exe` 与内置解析器语法检查）。 |
| `diagnostics.onType` | `boolean` | `true` | 是否在 `textDocument/didChange` 时运行防抖实时诊断（关闭后仅在打开、保存、配置或依赖变更时检查）。 |
| `diagnostics.debounceMs` | `number` | `400` | 输入时实时诊断的防抖毫秒数（`<= 0` 会重置为 `400`）。 |
| `diagnostics.maxConcurrent` | `number` | `2` | 最大并发 `AU3Check.exe` 进程数（钳制在 `1`–`8`）。 |
| `workspace.enableBackgroundIndex` | `boolean` | `true` | 收到 `initialized` 后是否异步扫描工作区 `.au3` 文件（并发 `min(NumCPU, 4)`）。 |
| `workspace.maxFiles` | `number` | `2000` | 最多索引的 `.au3` 文件数量（`0` 表示不限制；负值重置为 `2000`）。 |
| `workspace.exclude` | `string[]` | `["**/node_modules/**", "**/.git/**", "**/BackUp/**", "**/_old*.au3", "**/dist/**", "**/build/**"]` | 额外排除 Glob 模式，与内置排除规则及工作区根目录 `.gitignore` 合并生效。 |
| `definition.fallbackToWorkspace` | `boolean` | `true` | 当前文件、`#include` 链与兄弟模块未命中时，是否回退到工作区全局符号表（同时控制转到定义与用户符号悬停）。 |
| `completion.autoInsertInclude` | `boolean` | `true` | 接受官方 UDF 或官方全局常量补全时，是否通过 `additionalTextEdits` 自动补齐缺失的 `#include <...>`。 |
| `lsp.logLevel` | `string` | `"info"` | 服务端日志级别：`"error"`、`"warn"`（或 `"warning"`）、`"info"`、`"debug"`。 |
| `outputCodePage` | `string` | `"auto"` | Windows 上解码 `AU3Check.exe` 输出的字符编码（`"auto"` 优先识别 UTF-8/BOM 后回退 Win32 `GetACP`；亦可指定 `"utf8"`、`"gbk"`、`"cp936"`、`"cp1252"` 或数字代码页）。 |

> **说明**：为保持与 VS Code 配置结构兼容，服务端在 JSON 中也会无错接受 `wrapperPath`、`helpPath`、`infoPath` 与 `kodaPath`，但不会执行这些外部工具。VS Code 客户端专属项（`autoit.lsp.path`、`autoit.multiOutput`、`autoit.clearOutput`、`autoit.consoleParams`、`autoit.UDFCreator`、`autoit.syncIncludePathsToRegistry`、`autoit.debug.enableCodeLens`）不属于 Go LSP 配置负载。完整 VS Code 扩展配置与 `launch.json` 属性请参阅 [完整配置与命令参考](./configuration.zh-CN.md)。

### 5.3 独立使用时的关键注意事项

1. **`autoit-lsp` 不展开路径变量**：与 VS Code 客户端不同，独立 Go 二进制**不会**展开 `${workspaceFolder}`、`${home}`、`${cwd}` 或 `${env:VAR}`。请在编辑器配置中直接填入已解析的路径（推荐使用绝对路径），或在自建插件发送配置前先行展开。
2. **`checkPath` 不会自动从 `aiPath` 推导**：在 Windows 上，若 AutoIt3 按常规方式安装，`autoit-lsp` 会通过注册表（`HKLM\SOFTWARE\AutoIt v3\AutoIt` / `WOW6432Node`）和默认目录（`C:\Program Files (x86)\AutoIt3`、`C:\Program Files\AutoIt3`、`C:\AutoIt3`）自动探测 `Include\` 与 `AU3Check.exe`。但如果使用**便携版或非默认目录的 Windows 安装**，仅设置 `aiPath` 只会启用本机标准库索引而**不会**自动推导 `checkPath`——此时请**同时**显式配置 `aiPath` 与 `checkPath`。
3. **在 Linux / macOS 上解锁完整标准库能力**：非 Windows 环境下 `DetectAutoItInstall()` 为空操作。无需任何 Windows 工具即可开箱使用全部编辑智能与内置语法检查；如希望进一步支持本机标准库补全与头文件跳转，只需将 AutoIt3 的 `Include/` 目录复制到本机并把 `aiPath` 直接指向该目录即可。

### 5.4 完整的 `initializationOptions` JSON 示例

**Windows（便携版或自定义安装目录）：**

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

**Linux / macOS（附带可选的本地 `Include/` 目录）：**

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

## 6. 主流编辑器开箱即用配置示例

以下所有示例均以 `autoit-lsp --stdio` 启动服务端，为 `.au3` 文件绑定语言 ID `autoit`，并传入真实有效的 `{ "autoit": { ... } }` 配置结构。如果二进制不在 `PATH` 中，请将 `"autoit-lsp"` 替换为绝对路径（例如 `"C:\\Tools\\autoit-lsp.exe"`）。

### 6.1 Neovim（Neovim 0.11+ 原生 `vim.lsp.config` 与 `vim.lsp.start` 回退）

首先将 `.au3` 扩展名映射到 `autoit` 文件类型，再通过 Neovim 0.11+ 内置的 `vim.lsp.config` 启用服务：

```lua
-- 1. 注册 `.au3` -> `autoit` 文件类型
vim.filetype.add({
  extension = {
    au3 = "autoit",
  },
})

-- 2. 配置并启用 autoit-lsp（Neovim 0.11+）
local autoit_settings = {
  autoit = {
    -- Windows 默认安装通常无需手填；便携版或 Linux/macOS 的 Include/ 目录请填已解析路径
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

> **提示（Neovim 0.10 或零插件方案）**：在尚未提供 `vim.lsp.config` 的 Neovim 0.10 上，可直接在 `FileType` 自动命令中调用 `vim.lsp.start({ name = "autoit_lsp", cmd = { "autoit-lsp", "--stdio" }, root_dir = vim.fs.root(0, { ".git" }) or vim.fn.getcwd(), init_options = autoit_settings, settings = autoit_settings })`。

> **提示（解锁 `MsgBox` / `@error` 等内置符号的转到定义）**：为 `autoit-builtin://*` 注册一个调用 `autoit/virtualDocument` 的 `BufReadCmd`，即可在跳转到内置函数与宏时直接打开只读声明缓冲区：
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

### 6.2 Helix（`languages.toml`）

将以下配置添加到 `~/.config/helix/languages.toml`（Windows 路径为 `%AppData%\helix\languages.toml`）：

```toml
[language-server.autoit-lsp]
command = "autoit-lsp"
args = ["--stdio"]

[language-server.autoit-lsp.config.autoit]
enableDiagnostics = true
outputCodePage = "auto"
# 可选：Windows 便携版或 Linux/macOS 本地复制的 Include/ 目录请填绝对路径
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

### 6.3 Emacs（`eglot` 与 `lsp-mode`）

Emacs 未内置 AutoIt 主模式。如果尚未安装第三方 AutoIt 主模式包，可先为 `.au3` 文件定义一个轻量 `autoit-mode`：

```elisp
(define-derived-mode autoit-mode prog-mode "AutoIt"
  "Minimal major mode for AutoIt3 (.au3) scripts."
  (setq-local comment-start "; "))
(add-to-list 'auto-mode-alist '("\\.au3\\'" . autoit-mode))
```

**方案 A：内置 `eglot`（Emacs 29+）：**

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

**方案 B：`lsp-mode`：**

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

> **说明**：在 Emacs 的 JSON 序列化中，`t` 对应 JSON `true`，`:json-false` 对应 JSON `false`，`[]` 对应空数组（例如 `:includePaths []`）。

### 6.4 Sublime Text（`LSP` 插件）

安装 Sublime Text 的 **LSP** 插件以及提供 `source.autoit` 作用域的 AutoIt 语法包（例如复用本仓库的 `syntaxes/autoit.tmLanguage.json`），然后打开 **Preferences → Package Settings → LSP → Settings**（`LSP.sublime-settings`）并添加：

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

### 6.5 Zed 与其他通用 LSP 客户端

**Zed**：

Zed 通过轻量级扩展（`extension.toml` + `zed_extension_api::Extension`）接入第三方语言服务器：注册 `.au3` 对应的 `autoit` 语言，并实现：
- `language_server_command` → 返回 `"autoit-lsp"`（从 `PATH` 查找或从 GitHub Releases 下载）与参数 `["--stdio"]`。
- `language_server_initialization_options` → 透传用户 Zed `settings.json` 中的 `lsp.autoit-lsp.initialization_options`，例如：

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

**通用 LSP 客户端速查表（适用于 Kakoune `kak-lsp`、`coc.nvim`、`vim-lsp`、Kate、Lapce、JetBrains 等）：**

| 参数 | 配置值 |
| :--- | :--- |
| **可执行文件** | `autoit-lsp`（Windows 为 `autoit-lsp.exe`） |
| **命令行参数** | `["--stdio"]`（或 `[]`） |
| **传输协议** | `stdio`（`Content-Length` JSON-RPC 2.0） |
| **语言 ID** | `autoit` |
| **文件扩展名 / 监听 Glob** | `.au3` / `**/*.au3` |
| **初始化与配置负载** | 通过 `initializationOptions` 和/或 `workspace/didChangeConfiguration` 传入 `{ "autoit": { ... } }` |
| **可选虚拟文档请求** | `autoit/virtualDocument`，参数 `{ "uri": "autoit-builtin:///builtins.au3" }` |

---

## 7. 构建你自己的编辑器插件

如果你想为其他编辑器或 IDE 编写专属的 AutoIt3 插件，可以直接把 `autoit-lsp` 作为完整的语言智能（以及可选的 Windows 调试）后端，只需编写一层薄客户端即可：

### 7.1 最小可行插件开发清单

1. **二进制发现、可选自动下载与 SHA-256 校验**：
   - 优先允许用户配置自定义二进制路径，其次从 `PATH` 中查找 `autoit-lsp` / `autoit-lsp.exe`。
   - 若插件支持从 [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) 自动下载，按第 2.1 节将 `(os, arch)` 直接映射到对应的裸可执行文件名，对照 Release 正文中的 `## Checksums (SHA-256)` 表格校验 SHA-256，并在 Linux/macOS 上设置可执行权限（`0755`）。
2. **进程拉起与生命周期管理**：
   - 通过 stdio 拉起 `autoit-lsp` 并传入 `["--stdio"]`（或不传参），继承父进程环境变量以便用户按需设置 `GOMEMLIMIT`。
   - 关闭时执行标准 LSP `shutdown` → `exit`（期望退出码 `0`），并提供**重启语言服务器**命令以便在切换二进制或 AutoIt3 路径后平滑恢复。
3. **语言注册、工作区根目录与文件监听**：
   - 将 `.au3` 关联到 `languageId: "autoit"`，并将 LSP 文档同步限定在本地文件与未命名缓冲区（排除 `autoit-builtin:` 虚拟文档）。
   - 在 `initialize` 中传入 `workspaceFolders`（或 `rootUri`），转发 `workspace/didChangeWorkspaceFolders`，监听 `**/*.au3` 并转发 `workspace/didChangeWatchedFiles`，确保后台索引与反向 `#include` 诊断保持最新。
4. **配置解析与推送更新**：
   - 在发送 `initializationOptions: { "autoit": { ... } }` 之前，由**客户端侧**先完成编辑器路径变量（如 `${workspaceFolder}`、`${home}`、`${env:VAR}`）的展开。
   - 在 Windows 上，若用户只填了自定义 `aiPath` 而未填 `checkPath`，建议参照官方 VS Code 客户端自动探测 `aiPath` 同目录下的 `AU3Check.exe` 并一并填入 `checkPath`。
   - 每当用户修改配置时，通过 `workspace/didChangeConfiguration` 推送更新后的 `{ "autoit": { ... } }` 对象。
5. **支持 `autoit-builtin:` 内置符号跳转**：
   - 为 `autoit-builtin` URI scheme 注册只读文档/缓冲区提供器：调用自定义 LSP 请求 `autoit/virtualDocument`（`{ "uri": uri }`），将返回的 `{ "content": "..." }` 以 AutoIt 语法高亮只读展示。
   - 对运行、调试、保存命令做好守卫，防止把 `autoit-builtin:` 虚拟缓冲区误当作本地脚本执行。
6. **复用语法高亮、代码片段与内置 `--dap` 调试**：
   - **语法高亮与代码片段**：本仓库包含衍生自 `loganch/AutoIt-VSCode` 的可复用 AutoIt3 资源（按 **MIT License** 许可，详见 [NOTICE](../NOTICE)）：
     - `syntaxes/autoit.tmLanguage.json`（作用域 `source.autoit`）
     - `syntaxes/autoit-language-configuration.json`（注释、括号、折叠规则）
     - `snippets/autoit.json` 与 `snippets/abbreviations.json`
   - **可选 Windows 交互式调试（DAP 1.x）**：任何支持 DAP 的编辑器（如 Neovim `nvim-dap`、Emacs `dap-mode` / `dape`、Helix、Sublime `Debugger` 等）都可以直接以 `["--dap"]` 参数通过 stdio 拉起**同一个二进制**。该模式声明了 7 项 DAP 能力（`supportsConfigurationDoneRequest`、`supportsConditionalBreakpoints`、`supportsHitConditionalBreakpoints`、`supportsLogPoints`、`supportsEvaluateForHovers`、`supportsSetVariable`、`supportsTerminateRequest`）与 15 项 `launch` 属性（含 `entryFunction` 单函数调试与 `#RequireAdmin` / UAC 提权交接）。完整启动参数与实现原理请参阅 [完整配置与命令参考](./configuration.zh-CN.md) 与 [系统架构与技术实现](./architecture.zh-CN.md)。
   - **可选 Windows 格式化与脚本工具**：由于 `autoit-lsp` 不提供 `textDocument/formatting`，如需格式化或运行/编译功能，可在 Windows 客户端侧直接调用 `AutoIt3.exe` 与 SciTE4AutoIt3 的 `AutoIt3Wrapper.au3`（`/Tidy`、`/NoStatus`、`/ShowGui`；可参考 `client/src/commands.ts` 与 `client/src/formatter.ts`）。
7. **故障排查与日志诊断**：
   - 将 LSP `window/logMessage` 通知接入编辑器的 LSP 日志面板。
   - 深度排障时可将 `autoit.lsp.logLevel` 设为 `"debug"`，和/或在启动参数中加入 `--log-file /path/to/autoit-lsp.log`（请留意活跃 LSP 会话期间常规日志不会输出到 `stderr`）。
   - 在 CI 或插件自检中，可通过执行 `autoit-lsp --version` 验证输出 `autoit-lsp <version>` 且退出码为 `0`。

> **许可证提醒**：**AutoIt-LSP-Go** 的原创代码、预编译二进制与文档采用 **MIT + NO CLAUDE License (MITNC-1.0)**（[LICENSE](../LICENSE)），而衍生自 `loganch/AutoIt-VSCode` 的 TextMate 语法定义、代码片段与基础静态文档数据保留原 **MIT License**（[NOTICE](../NOTICE)）。在第三方插件中分发二进制或静态资源时，请同时保留这两份许可声明。

---

## 8. 相关文档

- [首页（README）](../README.zh-CN.md) — 项目概览、VS Code 安装指南、核心功能与快速上手
- [完整配置与命令参考](./configuration.zh-CN.md) — 全部 26 项 VS Code `autoit.*` 设置、15 项 `--dap` `launch.json` 调试属性、命令与配置示例
- [系统架构与技术实现](./architecture.zh-CN.md) — 词法/解析器、工作区与标准库索引、内置虚拟声明文档、`AU3Check` 诊断管线与 `--dap` 调试器原理
- [本地开发、构建与测试指南](./development.zh-CN.md) — 源码构建、Go 单元测试与 VSIX E2E 测试，以及 GitHub Actions CI/CD 发布流水线
- [更新日志](../CHANGELOG.zh-CN.md) — 版本历史与变更记录
- [LICENSE](../LICENSE) 与 [NOTICE](../NOTICE) — 项目许可证（`MITNC-1.0`）与第三方声明（`MIT`）
