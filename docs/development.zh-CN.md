# 本地开发、构建与测试指南

**简体中文** | [English](./development.md)

[← 返回首页](../README.zh-CN.md) · [独立 LSP](./standalone-lsp.zh-CN.md) · [配置与命令](./configuration.zh-CN.md) · [系统架构](./architecture.zh-CN.md) · **开发与测试** · [更新日志](../CHANGELOG.zh-CN.md)

本文档介绍如何从源码构建 **AutoIt LSP (Go)**、运行单元测试与真实 VS Code VSIX 端到端测试、国际化与添加新语言、维护同步中英双语文档、更新内置 AutoIt3 文档数据集，以及仓库的 GitHub Actions CI/CD 流程。

---

## 1. 环境准备

- **Go**：`1.27+`（参见 `server/go.mod`）
- **Node.js**：`24.5+` 或 `26 LTS`（`@vscode/test-electron@4` 要求 `>=24.5`；CI 使用 Node.js `26 LTS`）与随附的 `npm`
- **Visual Studio Code**：`1.107.0+`（与 `package.json` 中的 `engines.vscode: "^1.107.0"` 一致）
- **Windows 环境（可选，用于实机联调与 E2E）**：如需测试 `AU3Check.exe`、运行/编译/Tidy 格式化命令、交互式调试或运行 Windows VSIX E2E 套件，需在 Windows 上安装 AutoIt3（可选配 SciTE4AutoIt3）

---

## 2. 仓库目录结构

```text
.
├── client/src/                 # VS Code 扩展客户端 TypeScript 源码
│   ├── extension.ts            # 扩展入口、LSP 客户端、autoit-builtin 虚拟文档提供器与配置同步
│   ├── debug.ts                # DAP 调试器工厂、配置提供器、函数 CodeLens、快捷断点、智能 F5 与单函数调试命令
│   ├── config.ts               # 配置加载、变量展开、Windows 注册表与代码页探测
│   ├── commands.ts             # AutoIt3 运行/编译/构建/Tidy/帮助等命令实现
│   ├── processRunner.ts        # 子进程调度、iconv-lite 输出解码与进程树终止
│   └── formatter.ts            # 基于 Tidy 临时文件的文档格式化提供器
├── server/                     # Go 1.27 独立语言与调试服务端源码
│   ├── cmd/autoit-lsp/         # CLI 入口（--version / --stdio / --dap / --log-file）
│   └── internal/
│       ├── protocol/           # LSP 3.17 类型与 JSON-RPC 2.0 Content-Length 传输
│       ├── lexer/              # AutoIt3 词法分析器与 UTF-16 行列索引
│       ├── parser/             # 容错结构化 AST 解析器
│       ├── workspace/          # 工作区扫描、倒排索引、本机标准库索引（stdlib.go）、双向 #include 图与注册表
│       ├── builtins/           # 嵌入式文档（builtins.json.gz）、离线官方常量（extra_constants.go）与只读存根（stub.go）
│       ├── au3check/           # AU3Check.exe 调度、输出解析、编码解码与所有权追踪
│       ├── server/             # LSP 请求/通知分发、Quick Fix（handlers_actions.go）、虚拟文档与诊断调度
│       └── dap/                # DAP 1.x 调试适配器、源码插桩、entryFunction 单函数框架、Source Map、嵌入式 runtime/au3dap_runtime.au3、Named Pipe IPC 与提权交接
├── l10n/                       # VS Code 运行时本地化文案（l10n = Localization，小写字母 l）
│   ├── bundle.l10n.json        # 英文默认源文案模板
│   └── bundle.l10n.zh-cn.json  # 简体中文运行时文案
├── syntaxes/                   # TextMate 语法高亮与语言配置
├── snippets/                   # AutoIt3 代码片段与缩写
├── img/                        # 扩展图标
├── scripts/
│   └── export-builtins.mjs     # 从 AutoIt-VSCode 导出内置文档数据集的脚本
├── test/e2e/                   # 真实 VS Code VSIX 端到端测试框架与用例（14 项）
├── docs/                       # 同步中英双语技术文档
│   ├── architecture.md         # 英文架构文档（默认）
│   ├── architecture.zh-CN.md   # 简体中文架构文档
│   ├── configuration.md        # 英文配置与命令参考（默认）
│   ├── configuration.zh-CN.md  # 简体中文配置与命令参考
│   ├── development.md          # 英文开发与测试指南（默认）
│   ├── development.zh-CN.md    # 简体中文开发与测试指南
│   ├── standalone-lsp.md       # 英文独立 LSP 服务器与编辑器集成指南（默认）
│   └── standalone-lsp.zh-CN.md # 简体中文独立 LSP 服务器与编辑器集成指南
├── README.md                   # 英文默认首页文档（顶部附带中文版切换链接）
├── README.zh-CN.md             # 简体中文版首页文档
├── CHANGELOG.md                # 英文默认更新日志
├── CHANGELOG.zh-CN.md          # 简体中文版更新日志
├── package.json                # VS Code 扩展清单（含 "l10n": "./l10n"）与 npm 脚本
├── package.nls.json            # 英文清单本地化文案
├── package.nls.zh-cn.json      # 简体中文清单本地化文案
└── .github/                    # GitHub Actions 工作流与发布辅助脚本
    ├── scripts/
    │   └── update-release-checksums.mjs  # 并发安全的 Release 正文内联 SHA-256 更新脚本
    └── workflows/
        ├── build-vsix.yml                # 主工作流：VSIX 测试、打包、Windows E2E 与即时发布 Release
        ├── build-server-windows.yml      # 独立 Windows（amd64/arm64）服务端构建与附加工作流
        ├── build-server-linux.yml        # 独立 Linux（amd64/arm64）服务端构建、冒烟测试与附加工作流
        └── build-server-macos.yml        # 独立 macOS（amd64/arm64）服务端构建与附加工作流
```

