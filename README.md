# AutoIt LSP (Go)

使用 Go 实现的高性能 AutoIt3 VS Code 语言服务器（LSP）插件，专为 Windows 平台下的 AutoIt3 开发工作流打造。

> **English Summary**: **AutoIt LSP (Go)** is a standalone Visual Studio Code extension powered by an independent Go Language Server (`autoit-lsp.exe`) over stdio JSON-RPC (LSP 3.17). Designed specifically for Windows AutoIt3 development, it eliminates VS Code Extension Host CPU storms on large workspaces, provides bidirectional `#include` & workspace-wide Go to Definition / References / Rename, embeds 3,600+ built-in/UDF signatures and 5,400+ completions, and integrates upgraded real-time `AU3Check.exe` diagnostics.

---

## 核心特性

### 1. 独立 Go 语言服务器架构（零 Extension Host 阻塞）
- 基于 Go 1.27 编写的独立 LSP 服务进程（`bin/autoit-lsp.exe`），通过标准 stdio JSON-RPC 与 VS Code 轻量化客户端通信。
- 词法分析、容错结构化解析、符号索引、引用图与诊断全部在独立进程中并发执行，彻底避免占用 VS Code 主扩展宿主线程。
- 完整的 AutoIt3 词法支持：嵌套 `#cs ... #ce` 注释块、`_` 跨行续行符、`""` / `''` 双写引号转义、UTF-8 BOM、大小写不敏感标识符以及精确的 UTF-16 行列偏移（完美兼容中文注释与字符串）。

### 2. 零 CPU 风暴的工作区索引
- 仅在打开 `.au3` 文件或触发相关命令时按需激活（移除对全局 Output 面板的无意激活与 `.a3x` 监听）。
- 可控的后台工作区索引：支持 `autoit.workspace.maxFiles` 上限保护与 `autoit.workspace.exclude` 忽略规则，避免在大型仓库启动时发生目录扫描风暴。
- 基于文件变更的增量解析与缓存更新。

### 3. 双向 `#include` 图与全局符号导航
- **转到定义（Go to Definition）**：支持 `#include <...>` / `#include "..."` 文件跳转、当前文件局部/全局变量与函数跳转、沿 `#include` 正向依赖链查找、沿反向被引用（Entry Point / 兄弟模块）关系解析，并支持工作区级回退（`autoit.definition.fallbackToWorkspace`）。
- **查找所有引用（Find References）与重命名（Rename）**：基于全工作区倒排引用索引，准确区分函数与局部变量/全局变量作用域。
- **文档大纲、工作区符号、文档链接与代码折叠**：完整支持 `Func..EndFunc`、`If..EndIf`、`For/While/Do/Switch/Select/With`、`#Region..#EndRegion`、`#cs..#ce` 折叠与 `#include` 可点击链接。

### 4. 内置全量 AutoIt3 / UDF / WinAPIEx 文档与智能补全
- 通过 `//go:embed` 内置全部 AutoIt3 原生函数、标准 UDF、WinAPIEx、关键字、宏、常量及编译指令文档。
- **Hover 悬停文档**与**Signature Help 参数签名提示**（跨 `_` 续行与嵌套调用依然精准定位当前参数）。
- **智能补全与自动插入 `#include`**：补全 UDF 函数或标准常量时可自动补齐对应的 `#include <...au3>`（`autoit.completion.autoInsertInclude`）。

### 5. 升级版实时 `AU3Check` 诊断
- 支持**编辑时实时诊断**（`autoit.diagnostics.onType`）：通过临时文件 + 防抖（`debounceMs`）+ 并发上限控制（`maxConcurrent`）安全调用 Windows 原生 `AU3Check.exe`，无需每次手动保存。
- 自动将 `AU3Check` 的单点行列位置扩展至完整的词法 Token 范围，红/黄波浪线更精准；自动解析 `#AutoIt3Wrapper_AU3Check_Parameters`。

### 6. 完整的 Windows AutoIt3 工具链集成
- 保留熟悉的 Windows AutoIt3 命令与快捷键：运行脚本（`F5`）、编译（`Ctrl+F7`）、构建（`F7`）、语法检查（`Ctrl+F5`）、Tidy 格式化（`Ctrl+T` / 编辑器格式化）、帮助文档（`F1`）、Au3Info（`Ctrl+F6`）、Koda（`Alt+M`）、打开 Include（`Alt+I`）、插入函数头（`Ctrl+Alt+H`）、终止运行中脚本（`Ctrl+Break`）以及重启 Go LSP 服务。

---

## 环境要求

