# 完整配置与命令参考

**简体中文** | [English](./configuration.md)

[← 返回首页](../README.zh-CN.md) · [独立 LSP](./standalone-lsp.zh-CN.md) · **配置与命令** · [系统架构](./architecture.zh-CN.md) · [开发与测试](./development.zh-CN.md) · [更新日志](../CHANGELOG.zh-CN.md)

本文档列出 **AutoIt LSP (Go)** 提供的全部 **26 项 `autoit.*` 设置**、路径变量展开规则、全部 **16 个注册命令与快捷键**（含函数 CodeLens 与快捷断点命令）、**15 项交互式调试（`launch.json`）启动配置属性**，以及常见场景的配置示例。如果是在 VS Code 之外独立运行 `autoit-lsp` 二进制文件（如 Neovim、Helix、Emacs、Sublime Text、Zed 或自定义编辑器插件），请参阅 [独立 LSP 服务器与编辑器集成指南](./standalone-lsp.zh-CN.md) 了解服务端实际消费的 LSP JSON 配置结构及独立运行注意事项（例如路径变量需预先展开）。

> **多语言界面（i18n / l10n）**：扩展采用 VS Code 标准两层本地化资源（`package.nls*.json` 与 `l10n/bundle.l10n*.json`），设置项说明、命令名称、右键菜单、CodeLens 与运行时弹窗会自动跟随 VS Code 显示语言切换（内置英文默认与简体中文 `zh-cn`，并易于扩展更多语言）。

---

## 1. 路径变量展开规则

所有路径类配置项（`autoit.aiPath`、`autoit.wrapperPath`、`autoit.checkPath`、`autoit.helpPath`、`autoit.infoPath`、`autoit.kodaPath`、`autoit.includePaths`、`autoit.entryPoints`、`autoit.lsp.path`）均支持在字符串中使用以下变量：

| 变量 | 展开说明 |
| :--- | :--- |
| `${workspaceFolder}` | 当前活动编辑器所属的工作区根目录路径（无活动编辑器时取第一个工作区文件夹） |
| `${workspaceFolderBasename}` | 上述工作区根目录的文件夹名称 |
| `${home}` | 当前用户主目录（依次取 `os.homedir()`、`USERPROFILE`、`HOME`） |
| `${cwd}` | 当前进程工作目录 |
| `${env:VAR}` | 环境变量 `VAR` 的值（不存在时展开为空字符串） |

---

## 2. 配置项完整列表（共 26 项）

### 2.1 AutoIt3 工具链路径

| 配置项 | 类型 | 默认值 | 说明与行为 |
| :--- | :--- | :--- | :--- |
| `autoit.aiPath` | `string` | `"C:\\Program Files (x86)\\AutoIt3\\AutoIt3.exe"` | `AutoIt3.exe` 的完整路径，或直接填写 AutoIt3 安装目录（结尾带不带 `\` 均可）。若留空，或在 Windows 上默认路径不存在，扩展会自动查询注册表（`HKLM\SOFTWARE\AutoIt v3\AutoIt` / `WOW6432Node`）和常见安装目录。 |
| `autoit.wrapperPath` | `string` | `""` | `AutoIt3Wrapper.au3` 路径。留空时基于 `autoit.aiPath` 所在目录自动推导为 `SciTE\AutoIt3Wrapper\AutoIt3Wrapper.au3`。`编译`、`构建`、`Tidy` 与编辑器文档格式化依赖此文件（通常随 SciTE4AutoIt3 安装）。 |
| `autoit.checkPath` | `string` | `""` | `AU3Check.exe` 路径。留空时基于 `autoit.aiPath` 自动推导为同目录 `AU3Check.exe`；Go 语言服务器在 Windows 上也会通过注册表自动探测。 |
| `autoit.helpPath` | `string` | `""` | `AutoIt3Help.exe` 路径。留空时基于 `autoit.aiPath` 自动推导为同目录 `AutoIt3Help.exe`。 |
| `autoit.infoPath` | `string` | `""` | `Au3Info.exe` 路径。留空时基于 `autoit.aiPath` 自动推导为同目录 `Au3Info.exe`。 |
| `autoit.kodaPath` | `string` | `""` | Koda 窗体设计器（`FD.exe`）路径。留空时基于 `autoit.aiPath` 自动推导为 `SciTE\Koda\FD.exe`。 |

> **提示**：上述 5 个可选工具路径也支持填写目录路径（会自动拼接默认文件名）或相对路径（以 `./`、`../`、`.\`、`..\` 开头时相对工作区根目录解析，否则相对 AutoIt3 安装目录解析）。

### 2.2 `#include` 搜索与模块依赖