---

## 3. Go 语言服务器开发与测试

### 3.1 运行静态检查与单元测试

```bash
cd server
go vet ./...
GOOS=windows GOARCH=amd64 go vet ./...
go test -race -v ./...
```

> **关于 `server/internal/dap/` 测试套件**：上述测试覆盖全部 9 个 Go 包，包括 `cmd/autoit-lsp/main_test.go` 中的 `--dap` 管道握手测试以及 `server/internal/dap/` 下的完整调试测试集（`instrument_test.go`、`runtime_test.go`、`session_test.go`）。其中 `runtime_test.go` 与 `instrument_test.go` 使用 `parser.Parse` 验证嵌入式 `au3dap_runtime.au3` 及全部插桩产物（含单函数 `entryFunction`/`entryArgs` 顶层跳过、宏重写与 `#include` 目标函数）0 语法错误并校验 `Opt("MustDeclareVars", 1)`、UTF-8 BOM、4095 字符行长限制、DBCS 安全的十六进制行切分及 `$__au3dap_*` 作用域前缀防遮蔽守卫；`session_test.go` 基于真实 `IPCServer`（非 Windows 下走 Unix 域套接字）与模拟运行时完整测试 DAP 生命周期、启动前断点 ID 保留与校验事件、单函数 `entryFunction` 首行一次性自动停顿与用户断点保留、`#RequireAdmin` 提权交接、动态 `ShellExecute("runas")` 重叠交接、错误令牌拒绝、UAC 超时清理与 `/ErrorStdOut` 行号回映；`GOOS=windows GOARCH=amd64 go vet ./...` 则同步校验 `ipc_windows.go` 与 `proc_windows.go` 的 Win32 API 编译正确性。

### 3.2 编译语言服务器二进制

**交叉编译 Windows 64 位二进制（打包 VSIX 所需）**：

```bash
mkdir -p bin
cd server
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build \
  -trimpath \
  -ldflags="-s -w -X main.version=0.2.3" \
  -o ../bin/autoit-lsp.exe \
  ./cmd/autoit-lsp
```

**编译当前平台本地调试二进制（Linux / macOS 开发）**：

```bash
mkdir -p bin
cd server
go build -o ../bin/autoit-lsp ./cmd/autoit-lsp
```

