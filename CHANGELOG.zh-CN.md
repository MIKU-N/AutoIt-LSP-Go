# 更新日志

**简体中文** | [English](./CHANGELOG.md)

本文件记录 **AutoIt LSP (Go)** 的所有重要变更。

## [0.2.3] - 2026-12-23

### 修复
- **LSP 服务器长时运行内存膨胀与堆驻留修复（`server/internal/lexer/`、`server/internal/parser/`、`server/internal/workspace/`）**：
  - **非打开文档压缩与词法/语法内存瘦身（`lexer.go`、`token.go`、`ast.go`、`parser.go`、`index.go`）**：新增 `(*parser.Document).Compact()`，对所有非打开状态的后台、已关闭及外部文档剥离仅编辑器打开时所需的重型字段（`Lines`、`Tokens`、`Comments`、`Calls`、`FoldBlocks`、`Regions`、`SyntaxErrors`）、收缩保留切片并克隆/驻留所有保留字符串（同时保持已打开编辑器缓冲区完整）；移除只写不读的 `CallSite.ArgRanges` 并跳过非 `Opt`/`AutoItSetOption` 调用的表达式参数切分；在写入 `refIndex` 后清空重复的 `doc.References`；限制词法器与 `LineIndex` 初始切片预分配上限（`min(..., 1024)`）、通过 `shrinkSlice` 裁剪最终切片，并停止为 `Comment` 以及 `TokenString`/`TokenNumber`/`TokenUnknown` 计算未使用的 `.Lower`。
  - **监听文件排除/上限校验、目录删除清理与配置变更裁剪（`index.go`、`graph.go`、`server/server.go`）**：新增 `Workspace.IndexWatchedFile`（接入 `handleDidChangeWatchedFiles`），严格校验工作区根目录归属、`.au3` 扩展名、默认排除规则（`BackUp/`、`_old*.au3`、`dist/`、`build/`、`.git/`、`node_modules/`）、`autoit.workspace.exclude`、根目录 `.gitignore` 及 `autoit.workspace.maxFiles`；更新 `CloseDocument` 在恢复磁盘文档前校验排除规则与 `MaxFiles`；扩展 `RemoveURI`（配合 `IncludeGraph.RemoveByPrefix`）在目录删除/重命名时同时清理精确 URI 及其下所有非打开子 URI；更新 `UpdateConfig` 在工作区根目录或排除规则变化时自动裁剪不再符合条件的非打开文档。
  - **外部 `#include` 有界 LRU 缓存、并发单飞去重与依赖图竞态修复（`index.go`）**：为 `EnsureIncludedIndexed`/`ScopedDocuments` 按需拉入的外部 `#include` 头文件增加有界 LRU 淘汰机制（`defaultMaxExternalDocs = 128`，保护当前已打开文档的包含闭包不被淘汰）；外部非打开文件跳过将函数局部变量声明及被遮蔽的局部引用写入 `varIndex`/`refIndex`；为并发 `IndexFile` 加载增加 single-flight 去重；对持续无法解析的 `#include` 增加 5 秒冷却期（在文件系统变更时自动失效）；并引入 `graphOpMu` 串行化以消除 `indexFileFromDisk` 与 `RemoveURI` 之间的依赖图更新竞态。
  - **消除 Go 子串钉住整块源码缓冲区（`index.go`、`stdlib.go`）**：对倒排索引外层 Map 键（`funcIndex`、`varIndex`、`refIndex`）、压缩文档保留字符串、`ApplyContentChanges` 显著缩短的前后缀删除文本以及 `extractStdlibFileSymbols` 提取的全部字段执行 `strings.Clone`，确保被替换、关闭、删除或扫描过的原始源码缓冲区能立即被 GC 回收。