| 配置项 | 类型 | 默认值 | 说明与行为 |
| :--- | :--- | :--- | :--- |
| `autoit.includePaths` | `string[]` | `[]` | 额外的自定义 `#include` 搜索目录列表。支持变量展开；相对路径优先按工作区目录解析，不存在时回退到 AutoIt3 安装目录。实际搜索时会与 Windows 注册表 `HKCU\Software\AutoIt v3\AutoIt\Include` 及标准库 `Include` 目录合并去重（Go 服务端同时会自动在后台索引本机 AutoIt3 标准库 `Include\*.au3` 中的官方 UDF 与全局常量）。 |
| `autoit.entryPoints` | `string[]` | `[]` | 可选的主入口 `.au3` 脚本路径列表（支持变量展开及相对工作区路径）。当项目拆分为多个子模块且模块之间不直接互相 `#include`、而是由同一个主入口串联时，配置此项可帮助语言服务器精准识别兄弟模块间的函数、全局变量与 Map 键。未配置时服务器也会尝试自动沿反向 `#include` 链寻找顶层入口脚本。 |

### 2.3 语法检查与实时诊断

| 配置项 | 类型 | 默认值 | 说明与行为 |
| :--- | :--- | :--- | :--- |
| `autoit.enableDiagnostics` | `boolean` | `true` | 诊断功能总开关（包含 Windows 下的 `AU3Check.exe` 检查与内置解析器语法检查）。关闭后会立即取消所有运行中的检查并清空当前问题列表。 |
| `autoit.diagnostics.onType` | `boolean` | `true` | 是否在输入代码时执行防抖实时诊断（在 Windows 上通过隔离临时文件调用 `AU3Check.exe`；在非 Windows 或未找到 `AU3Check.exe` 时执行内置解析器语法检查）。关闭后仅在打开、保存、配置变更或依赖文件变更时触发诊断。 |
| `autoit.diagnostics.debounceMs` | `number` | `400` | 输入时实时诊断的防抖等待时间（毫秒，最小值 `100`，低于 `100` 会自动钳制为 `100`）。 |
| `autoit.diagnostics.maxConcurrent` | `number` | `2` | 允许同时运行的 `AU3Check.exe` 进程上限（范围 `1`–`8`，超出范围自动钳制）。 |

> **脚本指令兼容**：在 `.au3` 顶部写入 `#AutoIt3Wrapper_Run_AU3Check=n`（或 `no` / `0` / `false`）可跳过该文件的 `AU3Check` 检查；写入 `#AutoIt3Wrapper_AU3Check_Parameters=-d -w 1 ...` 时，服务端会自动解析白名单参数（`-q`、`-d`、`-w`、`-w-`、`-v`、`-U`、`-I`）传给 `AU3Check.exe`。

### 2.4 工作区索引与智能感知

| 配置项 | 类型 | 默认值 | 说明与行为 |
| :--- | :--- | :--- | :--- |
| `autoit.workspace.enableBackgroundIndex` | `boolean` | `true` | 是否在 Go LSP 服务器启动后于后台异步扫描工作区内的 `.au3` 文件，用于跨文件跳转、查找引用、全局符号搜索与重命名。 |
| `autoit.workspace.maxFiles` | `number` | `2000` | 后台扫描与文件监听事件最多索引的 `.au3` 文件数量（最小值 `0`）。设为 `0` 表示**不限制**文件数量；在超大仓库中调低此值可降低扫描与内存开销。 |
| `autoit.workspace.exclude` | `string[]` | `["**/node_modules/**", "**/.git/**", "**/BackUp/**", "**/_old*.au3", "**/dist/**", "**/build/**"]` | 工作区扫描、监听文件索引及关闭恢复时忽略的 Glob 路径模式列表。服务端同时会自动应用工作区根目录下的 `.gitignore` 规则，且始终忽略 `.a3x` 等非 `.au3` 文件。 |
| `autoit.definition.fallbackToWorkspace` | `boolean` | `true` | 当当前文件、正向 `#include` 依赖链与兄弟模块中均未找到目标符号时，是否回退到全局工作区符号表查找。**该选项同时影响“转到定义”和用户函数/变量的悬停文档（Hover）。** 若仍未在用户工程中命中，官方 UDF / 全局常量会自动定位到本机 `Include\*.au3` 源码（或离线回退至只读内置声明视图），原生内置函数与宏则定位到只读内置声明视图。 |
| `autoit.completion.autoInsertInclude` | `boolean` | `true` | 接受官方 UDF 函数或官方 `$` 全局常量补全项（覆盖本机 `Include\*.au3` 标准库与扩展离线内置常量）时，若当前文件及其正向 `#include` 依赖链均尚未包含所需头文件，自动插入对应的 `#include <...>` 语句（已有 `#include` 时接在末尾，否则自动跳过顶部文件注释、`#AutoIt3Wrapper`、`#RequireAdmin`、`#NoTrayIcon`、`#pragma` 等前导区块）。对于已手敲但未引入头文件的符号，也可按 `Ctrl+.` 执行 `Add #include <...>` 快速修复。 |