扩展在非 Windows 环境下会自动回退查找 `bin/autoit-lsp`，也可以通过设置 `autoit.lsp.path` 直接指向任意自定义二进制。此外，[GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) 也直接附带面向 Windows（`autoit-lsp-<version>-windows-{amd64,arm64}.exe`）、Linux（`autoit-lsp-<version>-linux-{amd64,arm64}`）与 macOS（`autoit-lsp-<version>-darwin-{amd64,arm64}`）的预编译独立 `autoit-lsp` 裸可执行文件（发行说明正文内直接给出 SHA-256 校验值），可用于独立 LSP/DAP 场景或直接配置 `autoit.lsp.path`（非 VS Code 编辑器接入与插件开发指南请参见 [独立 LSP 服务器与编辑器集成指南](./standalone-lsp.zh-CN.md)）。

### 3.3 命令行参数

`autoit-lsp` 可执行文件支持以下参数：

| 参数 | 说明 |
| :--- | :--- |
| `--version` | 输出版本号（例如 `autoit-lsp 0.2.3`）并退出 |
| `--stdio` | 显式声明以 LSP 模式使用 stdio 传输（默认模式） |
| `--dap` | 以 Debug Adapter Protocol（DAP 1.x）模式运行交互式调试适配器（通过 stdio 通信，可配合 `--log-file`） |
| `--log-file <path>` | 将服务端日志追加写入指定文件（默认输出至 `stderr`，LSP 模式下由 VS Code `AutoIt LSP (Go)` 输出面板承接） |

> **运行时内存上限（`GOMEMLIMIT`）**：在 LSP 模式（`--stdio`，不包含 `--version` 与 `--dap`）下，若环境变量 `GOMEMLIMIT` 未设置或为空，`autoit-lsp` 会通过 `debug.SetMemoryLimit` 默认设置 `512 MiB` 的 Go 软内存上限；如需调整，可显式设置 `GOMEMLIMIT`（例如 `GOMEMLIMIT=1GiB` 或 `GOMEMLIMIT=off`）。

---

## 4. VS Code 客户端构建与调试

在仓库根目录执行：

```bash
# 安装依赖
npm ci

# TypeScript 类型检查（tsc --noEmit）
npm run typecheck

# 使用 esbuild 打包 dist/extension.js（目标：node22）
npm run build

# 类型检查 + 打包（一步校验）
npm run check

# 监听源码变更自动重新打包
npm run watch
```

> **打包目标（`node22` / `ES2024`）与 CI/开发 Node.js（`26 LTS` / `24.5+`）的区别**：`esbuild.config.mjs` 有意使用 `target: 'node22'` 打包 `dist/extension.js`（搭配 `tsconfig.json` 的 `ES2024`），以匹配 VS Code `^1.107.0` 内置的 Electron Extension Host 运行时（VS Code `1.107.0` 内置 Node.js `22.21.1`，直至 VS Code `1.151.x` 仍为 Node.js `24.22.3`）；而 CI 与本地开发/测试工具链运行在 Node.js `26 LTS`（`24.5+`）上。

> 在 VS Code 中开发调试时，确保已编译好对应的 `bin/autoit-lsp`（或 `bin/autoit-lsp.exe`）并执行 `npm run build` / `npm run watch`，然后按 `F5` 启动 Extension Development Host 即可加载本地扩展。

---

## 5. 打包与检验 VSIX

打包前请先生成 `bin/autoit-lsp.exe`（见 3.2 节）和 `dist/extension.js`：

```bash
# 预览将要打入 VSIX 的文件列表（排查遗漏或多余源码文件）
npx @vscode/vsce ls

# 构建客户端并生成 .vsix 安装包
npm run build
npx @vscode/vsce package --out autoit-lsp-go-0.2.3.vsix
```

> 也可以直接运行 `npm run package`（等价于 `npm run build && vsce package`）。