- **LSP 默认软内存上限、请求并发控制、补全减负与诊断状态清理（`server/cmd/autoit-lsp/`、`server/internal/protocol/`、`server/internal/server/`）**：
  - **默认 `512 MiB` 软内存上限（`main.go`）**：在 LSP 模式下新增 `applyDefaultLSPMemoryLimit()`，当未设置或为空的 `GOMEMLIMIT` 时默认调用 `debug.SetMemoryLimit(512 << 20)`，同时完全尊重用户显式设置的 `GOMEMLIMIT`（含 `GOMEMLIMIT=off`）。
  - **JSON-RPC 请求并发上限与取消短路（`protocol/jsonrpc.go`）**：在请求 goroutine 内引入 64 路并发信号量（`Conn.reqSem`，不阻塞串行通知与 `$/cancelRequest` 读取循环），并在序列化响应前再次检查 `reqCtx.Err()`，对已取消请求直接返回 `-32800`（`RequestCancelled`）而不再序列化大型响应体。
  - **惰性补全解析与瞬态分配优化（`server.go`、`handlers_intel.go`、`handlers_nav.go`、`handlers_actions.go`）**：启用 `completionItem/resolve`（`ResolveProvider: true`）以延迟加载标准库常量/函数与内置符号的 Markdown 文档；将 `completeGeneral` 从 `SearchWorkspaceSymbols("", 0)` 改为直接读取 `Workspace.AllFunctions()`；在单次补全/快速修复请求内仅计算一次 `#include` 前导插入位置（`computeIncludeInsertAnchor` / `includeEditBuilder`）；在补全、引用、工作区符号和快速修复循环内加入 `ctx.Err()` 取消检查；并全面适配压缩后的非打开 `*parser.Document`（`Lines == nil || len(Tokens) == 0`）。
  - **全局单调 `diagGen` 清理与保存回声去重（`server.go`、`diagnostics.go`）**：将 `Server.diagGen` 切换为服务端级单调递增计数器 `nextDiagGen`，使 `clearDiagnosticsOnClose`、`FileDeleted`（含被删目录前缀）、`clearAllDiagnostics` 与退出关闭均能安全清理 `s.diagGen` 条目且不会在快速重新打开时发生世代号复用冲突；新增 2 秒 `recentSaves` 窗口，消除 `textDocument/didSave` 后紧随而来的监听文件 `FileChanged` 回声所触发的重复反向依赖诊断。
- **`AU3Check` 执行器与 VS Code 格式化器资源加固（`server/internal/au3check/`、`client/src/`）**：
  - **有界输出捕获、`WaitDelay`、子串克隆与按需懒词法（`au3check/runner.go`）**：以有界 `8 MiB` 排空缓冲（`DefaultMaxOutputBytes`）与 `cmd.WaitDelay = 3s` 替换无上限 `cmd.CombinedOutput()`，防止失控输出或残留孙进程导致内存膨胀或 `cmd.Wait()` 永久阻塞；在 `ParseOutput` 与 `OwnerTracker` 中克隆 `scriptPath`/`message` 字符串，彻底消除对完整 `AU3Check` 输出缓冲的钉住；并为压缩或未索引的出错被包含文件增加按需瞬态词法解析（上限 `4 MiB`），在展开诊断 Token 范围后即可回收。
  - **Tidy 进程树终止与输出上限（`client/src/processRunner.ts`、`client/src/formatter.ts`）**：导出 `terminateProcessTree` 并在 `AutoItFormatterController` 取消或超时时先在 Windows 上终止整棵进程树（`taskkill /T /F`）再清理临时目录，同时将捕获的 Tidy stdout/stderr 上限控制在 `1 MiB`。

## [0.2.2] - 2026-12-22