### 2.5 语言服务器、输出、调试与工作流

| 配置项 | 类型 | 默认值 | 说明与行为 |
| :--- | :--- | :--- | :--- |
| `autoit.lsp.path` | `string` | `""` | 自定义 `autoit-lsp.exe`（或非 Windows 下的 `autoit-lsp`）二进制路径，用于覆盖扩展内置的语言服务器。支持路径变量展开；修改此项后扩展会自动重启语言服务器。 |
| `autoit.lsp.logLevel` | `string` | `"info"` | Go LSP 服务器日志详细程度，可选值：`error`（仅错误）、`warn`（警告和错误）、`info`（常规信息）、`debug`（详细调试日志）。实时生效，日志位于输出面板的 `AutoIt LSP (Go)` 通道。 |
| `autoit.outputCodePage` | `string` | `"auto"` | 解码 AutoIt3 / `AU3Check` 子进程输出所用的字符编码。设为 `auto` 时，客户端自动检测 Windows 控制台代码页并用 `iconv-lite` 解码，Go 服务端优先识别 UTF-8/BOM 并在必要时调用 Windows ANSI 代码页（`GetACP`）解码；也可手动填写 `utf8`、`gbk`、`cp936`、`gb18030`、`big5`、`cp950`、`cp1252` 或数字代码页（如 `936`、`65001`）。 |
| `autoit.multiOutput` | `boolean` | `true` | 是否为每个正在运行的 AutoIt 脚本创建独立的输出面板（`AutoIt: <文件名>`）。设为 `false` 时所有脚本共用同一个 `AutoIt` 输出面板。 |
| `autoit.clearOutput` | `boolean` | `true` | 每次执行运行脚本或 AutoIt 工具命令前，是否先清空对应的输出面板。 |
| `autoit.consoleParams` | `string` | `""` | 执行“运行脚本”（`F5`）时额外传给脚本的命令行参数，支持用单引号或双引号包裹含空格的参数。当存在 `AutoIt3Wrapper.au3` 时经由 `/UserParams` 传递；无 Wrapper 时直接作为参数传给 `AutoIt3.exe`。 |
| `autoit.UDFCreator` | `string` | `"Your Name"` | 执行“插入函数注释头”（`Ctrl+Alt+H`）时自动填入 `Author` 字段的作者名。若留空或仅填空白字符，会自动回退到当前操作系统用户名（仍无法获取时回退为 `Your Name`）。 |
| `autoit.syncIncludePathsToRegistry` | `boolean` | `false` | **仅限 Windows**：启用后，每当 `autoit.includePaths` 发生变更时，将用户自定义 Include 目录同步写入 `HKCU\Software\AutoIt v3\AutoIt\Include`，以便 SciTE 或独立运行的 AutoIt 工具也能找到这些目录。 |
| `autoit.debug.enableCodeLens` | `boolean` | `true` | 是否在 `.au3` 文件的每个 `Func` / `Volatile Func` 定义上方显示内联的 **调试函数（`Debug Func`）** 与 **设断点（`Breakpoint` / `Remove Breakpoint`）** CodeLens 快捷操作；修改该设置或增删断点时会实时刷新。 |

---

## 3. 命令、快捷键与格式化

### 3.1 命令与默认快捷键（共 16 个注册命令）