检验要点：
- 包内必须包含 `dist/extension.js`、`bin/autoit-lsp.exe`、`package.json`、`package.nls.json`、`package.nls.zh-cn.json`、`l10n/bundle.l10n.json`、`l10n/bundle.l10n.zh-cn.json`（即全部 `package.nls*.json` 与 `l10n/bundle.l10n*.json`）、`LICENSE`、`NOTICE`、`README.md`、`CHANGELOG.md`、`syntaxes/`、`snippets/`、`img/`。
- 包内不应包含 `server/`、`client/`、`scripts/`、`test/`、`docs/`、`.github/`、`server-bins/`、`README.zh-CN.md`、`CHANGELOG.zh-CN.md`、`node_modules/` 等开发、测试与附属文档（由 `.vscodeignore` 排除；`vsce` 会自动将 `README.md` 与 `CHANGELOG.md` 中指向 `./README.zh-CN.md`、`./CHANGELOG.zh-CN.md`、`./docs/*`、`./LICENSE`、`./NOTICE` 的相对链接改写为 GitHub 仓库链接）。

本地安装验证：

```bash
code --install-extension autoit-lsp-go-0.2.3.vsix --force
```

---

## 6. 运行真实 VS Code VSIX 端到端测试

仓库内置了基于 `@vscode/test-electron` 的真实 VS Code E2E 测试（`test/e2e/runVsixTest.mjs` 与 `test/e2e/suite.cjs`）：它会下载/启动真实 VS Code 稳定版，将目标 `.vsix` 安装到隔离的临时配置目录中，并打开包含多文件 `#include`、兄弟模块、中文 UTF-16 注释、嵌套 `#cs/#ce`、`_` 续行与 Map 访问的测试工作区，端到端验证扩展激活及 **14 项核心 LSP / DAP / CodeLens 能力**：

1. 悬停（内置 `MsgBox` 与用户 UDF `_AddNumbers` 的中文注释头）
2. 补全（含 `_ArrayDisplay`、`$GUI_EVENT_CLOSE` 自动 `#include` 与 Map 键补全）
3. 参数签名（`MsgBox` 与跨 `_` 续行调用）
4. 转到定义（同文件、`#include` 路径、正向依赖、兄弟模块与 `MsgBox` 只读内置声明存根 `autoit-builtin:///builtins.au3`）
5. 文档链接（可点击 `#include` 链接）
6. 文档符号与工作区符号
7. 跨文件查找引用
8. 代码折叠（含 `#Region` 与 `#cs..#ce`）
9. 安全重命名
10. 快速修复（`Ctrl+.` 自动补齐 `Add #include <GUIConstantsEx.au3>` 与 `Add #include <Array.au3>`）
11. 实时诊断与撤销清除
12. `autoit.restartServer` 重启语言服务器与恢复验证
13. 调试器注册清单校验（`autoit.debugScript`、`autoit.debugFunction`、`autoit.toggleFunctionBreakpoint`、`autoit.toggleBreakpoint`、`autoit.addConditionalBreakpoint` 命令、`autoit.debug.enableCodeLens` 设置、`contributes.breakpoints`、`contributes.debuggers` 全部 **15 项**启动属性、智能 `F5` 上下文条件与 `SourceBreakpoint` API 注册）
14. 函数 CodeLens 与快捷断点验证（`vscode.executeCodeLensProvider` 在 `Func` 上方产出 `Debug Func` 与 `Breakpoint` 项、`autoit.toggleFunctionBreakpoint` 动态刷新 `Breakpoint` ↔ `Remove Breakpoint`，以及 `autoit.toggleBreakpoint` 切换活动行断点）

```bash
# 指定 VSIX 路径运行
npm run test:e2e:vsix -- --vsix ./autoit-lsp-go-0.2.3.vsix

# 或通过环境变量指定（不传参时会自动在仓库根目录和 vsix-artifact/ 查找 autoit-lsp-go-*.vsix）
VSIX_PATH=./autoit-lsp-go-0.2.3.vsix npm run test:e2e:vsix
```

> **提示**：该测试用于验证最终打包产物（包含 Windows `autoit-lsp.exe`），推荐在 Windows 环境下执行；在无图形界面的 Linux 环境中需借助 `xvfb-run` 且使用对应平台二进制。

---

## 7. 国际化（i18n / l10n）与同步双语文档

本扩展采用 VS Code 官方标准的两层本地化架构，会随 VS Code 显示语言自动切换（当前内置默认英文与简体中文 `zh-cn`）：

