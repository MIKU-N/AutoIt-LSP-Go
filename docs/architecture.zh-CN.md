# 系统架构与技术实现

**简体中文** | [English](./architecture.md)

[← 返回首页](../README.zh-CN.md) · [独立 LSP](./standalone-lsp.zh-CN.md) · [配置与命令](./configuration.zh-CN.md) · **系统架构** · [开发与测试](./development.zh-CN.md) · [更新日志](../CHANGELOG.zh-CN.md)

本文档面向希望了解 **AutoIt LSP (Go)** 内部工作原理的开发者与高级用户，详细介绍客户端与 Go 服务端之间的分层架构、解析与索引引擎、实时 `AU3Check` 诊断设计，以及单二进制 `--dap` 交互式调试器（含函数 CodeLens、快捷断点与单函数调试框架）的内部实现。如需在其他支持 LSP 的编辑器中直接调用独立的 `autoit-lsp` 二进制或编写第三方编辑器插件，请参阅 [独立 LSP 服务器与编辑器集成指南](./standalone-lsp.zh-CN.md)。

---

## 1. 整体架构总览

AutoIt LSP (Go) 采用 **轻量级 VS Code 客户端 + 独立单二进制 Go 1.27 服务端（`autoit-lsp.exe`）** 的双进程架构：默认（`--stdio`）作为 LSP 3.17 语言服务器运行，传入 `--dap` 时切换为 DAP 1.x 交互式调试适配器，两者均基于标准输入输出（stdio）上的 `Content-Length` 帧协议通信：

```text
+------------------------------------------------------+
|            VS Code Extension Host (Node.js)          |
|  client/src/                                         |
|  - extension.ts     按需激活、LSP 客户端与虚拟文档    |
|  - debug.ts         DAP 调试器、函数 CodeLens、快捷   |
|                     断点、单函数调试与智能 F5         |
|  - config.ts        设置解析、路径变量展开与探测      |
|  - commands.ts      运行/编译/构建/Tidy/帮助命令      |
|  - processRunner.ts 子进程管理、编码解码与输出        |
|  - formatter.ts     基于 Tidy 临时文件的格式化        |
+-------------+---------------------------+------------+
              | stdio (LSP 3.17)          | stdio (DAP 1.x, --dap)
              v                           v
+------------------------------------------------------+
|        Standalone Go Binary: autoit-lsp.exe          |
|  server/cmd/autoit-lsp + server/internal/            |
|  - protocol/   Content-Length 帧、并发分发与取消     |
|  - lexer/      AutoIt3 词法分析、UTF-16 行列索引     |
|  - parser/     容错结构化 AST、作用域与调用分析      |
|  - workspace/  工作区扫描、标准库索引、双向依赖图    |
|  - builtins/   嵌入式文档、离线官方常量、虚拟存根    |
|  - au3check/   并发受控实时诊断与多所有权追踪        |
|  - server/     LSP 能力、Quick Fix 与诊断调度        |
|  - dap/        源码插桩、单函数调试框架、嵌入式运行  |
|                时、Named Pipe IPC 与 UAC 提权交接    |
+------------------------------------------------------+
```

核心设计目标是将所有 CPU 密集型与 I/O 密集型语言分析工作（词法/语法解析、工作区扫描、引用图查询、外部 `AU3Check` 调度）完全移出 VS Code Extension Host，避免主扩展线程卡顿。

---

## 2. VS Code 客户端层（`client/src/`）

- **按需激活与精简监听**：`package.json` 中 `activationEvents` 为空数组，依赖 VS Code 的隐式激活机制，仅在打开 `.au3` 文件或用户手动调用插件命令时加载扩展；文件系统监听严格限定为 `**/*.au3`，不会监听 `.a3x` 编译产物或误触发无关 Output 面板。
- **二进制定位策略**（`extension.ts`）：
  1. 若配置了 `autoit.lsp.path`，优先使用用户指定的路径。
  2. Windows 默认依次查找 `bin/autoit-lsp-${process.arch}.exe`、`bin/autoit-lsp.exe`。
  3. 非 Windows 开发环境回退查找 `bin/autoit-lsp-${process.platform}-${process.arch}`、`bin/autoit-lsp-${process.arch}`、`bin/autoit-lsp`。
- **异步环境探测与配置解析**（`config.ts`）：
  - 在 Windows 上异步查询注册表（`HKLM\SOFTWARE\AutoIt v3\AutoIt` / `WOW6432Node`）与常见安装目录，以及 `HKCU\Software\AutoIt v3\AutoIt\Include` 用户库目录和控制台代码页（`chcp.com`），并做进程内缓存，不阻塞扩展激活。
  - 支持在路径配置中展开 `${workspaceFolder}`、`${workspaceFolderBasename}`、`${home}`、`${cwd}` 和 `${env:VAR}`。
  - 监听配置与工作区文件夹变更，实时通过 `workspace/didChangeConfiguration` 推送到 Go LSP；当 `autoit.lsp.path` 变化时自动重启语言服务器。
- **Windows 工具链与文档格式化**（`commands.ts`、`processRunner.ts`、`formatter.ts`）：
  - 统一管理运行、编译、构建、语法检查、Tidy、帮助、Au3Info、Koda 等本地命令，终止脚本时在 Windows 上使用 `taskkill /PID <pid> /T /F` 清理整棵子进程树。
  - 文档格式化（`AutoItFormatterController`）仅在 Windows 且 `AutoIt3.exe` 与 `AutoIt3Wrapper.au3` 均存在时动态注册，通过临时目录写入副本调用 `/Tidy` 后整体替换文档内容（带 15 秒超时、取消支持、清理临时目录前通过 `taskkill /T /F` 终止 Windows 进程树以及 `1 MiB` 输出捕获上限），避免直接改写未保存的原文件。
- **只读内置虚拟文档提供器（`autoit-builtin:`）**（`extension.ts`、`commands.ts`）：
  - 注册 `vscode.workspace.registerTextDocumentContentProvider("autoit-builtin", ...)` 及 `onDidChange` 事件源，响应 `autoit-builtin:///builtins.au3` 文档加载，通过自定义 LSP 请求 `autoit/virtualDocument`（参数 `{ uri }`，返回 `{ content }`）向 Go 服务端拉取只读 AutoIt3 声明存根。
  - 若语言服务器正在启动或重启中，提供器会等待进行中的启动流程（并响应取消令牌），重启完成后主动触发 `onDidChange` 刷新已打开的虚拟文档；服务不可用时返回本地化 AutoIt 注释占位内容而不抛未捕获异常。
  - `LanguageClient` 的 `documentSelector` 严格限定为 `file` 与 `untitled`（`.au3` 扩展名由 TextMate 语法自动高亮，确保 `F12` 与 `Alt+F12` 正常展示且不会触发多余诊断），同时在 `commands.ts` 中对 `scheme !== "file"` 做保护，防止将虚拟文档误当作本地脚本运行。