| 命令 ID | 命令名称（中文 / 英文） | 默认快捷键 | 适用平台 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `autoit.runScript` | `AutoIt: 运行脚本` / `Run Script` | `F5`（无断点且未调试时） | Windows | 保存并运行当前脚本（优先使用 `AutoIt3Wrapper.au3`，无 Wrapper 时自动回退为直接调用 `AutoIt3.exe /ErrorStdOut`）。仅当 `!inDebugMode && !autoit.hasBreakpoints` 时响应 `F5` |
| `autoit.debugScript` | `AutoIt: 调试脚本` / `Debug Script` | 无（有断点时按 `F5` 自动启动调试） | Windows | 保存当前 `.au3` 脚本并通过内置 Go DAP 适配器（`autoit-lsp.exe --dap`）启动交互式调试会话；可在命令面板、编辑器右键菜单与编辑器右上角运行菜单中直接调用 |
| `autoit.debugFunction` | `AutoIt: 调试函数` / `Debug Function` | 无（点击函数上方 `Debug Func` CodeLens / 右键菜单 / 命令面板） | Windows | 直接调试单个 `Func`（跳过入口脚本顶层执行语句并在该函数第一条可执行语句处自动暂停）。从 CodeLens 调用时定位对应函数；从右键菜单或命令面板调用时自动识别光标所在函数，若光标不在函数内则弹出当前文件函数列表供选择；带参函数会弹窗提示输入 AutoIt 参数表达式（全部参数含默认值时自动预填），无参函数直接启动 |
| `autoit.toggleBreakpoint` | `AutoIt: 切换断点` / `Toggle Breakpoint` | 无（右键菜单 / 命令面板；VS Code 标准 `F9` 同样可用） | 跨平台 | 快速在当前活动 `.au3` 编辑器光标所在行添加或移除断点（`SourceBreakpoint`） |
| `autoit.addConditionalBreakpoint` | `AutoIt: 添加条件断点` / `Add Conditional Breakpoint` | 无（右键菜单 / 命令面板） | 跨平台 | 在当前行弹出输入框填写 AutoIt 条件表达式（如 `$i > 10`）并设置条件断点（若该行已有断点则自动预填旧条件并干净替换） |
| `autoit.build` | `AutoIt: 构建` / `Build` | `F7` | Windows | 通过 `AutoIt3Wrapper.au3 /NoStatus` 静默构建当前脚本（需要 SciTE4AutoIt3） |
| `autoit.compile` | `AutoIt: 编译` / `Compile` | `Ctrl+F7` | Windows | 打开 `AutoIt3Wrapper.au3 /ShowGui` 编译选项界面（需要 SciTE4AutoIt3） |
| `autoit.check` | `AutoIt: 语法检查 (AU3Check)` / `Check Syntax (AU3Check)` | `Ctrl+F5` | Windows | 对当前脚本执行完整语法检查并在输出面板展示结果（优先使用 Wrapper，无 Wrapper 时直接调用 `AU3Check.exe`） |
| `autoit.tidy` | `AutoIt: Tidy 格式化` / `Tidy` | `Ctrl+T` | Windows | 通过 `AutoIt3Wrapper.au3 /Tidy` 直接格式化当前已保存的脚本文件（需要 SciTE4AutoIt3） |
| `autoit.help` | `AutoIt: 帮助文档` / `Help` | `F1` | Windows | 打开 `AutoIt3Help.exe`，若光标位于函数/关键字上则直接定位到对应词条 |
| `autoit.au3Info` | `AutoIt: Au3Info 窗口信息工具` / `Au3Info` | `Ctrl+F6` | Windows | 启动独立的 `Au3Info.exe` 窗口信息探测工具 |
| `autoit.koda` | `AutoIt: Koda 窗体设计器` / `Koda Form Designer` | `Alt+M` | Windows | 启动独立的 Koda GUI 设计器（`FD.exe`） |
| `autoit.openInclude` | `AutoIt: 打开 Include 文件` / `Open Include File` | `Alt+I` | 跨平台 | 打开光标所在行的 `#include` 目标文件（也可直接 `Ctrl+单击` `#include` 路径链接） |
| `autoit.insertHeader` | `AutoIt: 插入函数注释头` / `Insert Function Header` | `Ctrl+Alt+H` | 跨平台 | 光标位于 `Func` / `Volatile Func` 定义行时，在上方自动生成标准 `#FUNCTION#`（或 `__` 开头函数的 `#INTERNAL_USE_ONLY#`）注释头，支持跨 `_` 续行的参数列表 |
| `autoit.killScript` | `AutoIt: 终止正在运行的脚本` / `Kill Running Script` | `Ctrl+Break` | 跨平台 | 终止当前脚本（或最近运行）的子进程；在 Windows 上会连同子进程树一并终止 |
| `autoit.restartServer` | `AutoIt: 重启 AutoIt Go LSP 服务器` / `Restart AutoIt Go LSP Server` | 无（命令面板调用） | 跨平台 | 停止并重新启动 Go 语言服务器，同时重新探测本地 AutoIt3 环境与配置 |