### 7.1 两层文件结构

| 层级 | 作用范围 | 相关文件与机制 |
| :--- | :--- | :--- |
| **清单层（Manifest / NLS）** | 扩展名称与简介、全部设置项说明与枚举描述、命令名称、右键菜单、调试器启动配置说明 | `package.json` 通过 `%key%` 引用；英文默认为 `package.nls.json`，各语言为 `package.nls.<locale>.json`（如 `package.nls.zh-cn.json`） |
| **运行时层（Runtime / `vscode.l10n`）** | 客户端运行时的信息/警告/错误弹窗、CodeLens 标题与提示、输入框、状态栏提示、操作名称与格式化错误提示 | `package.json` 声明 `"l10n": "./l10n"`；`client/src/*.ts` 统一使用 `vscode.l10n.t(...)` 调用；规范英文源模板为 `l10n/bundle.l10n.json`，各语言为 `l10n/bundle.l10n.<locale>.json`（如 `l10n/bundle.l10n.zh-cn.json`） |

> **为什么目录名是 `l10n`（小写字母 L）？**
> `l10n` 是英文 **Localization**（本地化）的国际通用缩写词（由小写字母 **`l`** + 中间 10 个字母 + **`n`** 组成，与 `i18n` = Internationalization 对应，首字符不是数字 `1`）。VS Code 官方扩展清单规范固定使用 `"l10n"` 字段及 `l10n/bundle.l10n*.json` 命名约定，因此该目录名必须保持为 `l10n`。

> **以下内容有意保持英文，请勿翻译**：
> - `client/src/processRunner.ts` 输出到输出面板、用于触发 `syntaxes/vscode-autoit-output.tmLanguage.json` 语法高亮的协议标记行（`Starting process #...`、`>Exit code ...`、`! Process error:...`、`! Stopping process...`）。
> - `AutoIt LSP (Go)` 输出通道中的 `[client]` 内部调试日志。
> - `client/src/commands.ts`（`buildFunctionHeader`）生成的 AutoIt `#FUNCTION#` / `#INTERNAL_USE_ONLY#` 注释头模板（遵循 SciTE / AutoIt 社区通用英文格式）。

### 7.2 贡献新语言步骤（以 `zh-tw` / `ja` / `de` 为例）

1. **翻译扩展清单文案（NLS）**：
   - 复制根目录下的 `package.nls.json` 为 `package.nls.<locale>.json`（`<locale>` 使用 VS Code 标准全小写语言标签，如 `zh-tw`、`ja`、`de`）。
   - 仅翻译 JSON 的值，保持所有键名不变，并保留 `#autoit.*#` 设置交叉引用以及 `${workspaceFolder}`、`${home}` 等路径变量原样不变。
2. **翻译运行时文案（`vscode.l10n`）**：
   - 复制 `l10n/bundle.l10n.json` 为 `l10n/bundle.l10n.<locale>.json`。
   - 保持每个 JSON 键与 `client/src/*.ts` 中传给 `vscode.l10n.t(...)` 的首个字符串参数**完全一致**，仅翻译 JSON 值，并保留 `{0}`、`{1}`、`{2}` 等位置占位符的编号和语义对应关系。
3. **开发新增或修改客户端文案时**：
   - 在 `client/src/*.ts` 中统一通过 `vscode.l10n.t("...", arg0, arg1)` 书写用户可见提示，避免拼接半截硬编码字符串。
   - 同步更新 `l10n/bundle.l10n.json` 以及所有已存在的 `l10n/bundle.l10n.<locale>.json`，确保键名集合和占位符 100% 一致。