- **交互式调试器、函数 CodeLens 与快捷断点接入（`debug.ts`、`extension.ts`）**：
  - `AutoItDebugAdapterDescriptorFactory` 复用 `extension.ts` 导出的 `resolveServerBinary`，以 `["--dap"]` 参数拉起同一个 `autoit-lsp.exe` / `autoit-lsp` 可执行文件，无需单独分发第二个二进制。
  - `AutoItDebugConfigurationProvider` 提供两套起始 `launch.json` 模板、在非 Windows 平台上给出本地化警告并阻止启动、支持无 `launch.json` 的零配置调试、在启动前自动保存已修改的 `.au3` 文档、按需继承扩展配置中的 `aiPath`、`includePaths`、`outputCodePage` 以及入口脚本目录 `cwd`，并透传规范化后的 `entryFunction` 与 `entryArgs`。
  - **函数 CodeLens（`AutoItDebugCodeLensProvider`）**：面向 `{ scheme: 'file', language: 'autoit' }` 注册，受 `autoit.debug.enableCodeLens`（默认 `true`）控制，并在该配置或 `vscode.debug.onDidChangeBreakpoints` 变更时自动刷新。内置 `parseAutoItFunctions` 解析器跳过 `;` 行注释及嵌套 `#cs`/`#comments-start`..`#ce`/`#comments-end` 块注释，兼容 `Func` / `Volatile Func` / `Func Volatile` 及 `_` 跨行续行参数列表，定位每个函数体内的首条可执行语句行（`firstExecLine`），在函数上方展示两项本地化内联操作：
    1. `$(debug-alt) 调试函数`（`Debug Func`）→ 调用 `autoit.debugFunction`；
    2. `$(debug-breakpoint) 设断点`（`Breakpoint`）或当该行已有断点时切换为 `$(debug-breakpoint-disabled) 取消断点`（`Remove Breakpoint`）→ 调用仅限 CodeLens 的内部命令 `autoit.toggleFunctionBreakpoint`。
  - **智能 `F5`、单函数调试与快捷断点命令**：监听 `vscode.debug.onDidChangeBreakpoints` 维护 `autoit.hasBreakpoints` 上下文键以实现智能 `F5` 分流；注册 `autoit.debugScript`、`autoit.debugFunction`（支持 CodeLens 指定、编辑器光标所在函数自动识别或 QuickPick 选择；无参函数直接启动，带参函数弹出输入框展示签名并在全部参数有默认值时预填默认值，最终以 `entryFunction` + `entryArgs` 启动调试）、`autoit.toggleBreakpoint`（快速切换当前行 `SourceBreakpoint`）、`autoit.addConditionalBreakpoint`（弹出输入框填写 AutoIt 条件表达式并替换当前行已有断点），以及仅限 CodeLens 调用的 `autoit.toggleFunctionBreakpoint`。
- **标准两层国际化（i18n / l10n）**：
  - 扩展清单、设置说明、命令标题与右键菜单通过 `package.nls.json` / `package.nls.<locale>.json` 本地化；运行时弹窗、警告/错误消息、CodeLens 标签、状态栏提示与操作标签通过 `package.json` 声明 `"l10n": "./l10n"`（`l10n` 即 Localization，首字母为小写 L）并统一调用 `vscode.l10n.t(...)` 读取 `l10n/bundle.l10n*.json`。
  - 输出面板中供 `vscode-autoit-output` 语法高亮匹配的协议标记行、`[client]` 内部调试日志以及生成的 `#FUNCTION#` 注释头有意保留英文，确保输出高亮规则与 AutoIt 社区约定稳定。

---

## 3. JSON-RPC 传输与并发调度（`server/internal/protocol/`）

- **标准帧协议**：`Conn` 基于 64 KiB 缓冲读写 `Content-Length` 帧，单条消息设有 64 MiB 上限防止畸形输入导致内存溢出。
- **有序通知 + 有界并发请求**：
  - 所有 **Notification**（如 `textDocument/didOpen`、`didChange`、`didSave`、`didClose`、`didChangeConfiguration`）在读取循环中**严格串行处理**，确保增量文档变更与状态更新的因果顺序。
  - 所有 **Request**（如补全、悬停、跳转、查找引用、重命名）在可取消 goroutine 中**并发执行**，并受 64 路并发信号量（`Conn.reqSem`，在 goroutine 内获取以保证串行读取与 `$/cancelRequest` 循环永不阻塞）约束。各处理器在耗时循环内持续检查 `ctx.Err()`，`Conn` 在序列化响应前亦再次检查 `reqCtx.Err()`，已取消请求直接返回 `-32800`（`RequestCancelled`）而不序列化大型负载。
- **默认 LSP 软内存上限**：在 LSP 模式（`--stdio`，不影响 `--version` 与 `--dap`）下，当 `GOMEMLIMIT` 未设置或为空时，`main.go` 默认通过 `debug.SetMemoryLimit(512 << 20)` 设置 `512 MiB` 的 Go 软内存上限，同时完全尊重用户显式配置的 `GOMEMLIMIT`（如 `GOMEMLIMIT=off`）。
- **增量文本同步**：声明 `PositionEncoding: "utf-16"` 与 `TextDocumentSyncKind.Incremental`，按 UTF-16 范围精准应用局部编辑。
- **结构化服务端日志（`window/logMessage`）**：在已连接 LSP 会话期间，`Server.logAt` 通过标准 `window/logMessage` 通知输出日志（映射 `MessageTypeError = 1`、`MessageTypeWarning = 2`、`MessageTypeInfo = 3`、`MessageTypeLog = 4` 与 LSP 3.18 的 `MessageTypeDebug = 5`），使 `vscode-languageclient@12.0.0` 的 `LogOutputChannel` 准确显示 `[error]`/`[warning]`/`[info]`/`[debug]` 级别，既无重复时间戳/级别前缀，也避免经 `stderr` 输出的 `INFO`/`WARN`/`DEBUG` 消息被客户端误标为 `[error]`。仅当启用 `--log-file`（`Options.LogToFile`）、尚未连接（`conn == nil`）或错误通知发送失败时才写入 `s.logger`（`main.go` 中的致命传输错误继续写入 `stderr`）。

---

## 4. 词法分析与容错解析（`server/internal/lexer/`, `server/internal/parser/`）