> **说明**：扩展还注册了一个仅由函数 CodeLens 内部调用的命令 `autoit.toggleFunctionBreakpoint`（用于点击 `设断点` / `取消断点` 时在函数体内首条可执行行切换断点），该命令刻意不加入命令面板以保持面板整洁。

### 3.2 智能 `F5` 上下文规则（`autoit.hasBreakpoints`）与函数 CodeLens

为了兼顾经典 SciTE 一键运行习惯与 VS Code 断点调试体验，扩展通过 `vscode.debug.onDidChangeBreakpoints` 实时维护自定义上下文键 `autoit.hasBreakpoints`，并将 `autoit.runScript` 的 `F5` 快捷键条件设为：

```text
editorTextFocus && editorLangId == autoit && !inDebugMode && !autoit.hasBreakpoints
```

实际按键行为如下：

1. **未设置任何断点且未在调试中**：按 `F5` 执行 `autoit.runScript`，直接运行脚本，零插桩开销。
2. **设置了任意断点（`autoit.hasBreakpoints == true`）**：`autoit.runScript` 自动让出 `F5`，由 VS Code 原生“启动调试”接管，自动调用 `type: "autoit"` 调试器。
3. **已处于调试会话中（`inDebugMode == true`）**：按 `F5` 执行 VS Code 默认的“继续（Continue）”。

同时，在开启 `autoit.debug.enableCodeLens`（默认 `true`）时，每个 `Func` 定义上方会自动出现两枚快捷操作：

- **`$(debug-alt) 调试函数`（`Debug Func`）**：直接以 `entryFunction` 模式调试该函数；如果函数有参数，会弹窗展示完整函数签名提示输入参数（例如 `1, "hello"`），若全部参数都有默认值则自动预填默认值，按回车即可启动；无参函数则直接开跑并在函数体内首条可执行行自动停下。
- **`$(debug-breakpoint) 设断点` / `$(debug-breakpoint-disabled) 取消断点`**：一键在该函数体内第一条可执行语句上打断点或移除断点，并与编辑器断点状态实时同步。

### 3.3 编辑器右键菜单、运行菜单与标准格式化

- **编辑器右键菜单**：在 `.au3` 编辑器中右键按分组清晰呈现：
  - 常规操作组（`autoit`）：**运行脚本**、**语法检查 (AU3Check)**、**Tidy 格式化**、**打开 Include 文件**、**插入函数注释头**。
  - 调试与断点组（`autoit_debug`）：**调试脚本**、**调试函数**、**切换断点**、**添加条件断点**。
- **编辑器右上角运行下拉菜单（`editor/title/run`）**：在 `.au3` 编辑器右上角提供**运行脚本**与**调试脚本**快捷入口。
- **标准编辑器语言与调试操作**：除上述 16 个扩展命令外，可直接通过 VS Code 标准快捷键使用**切换断点（`F9`）**、**转到定义（`F12`）**、**速览定义（`Alt+F12`）**、**查找所有引用（`Shift+F12`）**、**重命名符号（`F2`）**、**快速修复（`Ctrl+.`，如 `Add #include <...>`）**以及**转到文件中的符号（`Ctrl+Shift+O`）**。
- **VS Code 标准文档格式化（`Shift+Alt+F` / 保存时格式化）**：在 Windows 上检测到有效的 `AutoIt3.exe` 与 `AutoIt3Wrapper.au3` 时，扩展会自动注册文档格式化提供器，借助临时文件调用 Tidy 并以标准编辑器修改应用结果（支持撤销与未保存文件）。

---

## 4. 交互式调试配置参考（`launch.json`）

交互式调试由 `autoit-lsp.exe --dap` 提供，**仅支持 Windows 且需要本机安装 `AutoIt3.exe`**（在非 Windows 平台尝试调试时会弹出本地化提示并中止）。扩展声明了 `contributes.breakpoints`（`autoit`）与 `type: "autoit"` 调试器类型（仅支持 `request: "launch"`）。