4. **验证与打包检查**：
   - 确保新增与修改的 JSON 文件均为 **UTF-8（无 BOM）+ LF 换行** 且无多余行尾空格。
   - `.vscodeignore` 默认已包含 `package.nls*.json` 与 `l10n/**`，无需额外改动打包忽略规则；执行 `npm run check` 与 `npx @vscode/vsce ls` 确认 `package.nls.<locale>.json` 与 `l10n/bundle.l10n.<locale>.json` 均在打包清单中。
   - 在 VS Code 中按 `F5` 启动 Extension Development Host，通过命令面板执行 `Configure Display Language` 切换到目标语言（或在启动参数中指定 `--locale=<locale>`），确认设置页、命令面板、函数 CodeLens 与运行时弹窗显示正常。
   - 如需在 CI 中显式校验新语言文件是否打入 VSIX，可在 `.github/workflows/build-vsix.yml` 的 `Verify VSIX contents` 步骤补充对应断言。

### 7.3 同步中英双语文档规范

仓库中全部 6 组 Markdown 文档均采用 **英文默认 + 简体中文伴随文件（`.zh-CN.md`）** 同步维护：

| 英文默认文档 | 简体中文伴随文档 |
| :--- | :--- |
| `README.md` | [README.zh-CN.md](../README.zh-CN.md) |
| `CHANGELOG.md` | [CHANGELOG.zh-CN.md](../CHANGELOG.zh-CN.md) |
| `docs/architecture.md` | [docs/architecture.zh-CN.md](./architecture.zh-CN.md) |
| `docs/configuration.md` | [docs/configuration.zh-CN.md](./configuration.zh-CN.md) |
| `docs/development.md` | [docs/development.zh-CN.md](./development.zh-CN.md) |
| `docs/standalone-lsp.md` | [docs/standalone-lsp.zh-CN.md](./standalone-lsp.zh-CN.md) |

维护文档时请遵循以下约定：
- **顶部语言切换栏**：英文文档顶部使用 `**English** | [简体中文](./<name>.zh-CN.md)`，中文文档顶部使用 `**简体中文** | [English](./<name>.md)`。
- **同语种相对链接**：英文文档中的站内链接一律指向英文文档，中文文档中的站内链接一律指向 `.zh-CN.md` 中文文档（`LICENSE` 与 `NOTICE` 为双方共用）。
- **内容同步与文件卫生**：新增设置、命令、调试属性或架构变更时同步更新中英两份文档，并保持 **UTF-8（无 BOM）+ LF 换行 + 零行尾空格**。

---

## 8. 刷新内置 AutoIt3 文档数据集