### 4.1 词法器（`lexer`）
- **永不 panic 的单遍扫描**：面对未闭合字符串、半截代码或异常字符均能安全恢复并产出非致命 `LexError`。
- **UTF-8 BOM 与 UTF-16 行列索引**：`LineIndex` 自动跳过开头的 UTF-8 BOM，同时将字节偏移与 LSP 要求的 0-based UTF-16 行列位置互相转换，保证中文注释、中文字符串乃至 Emoji/增补平面字符后的高亮、跳转与波浪线坐标完全准确。
- **AutoIt3 语法特性全覆盖**：
  - 嵌套 `#cs ... #ce` / `#comments-start ... #comments-end` 块注释，并直接产出注释折叠区间。
  - `_` 跨行续行符在词法阶段透明拼接为同一逻辑语句，同时保留每个 Token 在源码中的精确物理行列范围。
  - `""` 与 `''` 双写引号转义、十六进制/科学计数法数字、按需大小写折叠（仅对标识符、变量、宏、编译指令与 `#include` 路径缓存 `Lower`，跳过字符串、数字与注释的无用小写化），并对产出切片实施有界预分配与裁剪（`shrinkSlice`）以压低常驻堆开销。

### 4.2 容错结构化解析器（`parser`）
- **结构与符号提取**：单遍扫描逻辑语句，提取 `#include` / `#include-once`、`Func` / `Volatile Func`（含 `ByRef`/`Const`/默认值参数以及函数前方的 `;` 注释块与 `#FUNCTION#` 文档头）、变量声明（`Global`、`Local`、`Static`、`Dim`、`Const`、`Enum`、Map `$m[]` 与隐式赋值）、Map 键访问（`$m.key`、`$m["key"]`、`$m['key']`）、`#Region ... #EndRegion`、代码折叠块（`Func`、`If`、`For`、`While`、`Do`、`Switch`、`Select`、`With`、`#Region`、`#cs`）、`Opt("MustDeclareVars", ...)`、调用点以及非声明符号引用（`References`）。
- **非打开文档压缩（`(*Document).Compact()`）**：当前在编辑器中打开的缓冲区保留完整词法/语法结构（`Lines`、`Tokens`、`Comments`、`FoldBlocks`、`Regions`、`SyntaxErrors`），而非打开状态的后台、已关闭及外部文档会被压缩，剥离仅打开编辑器所需的重型字段并克隆/驻留所有保留字符串，使原始源码缓冲区能够立即被 GC 回收。
- **查询辅助能力**：
  - `TokenAt(line, char)`：基于有序 Token 数组的二分查找，兼容光标紧贴标识符末尾的常见编辑习惯。
  - `EnclosingFunction(line)`：二分查找定位当前光标所在函数作用域。
  - `CallContextAt(line, char)`：依托已拼接 `_` 续行的逻辑语句 Token 流，精确识别多层嵌套函数调用、分组括号和数组下标中的最内层目标函数及当前参数序号，供 Signature Help 使用。

---

## 5. 工作区索引与双向 `#include` 图（`server/internal/workspace/`）

### 5.1 零 CPU 风暴的后台扫描
- 收到 `initialized` 通知且开启 `autoit.workspace.enableBackgroundIndex` 后，在后台启动有界并发扫描池（并发数 `min(runtime.NumCPU(), 4)`）。
- 扫描仅处理 `.au3` 文件，天然跳过 `.a3x` 等二进制产物，并叠加三层过滤：
  1. 内置忽略目录/文件：`.git`、`node_modules`、`BackUp`、`dist`、`build`、`_old*.au3`。
  2. 工作区根目录 `.gitignore` 规则（支持 `!` 取反与目录锚定）。
  3. 用户配置的 `autoit.workspace.exclude` Glob 模式。
- 扫描受 `autoit.workspace.maxFiles` 数量上限保护（默认 `2000`，设为 `0` 表示不限制，达到上限或上下文取消时立即停止遍历）。
- **监听文件过滤与裁剪**：`workspace/didChangeWatchedFiles` 事件统一经由 `Workspace.IndexWatchedFile` 入口校验工作区根目录归属、`.au3` 扩展名、默认排除规则（`BackUp/`、`_old*.au3`、`dist/`、`build/`、`.git/`、`node_modules/`）、`.gitignore`、`autoit.workspace.exclude` 及 `autoit.workspace.maxFiles`；删除目录时通过前缀裁剪（`RemoveURI` + `IncludeGraph.RemoveByPrefix`）批量清理其下非打开子 URI；配置变更时 `UpdateConfig` 自动裁剪已移除根目录或命中新排除规则的非打开文档。

### 5.2 内存覆盖层、压缩存储与 O(1) 倒排索引
- **打开文档优先（Overlay）**：编辑器中打开的文档保存在 `openDocs` 中，每次 `didOpen`/`didChange` 立即增量解析（`ApplyContentChanges` 对大幅缩短的前后缀删除自动解除大字符串引用）并覆盖同名磁盘索引，后台扫描不会覆盖已打开的未保存缓冲区；关闭文件后若位于工作区内、通过排除规则与 `maxFiles` 校验且磁盘文件存在，则自动恢复为压缩态磁盘索引条目。
- **压缩倒排索引表**：维护 `funcIndex`（函数名 → 文档 → 声明）、`varIndex`（变量名 → 文档 → 声明）和 `refIndex`（符号名 → 文档 → 非声明引用）三张哈希表，所有外层 Map 键均经 `strings.Clone` 克隆以防旧源码缓冲区被钉住，所有符号查询与引用汇总均为 O(1) 键定位。非打开文档经 `(*parser.Document).Compact()` 压缩并在写入 `refIndex` 后清空重复的 `doc.References`，通用补全通过 `AllFunctions()` 直接读取 `funcIndex`。磁盘 I/O 与解析在持锁之外执行，并由 `graphOpMu` 串行化 `IncludeGraph` 更新与 `RemoveURI`。

### 5.3 双向 `#include` 依赖图与路径解析
- **`IncludeGraph`**：线程安全地维护 `imports`（正向边）和 `importedBy`（反向边），保证双向边严格一致，所有图遍历均为防环 BFS：
  - `DownwardClosure`：当前文件直接或传递 `#include` 的所有文件集合。
  - `ReverseClosure`：直接或传递引用了当前文件的所有上层入口文件。
  - `RelatedFiles(uri, entryPoints)`：计算当前文件的正向依赖闭包及“兄弟模块”集合——优先使用能触达当前文件的 `autoit.entryPoints` 作为根节点；若未配置，则自动回退到反向闭包中入度为 0 的顶层入口脚本（全环路场景下回退至所有反向依赖者），再向下展开这些入口依赖的其他兄弟文件。
- **`#include` 查找规则**（严格遵循 AutoIt3 语义）：
  - 绝对路径直接校验。
  - `#include <...>`（库形式）：先查 `IncludeDirs`（Windows 注册表自动探测的标准 `Include` 目录 → `HKCU` 用户 Include → `autoit.includePaths`），未命中再查当前文件同目录。
  - `#include "..."` / `'...'`（相对形式）：优先查当前文件同目录，未命中再回退到 `IncludeDirs`。