### 4.1 零配置启动、单函数直调与默认回退

无需手动编写 `.vscode/launch.json` 即可开始调试：在任意已保存的 `.au3` 文件行号左侧点击打上断点后按 `F5`，点击函数上方的 **`调试函数`** CodeLens，或执行 **AutoIt: 调试脚本** / **AutoIt: 调试函数**，扩展会自动：

1. 自动保存处于未保存修改状态的 `.au3` 文件（若为未命名的 `untitled` 缓冲区则会提示先保存）。
2. 从当前已解析的扩展设置自动补齐 `aiPath`、`includePaths` 与 `outputCodePage`（若 `launch.json` 未显式指定）。
3. 将 `cwd` 默认设为入口脚本所在目录。

若在“运行和调试”面板点击“创建 `launch.json` 文件”并选择 **AutoIt3 调试器**，扩展会自动生成两套开箱即用的起始配置模板：**AutoIt: 调试当前脚本** 与 **AutoIt: 调试当前脚本（管理员）**。

### 4.2 `type: "autoit"` 启动属性完整列表（共 15 项）

`program`、`cwd`、`aiPath` 与 `includePaths` 均支持 VS Code 标准变量（如 `${file}`、`${fileDirname}`、`${workspaceFolder}`）以及第 1 节中的扩展路径变量（`${home}`、`${cwd}`、`${env:VAR}`）。

| 属性 | 类型 | 默认值 | 必填 | 说明与行为 |
| :--- | :--- | :--- | :---: | :--- |
| `program` | `string` | `"${file}"` | 是 | 要调试的入口 AutoIt3（`.au3`）脚本路径；相对路径会按当前工作区根目录解析。 |
| `args` | `string[]` | `[]` | 否 | 传递给被调试 AutoIt3 脚本的命令行参数数组（对应脚本内的 `$CmdLine` / `$CmdLineRaw`）。 |
| `entryFunction` | `string` | 无（空） | 否 | 可选的要直接调试的 AutoIt `Func` 函数名（大小写不敏感，优先在入口脚本查找，其次查找已插桩的用户 `#include` 文件）。设置后会跳过入口脚本顶层的执行语句与顶层控制流块（保留 `#include` 等指令、顶层变量声明、`Opt(...)`/`AutoItSetOption(...)` 与全部函数定义），以 `entryArgs` 调用该函数，在其第一条可执行语句处一次性自动暂停，并在返回后将返回值、`@error` 与 `@extended` 打印到调试控制台。 |
| `entryArgs` | `string` | 无（空） | 否 | 可选的传递给 `entryFunction` 的 AutoIt 参数表达式字符串，多个参数用逗号分隔（例如 `1, "hello"` 或 `@ScriptDir & "\test.txt", True`）；表达式中的 `@ScriptDir`、`@ScriptFullPath`、`@ScriptName` 也会自动重写为原脚本路径与名称。 |
| `cwd` | `string` | `"${fileDirname}"` | 否 | 被调试脚本的工作目录；留空时默认使用 `program` 所在目录。 |
| `aiPath` | `string` | 继承 `autoit.aiPath` | 否 | 可选的 `AutoIt3.exe` 路径或 AutoIt3 安装目录；留空时使用已解析的 `autoit.aiPath`（并支持 Windows 注册表自动探测）。 |
| `useX64` | `"auto" \| boolean` | `"auto"` | 否 | 选择启动 `AutoIt3.exe` 还是 `AutoIt3_x64.exe`：`"auto"` 自动遵循脚本中的 `#AutoIt3Wrapper_UseX64=y/n` 指令，`true` 强制 64 位，`false` 强制 32 位。 |
| `includePaths` | `string[]` | 继承 `autoit.includePaths` | 否 | 源码插桩遍历 `#include` 时额外搜索的目录列表；未显式设置时继承 `autoit.includePaths`。 |
| `stopOnEntry` | `boolean` | `false` | 否 | 设为 `true` 时，在脚本执行第一条可执行语句前自动暂停。 |
| `justMyCode` | `boolean` | `true` | 否 | 设为 `true` 时跳过对 AutoIt3 标准库 `Include\` 目录中头文件的源码插桩与单步步入，仅调试用户自己的代码；设为 `false` 可步入标准库 UDF 内部。 |
| `runAsAdmin` | `boolean` | `false` | 否 | 设为 `true` 时，通过 Win32 `ShellExecuteW("runas")` 直接以管理员权限启动影子脚本（会触发 Windows UAC 提权确认框）。 |
| `expectElevation` | `boolean` | `false` | 否 | 当初始进程在连接调试管道前立即退出（常见于 UAC 自我提权）时，保持调试会话并等待提权后的新进程连接。**当脚本（含其 `#include` 文件）中检测到 `#RequireAdmin` 时会自动启用，无需手动开启。** |
| `followElevation` | `boolean` | `true` | 否 | 跟踪脚本运行过程中动态调用的 `ShellExecute(..., "runas")` 与 `ShellExecuteWait(..., "runas")` 自我提权，自动将调试会话和已设断点无缝交接给提权后的高权限进程。 |
| `elevationTimeoutMs` | `number` | `60000` | 否 | 等待用户确认 UAC 提示框并让提权后的进程重连的最长时间（毫秒，最小值 `5000`）；超时或取消 UAC 后会干净结束调试会话并给出提示。 |
| `outputCodePage` | `string` | 继承 `autoit.outputCodePage` | 否 | 解码 `AutoIt3.exe` 标准输出/错误输出（如 `/ErrorStdOut` 语法或运行期错误）所用的字符编码（如 `auto`、`utf8`、`gbk`、`cp936`）；未设置时继承 `autoit.outputCodePage`。（注：脚本中的 `ConsoleWrite` / `ConsoleWriteError` 通过 Named Pipe 以纯 UTF-8 镜像，不受控制台代码页限制。） |

