# AutoIt LSP (Go)

**简体中文** | [English](./README.md)

[![GitHub Release](https://img.shields.io/github/v/release/MIKU-N/AutoIt-LSP-Go)](https://github.com/MIKU-N/AutoIt-LSP-Go/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/MIKU-N/AutoIt-LSP-Go/build-vsix.yml?branch=main&label=CI)](https://github.com/MIKU-N/AutoIt-LSP-Go/actions/workflows/build-vsix.yml)
[![VS Code](https://img.shields.io/badge/VS%20Code-%5E1.107.0-007ACC)](https://code.visualstudio.com/)
[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Node.js](https://img.shields.io/badge/Node.js-26%20LTS-5FA04E?logo=nodedotjs&logoColor=white)](https://nodejs.org/)
[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-blue)](./LICENSE)

使用Go实现的 Autoit3 LSP 扩展，适用于vscode。把繁重的代码分析放进独立的 Go 可执行程序（`autoit-lsp.exe`）中执行，让大型 AutoIt3 项目也能保持流畅不卡顿，同时提供完整的智能补全、自动补 `#include`、跨文件与内置符号跳转、实时 `AU3Check` 查错、Windows 交互式断点调试（`--dap`）以及经典 AutoIt3 工具集成。

**快速导航：** [安装指南](#安装指南) | [快速上手](#快速上手) | [核心功能](#核心功能) | [平台支持](#平台支持) | [独立 LSP 服务器](#独立-lsp-服务器) | [常用配置](#常用配置) | [快捷键与命令](#快捷键与命令) | [常见问题](#常见问题) | [详细文档](#详细文档) | [许可证与致谢](#许可证与致谢)

---

## 安装指南

1. 前往 [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) 下载最新版本的 `autoit-lsp-go-<version>.vsix`。
2. 在 VS Code 中按 `Ctrl+Shift+X` 打开扩展面板 → 点击右上角 `...` → **从 VSIX 安装...**，选择下载的文件；或直接用命令行安装：

   ```bash
   code --install-extension autoit-lsp-go-0.2.3.vsix
   ```

3. 打开任意 `.au3` 文件即可自动按需启动，无需手动开启。

**独立服务器可执行文件（可选）：**

[GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) 同时直接附带独立的 `autoit-lsp` 裸可执行文件（无需解压），覆盖 Windows（`autoit-lsp-<version>-windows-{amd64,arm64}.exe`）、Linux（`autoit-lsp-<version>-linux-{amd64,arm64}`）与 macOS（`autoit-lsp-<version>-darwin-{amd64,arm64}`），并在 GitHub Release 说明正文内直接列出各文件的 SHA-256 校验值（`## Checksums (SHA-256)`）。如需单独以 LSP（`--stdio`）/ DAP（`--dap`）模式运行，或在非 Windows 平台通过 `autoit.lsp.path` 指定原生二进制，直接下载对应平台的可执行文件即可（Linux / macOS 下载后请执行 `chmod +x` 赋予执行权限）。快速了解请见 [独立 LSP 服务器](#独立-lsp-服务器)，在其他编辑器中配置或编写自定义插件请查阅 [独立 LSP 服务器与编辑器集成指南](./docs/standalone-lsp.zh-CN.md)。

**环境要求：**

- **VS Code**：`1.107.0` 及以上
- **[AutoIt3](https://www.autoitscript.com/site/autoit/downloads/)**：Windows 下自动识别默认安装目录与注册表路径
- **[SciTE4AutoIt3](https://www.autoitscript.com/site/autoit-script-editor/downloads/)**（可选，完整安装）：用于编译、构建、Tidy 格式化与 Koda 窗体设计器

---

## 快速上手

1. **安装 AutoIt3**（Windows 环境下）
2. **用 VS Code 打开 `.au3` 脚本**
3. **按 `F5` 直接运行脚本**；在行号左侧点红点、按 `F9` 或点 `Func` 上方的 **`设断点`** 打上断点后，按 **`F5`** 会自动启动交互式调试（Windows）；也可直接点函数上方的 **`调试函数`** 单独调试某一个函数
4. **把光标放到函数、常量或宏上按 `F12` 跳转定义**，或按 **`F1`** 查看 AutoIt3 官方帮助文档

如果 AutoIt3 安装在非默认目录，只需在设置中指定路径：

- 按 `Ctrl+,` 打开 VS Code 设置，搜索 `autoit.aiPath`
- 填入 `AutoIt3.exe` 的完整路径或 AutoIt3 安装目录即可

---

## 核心功能

### 大项目不卡顿的独立 Go 语言服务

打开 `.au3` 文件才按需启动，繁重的语法分析、工作区索引与引用计算全部由独立 Go 后台进程完成，不抢占 VS Code 界面线程；自动跳过备份目录和编译产物，大工程也不会启动即卡顿或狂转风扇。

### 全量提示、自动补 `#include` 与一键快速修复

- 内置三千多个原生函数、标准 UDF 与 WinAPIEx 的用法文档、参数实时高亮、宏、关键字、编译指令与 `Send()` 按键补全。
- **自动索引本机标准库 + 扩展离线官方常量**：后台自动扫描本机 AutoIt3 `Include\*.au3` 标准库头文件，同时内置常用官方常量（`GUIConstantsEx.au3`、`AutoItConstants.au3`、`ColorConstants.au3`、`ButtonConstants.au3`、`WindowsConstants.au3` 等），离线或非 Windows 环境也能直接补全。
- **智能位置自动插 `#include`**：补全任意官方 UDF 或全局常量（例如 `$GUI_EVENT_CLOSE`、`_ArrayDisplay`）时，如果还没引入对应头文件，会自动把 `#include <...>` 补到合适的位置——已有 `#include` 时接在后面，没有时自动跳过文件头注释、`#AutoIt3Wrapper` 区块、`#RequireAdmin`、`#NoTrayIcon`、`#pragma` 等顶部指令，不破坏文件结构。
- **`Ctrl+.` 快速修复**：如果已经手动敲好了官方常量或 UDF 却忘了写头文件，把光标放上去按 `Ctrl+.`，一键执行 **Add `#include <...>`** 自动补齐。

### 精准跳转、查引用与安全重命名

- **转到定义（`F12`）与速览定义（`Alt+F12`）**：
  - 点击或跳转 `#include` 路径、工程内函数与变量，以及同一主入口下的兄弟模块符号。
  - 对官方 UDF 和官方全局常量按 `F12`，即使当前文件还没写 `#include`，也能直接跳到本机 `Include\*.au3` 的真实源码定义行。
  - 对原生 C++ 内置函数（`MsgBox`、`StringSplit` 等）、原生宏（`@error`、`@ScriptDir` 等）以及离线环境下的官方符号，会打开内置的只读声明视图，直接查看签名、说明和官方在线文档链接。
- **区分作用域的查引用（`Shift+F12`）与重命名（`F2`）**：能分清函数局部变量和脚本全局变量，不会误改别的函数里碰巧同名的变量，也会拦住内置函数、宏和关键字。
- **中文与特殊语法友好**：面对大量中文注释/字符串、嵌套 `#cs ... #ce` 块注释和 `_` 跨行续行时，高亮、跳转与错误波浪线坐标依然精准。

### 符号大纲与代码折叠

- 支持当前文件大纲导航（`Ctrl+Shift+O`）和工作区全局符号搜索，清晰展示函数、参数、变量、常量、枚举、Map 及 `#Region` 区域。
- `#include` 路径可直接 `Ctrl+单击`（或按 `Alt+I`）打开，支持代码块、`#Region` 与 `#cs ... #ce` 注释折叠。

### 边写边查错，不用频繁保存

- 在 Windows 上打字时就会防抖调用原生 `AU3Check.exe` 实时检查（不弹黑框），并把红/黄波浪线精准画到出错的整个词上。
- 自动兼容 `#AutoIt3Wrapper_Run_AU3Check` 和 `#AutoIt3Wrapper_AU3Check_Parameters`，多文件错误互不串扰；在非 Windows 或未安装 `AU3Check.exe` 的环境下自动降级为内置语法检查。

### Map 键名智能补全

支持区分作用域与跨文件的 AutoIt Map 键名自动收集与补全：

```autoit
Local $mUser[]
$mUser.name = "John"
$mUser.age = 30

; 输入 $mUser. 即可看到键名补全：name, age
```

### 交互式断点调试（Windows）

内置基于 Go 的原生调试适配器（`autoit-lsp.exe --dap`），无需额外插件、也不占用 TCP 端口，直接在 VS Code 里像调试主流语言一样调试 AutoIt3 脚本：

- **函数上方一键调试与一键设断点（CodeLens）**：每个 `Func` 函数定义上方都会直接显示 **`调试函数`** 和 **`设断点`** / **`取消断点`** 两个内联按钮（可通过 `autoit.debug.enableCodeLens` 开关）。点一下 **`调试函数`**（或在右键菜单/命令面板执行 **AutoIt: 调试函数**，或在 `launch.json` 中配置 `entryFunction` / `entryArgs`），就能单独调试这一个函数——会自动跳过入口脚本顶层的业务执行代码（保留 `#include`、`Opt(...)`、顶层变量声明和所有函数定义），带参数的函数会弹窗让你填实参，启动后自动停在函数第一行可执行代码，结束时把返回值、`@error` 和 `@extended` 直接打印到调试控制台。
- **快捷打断点与单步控制**：除了点行号左侧和按 `F9`，还可以用函数上方的一键 **`设断点`** 按钮，或在右键菜单/命令面板执行 **AutoIt: 切换断点**、**AutoIt: 添加条件断点**；支持普通行断点、条件断点、命中次数断点和日志点（`{expr}`），以及单步跳过（`F10`）、单步步入（`F11`）、单步跳出（`Shift+F11`）、暂停与继续（`F5`）。
- **堆栈、变量查看与实时改值**：暂停时清晰展示调用堆栈、局部变量与全局变量（数组 Array 和 Map 可逐层展开），支持在监视（Watch）、鼠标悬停（Hover）与调试控制台（Debug Console）里直接计算表达式，还能现场修改变量值继续运行。
- **懂你习惯的智能 `F5`**：没打断点时按 `F5` 依然是零开销直接运行脚本；一旦打上任意断点，按 `F5` 自动启动断点调试；停在断点上再按 `F5` 就是继续执行。也可随时通过侧边栏“运行和调试”、编辑器右上角运行下拉菜单、右键菜单或命令面板的 **AutoIt: 调试脚本** / **AutoIt: 调试函数** 手动启动调试。
- **`#RequireAdmin` 与 UAC 提权无缝接管**：脚本写了 `#RequireAdmin`、配置了管理员模式启动，或者运行中调用 `ShellExecute(..., "runas")` 自我提权时，调试会话不会断线——点完 UAC 确认框后自动接管提权后的新进程，断点、单步、变量查看和 `ConsoleWrite` 输出全程不断线，停止调试时会先协作通知提权进程自行退出。

全部 15 项 `launch.json` 调试配置与常见模板请看 [完整配置与命令手册](./docs/configuration.zh-CN.md)，源码插桩、单函数调试、Named Pipe 通信与提权交接原理请看 [系统架构与技术实现](./docs/architecture.zh-CN.md)。

### 经典 AutoIt 工具顺手调用

- 直接在 VS Code 里运行脚本（无断点时按 `F5`）、调试脚本或单个函数（**AutoIt: 调试脚本**、**AutoIt: 调试函数**、函数上方 `调试函数` 按钮，或打断点后按 `F5`）、终止运行中的脚本及其子进程（`Ctrl+Break`）、语法检查（`Ctrl+F5`）、构建（`F7`）和编译（`Ctrl+F7`）。
- 支持 Tidy 格式化（`Ctrl+T`）以及 VS Code 标准“格式化文档”（`Shift+Alt+F` / 保存时格式化）。
- 一键调用 AutoIt3 帮助文档（`F1`）、Au3Info（`Ctrl+F6`）、Koda 窗体设计器（`Alt+M`）、打开 Include 文件（`Alt+I`）和插入标准 `#FUNCTION#` 函数注释头（`Ctrl+Alt+H`）。
- 每个脚本独立输出面板，自动适配 Windows 控制台编码，中文输出不乱码。

### i18n 多语言支持

设置项说明、命令名称、右键菜单、状态栏消息及运行时弹窗提示都会自动跟随 VS Code 显示语言切换；遵循标准 VS Code i18n/l10n 机制（`package.nls*.json` 与 `l10n/`），方便扩展更多语言。

---

## 平台支持

| 功能 | Windows | macOS / Linux |
| :--- | :---: | :---: |
| 语法高亮与代码片段 | ✓ | ✓ |
| 智能补全、自动 `#include` 与快速修复 | ✓ | ✓ |
| 转到定义、查找引用与安全重命名 | ✓ | ✓ |
| 符号导航、代码折叠与 `#include` 链接 | ✓ | ✓ |
| 内置语法检查 | ✓ | ✓ |
| **实时 `AU3Check` 诊断** | ✓ | **仅 Windows** |
| **交互式断点调试（需本机 `AutoIt3.exe`）** | ✓ | **仅 Windows** |
| **运行 / 编译 / 构建脚本** | ✓ | **仅 Windows** |
| **Tidy 格式化与 AutoIt 工具** | ✓ | **仅 Windows** |

> **说明**：AutoIt3 本身是 Windows 自动化语言。编辑与代码智能分析支持全平台，交互式断点调试（需本机 `AutoIt3.exe`）、脚本运行、`AU3Check`、Tidy 与原生工具需在 Windows 下使用。

---

## 独立 LSP 服务器

不使用 VS Code？你可以将 **`autoit-lsp`** 作为独立的 AutoIt3 语言服务器（LSP 3.17），直接接入任何支持 LSP 协议的编辑器——例如 **Neovim**、**Helix**、**Emacs**、**Sublime Text** 或 **Zed**——也可以基于它快速封装自己的编辑器插件。

- **零 VS Code / Node.js 依赖**：单个静态编译的 Go 可执行文件（`CGO_ENABLED=0`），内置 AutoIt3 离线文档数据库与 DAP 调试运行时，下载即可运行。
- **全平台裸可执行文件直下**：在 [GitHub Releases](https://github.com/MIKU-N/AutoIt-LSP-Go/releases) 直接提供 Windows、Linux 与 macOS（`amd64` / `arm64`）裸二进制文件及内联 SHA-256 校验值，无需解压；也可使用 Go `1.27+` 从源码构建。
- **开箱即用的标准 stdio LSP**：针对 `.au3` 文件（语言标识 `autoit`）启动 `autoit-lsp`（或 `autoit-lsp --stdio`），即可获得智能补全与自动 `#include`、悬停文档、参数签名、转到定义、查找引用、安全重命名、文档/工作区符号、代码折叠、`#include` 跳转链接、`Add #include` 快速修复及语法诊断（Windows 支持实时 `AU3Check.exe`，跨平台内置语法检查）。
- **轻松编写第三方编辑器插件**：通过标准 LSP `initializationOptions` 或 `workspace/didChangeConfiguration`（`{ "autoit": { ... } }`）下发配置；按需接入 `autoit/virtualDocument` 自定义请求以支持内置函数与宏的只读跳转（`autoit-builtin:///builtins.au3`）；通过 `--dap` 启用 Windows 交互式调试；还可直接复用仓库中 MIT 许可的 TextMate 语法高亮（`syntaxes/`）与代码片段（`snippets/`）。

> **完整指南**：获取下载与 SHA-256 校验步骤、命令行参数、LSP 能力清单、JSON 配置项、Neovim / Helix / Emacs / Sublime Text / Zed 及通用 LSP 客户端开箱配置示例，以及第三方插件开发清单，请参阅 **[独立 LSP 服务器与编辑器集成指南](./docs/standalone-lsp.zh-CN.md)**。

---

## 常用配置

如果 AutoIt3 安装在 Windows 默认目录，安装完即可开箱即用。按 `Ctrl+,` 搜索 `autoit` 即可查看全部配置说明，最常调整的几项如下：

| 配置项 | 说明 | 默认值 |
| :--- | :--- | :--- |
| `autoit.aiPath` | `AutoIt3.exe` 路径或 AutoIt3 安装目录 | `C:\Program Files (x86)\AutoIt3\AutoIt3.exe` |
| `autoit.includePaths` | 额外的自定义 `#include` 搜索目录 | `[]` |
| `autoit.entryPoints` | 多模块项目的主入口 `.au3` 脚本路径 | `[]` |
| `autoit.diagnostics.onType` | 是否边打字边运行防抖实时诊断 | `true` |
| `autoit.completion.autoInsertInclude` | 补全官方 UDF/常量时自动插入缺失的 `#include <...>` | `true` |
| `autoit.debug.enableCodeLens` | 在 `Func` 函数定义上方显示“调试函数”和“设断点” CodeLens 按钮 | `true` |
| `autoit.outputCodePage` | 输出解码编码（`auto`、`utf8`、`gbk` 等） | `"auto"` |

常用 `settings.json` 示例：

```jsonc
{
  // AutoIt3 安装在非默认位置时，填 AutoIt3.exe 或安装目录即可
  "autoit.aiPath": "D:\\Tools\\AutoIt3",

  // 额外的自定义 #include 搜索目录（支持 ${workspaceFolder}、${home}）
  "autoit.includePaths": ["${workspaceFolder}\\include"],

  // 多模块项目里，指定主入口脚本可以让兄弟模块之间准确跳转和补全
  "autoit.entryPoints": ["${workspaceFolder}\\main.au3"],

  // 如果不想边打字边跑实时查错，可改为 false（仅在保存时检查）
  "autoit.diagnostics.onType": true
}
```

全部 **26 项 `autoit.*` 配置**、**15 项 `launch.json` 调试属性**、路径变量与常见场景示例，请查看 [完整配置与命令手册](./docs/configuration.zh-CN.md)。

---

## 快捷键与命令

### 脚本运行、调试与构建

| 快捷键 | 功能 | 平台 |
| :--- | :--- | :--- |
| `F5` | 智能运行/调试：无断点直接运行 / 有断点自动启动调试 / 暂停时继续 | Windows |
| 命令面板 / 右上角运行菜单 / 右键菜单 | `AutoIt: 调试脚本` | Windows |
| CodeLens / 右键菜单 / 命令面板 | `AutoIt: 调试函数`（单独调试某个 `Func`，支持输入参数） | Windows |
| `F9` / CodeLens / 右键菜单 / 命令面板 | `AutoIt: 切换断点` / `AutoIt: 添加条件断点` | 跨平台 |
| `Ctrl+Break` | 终止正在运行的脚本 | 跨平台 |
| `Ctrl+F5` | 语法检查 (`AU3Check`) | Windows |
| `F7` | 构建（`AutoIt3Wrapper`） | Windows |
| `Ctrl+F7` | 编译（`AutoIt3Wrapper`） | Windows |

> **提示**：进入调试后，VS Code 标准调试快捷键 `F9`（切换断点）、`F10`（单步跳过）、`F11`（单步步入）、`Shift+F11`（单步跳出）、`F6`（暂停）、`Shift+F5`（停止）均可直接使用。

### 导航、编辑与格式化

| 快捷键 | 功能 | 平台 |
| :--- | :--- | :--- |
| `F12` | 转到定义（项目符号、`Include\*.au3` 源码或内置声明视图） | 跨平台 |
| `Alt+F12` | 速览定义 | 跨平台 |
| `Shift+F12` | 查找所有引用 | 跨平台 |
| `F2` | 重命名符号 | 跨平台 |
| `Ctrl+.` | 快速修复（`Add #include <...>`） | 跨平台 |
| `Ctrl+Shift+O` | 转到文件中的符号 | 跨平台 |
| `Alt+I` | 打开 Include 文件（也可直接 `Ctrl+单击` 路径） | 跨平台 |
| `Ctrl+T` | Tidy 格式化 | Windows |
| `Shift+Alt+F` | 格式化文档（VS Code 标准，底层调用 Tidy） | Windows |
| `Ctrl+Alt+H` | 插入函数注释头 | 跨平台 |

### AutoIt 工具与语言服务

| 快捷键 | 功能 | 平台 |
| :--- | :--- | :--- |
| `F1` | 打开 AutoIt3 帮助文档 | Windows |
| `Ctrl+F6` | 启动 Au3Info 窗口信息工具 | Windows |
| `Alt+M` | 启动 Koda 窗体设计器 | Windows |
| 命令面板（`Ctrl+Shift+P`） | `AutoIt: 重启 AutoIt Go LSP 服务器` | 跨平台 |

---

## 常见问题

### 提示找不到 `AutoIt3.exe`

在设置中配置 `autoit.aiPath` 指向你的 `AutoIt3.exe` 或安装目录：

```json
{
  "autoit.aiPath": "C:\\Program Files (x86)\\AutoIt3\\AutoIt3.exe"
}
```

### 编译、构建、Tidy 或 Koda 无法使用

这些功能依赖完整安装的 [SciTE4AutoIt3](https://www.autoitscript.com/site/autoit-script-editor/downloads/)（提供 `AutoIt3Wrapper.au3` 与 `Koda`）。安装后即可自动识别，也可手动配置 `autoit.wrapperPath` / `autoit.kodaPath`。

### 实时语法检查没有出现

请确认当前处于 Windows 环境、`AutoIt3.exe` 同目录存在 `AU3Check.exe`（或已设置 `autoit.checkPath`），且 `autoit.enableDiagnostics` 与 `autoit.diagnostics.onType` 均为开启状态。

### 输出面板中文乱码

默认的 `"auto"` 模式会自动适配 Windows 控制台代码页；如遇特殊脚本输出乱码，可手动将 `autoit.outputCodePage` 设为 `"gbk"` 或 `"utf8"`。

### 自定义 UDF 或兄弟模块无法跳转

将自定义 UDF 目录加入 `autoit.includePaths`；如果多个子模块没有直接互相 `#include`、而是由同一个主入口串联，将主入口路径加入 `autoit.entryPoints` 即可。

### UAC 提权调试超时，或提权脚本卡死时无法强杀

调试带 `#RequireAdmin`、`"runAsAdmin": true` 或 `ShellExecute(..., "runas")` 的脚本时，请在 `elevationTimeoutMs`（默认 `60000` 毫秒）内确认 UAC 提示框。点击停止调试时，调试器会优先通过命名管道发送协作退出指令；如果提权后的脚本正卡在阻塞式系统调用里无响应，受 Windows UAC 权限边界限制，普通权限的 VS Code 无法强杀高权限进程，此时请在管理员终端或任务管理器中手动结束对应的 `AutoIt3.exe`。

---

## 详细文档

完整配置清单、内部技术设计与源码构建指南已整理到 `docs/` 目录：

- [独立 LSP 服务器与编辑器集成指南（docs/standalone-lsp.zh-CN.md）](./docs/standalone-lsp.zh-CN.md) — 在 Neovim、Helix、Emacs、Sublime Text、Zed 或任意 LSP 客户端中独立使用 `autoit-lsp`，以及自定义编辑器插件开发指南
- [完整配置与命令手册（docs/configuration.zh-CN.md）](./docs/configuration.zh-CN.md) — 全部 26 个 `autoit.*` 配置项、全部 15 个 `launch.json` 调试属性、路径变量规则、全部 16 个命令与常见配置场景
- [系统架构与技术实现（docs/architecture.zh-CN.md）](./docs/architecture.zh-CN.md) — 双进程架构、词法/容错解析、标准库与工作区索引、内置虚拟声明文档、实时 `AU3Check` 以及 `--dap` 交互式调试器原理（含单函数调试）
- [本地开发、构建与测试（docs/development.zh-CN.md）](./docs/development.zh-CN.md) — Go + Node 本地构建、单元测试与 Windows VSIX E2E 测试、`--dap` 调试测试与 CI 冒烟测试、国际化/添加新语言、刷新内置文档与 CI/CD 说明
- [更新日志（CHANGELOG.zh-CN.md）](./CHANGELOG.zh-CN.md) — 各版本变更记录
- [问题反馈 / 建议](https://github.com/MIKU-N/AutoIt-LSP-Go/issues)

---

## 许可证与致谢

### 许可证（`MITNC-1.0`）

本项目原创代码与文档（`Copyright (c) 2026 Rain (MIKU-N)`）采用 [**MIT + NO CLAUDE License (MITNC-1.0)**](./LICENSE)（自定义 SPDX 标识：`LicenseRef-MITNC-1.0`，[标准全文](https://github.com/the-shop/mitnc/blob/main/LICENSE)）。

- 对普通个人、开发者与企业而言，条款与熟悉的 MIT 许可证基本一致——可以自由使用、复制、修改、分发和用于商业项目。
- 唯一额外限制是**明确排除 Anthropic, PBC** 及其关联方、代理人员、爬虫、训练/评测管线、产品及内部研究模型（禁止其以任何形式访问、抓取、训练或使用本仓库原创内容，并明示保留文本与数据挖掘 TDM 权利）。
- 因包含针对特定实体的排除条款，`MITNC-1.0` 属于基于 MIT 衍生的**源代码可用（Source-Available）**自定义许可证，而非 OSI 认证的传统开源许可证。

### 第三方致谢与许可边界

`MITNC-1.0` 仅适用于 `AutoIt-LSP-Go` 的原创代码与文档，不会变更任何第三方资源或上游依赖的原始许可：

- 内置的 AutoIt3 语法高亮定义（`syntaxes/`）、代码片段（`snippets/`）、扩展图标（`img/ai_icon.png`）以及原生函数/UDF/常量静态文档数据衍生自 [loganch/AutoIt-VSCode](https://github.com/loganch/AutoIt-VSCode)（`Copyright (c) 2018 Logan Hampton`），仍按原 **MIT License** 许可。
- 所使用的外部 Go / Node.js 开源依赖均继续遵循其各自的上游开源许可证。

完整第三方声明与许可边界请参见 [NOTICE](./NOTICE)。

---

**快速导航：** [安装指南](#安装指南) | [快速上手](#快速上手) | [核心功能](#核心功能) | [平台支持](#平台支持) | [独立 LSP 服务器](#独立-lsp-服务器) | [常用配置](#常用配置) | [快捷键与命令](#快捷键与命令) | [常见问题](#常见问题) | [详细文档](#详细文档) | [许可证与致谢](#许可证与致谢)