- **有界外部头文件懒加载**：在打开、保存及符号查询时按需沿 `#include` 链（服务端调用深度 4；`Workspace` 默认 8、上限 16）解析并索引工作区外头文件，搭配并发单飞去重（single-flight）、持续未解析 `#include` 的 5 秒重试冷却（文件系统变更时立即失效）、外部文件局部变量/引用过滤，以及有界 LRU 淘汰缓存（上限 `128` 份非打开外部文档，保护当前已打开文档的包含闭包），确保长时运行内存有界。
- **无子进程 Windows 注册表读取**（`registry_windows.go`）：服务端在 Windows 上通过 `golang.org/x/sys/windows/registry` 直接调用 Win32 API 探测 `InstallDir`、`AU3Check.exe`、`Include` 与 `HKCU` 用户 Include 目录，单次缓存、零子进程开销。

### 5.4 本机 AutoIt3 标准库索引器（`StdlibIndex` / `stdlib.go`）
- **后台非阻塞扫描**：基于 `autoit.aiPath`（及 Windows 注册表/默认目录回退）解析标准库目录 `AutoIt3\Include\`，在收到 `initialized` 通知及 `aiPath` / 标准库目录变更时通过有界并发池（`min(runtime.NumCPU(), 4)`）异步扫描其中的 `.au3` 头文件；与用户工作区的 `docs`、全局符号搜索及重命名完全隔离。
- **官方公开符号提取与规范头文件消歧**：提取所有公开的 `Global Const` / `Global Enum` 常量和 UDF / WinAPIEx `Func` 声明（自动跳过内部 `__*` / `$__*` 符号），对所有提取出的字符串调用 `strings.Clone` 以立即释放扫描过的原始标准库文件缓冲，记录精确名称、规范头文件、真实文件 URI、声明 `SelectionRange` 及签名/文档注释。同名符号按确定性规则优先归属规范公共头文件（例如 `GUIConstantsEx.au3` 优于已弃用的 `GUIConstants.au3`，具体 `*Constants.au3` 优于总包 `Constants.au3`，UDF 优先归属词干匹配的库头文件）。
- **并发安全查询接口**：在 `Workspace` 上暴露 `StdlibFunction`、`StdlibConstant`、`AllStdlibFunctions`、`AllStdlibConstants`、`ResolveStdlibHeader`、`ScanStdlib` 与 `EnsureStdlibIndexed`，供补全、悬停、参数签名、转到定义与快速修复统一调用。

---

## 6. 语言智能能力与内置数据集（`server/internal/server/`, `server/internal/builtins/`）

### 6.1 支持的 LSP 能力清单
- **Go to Definition（`textDocument/definition`）**：
  - 光标在 `#include` 行时直接跳转到目标文件开头。
  - **变量 / 常量查找优先级**：当前函数显式参数/局部变量 → 当前文件全局变量 → 正向 `#include` 链全局变量 → 共享入口兄弟模块全局变量 → 当前函数隐式局部变量 → 全局工作区回退（受 `autoit.definition.fallbackToWorkspace` 控制）→ 本机 `StdlibIndex` 官方常量（直跳真实 `Include\*.au3` 源码行，即使尚未 `#include`）→ `builtins` 带 `RequiredInclude` 的常量按需解析本机头文件 → 虚拟只读存根 `autoit-builtin:///builtins.au3`。
  - **函数查找优先级**：当前文件 → 正向 `#include` 链 → 兄弟模块 → 全局工作区回退 → 本机 `StdlibIndex` 官方 UDF（直跳真实 `Include\*.au3` `Func` 行）→ `builtins` 带 `RequiredInclude` 的 UDF 按需解析本机头文件 → 虚拟只读存根 `autoit-builtin:///builtins.au3`（覆盖原生 C++ 内置函数如 `MsgBox`、`StringSplit` 及离线 UDF 回退）。
  - **宏查找（`@ScriptDir`、`@error` 等）**：直接定位到虚拟只读存根 `autoit-builtin:///builtins.au3` 中的精确 `@Macro` 声明范围。
- **Find References（`textDocument/references`）与 Rename（`prepareRename` / `rename`）**：
  - 自动识别函数局部变量（仅在当前函数内查找与重命名，不影响同名全局变量或其他函数）。
  - 处理全局变量时，会自动排除其他函数中被显式 `Local`/参数遮蔽（shadow）的同名局部变量。
  - 重命名自动拦截 AutoIt3 关键字、内置函数/UDF、内置常量、宏、编译指令、`#include` 路径及 `autoit-builtin:` 只读虚拟文档，并为变量名自动校验/补全 `$` 前缀。
- **Hover / Signature Help / Completion（`completionItem/resolve`）**：
  - 补全触发字符：`.`、`$`、`#`、`@`，按上下文分流为 Map 键补全（`$map.`）、编译指令（`#`）、宏（`@`）、变量与官方常量（`$`）、字符串内 `Send()` 按键名（`{...`）以及通用函数/关键字补全（直接读取 `Workspace.AllFunctions()` 而无需全量扫描工作区符号）；补全、悬停与参数签名均融合本机 `StdlibIndex` 与内置 `builtins`（大小写不敏感去重），并启用 `completionItem/resolve`（`ResolveProvider: true`）延迟加载标准库与内置条目的重型 Markdown 文档，保持补全响应轻量。
  - 补全官方 UDF 或官方全局常量且开启 `autoit.completion.autoInsertInclude` 时，单次请求仅计算一次文件前导插入位置（`computeIncludeInsertAnchor` / `includeEditBuilder`），并同时检查当前文件直接引入以及正向 `IncludeGraph` 传递引入的头文件以避免重复；若尚未包含，则通过 `AdditionalTextEdits` 智能插入 `#include <...>`——已有 `#include` / `#include-once` 时追加在其末尾，否则自动跳过顶部 `;` / `#cs..#ce` 文件头注释、顶部 `#Region` 包装指令块、`#AutoIt3Wrapper_*`、`#RequireAdmin`、`#NoTrayIcon` 与 `#pragma` 指令，落点在文件前导区块之后。
  - 悬停展示用户函数注释头、变量声明位置（同样遵循 `autoit.definition.fallbackToWorkspace` 回退策略）、Map 已观测键列表，或本机标准库 / 内置文档与所需头文件。
- **Code Action / Quick Fix（`textDocument/codeAction`，`handlers_actions.go`）**：
  - 声明支持 `codeActionProvider`（`codeActionKinds: ["quickfix"]`）。
  - 扫描光标/选区及关联诊断范围内的符号：当已输入的官方全局常量或官方 UDF（来自 `StdlibIndex` 或 `builtins`）缺少所需头文件时，返回首选快速修复 `Add #include <Header.au3>`（`IsPreferred: true`），复用与补全相同的智能插入位置逻辑生成 `WorkspaceEdit`。