### 4.3 常见 `launch.json` 配置示例

#### 示例 A：调试当前打开的脚本（标准配置）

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

#### 示例 B：指定入口脚本、强制 64 位与自定义命令行参数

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

#### 示例 C：管理员权限直接启动（`runAsAdmin`）或 `#RequireAdmin` / 动态 UAC 提权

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

> **提示**：脚本顶部包含 `#RequireAdmin` 时，即使使用普通配置（不手动设 `runAsAdmin` 或 `expectElevation`），插桩器也会自动识别 `#RequireAdmin` 并开启提权等待交接；若脚本使用自定义逻辑在启动阶段自我提权，可显式设置 `"expectElevation": true`。

#### 示例 D：单函数调试（`entryFunction` + `entryArgs`）

适合反复调试某个核心计算或解析函数，而无需先跑完主脚本的 GUI 循环或初始化流程：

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

> **提示**：对于临时单次调试，无需写入 `launch.json`，直接点击编辑器中函数定义上方的 **`调试函数`** CodeLens（或右键选择 **AutoIt: 调试函数**）即可快速输入参数并启动。

---

## 5. 常见场景配置示例

### 5.1 便携版或非默认安装目录

```json
{
  "autoit.aiPath": "D:\\Tools\\AutoIt3",
  "autoit.includePaths": [
    "${workspaceFolder}\\include",
    "D:\\Shared\\AutoIt-UDFs"
  ]
}
```

### 5.2 模块化多文件项目（子模块互不直接 `#include`）

```json
{
  "autoit.entryPoints": [
    "${workspaceFolder}\\src\\main.au3"
  ],
  "autoit.UDFCreator": "你的名字"
}
```

### 5.3 超大型仓库降低后台占用 / 关闭边输边查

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

> **内存调优（`GOMEMLIMIT`）**：在 LSP 模式（`--stdio`）下，未设置 `GOMEMLIMIT` 时 `autoit-lsp` 会默认应用 `512 MiB` 的 Go 软内存上限。针对超大仓库或自定义内存预算，可在启动 VS Code 前通过环境变量 `GOMEMLIMIT` 覆盖（例如 `GOMEMLIMIT=1GiB` 或 `GOMEMLIMIT=off`）。

### 5.4 解决中文输出面板或诊断乱码

绝大多数简体中文 Windows 系统在默认 `"auto"` 模式下即可正常解码。如果运行旧脚本或自定义终端环境仍出现中文乱码，可手动指定编码：

```json
{
  "autoit.outputCodePage": "gbk"
}
```

如果脚本输出明确为 UTF-8，则可设为 `"utf8"`。

### 5.5 关闭函数上方的内联调试 CodeLens

如果更偏好极简的编辑器视图（仅通过行号栏、右键菜单或命令面板调试与设断点），可关闭内联函数 CodeLens：

```json
{
  "autoit.debug.enableCodeLens": false
}
```