`server/internal/builtins/data/builtins.json.gz` 由 `scripts/export-builtins.mjs` 从 [loganch/AutoIt-VSCode](https://github.com/loganch/AutoIt-VSCode) 的源码导出并做确定性排序、去重及已知文件名勘误（如 `ButtonConstant.au3` → `ButtonConstants.au3`、`WinAPITHeme.au3` → `WinAPITheme.au3`）。

如需基于更新后的上游仓库重新生成数据集：

```bash
node scripts/export-builtins.mjs \
  --source /path/to/AutoIt-VSCode/src \
  --out server/internal/builtins/data/builtins.json.gz
```

导出完成后，请重新运行 Go 测试验证内置数据解码与索引完整：

```bash
cd server && go test -v ./internal/builtins/...
```

---

## 9. GitHub Actions CI/CD 流水线

发布流水线拆分为一个**主 VSIX 工作流**（只要 VSIX 构建与验证通过即刻发布 GitHub Release）以及**三个独立的按平台服务端工作流**（各自交叉编译裸可执行文件、附加到对应 Release 并更新 Release 正文内的 SHA-256 校验表）。

### 9.1 主 VSIX 工作流（`.github/workflows/build-vsix.yml`）

`Build and Package VSIX` 在推送到 `main`、推送 `v*` 标签、发起 Pull Request 或手动触发（`workflow_dispatch`）时自动运行（使用 Go `1.27`、Node.js `26 LTS`、`actions/checkout@v7`、`actions/setup-go@v7`、`actions/setup-node@v7`、`actions/upload-artifact@v7`、`actions/download-artifact@v8` 与 `softprops/action-gh-release@v3`），专注于构建、测试并发布 VS Code 扩展（`.vsix`），不会因独立服务端构建而阻塞 Release 发布：

1. **`test`（`ubuntu-latest` + `windows-latest` 双平台矩阵）**：
   - 运行 `cd server && go vet ./... && go test -race -v ./...`。
   - 运行 `npm ci && npm run check`（TypeScript 类型检查 + esbuild 构建）。
2. **`package`（`ubuntu-latest`）**：
   - 从 `v*` 标签或 `package.json` 解析版本号，交叉编译 Windows `amd64` 的 `bin/autoit-lsp.exe`（注入 `-X main.version=${VERSION}`）。
   - 执行 `npm run build` 与 `npx @vscode/vsce package --out autoit-lsp-go-${VERSION}.vsix`，校验 VSIX 内包含 `extension/bin/autoit-lsp.exe`、`extension/dist/extension.js`、`extension/package.nls.json`、`extension/package.nls.zh-cn.json`、`extension/l10n/bundle.l10n.json`、`extension/l10n/bundle.l10n.zh-cn.json`、`extension/LICENSE`（或 `LICENSE.txt`）及 `extension/NOTICE`，且不含 `extension/test/`、`extension/docs/`、`extension/server-bins/` 与 `extension/.github/`（`.vscodeignore` 同时排除了 `README.zh-CN.md`、`CHANGELOG.zh-CN.md` 与 `release-body.md`）。
   - 上传 `.vsix` 工作流产物（`autoit-lsp-go-vsix`）。
3. **`e2e-windows-vsix`（`windows-latest`）**：
   - 下载构建好的 `.vsix`，解压后对 `autoit-lsp.exe` 依次执行三项二进制冒烟测试：`--version`、`--stdio` LSP JSON-RPC 握手（`initialize` → `shutdown` → `exit`），以及 `--dap` DAP `Content-Length` 帧握手（发送 `initialize` 验证 `success: true`、`supportsConditionalBreakpoints: true` 与 `initialized` 事件，再发送 `disconnect` 正常退出）。
   - 执行 `npm run test:e2e:vsix -- --vsix "${VSIX_PATH}"` 跑完整套 **14 项**真实 VS Code E2E 测试。
4. **`release`（仅 `refs/tags/v*` 触发，`permissions: contents: write, actions: write`）**：
   - 只要 `package` 与 `e2e-windows-vsix` 通过，即检出完整仓库历史（`fetch-depth: 0`）、下载 `autoit-lsp-go-vsix` 至 `release-artifacts/`；若 `actions/checkout` 将本地标签引用覆盖为轻量 commit 引用，则通过 `git fetch --no-tags --force origin "+refs/tags/${GITHUB_REF_NAME}:refs/tags/${GITHUB_REF_NAME}"` 恢复真实附注标签对象（校验其指向 `GITHUB_SHA`、剥离 PGP/SSH 签名，并在 `origin` 不可用时借助 `GH_TOKEN` 回退调用 `gh api`），进而从附注标签的精炼双语要点生成 `release-body.md`（仅在轻量标签或单行标签时回退提取 `CHANGELOG.md` 中对应的 `## [${VERSION}]` 章节），随后自动附加指向 `CHANGELOG.md (English)` 与 `CHANGELOG.zh-CN.md (简体中文)` 的直达链接（若正文尚未包含）及 **Release Assets** 摘要表。
   - 调用 `node .github/scripts/update-release-checksums.mjs --file release-body.md --init-markers --platform vsix --asset <vsix>`，在正文末尾生成 `## Checksums (SHA-256)` 章节，写入 VSIX 的 SHA-256 表格并预先种下 `windows`、`linux`、`macos` 三个空标记块。
   - 立即通过 `softprops/action-gh-release@v3` 发布 GitHub Release，附带 `autoit-lsp-go-${VERSION}.vsix`、`release-body.md` 以及自动生成的 Release Notes。
   - 发布完成后立即使用内置 `GITHUB_TOKEN` 通过 `gh workflow run <workflow> --repo "${GITHUB_REPOSITORY}" --ref "${TAG}" -f "tag=${TAG}"` 派发全部 3 个按平台服务端工作流（无需自定义 PAT、无需轮询，确保在 VSIX Release 已创建后再附加资产，每个工作流最多重试派发 3 次）。

### 9.2 按平台独立服务端工作流（`workflow_dispatch`）

三个目标操作系统各自拥有独立的工作流文件，均运行在 `ubuntu-latest` 上（`permissions: contents: write`，带按平台隔离的 `concurrency` 分组且 `cancel-in-progress: false`，使用 Go `1.27`、`actions/checkout@v7`、`actions/setup-go@v7` 与 `actions/upload-artifact@v7`），直接产出裸可执行文件，不再额外打压缩包：

| 工作流 | 裸可执行文件 | 校验步骤 | 工作流产物 |
| :--- | :--- | :--- | :--- |
| `.github/workflows/build-server-windows.yml`（`Build Standalone Server (Windows)`） | `autoit-lsp-<version>-windows-amd64.exe`、`autoit-lsp-<version>-windows-arm64.exe` | 校验 PE（`MZ`）文件头 | `autoit-lsp-server-windows` |
| `.github/workflows/build-server-linux.yml`（`Build Standalone Server (Linux)`） | `autoit-lsp-<version>-linux-amd64`、`autoit-lsp-<version>-linux-arm64` | 校验 ELF 文件头 + `linux-amd64 --version` == `autoit-lsp <version>` 冒烟测试 | `autoit-lsp-server-linux` |
| `.github/workflows/build-server-macos.yml`（`Build Standalone Server (macOS)`） | `autoit-lsp-<version>-darwin-amd64`、`autoit-lsp-<version>-darwin-arm64` | 校验 64 位 Mach-O 文件头 | `autoit-lsp-server-macos` |

触发方式（`on: workflow_dispatch`，支持可选的 `tag` 输入参数）：
- **Release 附加模式（传入 `v*` 标签，由 `build-vsix.yml` 自动派发，或手动触发以单独重构建/补传某一平台）**：检出 `refs/tags/<tag>`，确认目标 GitHub Release 已存在，通过 `gh release upload "${TAG}" ... --clobber` 直接上传该平台的裸可执行文件，再调用 `.github/scripts/update-release-checksums.mjs` 更新 Release 正文中对应平台的 SHA-256 表格。
- **仅产物模式（在分支上留空 `tag` 手动触发）**：仅执行交叉编译、文件头校验并上传工作流产物，不改动任何 GitHub Release。

### 9.3 Release 正文内联校验和（`.github/scripts/update-release-checksums.mjs`）

SHA-256 校验值不再单独打包成附件文件，而是直接写入 GitHub Release 正文的 `## Checksums (SHA-256)` 章节，按平台分块以 GFM 表格（`| File | SHA-256 |`）呈现，每个表格外层由 HTML 注释标记包裹：

- `<!-- sha256:vsix -->` ... `<!-- /sha256:vsix -->`（`### VS Code Extension (VSIX)`）
- `<!-- sha256:windows -->` ... `<!-- /sha256:windows -->`（`### Standalone Server (Windows)`）
- `<!-- sha256:linux -->` ... `<!-- /sha256:linux -->`（`### Standalone Server (Linux)`）
- `<!-- sha256:macos -->` ... `<!-- /sha256:macos -->`（`### Standalone Server (macOS)`）

`.github/scripts/update-release-checksums.mjs` 仅依赖 Node.js 原生内置模块（零外部依赖），采用“比较并重试（compare-and-retry）+ 平台初始错峰 + 写入后抖动确认”机制：先经 `gh release view --json body` 读取最新正文，仅替换目标平台的标记区块（并断言周围发行说明与其他平台区块逐字未变），经 `gh release edit --notes-file` 写回后再回读确认未被并发平台更新覆盖。同时支持 `--file <path>`（配合 `--init-markers`）用于 `build-vsix.yml` 本地初始化 `release-body.md` 以及离线单元测试。

---

## 10. 许可证与贡献说明

- 本仓库原创代码、构建脚本、测试与文档采用 [MIT + NO CLAUDE License (MITNC-1.0)](../LICENSE)（`LicenseRef-MITNC-1.0`）。
- 刷新内置数据集（`builtins.json.gz`）或维护语法/代码片段资源时，请保留 [NOTICE](../NOTICE) 中关于 `loganch/AutoIt-VSCode`（MIT License）的第三方版权声明与许可边界。