- **Document Symbol / Workspace Symbol / Document Link / Folding Range**：
  - 文档大纲按层级呈现函数（含参数、局部变量、局部 Map 键）、脚本级变量/常量/枚举/Map 及 `#Region`。
  - 工作区符号支持精确、前缀、子串、子序列四档模糊打分排序（默认返回前 200 条）。
  - `#include` 路径生成可点击 `DocumentLink`，代码块/区域/块注释生成精确 `FoldingRange`。

### 6.2 静态数据集、离线官方常量与内置只读虚拟存根（`builtins`）
- **编译期嵌入数据集（`builtins.json.gz`）**：服务端通过 `//go:embed data/builtins.json.gz` 将静态数据编译进可执行文件，首次访问经 `sync.Once` 解压并构建不可变、并发安全的小写哈希索引。基础数据集（版本 `v1`，压缩后约 570 KB）包含：
  - **3,503** 条可调用函数签名（原生函数、标准 UDF、WinAPIEx，其中 **3,100** 条附带 `requiredInclude`）
  - **5,366** 条悬停文档（覆盖函数、UDF、宏、关键字、常量与编译指令）
  - **5,456** 条静态补全项（其中 **4,767** 条附带 `requiredInclude`，包含 **24** 条代码片段）
  - 基础数据衍生自 `loganch/AutoIt-VSCode`（MIT License，详见 [NOTICE](../NOTICE)），可通过 `scripts/export-builtins.mjs` 重新导出。
- **扩展离线官方常量表（`extra_constants.go`）**：在 `Registry` 加载时以非破坏方式（不覆盖已有条目）合并常用官方全局常量，覆盖 `GUIConstantsEx.au3`、`AutoItConstants.au3`、`ColorConstants.au3`、`ButtonConstants.au3`、`WindowsConstants.au3`（如 `$GUI_EVENT_CLOSE`、`$GUI_SHOW`、`$GUI_HIDE`、`$GUI_DOCKALL`、`$STDOUT_CHILD`、`$UBOUND_ROWS`、`$OPT_COORDSRELATIVE`、`$COLOR_RED`、`$BS_PUSHBUTTON` 等），使离线或非 Windows 环境同样具备精准的补全、自动 `#include`、Quick Fix 与定义跳转。
- **只读内置声明存根（`stub.go`，`autoit-builtin:///builtins.au3`）**：
  - 基于 `Registry` 确定性生成零语法错误的只读 `.au3` 声明文档，按分区列出原生内置函数（`Func ...` / `EndFunc`）、原生宏（`@Macro`）、内置常量（`Global Const $...`）及离线 UDF 回退声明，附带文档注释与官方在线文档链接（`functions/<Name>.htm`、`libfunctions/<Name>.htm`、`macros.htm`），并预计算精确的 0-based UTF-16 `StubRange`。
  - 服务端通过自定义 LSP 请求 `autoit/virtualDocument`（请求 `{ "uri": "autoit-builtin:///builtins.au3" }`，响应 `{ "content": "..." }`）向客户端提供内容。
  - **安全护栏**：服务端在 `didOpen` / `didChange` / `didSave` / `diagnostics.go`、`codeAction` 与 `prepareRename` / `rename` 中全面拦截 `autoit-builtin:` URI，绝不对其触发 `AU3Check` 或发布诊断、不写入可变工作区索引、不允许重命名。

---

## 7. 升级版实时 `AU3Check` 诊断系统（`server/internal/au3check/`, `server/internal/server/diagnostics.go`）

实时诊断在保证编辑流畅度的同时，解决了传统 AutoIt 扩展常见的卡顿、误报、编码乱码与幽灵诊断问题：

1. **防抖与并发节流**：
   - 编辑（`didChange`）时按 `autoit.diagnostics.debounceMs`（默认 `400ms`）防抖调度；打开、保存、配置变更和反向依赖更新时立即触发。
   - 维护服务端级单调递增诊断世代号（`nextDiagGen` → `diagGen`，在文件关闭、文件/目录删除、全清与退出时干净移除条目）以及 `Runner` 级 single-flight 取消句柄：同一文档有新编辑时立即取消旧的 `AU3Check` 子进程，防止过期结果回写。
   - 全局通过信号量限制并发运行的 `AU3Check.exe` 进程数（`autoit.diagnostics.maxConcurrent`，默认 `2`，上限 `8`），单次执行默认 15 秒超时，stdout+stderr 捕获上限为 `8 MiB` 并设置 `3s` 的 `cmd.WaitDelay`（防止失控输出或残留子进程管道阻塞清理），且在 Windows 上以 `CREATE_NO_WINDOW` 隐藏控制台窗口防闪烁。
2. **未保存内容的临时文件检查**：
   - 开启 `autoit.diagnostics.onType` 时，在编辑输入后按防抖延迟执行诊断：Windows 上对未保存或无标题文档将内存内容写入独立临时目录的 `.au3` 副本，并自动将原文件所在目录作为首个 `-I` 参数传入 `AU3Check.exe`，确保相对 `#include "..."` 正常解析，随后将诊断路径精准映射回原文件路径并在结束后清理临时目录；若 `AU3Check.exe` 不可用（或非 Windows 环境），同样按该开关控制是否实时更新内置解析器的语法诊断。
3. **脚本指令支持与参数安全白名单**：
   - 检测 `#AutoIt3Wrapper_Run_AU3Check=n`（及 `no`/`0`/`false`）时跳过该文件检查，并忽略 `BackUp/` 目录与 `_old*.au3` 备份文件。
   - 自动解析 `#AutoIt3Wrapper_AU3Check_Parameters`，仅允许白名单参数（`-q`、`-d`、`-w`、`-w-`、`-v`、`-U`、`-I`），直接通过 `exec.CommandContext` 启动可执行文件而不经由 Shell，杜绝命令注入。
4. **AST Token 范围扩展与防子串钉住解析**：
   - `AU3Check.exe` 原始输出仅提供单点 `(行, 列)` 坐标。服务端结合已解析的 AST（对于已压缩或未索引的出错 `#include` 文件，则按需临时读取并词法扫描上限 `4 MiB` 的单个文件，计算后立即释放而不常驻内存），将单点自动扩展为完整 Token 范围（当指向函数调用的 `(` 且消息匹配函数名时进一步回溯到函数标识符本身），同时在 `ParseOutput` 与 `OwnerTracker` 中克隆解析出的路径和消息字符串，避免整段 `AU3Check` 输出缓冲区被钉住。
5. **多所有权诊断追踪器（`OwnerTracker`）与反向联检**：
   - AutoIt3 检查主脚本 `main.au3` 时，可能同时报告其 `#include` 的头文件 `lib.au3` 中的错误。`OwnerTracker` 按 `(owner -> file -> diagnostics)` 双向记录归属关系并合并去重：关闭或修复 `main.au3` 时仅清理其自身产生的诊断，绝不会误删另一个已打开脚本对 `lib.au3` 持有的诊断，也不会在问题修复后遗留幽灵红线。
   - 当某个被引用文件保存或外部变更时，服务端自动沿 `IncludeGraph.ReverseClosure` 触发所有受影响的已打开主脚本重新检查（内置 2 秒 `recentSaves` 回声过滤，避免紧随 `textDocument/didSave` 之后的监听变更触发重复反向重检）。