- **操作系统**：Windows（AutoIt3 运行/编译/AU3Check/Tidy 工具链依赖 Windows 环境）
- **VS Code**：`^1.90.0`
- **AutoIt3**：已安装 AutoIt3（默认路径 `C:\Program Files (x86)\AutoIt3\AutoIt3.exe`）；如需使用 Wrapper / Tidy / Koda，建议安装 SciTE4AutoIt3。

---

## 配置项一览

| 配置项 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `autoit.aiPath` | `string` | `C:\Program Files (x86)\AutoIt3\AutoIt3.exe` | `AutoIt3.exe` 路径 |
| `autoit.wrapperPath` | `string` | `""` | `AutoIt3Wrapper.au3` 路径（留空则按 `aiPath` 目录自动推导） |
| `autoit.checkPath` | `string` | `""` | `AU3Check.exe` 路径（留空则按 `aiPath` 目录自动推导） |
| `autoit.helpPath` | `string` | `""` | `AutoIt3Help.exe` 路径（留空则自动推导） |
| `autoit.infoPath` | `string` | `""` | `Au3Info.exe` 路径（留空则自动推导） |
| `autoit.kodaPath` | `string` | `""` | Koda `FD.exe` 路径（留空则自动推导） |
| `autoit.includePaths` | `string[]` | `[]` | 额外的自定义 `#include` 搜索目录列表 |
| `autoit.entryPoints` | `string[]` | `[]` | 可选的主入口脚本路径，用于辅助解析兄弟模块间符号 |
| `autoit.enableDiagnostics` | `boolean` | `true` | 是否启用诊断功能 |
| `autoit.diagnostics.onType` | `boolean` | `true` | 是否在输入时基于临时文件实时执行 `AU3Check` 诊断 |
| `autoit.diagnostics.debounceMs` | `number` | `400` | 实时诊断防抖延迟（毫秒，最小 `100`） |
| `autoit.diagnostics.maxConcurrent` | `number` | `2` | `AU3Check` 最大并发执行数（`1`–`8`） |
| `autoit.workspace.enableBackgroundIndex` | `boolean` | `true` | 是否启用后台工作区 `.au3` 索引 |
| `autoit.workspace.maxFiles` | `number` | `2000` | 后台索引最多扫描的文件数量（`0` 表示不限制） |
| `autoit.workspace.exclude` | `string[]` | `["**/node_modules/**", "**/.git/**", "**/BackUp/**", "**/_old*.au3", "**/dist/**", "**/build/**"]` | 工作区索引忽略的 Glob 路径模式 |
| `autoit.definition.fallbackToWorkspace` | `boolean` | `true` | `#include` 图未命中定义时是否回退到全局工作区符号表 |
| `autoit.completion.autoInsertInclude` | `boolean` | `true` | 补全内置 UDF / 常量时是否自动插入缺失的 `#include` |
| `autoit.lsp.path` | `string` | `""` | 自定义 `autoit-lsp.exe` 可执行文件路径（覆盖内置二进制） |
| `autoit.lsp.logLevel` | `string` | `"info"` | Go LSP 日志级别（`error` / `warn` / `info` / `debug`） |
| `autoit.outputCodePage` | `string` | `"auto"` | 子进程输出编码（`auto` 或 `iconv-lite` 支持的编码名） |
| `autoit.multiOutput` | `boolean` | `true` | 是否为不同脚本分别创建独立的 Output 通道 |

---

## 安装与从源码构建

### 安装 VSIX
1. 前往 [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) 下载最新版本的 `autoit-lsp-go-<version>.vsix`。
2. 在 VS Code 中打开扩展视图（`Ctrl+Shift+X`）→ 右上角 `...` → **从 VSIX 安装...**，或执行：
   ```bash
   code --install-extension autoit-lsp-go-0.1.0.vsix
   ```

### 本地从源码构建与打包
前置工具：Go `1.27+`、Node.js `24+` / `26 LTS`。

```bash
# 1. 运行 Go 语言服务器单元测试
cd server
go test -race -v ./...

# 2. 交叉编译 Windows 64 位 LSP 二进制
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build \
  -trimpath -ldflags="-s -w -X main.version=0.1.0" \
  -o ../bin/autoit-lsp.exe ./cmd/autoit-lsp

# 3. 编译 VS Code 客户端并打包 VSIX
cd ..
npm ci
npm run check
npx @vscode/vsce package --out autoit-lsp-go-0.1.0.vsix
```

---

## 致谢与许可证

本项目采用 [MIT License](./LICENSE) 开源。

内置的 AutoIt3 语法高亮定义、代码片段、图标以及静态函数/UDF/常量文档数据集衍生自 [loganch/AutoIt-VSCode](https://github.com/loganch/AutoIt-VSCode)（MIT License），详见 [NOTICE](./NOTICE)。