### 修复
- **Go DAP 跨用户提权与自我重启跟踪（`server/internal/dap/`）**：
  - **跨用户 `ShadowDir` 目录选址与受保护 DACL（`proc_windows.go`、`proc_other.go`、`session.go`）**：新增 `createShadowDir` 与 `applyShadowDirCrossUserACL`，当会话启用提权跟踪（`followElevation`、`runAsAdmin`、`expectElevation` 或 `#RequireAdmin`）时，优先在 `%ProgramData%\autoit-dap-*` 下创建单会话影子目录（不可用时回退至 `os.MkdirTemp`），并在写入插桩文件前通过 `windows.SetNamedSecurityInfo` 应用受保护可继承 DACL（`D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;<userSID>)(A;OICI;GRGX;;;AU)`）——确保跨用户进程（如 Over-the-Shoulder UAC 管理员或其他非管理员用户）无需穿越原用户私有配置目录或受 EFS/配置目录 ACL 阻拦即可读取影子脚本与 `__au3dap_runtime.au3`；同时确保即使开启 `justMyCode: true`，经 `HKCU` `UserIncludeDirs` 解析的用户 `#include` 文件也会完整写入影子目录。
  - **跨用户 Win32 Named Pipe DACL（`ipc_windows.go`）**：将命名管道 SDDL 更新为 `D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;<userSID>)(A;;GRGW;;;AU)`，并补充 `PIPE_REJECT_REMOTE_CLIENTS`，配合 `FILE_FLAG_FIRST_PIPE_INSTANCE`、128 位密码学随机管道名以及常量时间 `hello.token`（`sessionToken`）校验——在确保本机隔离与会话鉴权的同时，允许跨用户提权及非管理员（`"runasuser"` / `RunAs`）AutoIt3 进程安全连入。
  - **扩展自我重启识别（`"runas"`、`"runasuser"`、`RunAs`/`RunAsWait`、`@ScriptName` 与相对路径）（`instrument.go`、`runtime/au3dap_runtime.au3`）**：开启 `followElevation` 时将 `RunAs` 与 `RunAsWait` 同步包装为 `__au3dap_RunAs` / `__au3dap_RunAsWait`；扩展 `__au3dap_RewriteElevationArgs`（并新增 `__au3dap_RewriteRunAsArgs`）以同时支持 `"runas"` 与 `"runasuser"` 动词、`/` 与 `\` 路径分隔符归一化、`@ScriptName` / `.\@ScriptName` 搭配匹配或空 `WorkingDir`、`/AutoIt3ExecuteScript` 以及带引号/不带引号路径；并将 `__au3dap_PipeConnect` 重试超时从 `10000ms` 提高至 `15000ms`，以适应较慢的跨用户配置文件初始化。
  - **UAC 取消快速恢复（`elevate_failed`）与跨用户交接日志（`ipc.go`、`session.go`、`runtime/au3dap_runtime.au3`）**：当发送 `elevating` 之后 `ShellExecute`/`ShellExecuteWait`/`RunAs`/`RunAsWait` 调用失败时，运行时立即发送 `{"type":"elevate_failed","pid":@AutoItPID,"error":@error}`（完整保留 `@error`/`@extended`），使 `Session` 立即取消提权等待计时器而不再挂起 60 秒；`hello` 帧新增 `"user": @UserName` 字段，使 `Session` 追踪 `activeUser`、在调试控制台清晰记录跨用户交接日志，并在跨用户交接后正确维持会话生命周期。
- **LSP 基于 `window/logMessage` 的结构化日志输出（`server/internal/protocol/types.go`、`server/internal/server/server.go`、`server/cmd/autoit-lsp/main.go`）**：
  - 在 `MessageTypeError (1)`、`MessageTypeWarning (2)`、`MessageTypeInfo (3)` 与 `MessageTypeLog (4)` 基础上新增 LSP 3.18 的 `MessageTypeDebug = 5`，新增 `Options.LogToFile`，并更新 `Server.logAt` 在已连接时发送结构化 `window/logMessage` 通知（`conn.LogMessage`），不再将 `INFO` / `WARN` / `DEBUG` 镜像写入 `stderr`（`vscode-languageclient@12.0.0` 会将所有 `stderr` 输出路由至 `LogOutputChannel.error()` 并标记为 `[error]`）。
  - 保留配置 `--log-file` 时的文件与 LSP 双写（`LogToFile: true`）、未连接（`conn == nil`）或错误通知发送失败时回退至 `s.logger` 的机制，使 VS Code 的 `AutoIt LSP (Go)` 输出通道准确呈现 `[info]` / `[warning]` / `[debug]` / `[error]` 级别且无重复时间戳或级别前缀。

## [0.2.1] - 2026-12-21

### 新增
- **README 运行时与工具链版本徽章（`README.md`、`README.zh-CN.md`）**：在中英双语 README 顶部紧邻现有 Release、CI、VS Code 与许可证徽章处，新增 Go `1.27` 与 Node.js `26 LTS` shields.io 版本徽章。

### 变更
- **运行时/开发依赖与工具链升级至最新稳定版（VS Code 保持约 1 年向后兼容）**：
  - **VS Code 引擎**：将 `package.json` 与 `test/e2e/harness-ext/package.json` 中的 `engines.vscode` 从 `^1.90.0` 更新至 `^1.107.0`（以 2025 年 12 月发布的 VS Code 稳定版为下限，兼顾约 1 年向后兼容性与 `vscode-languageclient@12.0.0` 要求，并搭配 `~` 锁定的 `@types/vscode@~1.107.0` 避免 semver 漂移并通过 `@vscode/vsce` 校验）。
  - **npm 运行时依赖**：升级 `iconv-lite`（`^0.6.3` → `^0.7.3`）与 `vscode-languageclient`（`^9.0.1` → `^12.0.0`，并在 `client/src/extension.ts` 中适配为 `createOutputChannel(..., { log: true })` 返回的 `vscode.LogOutputChannel`）。
  - **npm 开发依赖**：升级 `@types/node`（`^26.0.0` → `^26.6.12`）、`@types/vscode`（`^1.90.0` → `~1.107.0`）、`@vscode/test-electron`（`^2.4.1` → `^4.0.0`，需 Node.js `>=24.5`）、`@vscode/vsce`（`^3.2.1` → `^4.1.1`）、`esbuild`（`^0.25.0` → `^0.28.2`）以及 `typescript`（`^5.7.0` → `^7.1.2`，同步将 `tsconfig.json` 更新为 `module: "NodeNext"`、`moduleResolution: "NodeNext"` 与 `types: ["node"]`）。
  - **Go 工具链、Go 模块与 Node.js CI 运行时**：审计确认 Go `1.27`（`server/go.mod` 与 CI `go-version: '1.27'`，最新稳定版 `go1.27.5`）、`golang.org/x/sys` `v0.51.0` 及 Node.js `26 LTS`（`v26.15.1`）均处于最新稳定发布版本，零预览版依赖。
- **GitHub Actions 工作流升级至最新稳定版**：
  - 将全部 4 个工作流（`.github/workflows/build-vsix.yml`、`.github/workflows/build-server-windows.yml`、`.github/workflows/build-server-linux.yml` 与 `.github/workflows/build-server-macos.yml`）升级至基于 Node 24 运行时的最新稳定 Action：`actions/checkout`（`@v4` → `@v7`）、`actions/setup-go`（`@v5` → `@v7`）、`actions/setup-node`（`@v4` → `@v7`）、`actions/upload-artifact`（`@v4` → `@v7`）、`actions/download-artifact`（`@v4` → `@v8`）以及 `softprops/action-gh-release`（`@v2` → `@v3`）。
- **Go 1.27 与 TypeScript 7.1 / Node 22+ 代码库现代化**：
  - **Go 1.27（`server/**`，Linux 与 Windows 双平台 `go fix` 零差异）**：对 31 个 Go 源码与测试文件完成 Go 1.27 现代化重构——采用 `errors.AsType[T]`（全面替代 `errors.As`）、`sync.WaitGroup.Go`、Go 1.27 嵌入结构体提升字段字面量（`embedlit`）、Go 1.26 `new(expr)`、标准库 `slices`/`maps`/`cmp` 工具函数（`slices.SortFunc`、`slices.SortStableFunc`、`slices.BinarySearch`、`slices.Backward`、`slices.Sorted(maps.Keys(...))`、`slices.Equal`/`Clone`/`Reverse`/`ContainsFunc`）、`strings.SplitSeq`/`Cut`/`CutPrefix`/`CutSuffix`、内置 `min`/`max`、`for range N`、`t.Context()`、`errors.Is(err, fs.ErrNotExist)`（替代 `os.IsNotExist`）以及 `windows.CREATE_NO_WINDOW`。
  - **TypeScript 7.1 / Node 22+（`client/`、`scripts/`、`test/`、`.github/`、`tsconfig.json`、`esbuild.config.mjs`）**：将所有 Node 内置模块导入迁移至 `node:*` 协议前缀（`client/src/formatter.ts` 改用 `node:fs/promises`）；将 `tsconfig.json` 更新为 `target`/`lib: "ES2024"`（移除已弃用的 `esModuleInterop`）并将 `esbuild.config.mjs` 打包目标更新为 `target: "node22"`（匹配 VS Code `^1.107.0` 内置 Electron 扩展宿主，而 CI 与开发脚本运行在 Node.js `26 LTS` / `24.5+` 上）；将 `client/src/extension.ts` 中的 `LogOutputChannel` 调用迁移至结构化 `.info()`/`.warn()`/`.error()`；在 CI 冒烟测试中以 `Buffer.subarray` 替代已弃用的 `Buffer.prototype.slice`；并采用 `Object.hasOwn`、`node:timers/promises`、`import.meta.dirname` 与 `.replaceAll(...)`。

### 修复
- **Release 发行说明附注标签恢复与双语更新日志链接（`.github/workflows/build-vsix.yml`）**：
  - 修复 `release` 任务中的 `Generate release notes body with inline VSIX SHA-256` 步骤：当 `actions/checkout` 将本地 `refs/tags/<tag>` 覆盖为轻量 commit 引用时，主动通过 `git fetch --no-tags --force origin "+${TAG_REF}:${TAG_REF}"` 恢复真实附注标签对象（校验 `${TAG_REF}^{commit} == ${GITHUB_SHA}`、剥离 PGP/SSH 签名，并在 `origin` 不可用时借助 `GH_TOKEN` 回退调用 `gh api`），确保后续 GitHub Release 稳定使用精炼的双语附注标签要点而非回退为整段 `CHANGELOG.md` 文本。
  - 在 `## Release Assets` 之前自动附加指向 `CHANGELOG.md (English)` 与 `CHANGELOG.zh-CN.md (简体中文)` 的直达链接（若正文尚未包含该链接），同时继续为轻量标签或单行标签保留 `CHANGELOG.md` 章节回退逻辑。
- **LSP 服务端默认回退版本号（`server/internal/server/server.go`）**：将 `opts.Version` 为空时的回退版本号从 `"0.1.0"` 更新至 `"0.2.1"`。

## [0.2.0] - 2026-12-21

### 新增
- **Go 原生 AutoIt3 交互式调试器（`autoit-lsp.exe --dap`，Windows）**：
  - **单二进制 DAP 1.x 调试服务端（`server/internal/dap/`、`server/cmd/autoit-lsp/main.go`）**：新增基于 stdio 的 `--dap` 运行模式，支持行断点、条件断点、命中次数断点和 `{expr}` 日志点；支持单步跳过 / 单步步入 / 单步跳出 / 暂停 / 继续；支持调用堆栈查看、**局部变量**与**全局变量**查看（多维 Array 数组与 Map 可逐层展开）、监视（Watch）/ 悬停（Hover）/ 调试控制台表达式求值（`evaluate`）以及暂停时动态修改变量值（`setVariable`）。
  - **词法/语句级源码插桩器与嵌入式纯 AutoIt3 运行时（`instrument.go`、`sourcemap.go`、`runtime/au3dap_runtime.au3`）**：递归对 `#include` 依赖进行插桩并输出到临时 UTF-8 BOM 影子目录（遵循 `justMyCode` 并安全处理循环引用）；在字符串与注释之外自动重写 `@ScriptDir`/`@ScriptFullPath`/`@ScriptName`/`@ScriptLineNumber`；自动展开单行 `If`；在探针与 `Return`/`EndFunc` 前后完整保留 `@error`/`@extended`；兼容 `Opt("MustDeclareVars", 1)` 与 4095 字符单行长度上限；在目标作用域内调度 `Eval`/`Execute`/`Assign` 以支持局部变量求值与赋值；通过 `SourceMap` 精准映射 `/ErrorStdOut` 报错行号并自动吸附断点；内置纯 AutoIt3 调试运行时（不干扰用户脚本的 `TCPStartup`/`ObjEvent`）。
  - **Win32 命名管道 IPC 与 `#RequireAdmin` / UAC 提权无缝交接（`ipc_windows.go`、`proc_windows.go`、`session.go`）**：采用重叠 I/O 的 Win32 Named Pipe（`\\.\pipe\autoit-dap-<token>`）通信，配置“当前用户 + `BUILTIN\Administrators`”访问控制列表（DACL）与常量时间会话令牌校验（零 TCP 端口冲突）；在 `#RequireAdmin`、`runAsAdmin: true` 以及动态 `ShellExecute("runas")` 自我提权过程中保持调试会话不断线，自动重同步断点并持续镜像 UTF-8 `ConsoleWrite`/`ConsoleWriteError` 输出；停止调试时优先通过 IPC 发送协作退出指令，必要时再回退 `taskkill`，遇到 Windows UAC `ACCESS_DENIED` 边界时给出清晰指引。
  - **单函数调试（`entryFunction` / `entryArgs`）（`protocol.go`、`instrument.go`、`session.go`）**：新增 `entryFunction` 与 `entryArgs` 启动配置项，可直接调试任意 `Func`（不区分大小写，优先在入口脚本中查找，未找到时继续在已插桩的用户 `#include` 文件中查找）；仅在入口脚本中跳过顶层业务执行语句和控制流块，同时保留所有预处理指令、`Opt(...)`/`AutoItSetOption(...)`、顶层变量声明和全部 `Func ... EndFunc` 定义；在影子入口脚本末尾自动生成兼容 `Opt("MustDeclareVars", 1)` 的调用入口（自动重写 `entryArgs` 中的 `@ScriptDir`/`@ScriptFullPath`/`@ScriptName`），并将返回值、`@error` 与 `@extended` 打印到调试控制台；自动在目标函数第一条可执行语句处注入一次性内部断点（完整保留用户断点，且同样兼容 UAC 提权交接）。
  - **VS Code 调试器集成、函数 CodeLens、快捷断点、智能 `F5` 与多语言支持（`client/src/debug.ts`、`package.json`、`package.nls*.json`、`l10n/bundle.l10n*.json`）**：注册 `type: "autoit"` 调试器及全部 15 项 `launch.json` 属性（`program`、`args`、`entryFunction`、`entryArgs`、`cwd`、`aiPath`、`useX64`、`includePaths`、`stopOnEntry`、`justMyCode`、`runAsAdmin`、`expectElevation`、`followElevation`、`elevationTimeoutMs`、`outputCodePage`）、默认调试模板与代码片段、`contributes.breakpoints`（启用 `.au3` 行号槽断点）；新增函数内联 CodeLens（每个 `Func` 上方显示 `调试函数` 与动态切换的 `设断点` / `取消断点`，受新设置 `autoit.debug.enableCodeLens` 控制，默认开启，使 `autoit.*` 设置总数达到 26 项）；新增快捷断点与调试命令（`autoit.debugScript`、支持光标自动识别/QuickPick 选择与参数输入框的 `autoit.debugFunction`、`autoit.toggleBreakpoint`、`autoit.addConditionalBreakpoint`，集中收纳于命令面板与独立的 `autoit_debug` 右键菜单分组，另含仅供 CodeLens 使用的 `autoit.toggleFunctionBreakpoint`）；实现基于 `autoit.hasBreakpoints` 的智能 `F5` 切换（无断点时直接高速运行脚本；有断点时自动启动调试；暂停时继续执行）。
- **本机 AutoIt3 标准库索引（`StdlibIndex`）与扩展离线官方常量**：
  - 新增本机 `AutoIt3\Include\*.au3` 标准库头文件的异步限并发索引器（`server/internal/workspace/stdlib.go`，与可写用户工作区符号和重命名隔离，并在 `autoit.aiPath` 变更时自动重载），提取公开的 `Global Const` / `Global Enum` 常量以及公开 UDF / WinAPIEx 函数，并按确定的规范头文件优先级排序（如 `GUIConstantsEx.au3` 优先于已弃用的 `GUIConstants.au3`，专用 `*Constants.au3` 优先于汇总文件 `Constants.au3`）。
  - 新增精选离线官方常量表（`server/internal/builtins/extra_constants.go`，无损合并到 `builtins.Registry`），覆盖 `GUIConstantsEx.au3`、`AutoItConstants.au3`、`ColorConstants.au3`、`ButtonConstants.au3`、`WindowsConstants.au3` 中的日常高频常量（如 `$GUI_EVENT_CLOSE`、`$GUI_SHOW`、`$GUI_DOCKALL`、`$STDOUT_CHILD`、`$UBOUND_ROWS`、`$COLOR_RED`、`$BS_PUSHBUTTON` 等），离线或非 Windows 环境也能可靠触发补全、悬停提示、自动 `#include` 与快速修复。
- **缺失 `#include` 头文件的快速修复（`textDocument/codeAction`）**：
  - 声明 `codeActionProvider`（`codeActionKinds: ["quickfix"]`），并在 `server/internal/server/handlers_actions.go` 中实现针对光标/选区或诊断范围内已输入官方全局常量与 UDF 的 `Add #include <Header.au3>` 一键快速修复（`Ctrl+.`）。
- **官方 UDF/常量、原生内置函数与宏的转到定义**：
  - 按 `F12` / `Alt+F12` 可直接跳转到本机 `AutoIt3\Include\*.au3` 中官方 UDF 与官方全局常量的真实源码定义行（即使当前文件尚未添加 `#include`）。
  - 新增确定性的只读 AutoIt3 声明虚拟文档（`autoit-builtin:///builtins.au3`，`server/internal/builtins/stub.go`），通过自定义 LSP 请求 `autoit/virtualDocument` 与 VS Code `autoit-builtin` `TextDocumentContentProvider`（`client/src/extension.ts`）提供，支持对原生 C++ 内置函数（`MsgBox`、`StringSplit` 等）、原生宏（`@ScriptDir`、`@error` 等）及离线官方 UDF/常量按 `F12` / `Alt+F12` 查看声明、用法文档与官方在线参考链接，同时隔离诊断/`AU3Check`、工作区索引、脚本运行与重命名操作。
- **标准 VS Code i18n/l10n 国际化与简体中文（`zh-cn`）本地化**：
  - **清单本地化**：新增 `package.nls.json`（英文默认）与 `package.nls.zh-cn.json`（简体中文），使 VS Code 设置项、枚举说明、命令标题和右键菜单原生支持简体中文显示。
  - **运行时本地化（`vscode.l10n`）**：在 `package.json` 中声明 `"l10n": "./l10n"`，将 `client/src/*.ts` 中所有面向用户的运行时通知、警告/错误弹窗、状态栏文案和操作标签均改用 `vscode.l10n.t(...)` 包装，并新增 `l10n/bundle.l10n.json`（规范英文模板）与 `l10n/bundle.l10n.zh-cn.json`（简体中文），遵循 VS Code 标准双层 i18n 结构，方便后续扩展其他语言（同时保留英文输出面板语法标记与标准 AutoIt `#FUNCTION#` 函数注释头模板）。
- **全套中英同步文档**：全部 5 组文档均已提供英文默认版与简体中文同步配套版，顶部配有语言切换链接，涵盖 [README.zh-CN.md](./README.zh-CN.md)（`README.md`）、更新日志（`CHANGELOG.zh-CN.md` / `CHANGELOG.md`）、[系统架构与技术实现](./docs/architecture.zh-CN.md)（`docs/architecture.md`，含 `--dap` 交互式调试器与单函数调试实现）、[完整配置与命令手册](./docs/configuration.zh-CN.md)（`docs/configuration.md`，涵盖全部 26 项 `autoit.*` 配置、15 项 `launch.json` 调试属性与 16 个命令）以及 [本地开发、构建与测试](./docs/development.zh-CN.md)（`docs/development.md`，含 `--dap` 测试/CI 冒烟测试及 i18n/l10n 贡献指南）。
- **按平台拆分的独立 `autoit-lsp` 服务端工作流与 Release 正文内联 SHA-256 校验**：
  - 将独立 `autoit-lsp` 可执行文件构建（同时支持 `--stdio` LSP 与 `--dap` 调试模式）拆分为 3 个独立的按平台 GitHub Actions 工作流——`.github/workflows/build-server-windows.yml`、`.github/workflows/build-server-linux.yml` 与 `.github/workflows/build-server-macos.yml`（均支持手动 `workflow_dispatch` 触发）；`.github/workflows/build-vsix.yml` 保持为主 VSIX 流水线，在 VSIX 测试、打包与 Windows E2E 通过后即刻发布 GitHub Release，并自动派发这 3 个平台工作流。
  - 各平台工作流将裸可执行文件直接附加至对应 Release（`autoit-lsp-<version>-windows-{amd64,arm64}.exe`、`autoit-lsp-<version>-linux-{amd64,arm64}`、`autoit-lsp-<version>-darwin-{amd64,arm64}`，无需额外压缩包封装），并通过 `.github/scripts/update-release-checksums.mjs` 并发安全地更新发行说明正文内 `## Checksums (SHA-256)` 表格中各自平台的标记区块（与 `build-vsix.yml` 发布的 VSIX SHA-256 一同展示）。

### 变更
- **英文默认 `README.md` 与扩展简介更新**：参考 `loganch/AutoIt-VSCode` 的亲切风格重构英文默认 `README.md`，并在顶部提供醒目的语言切换链接指向 [README.zh-CN.md](./README.zh-CN.md)；将详尽技术文档拆分至 `docs/` 目录；更新扩展简介（`使用Go实现的 Autoit3 LSP 扩展，适用于vscode` / `An AutoIt3 LSP extension for VS Code, implemented in Go.`）。
- **更智能的自动 `#include` 插入与传递去重**：补全现已合并本机 `StdlibIndex` 与内置 `builtins` 符号，在生成 `AdditionalTextEdits` 前同时检查直接和传递向下的 `#include` 依赖以避免重复插入，并将新增 `#include <...>` 置于已有 `#include`/`#include-once` 区块之后，或自动跳过文件头注释、顶部 `#Region` 区块、`#AutoIt3Wrapper_*`、`#RequireAdmin`、`#NoTrayIcon` 和 `#pragma` 指令后整洁插入。
- **许可证更新（`MITNC-1.0`）**：将 `AutoIt-LSP-Go` 原创内容（`Copyright (c) 2026 Rain (MIKU-N)`）切换至 **MIT + NO CLAUDE License (MITNC-1.0)**（`LicenseRef-MITNC-1.0`，`package.json` 的 `license` 字段设为 `SEE LICENSE IN LICENSE`），同时在 [NOTICE](./NOTICE) 中明确声明并保留复用/衍生自 `loganch/AutoIt-VSCode` 资产的原始 **MIT License** 许可边界。
- **打包、E2E 测试与 CI 规范化**：在 `.vsix` 打包中排除 `docs/**`、`README.zh-CN.md`、`CHANGELOG.zh-CN.md`、`.github/**`、`server-bins/**` 与本地 CI 产物目录（由 `vsce` 自动将 README 相对链接改写为 GitHub 地址）；在 CI 中新增 `go vet ./...` 与 `--dap` 握手冒烟测试（`initialize` -> `disconnect`）；扩展 CI VSIX 校验项以检查 `package.nls.json`、`package.nls.zh-cn.json`、`l10n/bundle.l10n.json`、`l10n/bundle.l10n.zh-cn.json`、`NOTICE` 以及 `docs/`、`server-bins/`、`.github/` 排除规则；将 Windows VSIX E2E 测试套件（`test/e2e/suite.cjs`）扩展至 14 项测试，覆盖 `$GUI_EVENT_CLOSE` 自动引入补全、原生 `MsgBox` 虚拟声明转到定义、快速修复 `Add #include <...>`、`type: "autoit"` 调试器 / 15 项 `launch.json` 属性 / `autoit.debug.enableCodeLens` / 调试命令 / 智能 `F5` / `SourceBreakpoint` 注册，以及 `vscode.executeCodeLensProvider` 动态切换 `设断点` <-> `取消断点` 与 `autoit.toggleBreakpoint` 行为。

### 修复
- **不限制工作区索引文件数（`autoit.workspace.maxFiles = 0`）**：修复 `server/internal/workspace/index.go`，使 `autoit.workspace.maxFiles` 设为 `0` 时真正按文档说明取消文件扫描数量上限，而负数则回退至默认值 `2000`。

### 移除
- 移除未使用的旧版 XML 语法文件重复副本 `syntaxes/autoit.tmLanguage`（已由 `syntaxes/autoit.tmLanguage.json` 替代）、无用的 Go 字段/辅助函数以及客户端重复的文件检查工具代码。

## [0.1.0] - 2026-12-18

### 新增
- **独立 Go 语言服务器（`autoit-lsp.exe`）**：
  - 自包含的 LSP 3.17 JSON-RPC stdio 服务端，支持单请求取消（`$/cancelRequest`）与并发请求处理。
  - 完整的 AutoIt3 词法分析器与容错结构解析器，支持 UTF-16 LSP 坐标、嵌套 `#cs`/`#ce` 块注释、`_` 跨行续行、双引号转义、`Volatile Func`、复杂变量声明（`Global`/`Local`/`Static`/`Dim`/`Const`/`Enum`）以及 Map 键名访问。
  - 受控的后台工作区索引器，支持 `maxFiles` 上限、`exclude` 排除规则与增量更新，消除启动时的 CPU 飙升。
  - 双向 `#include` 依赖图与工作区回退机制，完整支持转到定义、查找引用、重命名、文档符号大纲、工作区符号搜索、文档链接与代码折叠。
  - 内嵌静态 AutoIt3 内置数据集（`builtins.json.gz`），覆盖原生函数、标准 UDF、WinAPIEx、宏、关键字、常量及 Wrapper/AU3Check/Au3Stripper 编译指令，附带 `requiredInclude` 元数据，支撑悬停提示、签名帮助与自动插入 `#include` 的智能补全。
  - 基于临时文件的防抖实时 `AU3Check.exe` 诊断，支持并发限流与完整符号范围下划线展开。
- **轻量 VS Code 扩展客户端**：
  - 干净的 stdio `LanguageClient` 集成与按需隐式激活（不会在非 AutoIt 输出通道或 `.a3x` 监听时误激活）。
  - 集成 Windows AutoIt3 工作流命令（运行、编译、构建、语法检查、Tidy、帮助文档、Au3Info、Koda、打开 Include、插入函数注释头、终止脚本、重启 LSP 服务器）以及修复后的 Windows Tidy 文档格式化支持。
- **CI/CD**：
  - GitHub Actions 工作流（`build-vsix.yml`），在 Ubuntu 与 Windows 上执行 Go 与 TypeScript 检查、交叉编译 `bin/autoit-lsp.exe`、打包并校验 `.vsix`，并在推送 `v*` 标签时自动发布 GitHub Release。