6. **编码解码与优雅降级**：
   - Windows 上自动探测 UTF-8 / BOM，若为本地 ANSI 编码则通过 `kernel32.dll` 的 `GetACP` + `MultiByteToWideChar` 原生转换（或按 `autoit.outputCodePage` 指定代码页转换）。
   - 在非 Windows 环境或未找到 `AU3Check.exe` 时，自动降级为内置词法/语法解析器的结构语法错误提示（source 为 `autoit-lsp`），不会报错刷屏。

---

## 8. 交互式调试器（`--dap`）架构（`server/internal/dap/`）

AutoIt3 解释器本身不提供原生远程调试协议，因此 `AutoIt LSP (Go)` 在同一份 Go 二进制（`autoit-lsp.exe --dap`）内实现了一套 **源码插桩 + 单函数调试入口框架 + 嵌入式纯 AutoIt3 运行时 + Win32 Named Pipe IPC + UAC 提权交接** 的交互式调试架构。

```text
VS Code Debug UI (含 Function CodeLens 与快捷断点命令)
   │ stdio (DAP 1.x / Content-Length)
   ▼
autoit-lsp.exe --dap (server/internal/dap/)
   ├─ instrument.go + sourcemap.go  ──► ShadowDir (%ProgramData% / Temp, UTF-8 BOM, 跨用户 ACL)
   │   (含 entryFunction 入口框架)       f1_main.au3, f2_lib.au3, __au3dap_runtime.au3
   ├─ proc_windows.go               ──► AutoIt3.exe / AutoIt3_x64.exe (/ErrorStdOut)
   │                                    或 ShellExecuteW("runas")
   └─ ipc_windows.go (Named Pipe)   ◄──► \\.\pipe\autoit-dap-<token> (UTF-8 NDJSON)
      保护 DACL: SY/BA/当前用户 (GA) + AU (GRGW), PIPE_REJECT_REMOTE_CLIENTS
      支持进程 A ──► 提权 / 跨用户进程 B 无缝会话交接
```

### 8.1 单二进制 `--dap` 模式与 DAP 会话状态机（`protocol.go`, `session.go`, `proc_*.go`）

- **协议复用与零额外二进制**：`server/cmd/autoit-lsp/main.go` 提供 `--dap` 开关（继续复用 `--log-file` 与信号处理）。`dap.Conn` 复用 `server/internal/protocol` 的 `ReadFrame` / `WriteFrame`，以线程安全且单调递增的 `seq` 收发 DAP 1.x 请求、响应与事件。
- **能力声明与非阻塞启动**：
  - `initialize` 响应声明支持 `supportsConfigurationDoneRequest`、`supportsConditionalBreakpoints`、`supportsHitConditionalBreakpoints`、`supportsLogPoints`、`supportsEvaluateForHovers`、`supportsSetVariable` 与 `supportsTerminateRequest`，随后立即发送 `initialized` 事件。
  - `launch` 完成源码插桩与进程拉起后**立即返回响应**（绝不阻塞至脚本结束），确保 VS Code 能够按标准序列及时下发 `setBreakpoints` 与 `configurationDone`；对在 `launch` 之前下发的断点，会话会保留原始分配 ID 并在生成 `SourceMap` 后统一重新吸附并发送 `breakpoint`（`reason: "changed"`）事件完成校验。
- **完整调试生命周期**：
  - 单线程模型（AutoIt 线程 `id=1`）；支持运行时动态更新断点，并通过 `SourceMap.NearestExecutableLine` 将断点行吸附到最近的可执行语句。
  - `stackTrace`、`scopes`（`Locals` / `Globals`）、`variables`（含动态分配并在每次恢复执行时清理的 `variablesReference`，支持多维数组与 Map 逐层展开）、`evaluate`（覆盖 Watch、Hover 与 Debug Console）及 `setVariable` 均通过异步 `reqId` 请求与运行时交互。
  - `proc_windows.go` 根据 `aiPath`（及 Windows 注册表回退）、`useX64`（`"auto" | true | false`）和 `#AutoIt3Wrapper_UseX64=y/n` 自动解析 `AutoIt3.exe` 或 `AutoIt3_x64.exe`；普通模式使用 `CREATE_NO_WINDOW` 与 `/ErrorStdOut` 启动，经 `au3check.DecodeOutput` 与 `SourceMap.RemapErrorLine` 解码并还原错误行号；`runAsAdmin: true` 时调用 `shell32.dll` 的 `ShellExecuteW("runas")` 直接提权启动。

### 8.2 Token/语句感知源码插桩与 Source Map（`instrument.go`, `sourcemap.go`）

- **递归 `#include` 影子目录、跨用户 ACL 与 UTF-8 BOM**：
  - 两遍式插桩器直接复用 `lexer.Lex`、`parser.Parse` 与 `workspace.ResolveInclude`/`CanonicalPath`，从入口脚本递归遍历依赖树（安全处理循环 `#include`）并在独立单会话 `ShadowDir` 中生成 `f1_<name>.au3`、`f2_<name>.au3` 等影子文件。当启用提权跟踪（`followElevation`、`runAsAdmin`、`expectElevation` 或 `#RequireAdmin`）时，Windows 上的 `createShadowDir` 优先在 `%ProgramData%\autoit-dap-*` 下创建目录（不可用时回退至 `os.MkdirTemp`），并在写入文件前通过 `windows.SetNamedSecurityInfo` 应用受保护可继承 DACL（`D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;<userSID>)(A;OICI;GRGX;;;AU)`），确保跨用户提权或非管理员进程无需穿越原用户私有配置目录即可读取影子脚本。
  - 当 `justMyCode: true` 时自动跳过 AutoIt3 标准库 `Include\` 目录文件，同时保留原始 `#include <...>` 与 `#include-once` 语义——用户 `#include` 文件（包括经 `HKCU` `UserIncludeDirs` 解析的文件）仍会写入影子目录，避免跨用户进程无法读取原用户 `HKCU` 包含目录——并同步扫描入口及被包含文件中的 `#RequireAdmin` 与 `#AutoIt3Wrapper_UseX64`。
  - 透明解码 UTF-8 / UTF-16LE / UTF-16BE 输入源码，并将**所有影子 `.au3` 文件及 `__au3dap_runtime.au3` 统一写入 UTF-8 BOM（`0xEF 0xBB 0xBF`）**，确保 `AutoIt3.exe` 准确解析中文及各类 Unicode 字符串。
- **源码语义保真与控制流安全**：
  - **宏重写（严格避开字符串与注释）**：将 `@ScriptDir`、`@ScriptFullPath`、`@ScriptName` 改写为原始入口脚本的路径与名称，将 `@ScriptLineNumber` 改写为原始 1-based 行号字面量，防止脚本因运行在临时目录而行为偏移。
  - **语法结构保护**：基于词法流完整处理 `_` 跨行续行与嵌套 `#cs..#ce` 块注释；将单行 `If <cond> Then <stmt>`（含嵌套单行 `If` 与 `If ... Then Return`）展开为多行 `If ... EndIf` 后再插桩；绝不在指令、`Func` 头、`ElseIf`/`Else`/`EndIf`、`Case`/`EndSwitch`/`EndSelect`、`Next`/`WEnd`/`EndWith` 之前，或 `Switch`/`Select` 与首个 `Case` 之间插入停顿钩子。
  - **`@error` / `@extended` 无损保存**：每一次停顿钩子以及每一条 `Return <expr>` / 裸 `Return` / 隐式 `EndFunc` 改写都会先捕获并最终通过 `SetError` 恢复 `@error` 与 `@extended`。
  - **`Opt("MustDeclareVars", 1)` 与 4095 字符行长安全**：所有插桩临时变量（`$__au3dap_e`、`$__au3dap_x`、`$__au3dap_i`、`$__au3dap_rv`、`$__au3dap_ln`）均在函数内显式 `Local`、顶层显式 `Global` 声明；长局部/全局变量表自动分块，保证每行远低于 AutoIt3 的 4095 字符限制。
- **作用域内局部变量访问（`Eval` / `Execute` / `Assign`）**：
  - AutoIt3 无法从被调用函数内部读取调用者的局部变量，因此插桩器在每个函数体（及顶层）内插入作用域内暂停调度循环 `While __au3dap_Wait(...)`：
    - `Op=1`：通过 `IsDeclared(...) = -1` 守卫（兼容尚未执行到的后续声明及 `ByRef` 全局回退）执行 `Eval` 采集局部变量；
    - `Op=2`：在原作用域内执行 `Execute($__au3dap_Arg)`，同时服务于 Watch / Hover / Debug Console 求值、条件断点与 `{expr}` 日志点；
    - `Op=3`：执行 `Assign($__au3dap_Arg, Execute($__au3dap_Arg2), 4)` 实现运行期实时修改变量（`setVariable`）。
- **`SourceMap` 双向映射**：维护影子文件到原文件的精确行号映射，提供 `LookupOriginal`、`NearestExecutableLine`（基于有序可执行行数组的二分查找前向吸附）与 `RemapErrorLine`（将 AutoIt3 `/ErrorStdOut` 的多种路径/行号输出格式还原为原始文件与 1-based 行号）。

### 8.3 单函数调试（`entryFunction` / `entryArgs`）插桩框架与自动停顿

为了支持直接点击函数上方的 `Debug Func` CodeLens 或在 `launch.json` 中单独调试任意辅助函数而无需先走完主流程，插桩器与会话层协同提供一套无侵入的单函数调试机制：

- **目标函数定位**：当 `LaunchRequestArguments.EntryFunction`（`entryFunction`）非空时，`instrument.go` 优先在入口文件、其次在已插桩的用户 `#include` 文件中按大小写不敏感方式查找匹配的 `Func` / `Volatile Func` / `Func Volatile` 定义（自动跳过 `;` 与嵌套 `#cs..#ce` 注释）；未找到时立即返回明确的 `entryFunction "<name>" not found` 错误。
- **入口文件选择性顶层跳过**：仅针对**入口文件**，插桩器完整保留所有编译指令（`#include`、`#include-once`、`#RequireAdmin`、`#NoTrayIcon`、`#pragma`、`#AutoIt3Wrapper_*`、`#Region`/`#EndRegion`）、顶层变量声明（`Global`、`Local`、`Static`、`Dim`、`Const`、`Enum`）、`Opt(...)`/`AutoItSetOption(...)` 调用（如 `Opt("MustDeclareVars", 1)`）以及全部已插桩的 `Func ... EndFunc` 定义，同时**跳过顶层执行语句与顶层控制流块**（`While`/`For`/`If`/`Do`/`Switch`/`Select`/`With`，含其内部嵌套声明），确保不会触发或卡死在主循环/弹窗上；被 `#include` 的头文件则保持原样完整执行初始化。
- **生成式入口调用框架**：在影子入口文件末尾追加一段完全兼容 `Opt("MustDeclareVars", 1)` 的调用代码——执行 `$__au3dap_rv = <FuncName>(<EntryArgs>)`（同步对 `entryArgs` 中的 `@ScriptDir`、`@ScriptFullPath`、`@ScriptName` 进行宏重写），捕获返回后的 `@error` 与 `@extended`，并通过 `__au3dap_FormatVal` 与 `__au3dap_ConsoleWrite` 将结果格式化输出到调试控制台：
  `[AutoIt DAP] <FuncName> returned (<Type>): <Value> (@error=<e>, @extended=<x>)`。
- **首行一次性自动停顿（`session.go`）**：`InstrumentPlan` 记录 `EntryFunctionName`、`EntryFunctionFileID` 与 `EntryFunctionLine`（目标函数体内首条可执行插桩语句的 1-based 原行号，空函数为 `0`）。启动时会话在调试控制台打印 `[AutoIt DAP] Debugging function <FuncName>(<EntryArgs>)...`；若 `EntryFunctionLine > 0`（且非 `noDebug`）且用户尚未在该行设置断点，会话会自动注入一枚**一次性内部断点**，命中的瞬间向 VS Code 发送 `stopped`（`reason: "entry"`）并通过串行化 `setBreakpoints` 立即清除该内部断点，从而避免后续递归或循环再次意外中断；若用户本身已在该行放置断点，则保留用户断点并以 `reason: "breakpoint"` 报告。整套单函数停顿与断点重同步机制同样兼容 `#RequireAdmin` / UAC 提权交接。

### 8.4 嵌入式纯 AutoIt3 调试运行时（`runtime/au3dap_runtime.au3`, `runtime_embed.go`）

- 调试运行时以 `//go:embed` 编入 `autoit-lsp.exe`，启动时释放至 `ShadowDir/__au3dap_runtime.au3`。
- 100% 纯 AutoIt3 实现，`#include-once` 与 `$__au3dap_*` 命名空间完全兼容 `Opt("MustDeclareVars", 1)`（所有调用 `IsDeclared`/`Eval`/`Execute`/`Assign` 的运行时函数参数与局部变量均严格以 `$__au3dap_` 为前缀，杜绝遮蔽用户全局变量），**不调用 `TCPStartup`/`TCPShutdown`、不注册 `ObjEvent`**，避免与被调试脚本自身网络或 COM 错误处理冲突。
- 通过 `kernel32.dll` 的 `WaitNamedPipeW`、`CreateFileW`、`ReadFile`、`WriteFile`、`PeekNamedPipe` 与 `CloseHandle` 实现 Win32 Named Pipe 客户端，采用 UTF-8（`StringToBinary` / `BinaryToString` flag `4`）按行分隔 JSON（NDJSON）通信（通过扫描原始大写十六进制字节流中的奇数位 `"0A"` 实现对 CP936/CP932/CP949 等 DBCS 系统完全免疫的帧切分），并内置纯 AutoIt3 JSON 编解码器（支持 `\uXXXX` 解码）。
- 内置重入保护（`$__au3dap_InHook` + 调用栈深度检查）、单步状态机（`continue`/`next`/`stepIn`/`stepOut`/`entry`/`pause`）、循环内非阻塞 `PeekNamedPipe` 轮询（确保脚本高速运行中也能即时响应 `pause`、动态 `setBreakpoints` 与 `terminate`）、断点命中计数/条件/日志点求值、`OnAutoItExitRegister("__au3dap_OnExit")` 退出通知，以及面向基本类型、多维 Array、Map（使用独立临时变量 `$__au3dap_MapExpTmp` 安全展开嵌套 Map）、`DllStruct`、`Binary`、`Ptr`/`HWnd`、`Func` 与 `Obj` 的安全格式化器。

### 8.5 Win32 Named Pipe IPC 与零端口冲突安全模型（`ipc.go`, `ipc_windows.go`, `ipc_other.go`）

- **零 TCP 端口冲突**：Windows 下使用重叠 I/O Win32 Named Pipe `\\.\pipe\autoit-dap-<token>`（`PIPE_ACCESS_DUPLEX | FILE_FLAG_OVERLAPPED`、`FILE_FLAG_FIRST_PIPE_INSTANCE`、`PIPE_REJECT_REMOTE_CLIENTS`、`PIPE_UNLIMITED_INSTANCES`），避免端口占用与 Windows Defender 防火墙弹窗，同时支持顺序与重叠多连接以服务提权交接，并通过读写锁（`acceptMu`）严格保护 `Accept()` 与 `Close()` 期间的 Win32 句柄与安全描述符生命周期。
- **跨完整性级别 / 跨用户 DACL + 会话令牌校验**：通过 `windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;<userSID>)(A;;GRGW;;;AU)")` 构造受保护 DACL，向 `SYSTEM`（`SY`）、`BUILTIN\Administrators`（`BA`）与当前用户 SID 授予完全访问权限，同时仅向 `Authenticated Users`（`AU`）授予客户端读写权限（`GRGW`）——既允许高完整性（High）提权进程（含 Over-the-Shoulder UAC 管理员账号）以及非管理员跨用户进程（`"runasuser"` / `RunAs`）在本机连入中完整性（Medium）的 Go DAP 服务端，又借助 `PIPE_REJECT_REMOTE_CLIENTS`、`FILE_FLAG_FIRST_PIPE_INSTANCE`、128 位密码学随机管道名以及首条 `hello` 帧中的常量时间 `sessionToken` 校验（同时上报 `"user": @UserName`）严格保障本机隔离与单会话鉴权。
- **跨平台可测性**：非 Windows 平台（`ipc_other.go`）基于 Unix 域套接字（回退回环 TCP）实现相同的 `IPCServer` 接口，使完整的 DAP 生命周期、单函数自动停顿与提权交接测试可在 Linux CI 中稳定运行。

### 8.6 `#RequireAdmin`、动态提权交接、`ConsoleWrite` 镜像与 Windows UAC 边界

- **`#RequireAdmin` 与初始提权交接**：当初始进程 A 在发送 `hello` 之前就退出，且满足 `HasRequireAdmin || expectElevation || runAsAdmin` 时，会话不会终止，而是向调试控制台输出等待提示并在 `elevationTimeoutMs`（默认 `60000` ms）窗口内等待提权后的进程 B 携带同一 `sessionToken` 连入，连入后立即重同步全部断点与配置并无缝继续调试。
- **动态 `ShellExecute("runas" / "runasuser")` 与 `RunAs`/`RunAsWait` 跨用户交接**：开启 `followElevation`（默认 `true`）时，插桩器将直接调用 `ShellExecute`、`ShellExecuteWait`、`RunAs` 与 `RunAsWait` 改写为 `__au3dap_ShellExecute`、`__au3dap_ShellExecuteWait`、`__au3dap_RunAs` 与 `__au3dap_RunAsWait`（自动忽略 `$obj.*` 方法调用）：检测到 `"runas"`、`"runasuser"` 或 `RunAs`/`RunAsWait` 的目标为原入口脚本（支持 `/` 与 `\` 路径分隔符归一化、`@ScriptName` / `.\@ScriptName` 搭配匹配或空 `WorkingDir`、`/AutoIt3ExecuteScript` 以及带引号/不带引号路径）时，先经管道发送 `{"type":"elevating"}` 并将启动目标重定向到影子入口 `$__au3dap_ShadowEntry`；若拉起调用失败（例如 UAC 被取消或拒绝），运行时立即发送 `{"type":"elevate_failed","pid":@AutoItPID,"error":@error}`（完整保留 `@error`/`@extended`），使会话即时取消提权等待计时器而无需空等 60 秒。管道客户端提供 `15000ms` 重试窗口以适应较慢的跨用户配置文件加载；待进程 B 连入（包括进程 A 尚未完全退出时的重叠连接场景）后原子切换活动连接、根据 `hello` 帧中的 `"user": @UserName` 追踪 `activeUser` 以清晰记录跨用户交接日志，并重同步断点。
- **`ConsoleWrite` / `ConsoleWriteError` 镜像**：直接调用包装为 `__au3dap_ConsoleWrite` / `__au3dap_ConsoleWriteError`，在管道已连接时**仅经 Named Pipe 以纯 UTF-8 转发**（断连时回退原生函数），返回原始字符长度并保留 `@error`/`@extended`。这既避免了普通进程 A 与 stdout 重复输出，又让脱离了父进程 stdout 句柄的提权进程 B 依然能将所有 `ConsoleWrite` 实时送回 VS Code 调试控制台，同时 `/ErrorStdOut` 报错继续通过 stdout/stderr 经 `SourceMap.RemapErrorLine` 精准映射。
- **Windows UAC 权限硬边界与协作终止**：收到 `terminate` 或 `disconnect` 时，服务端优先向当前活动连接（包括已提权的高完整性进程 B）发送 `{"cmd":"terminate"}` 并给予 2 秒退出宽限期，从而在无需管理员权限的前提下优雅结束提权脚本；若脚本无响应再回退到 `taskkill /PID <pid> /T /F`，并在 `OpenProcess(PROCESS_TERMINATE)` 遇到 `ERROR_ACCESS_DENIED`（中完整性进程受 Windows UAC/UIPI 限制无法强杀卡死的高完整性进程）时输出明确指引，同时清理临时 `ShadowDir` 后发送 `terminated` 事件。
