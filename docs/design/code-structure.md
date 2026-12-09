# Cago 代码结构

| 项目 | 内容 |
|---|---|
| 状态 | 草案（Draft） |
| 最后更新 | 2026-12-08 |

本文档描述 Cago 的代码分层、包划分、依赖规则、事件和测试策略。功能与技术方案见 [architecture.md](architecture.md)。

---

## 1. 原则

### 1.1 只为已存在的需求建立抽象

接口只在有两个以上的实现时才定义；测试中的替身算作一个实现。不为尚未实现的功能预留接口、参数或配置项。

这与 Go 官方代码评审规范的要求一致 [1]：

- 接口定义在**使用方**的包中，而不是实现方的包中。实现方返回具体类型。
- 不要在实现方为了"方便 mock"而定义接口，应当设计成可以直接用真实实现进行测试的 API。
- 不要在使用之前定义接口：没有实际的使用场景，就无法判断接口是否必要，也无法判断它应该包含哪些方法。

可扩展性依靠的是**职责清晰的包划分和单向依赖**，而不是提前定义的接口。例如，QEMU 相关的代码全部集中在 `qemu` 包中；以后需要接入其他后端时，由使用方根据实际需要提取接口，改动只发生在使用方和新增的包中。

### 1.2 深模块

每个包对外提供尽量少的类型和函数，把复杂性留在包内部。调用方需要了解的内容（类型、函数、约束、错误情况）越少越好。

判断一个包是否有存在的必要，可以设想把它删掉：如果它的逻辑会分散到多个调用方中重复出现，这个包就是有价值的；如果删掉之后什么都不会重复，它只是一层转发，应当合并到调用方。

### 1.3 单向依赖

依赖只能从外层指向内层（见 §3）。界面层（TUI、CLI）不包含业务逻辑，业务逻辑也不依赖界面层。依赖规则由自动化测试检查（见 §3.3），不依赖人工审查。

### 1.4 替身只用于真正的外部边界

测试优先使用真实实现。Cago 自己的代码在测试中一律使用真实实现，只有无法在快速测试中运行的外部系统才使用替身。当前的替身是**虚拟机**（QEMU 及其中运行的 Linux），以及 `agent` 在 `synctest` 测试中创建 host 钩子进程的函数，见 §2.2。

替身的行为可能逐渐偏离真实实现（漂移），因此虚拟机替身由契约测试约束（见 §6.5）；host 钩子进程的替身由不使用 `synctest` 的真实进程测试和端到端测试约束（见 [hooks.md](hooks.md) §10）。

---

## 2. 包划分

```
cmd/cago/              程序入口：读取环境、组装各个包，不包含逻辑
internal/
  vm/                  领域：虚拟机名称、规格、状态机、事件、路径映射、命令转义
  app/                 用例：列出、创建、修改、删除、启动、停止、进入、执行命令
  tui/                 TUI（Bubble Tea）
  cli/                 命令行参数解析与执行
  api/                 CLI 与 agent 之间的协议：消息类型、客户端、服务端
  agent/               agent 进程：管理一个虚拟机的完整生命周期
    agenttest/         虚拟机替身与虚拟机契约测试
  store/               数据目录：配置、状态文件的读写与布局
  image/               基础镜像：下载、校验、缓存
  seed/                cloud-init 数据：生成 user-data 等文件和 cidata.iso
  qemu/                QEMU 虚拟机：命令行组装、进程管理、QMP、qemu-img、与网络栈的连接
  netstack/            虚拟机网络：对 gvisor-tap-vsock 的封装
  guestssh/            SSH 客户端：交互式会话、命令执行、PTY、窗口大小同步、退出码
  mount/               目录挂载：SFTP 服务与 reverse-sshfs
  platform/            平台相关实现：Job Object、命名管道、ACL、脱离终端的进程、显示语言
  l10n/                界面文本的翻译：语言选择、消息渲染、可翻译的错误、翻译文件
  systemtest/          跨包的流程测试（只包含测试代码）
  archtest/            依赖规则与禁止调用的检查（只包含测试代码）
e2e/                   端到端测试（构建标签 e2e）
```

### 2.1 各包的职责

| 包 | 职责 | 对外提供（示意） |
|---|---|---|
| `vm` | 纯逻辑，不进行任何 I/O。名称校验、规格校验与默认值、状态机、事件类型、宿主机路径到虚拟机路径的映射、命令参数的 POSIX 转义、退出码约定、钩子的定义与校验 | `ParseName`、`Spec`、`State`、`Event`、`GuestPath`、`ShellQuote`、`Hooks` |
| `app` | 实现用例，是 CLI 和 TUI 唯一调用的业务入口。负责把各个包组合成完整的操作 | `Service`（`List`、`Create`、`Update`、`Delete`、`Start`、`Stop`、`Enter`、`Exec`、`Watch`） |
| `tui` | 只负责界面状态和渲染，通过 `app` 执行所有操作 | `New(...)` 返回 Bubble Tea 程序 |
| `cli` | 解析命令行参数，调用 `app` 或启动 `tui`，把结果转换为退出码 | `Run(args, stdio) int` |
| `api` | CLI 与 agent 之间的消息格式（命名管道上的 HTTP + JSON）。同时提供客户端和服务端，保证两端使用同一份定义 | `NewClient`、`NewHandler`、`Backend` |
| `agent` | agent 进程的主体：启动虚拟机，等待就绪，执行钩子，处理挂载和 SSH 连接请求，驱动状态机并发出事件 | `Run(ctx, Config) error`；使用方接口 `Machine` |
| `store` | `~/.cago` 的目录布局，配置与状态文件的原子写入、格式迁移，钩子配置的读取与首次启动标记。文件锁需要系统 API，由 `platform` 提供 | `Store`（`Create`、`List`、`Load`、`Save`、`Delete`、`VMPaths`、`SaveState`、`LoadState`、`LoadHooks`） |
| `image` | 下载基础镜像，支持断点续传，校验 sha512，管理缓存 | `Cache.Ensure(ctx) (path, error)` |
| `seed` | 根据输入生成 cloud-init 的各个文件和 ISO 镜像 | `Build(Config) ([]byte, error)` |
| `qemu` | 组装 QEMU 命令行，启动和停止进程，QMP 通信，调用 `qemu-img` 创建磁盘，把 QEMU 连接到网络栈 | `Machine`（`Start`、`Stop`、`Wait`、`DialGuest`）、`CreateDisk` |
| `netstack` | 创建虚拟机网络，服务 QEMU 的连接，在进程内连接虚拟机端口，过滤转发的目标地址 | `Network`（`GuestMAC`、`ServeQEMU`、`DialGuest`、`Close`） |
| `guestssh` | 建立 SSH 会话：交互式 Shell 与命令执行，终端 raw 模式、PTY、窗口大小同步、退出状态 | `Shell`、`Exec` |
| `mount` | 带根目录限制的 SFTP 服务，以及通过 SSH 在虚拟机内启动 sshfs | `Ensure(ctx, conn, hostDir, guestDir)` |
| `platform` | 封装 Windows 系统 API。只有这个包和 `qemu` 包使用构建标签 | `ListenPipe`、`DialPipe`、`SpawnDetached`、`JobObject`、`UILanguages` |
| `l10n` | 选择界面语言，按所选语言渲染消息，提供可翻译的错误；内嵌翻译文件。不进行 I/O，不读取环境变量，语言偏好由 `cmd/cago` 传入（见 §7） | `New`、`Localizer`（`Text`、`Plural`、`Error`）、`NewError`、`Wrap` |

上表中的类型和函数名只是示意，实际名称在实现时根据测试确定。

### 2.2 接口与替身

按照 §1.1 和 §1.4 的原则，当前只在两处定义接口：

| 接口 | 定义在 | 实现 1（生产） | 实现 2（测试） |
|---|---|---|---|
| `Machine`：启动、停止、等待退出、连接虚拟机端口 | `agent` | `qemu.Machine` | `agenttest` 中的虚拟机替身 |
| 协议的服务端后端：查询状态、确保挂载、连接 SSH、停止、订阅事件 | `api` | `agent` | `api` 测试中的后端替身 |

虚拟机替身不返回预设值，而是在进程内运行一个真实的 SSH 服务器（`golang.org/x/crypto/ssh`），通过内存连接与 agent 通信。agent 对替身的操作（建立连接、打开会话、执行命令、读取退出状态）与对真实虚拟机完全相同。

`api` 的后端替身只用于测试协议本身（编码、错误映射、连接升级、事件流）。agent 是否正确实现这些操作，由 `agent` 自己的测试和 `systemtest` 中的真实 agent 验证，因此这个替身不会掩盖 agent 的行为。

其他依赖在测试中都使用真实实现：

| 依赖 | 测试中的做法 |
|---|---|
| TUI → `app` | 使用真实的 `app`。大部分 TUI 测试直接向 `Update` 发送消息，不需要 `app` |
| `app` → agent | 在测试进程内以 goroutine 运行真实的 agent，通过内存连接与 `app` 通信。与生产环境的唯一区别是 agent 是否运行在独立进程中，这一点通过向 `app` 传入"如何启动 agent"的函数实现 |
| `store` | 使用 `t.TempDir()` 作为数据目录 |
| `image` | HTTP 客户端连接到内存中的处理函数，不监听端口 |
| `api` | 客户端与服务端通过内存连接直接相连 |
| `guestssh`、`mount` | 连接进程内的 SSH 服务器；挂载根目录使用 `t.TempDir()` |
| `agent` → host 钩子进程 | agent 的大部分测试在 `synctest` 中运行，无法等待真实进程，因此创建 host 钩子进程的函数在这些测试中替换为进程内的实现（与挂载的启动函数相同，是 `agent` 包内的未导出字段，不定义接口）。真实的进程创建由 `agent` 中不使用 `synctest` 的测试（以测试程序自身作为钩子程序）和端到端测试覆盖，见 [hooks.md](hooks.md) §10 |
| 时间 | 使用 `testing/synctest` 的假时钟（见 §6.3），业务代码直接使用 `time` 包，不注入时钟 |

---

## 3. 依赖规则

### 3.1 分层

```
入口       cmd/cago                      读取环境、组装所有包
              │
界面       cli ──▶ tui                   只做输入输出与界面状态
              │      │
用例          └─▶ app ◀┘                 CLI 与 TUI 唯一的业务入口
                     │
进程                 │        agent       独立进程，与 app 之间只通过 api 通信
                     │          │
适配器     store  image  seed  api  qemu  netstack  guestssh  mount  platform
                     │
领域                 vm    l10n          所有包都可以依赖；vm 只依赖标准库和 l10n
```

箭头表示"依赖"。`app` 与 `agent` 运行在不同的进程中，彼此不直接导入，只共同依赖 `api` 中的协议定义。

### 3.2 允许的依赖

| 包 | 可以依赖 | 不可以依赖 |
|---|---|---|
| `vm` | 标准库、`l10n`；生产代码还可以依赖 `github.com/nicksnyder/go-i18n/v2/i18n`，用于声明消息（见 §7.2） | 项目内的其他包、其他第三方库 |
| `l10n` | 第三方库（`go-i18n`、`golang.org/x/text`、TOML 解析） | 项目内的所有包 |
| `store`、`image`、`seed`、`netstack`、`guestssh`、`mount`、`platform` | `vm`、第三方库 | 除 `vm` 外的项目内包 |
| `qemu` | `vm`、`netstack`、`platform` | 其他项目内包 |
| `api` | `vm` | 除 `vm` 外的项目内包 |
| `agent` | `vm`、`api`、`qemu`、`mount`、`guestssh`、`store`、`platform`；测试代码还可以依赖 `agent/agenttest` | `app`、`tui`、`cli` |
| `agent/agenttest` | `vm`、`agent`；测试代码还可以依赖 `mount`、`guestssh`，用真实的挂载和 SSH 客户端代码驱动替身，避免复制它们发出的命令 | 其他项目内包 |
| `app` | `vm`、`api`、`store`、`image`、`seed`、`qemu`（仅 `CreateDisk`）、`guestssh`、`platform`；测试代码还可以依赖 `agent`、`agent/agenttest`，在测试进程内运行真实的 agent | `tui`、`cli`；生产代码不可以依赖 `agent` |
| `tui` | `vm`、`app` | 其他项目内包 |
| `cli` | `vm`、`app`、`tui` | 其他项目内包 |
| `cmd/cago`、`internal/systemtest`、`e2e`（含各自的子目录） | 全部 | — |
| `internal/archtest` | 标准库 | 项目内的所有包 |

除 `archtest` 外，所有包都可以依赖 `l10n`，以便在产生文本的位置声明消息；上表"不可以依赖"一栏不包括 `l10n`。

适配器包之间原则上互不依赖，确有需要时在本表中显式列出。`vm` 不能使用 cgo（`import "C"`）。

### 3.3 自动检查

`internal/archtest` 在 `go test ./...` 中运行，检查两类规则，违反时测试失败：

1. **依赖规则**：遍历仓库源码，用 `go/parser` 解析每个文件的导入，与 §3.2 比较。不调用 `go list` 等外部程序，以满足快速测试不启动外部进程的要求。
2. **禁止的调用**：解析源码，检查以下调用是否出现在不允许的位置。

| 规则 | 防止的问题 |
|---|---|
| 读取环境变量和用户目录的函数（`os.Getenv`、`os.LookupEnv`、`os.Environ`、`os.ExpandEnv`、`syscall.Getenv`、`syscall.Environ`、`os.UserHomeDir`、`os.UserCacheDir`、`os.UserConfigDir`）只允许在 `cmd/cago` 和 `e2e` 中调用 | 测试意外读写真实的 `~/.cago`；包依赖隐藏的全局状态 |
| 测试代码中禁止 `time.Sleep`，应使用 `synctest`（`synctest.Sleep`、`synctest.Wait`）或等待具体事件 | 依赖真实时间等待 |
| 测试代码中禁止修改环境变量（`os.Setenv`、`os.Unsetenv`、`os.Clearenv`、`syscall.Setenv`、`syscall.Unsetenv`）和自行创建临时文件（`os.MkdirTemp`、`os.CreateTemp`、`ioutil.TempDir`、`ioutil.TempFile`），应使用 `t.TempDir()` 和参数传递。`e2e` 可以使用 `os.MkdirTemp`，因为它的数据目录需要在 `-e2e.keep` 时保留 | 测试之间互相影响，测试后留下文件 |
| 禁止真实网络调用：`net` 包的 `Listen*`、`Dial*` 函数，`net.Dialer`、`net.ListenConfig` 类型，`net/http` 的 `ListenAndServe*`、`Get`、`Head`、`Post`、`PostForm`、`DefaultClient`，`httptest` 的 `NewServer`、`NewTLSServer`、`NewUnstartedServer`。例外：`e2e` 目录，以及其他目录中只在 `e2e` 构建标签下编译的测试文件（例如需要真实回环连接才能验证的平台函数）；`qemu` 的非测试代码（QEMU 的 `-netdev stream` 连接点，见 [architecture.md](architecture.md) §4.3） | 依赖网络；端口冲突；防火墙提示 |

| go-i18n 中用于渲染消息的类型和函数（`NewBundle`、`Bundle`、`NewLocalizer`、`Localizer`、`LocalizeConfig`）只允许在 `l10n` 中使用；其他包只声明 `i18n.Message` | 语言选择、回退规则和错误渲染分散到各个包中，彼此不一致 |

依赖规则的变更需要同时修改本文档和 `archtest`。

---

## 4. 事件

### 4.1 用途

虚拟机启动是一个耗时较长、分阶段进行的过程：下载镜像、创建磁盘、启动 QEMU、等待系统启动、等待 cloud-init 完成。CLI 和 TUI 都需要实时显示进度，TUI 还需要在虚拟机状态变化时刷新列表。因此 Cago 使用事件传递这些信息。

这是一个已经存在的需求，不属于提前设计。Lima 的 hostagent 也采用同样的方式，以 JSON Lines 格式输出事件 [2]。

### 4.2 设计

- **事件类型定义在 `vm` 包中**，是普通的值类型，不包含行为。当前包括状态变化（`StateChanged`）和启动进度（`Progress`，带阶段名称）。
- **状态机是纯函数**：`vm` 包根据当前状态和输入计算新状态，同时返回应当发出的事件，不进行任何 I/O。非法的状态转换（例如对已停止的虚拟机执行停止）返回错误。
- **agent 是事件的唯一来源**：agent 驱动状态机，把产生的事件写入日志，并通过 `api` 推送给订阅的客户端。
- **`app` 将事件提供给界面层**：`Service.Watch` 返回事件通道。TUI 将事件转换为 Bubble Tea 消息，CLI 将启动进度显示为进度信息。

不引入通用的事件总线或事件框架。事件的发布方只有 agent，订阅方只有通过 `api` 连接的客户端，使用通道即可满足需求。

---

## 5. TUI 与逻辑的分离

Bubble Tea 采用 Elm 架构：`Update(model, msg) → (model, cmd)` 根据消息计算新状态，`View(model)` 根据状态渲染界面。Cago 的 TUI 遵循以下约定：

- `tui` 包只包含界面状态（当前选中项、表单内容、对话框）和渲染。名称校验、规格校验等规则调用 `vm` 包，不在 TUI 中重复实现。
- 所有 I/O 都通过 `tea.Cmd` 调用 `app`，结果以消息的形式返回给 `Update`。`Update` 本身不执行 I/O。
- 进入虚拟机时，TUI 通过 Bubble Tea 的外部进程执行机制暂时交出终端，会话结束后恢复界面。

因此，`Update` 可以在测试中直接调用，检查返回的状态；`View` 的输出与预先保存的文本比较（golden file）。

---

## 6. 测试策略

### 6.1 开发流程

采用 Kent Beck 定义的 TDD 流程 [3]：

1. 列出要覆盖的测试场景（测试清单）。这一步只分析行为，不涉及实现。
2. 将清单中的**一项**写成可运行的测试，确认它失败。
3. 修改代码，使这个测试和之前的所有测试通过。过程中发现新的场景时，加入清单。
4. 根据需要重构实现。
5. 重复第 2 步，直到清单为空。

需要避免的做法：

- 一次写完所有测试再开始实现。
- 将程序实际输出的值复制到测试的期望值中。期望值应当来自独立的依据，例如规格、手工推算的例子或已知正确的数据。
- 在让测试通过的同时进行重构。
- 为了提高覆盖率而编写没有断言的测试。

测试通过包的公开 API 检查行为，不检查内部实现：重构实现但行为不变时，测试不应需要修改。不使用 mock 框架。多组输入输出的情况使用表驱动测试。

### 6.2 测试分层

| 层 | 命令 | 内容 | 时间要求 |
|---|---|---|---|
| 快速测试 | `go test ./...` | 除端到端测试外的全部测试 | 整体 60 秒以内；单个测试超过 1 秒视为问题 |
| 端到端测试 | `go test -tags e2e ./e2e/...` | 真实的 QEMU、虚拟机和网络 | 镜像已缓存时约 3 分钟；`-timeout 10m` 为硬上限 |

开发时的 TDD 循环只运行快速测试。端到端测试在修改虚拟机相关代码后、合并前运行。端到端测试通过构建标签隔离，执行 `go test ./...` 时不会被编译。

### 6.3 快速测试的要求

| 要求 | 做法 |
|---|---|
| 60 秒以内 | 不运行 QEMU，不进行真实下载，不启动外部程序；SSH 密钥使用 ed25519；CI 中通过 `go test -json` 统计耗时，整体超过 60 秒时失败，并列出超过 1 秒的测试 |
| 不依赖外部服务和网络 | 一律使用内存连接，不监听任何端口，包括回环地址。`net.Pipe` 没有缓冲，SSH 握手（双方都先发送版本信息）会在其上死锁；`net/http` 的连接接管又依赖读超时。因此需要时使用测试中自带的、带缓冲并支持超时的内存连接 |
| 不依赖真实时间 | 涉及时间的测试在 `synctest.Test` 中运行：其中的 `time.Now`、`time.Sleep`、定时器使用假时钟，所有 goroutine 阻塞后时间直接推进到下一个定时器 [4]；用 `synctest.Wait` 等待后台 goroutine 完成，不使用 `time.Sleep` |
| 不依赖执行顺序 | 不使用包级可变状态；环境信息只在 `cmd/cago` 中读取并以参数传递；测试默认并行；CI 中使用 `-shuffle=on` |
| 不留下文件 | 只使用 `t.TempDir()`；不启动外部进程；`synctest.Test` 要求其中启动的 goroutine 全部退出，泄漏的 goroutine 导致测试失败 |

以上要求中可以由工具检查的部分，由 `archtest` 自动检查（见 §3.3）。

`synctest` 要求测试中的阻塞操作可以由测试内部解除（例如通道操作），网络 I/O 和互斥锁不满足这一条件 [4]。gVisor 网络栈内部使用互斥锁和自己的定时器，可能无法在 `synctest` 中运行 [待验证]。如果不能，`netstack` 的测试改为等待具体事件（通过通道），并以 `context` 截止时间作为防止测试卡死的上限；该上限在正常情况下不会触发。

`platform` 包的测试会实际调用 Windows 系统 API（命名管道、Job Object、ACL）。这些调用不涉及网络，耗时很短，测试结束后资源由操作系统回收，因此包含在快速测试中，只在 Windows 上运行。测试 Job Object 和脱离终端的进程时，需要启动子进程；这类测试只允许启动测试程序自身（以辅助进程模式重新执行），并且必须保证这些进程在测试结束前退出。

### 6.4 测试的位置

| 测试对象 | 测试方式 | 能发现的问题 | 不能发现的问题 |
|---|---|---|---|
| `vm` | 纯函数单元测试，表驱动 | 名称与规格校验、状态转换、路径映射、命令转义的错误 | 与外部系统交互的问题 |
| `store` | 使用临时目录 | 目录布局、原子写入、格式迁移、损坏文件的处理 | Windows ACL 的实际效果 |
| `image` | HTTP 客户端连接内存中的处理函数 | 断点续传、校验失败、缓存命中 | 真实下载源的变化 |
| `seed` | 比较生成的文件内容 | cloud-init 配置内容的错误 | 虚拟机是否正确执行这些配置 |
| `qemu` | 命令行组装为纯函数测试；QMP 使用内存中的假服务器 | 参数错误、QMP 协议处理错误 | QEMU 的实际行为（由端到端测试覆盖） |
| `api` | 客户端与服务端通过内存连接相连 | 协议两端不一致、事件推送错误 | 命名管道的权限 |
| `guestssh` | 连接进程内的 SSH 服务器 | 会话处理、PTY 请求、窗口大小更新、终端状态恢复、退出状态转换 | 真实终端的兼容性 |
| `mount` | 进程内的 SFTP 客户端与服务端；根目录使用临时目录 | 越出根目录的访问、路径与错误的转换 | 虚拟机内 sshfs 的行为 |
| `agent` | 使用虚拟机替身 | 生命周期与事件顺序的错误 | 真实虚拟机的行为 |
| `tui` | 直接调用 `Update`；`View` 使用 golden file | 界面状态与交互逻辑的错误 | 终端兼容性 |
| `systemtest` | 真实的 `cli`、`app`、`api`、agent，加虚拟机替身 | 各部分组合后的流程错误，例如启动、执行命令、退出码 | 真实虚拟机的行为 |
| `l10n` | 使用 `fstest.MapFS` 中的翻译文件；另以真实的源码和翻译文件检查一致性（§7.3） | 语言选择、回退、错误渲染的错误；遗漏的提取步骤；与原文不一致的译文模板 | 译文的质量 |
| 依赖规则与禁止的调用 | `archtest`（§3.3） | 违反分层的导入、违反测试要求的调用 | — |

### 6.5 契约测试

虚拟机替身的行为必须与真实虚拟机一致。`agenttest` 提供一组契约测试，描述 `agent.Machine` 应有的行为，例如：

- 启动后可以建立 SSH 连接；
- 停止后连接断开，`Wait` 返回；
- 命令的退出状态原样返回；
- 重复停止不返回错误；
- 启动失败时返回错误，而不是一直等待。

同一组契约测试运行两次：

| 运行位置 | 被测实现 |
|---|---|
| 快速测试 | 虚拟机替身 |
| 端到端测试 | `qemu.Machine` |

真实虚拟机的行为与替身不一致时，端到端测试失败，从而在漂移发生时立即发现。Go 标准库采用同样的做法验证接口实现，例如 `testing/fstest.TestFS` [5]。

### 6.6 端到端测试

#### 6.6.1 要求

| 项目 | 要求 |
|---|---|
| 时间 | 镜像已缓存时约 3 分钟；`-timeout 10m` 为硬上限 |
| 清理 | 无论测试通过、失败、崩溃还是被中断，都不残留进程、临时目录和命名管道 |
| 隔离 | 不读写开发者的 `~/.cago`；不与开发者正在运行的 Cago 冲突；不与同时运行的另一次端到端测试冲突 |
| 保留的文件 | 只保留镜像缓存，位置固定，可以随时删除 |

#### 6.6.2 控制耗时

耗时主要来自虚拟机的启动，尤其是首次启动时 cloud-init 安装软件包。因此尽量减少启动次数：

- **测试目录**：端到端测试的所有文件都位于环境变量 `CAGO_E2E_DIR` 指定的目录下（未设置时为 `%TEMP%\cago-e2e`）。该目录必须位于 NTFS 卷上。
- **镜像缓存**：基础镜像缓存在测试目录的 `cache\` 下，每次运行前校验 sha512。使用时通过硬链接放入本次运行的数据目录，不复制文件。
- **共用虚拟机**：
  - 生命周期用例（创建、启动、停止、删除）使用一台虚拟机，覆盖完整的首次启动流程；
  - 会话用例（工作目录映射、双向读写文件、退出码、标准输入、挂载复用）共用一台虚拟机，以子测试的形式依次执行；
  - 契约测试的真实一侧使用一台虚拟机。
- **小规格、串行执行**：虚拟机使用 1 个 CPU 和 1 GiB 内存，测试串行执行。

#### 6.6.3 驱动方式

- 会话相关的用例通过 `os/exec` 运行编译好的 `cago.exe -d <名称> -- <命令>`，覆盖 CLI、agent 进程和虚拟机的完整链路。由于标准输入输出不是终端，不会分配 PTY，输出可以直接比较。
- 虚拟机的创建与删除在测试进程内调用 `app`，agent 仍然作为独立进程运行。
- 交互式终端（raw 模式、窗口大小同步、TUI 与 Shell 的切换）不在端到端测试中覆盖，由 `guestssh` 的快速测试和发布前的手动检查覆盖。

#### 6.6.4 清理与隔离

| 资源 | 做法 |
|---|---|
| agent 与 QEMU 进程 | 测试进程启动时创建 Job Object，并设置 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`，且不允许脱离。之后启动的 agent 和 QEMU 都在其中；测试进程以任何方式结束时，操作系统终止其中的全部进程 |
| 数据目录 | 每次运行使用独立的 `CAGO_HOME`（测试目录下的 `run-<运行编号>\`）。清理时先停止虚拟机，再删除目录，因为 QEMU 打开的磁盘文件在 Windows 上无法删除 |
| 异常中断后残留的目录 | 每次运行开始时，删除测试目录下对应进程已不存在的 `run-*` 目录；`cache\` 不受影响 |
| 命名管道 | 名称包含数据目录的哈希值（见 [architecture.md](architecture.md) §4.1），不与其他实例冲突；进程结束后由操作系统回收 |
| 宿主机端口 | 设计上不监听任何端口 |

测试结束时检查是否仍有残留的进程或目录；如有，端到端测试失败。

需要排查失败原因时，可以使用参数 `-e2e.keep` 保留本次运行的数据目录。只有显式指定时才保留。

#### 6.6.5 QEMU 的来源

端到端测试通过环境变量 `CAGO_E2E_QEMU` 指定 QEMU 所在目录。测试框架将其放入临时数据目录的 `runtime/qemu/<版本>/` 下，目录结构与用户安装后完全相同。产品代码中不存在指定 QEMU 路径的入口。

---

## 7. 界面文本与翻译

界面语言的选择规则见 [architecture.md](architecture.md) §2.6。本节描述代码中文本的组织方式。翻译使用 go-i18n [7]。

### 7.1 范围

需要翻译的是用户在 CLI 和 TUI 中看到的文本：界面标签、提示、帮助信息、状态描述，以及显示给用户的错误信息。以下内容不翻译：

- 日志（`log/slog` 的输出）；
- agent 与 CLI 之间协议中的取值，例如状态名称 `running`、启动阶段名称 `waiting-for-ssh`、错误代码。`vm.State`、`vm.Stage` 等类型的 `String` 方法返回的是这些稳定的取值，界面层显示时另行映射为可翻译的文本；
- 生成给虚拟机的内容（cloud-init 配置、命令行等）；
- 程序装配错误（例如 `tui: no service`），这类错误只在开发中出现。

### 7.2 声明消息

每条文本声明为一个 go-i18n 的 `i18n.Message`，放在使用它的包中，英文原文写在 `Other` 字段（需要区分单复数时同时使用 `One` 等字段）：

```go
var msgCreated = &i18n.Message{ID: "tui.created", Other: "Created {{.Name}}"}
```

约定如下，由 `l10n` 的测试检查：

- 消息 ID 以所在 Go 包的名称和 `.` 开头，例如 `tui.created`、`vm.nameEmpty`。ID 在整个仓库中唯一。
- 所有字段都是字符串字面量，不使用常量或拼接。这保证提取工具与测试读到的文本一致。
- 模板参数使用 `text/template` 语法（`{{.Name}}`）。句子作为整体声明，不把翻译后的片段拼接成句子，因为不同语言的语序不同。
- 需要向译者说明上下文时，写在 `Description` 字段。

使用方通过 `l10n.Localizer` 渲染消息：`Text(m, data)` 渲染普通消息，`Plural(m, n, data)` 按数量选择复数形式。

### 7.3 翻译文件

翻译文件位于 `internal/l10n/locales/`，编译时内嵌到程序中：

| 文件 | 内容 | 来源 |
|---|---|---|
| `active.en.toml` | 英文原文 | 由代码生成，不手工编辑 |
| `active.<语言>.toml` | 某种语言的译文，每条带有原文的哈希值 | 由译者提供，经 `goi18n merge` 合并 |
| `translate.<语言>.toml` | 某种语言待翻译或原文已变化的消息 | `goi18n merge` 生成的中间文件，不内嵌到程序中 |

工作流程：

1. 新增或修改消息后，重新生成英文原文：`go tool goi18n extract -sourceLanguage en -outdir internal/l10n/locales -format toml .`
2. 在 `internal/l10n/locales/` 下执行 `go tool goi18n merge -sourceLanguage en -outdir . active.*.toml`，为每种语言生成 `translate.<语言>.toml`。
3. 译者翻译 `translate.<语言>.toml` 中的文本。
4. 执行 `go tool goi18n merge -sourceLanguage en -outdir . active.*.toml translate.*.toml`，把译文合并到 `active.<语言>.toml`，然后删除 `translate.*.toml`。

新增一种语言时，先创建空的 `active.<语言>.toml`，再从第 2 步开始。

没有翻译的消息显示英文原文，因此译文可以晚于代码合入。`l10n` 的测试保证：

- `active.en.toml` 与代码中声明的消息一致（遗漏第 1 步时测试失败）；
- 各语言文件中的每条消息都在代码中声明；
- 译文能够解析为模板，且只使用原文中出现的模板参数。

### 7.4 错误信息

显示给用户的错误，在产生错误的位置用 `l10n.NewError(m, data)` 或 `l10n.Wrap(err, m, data)` 创建。这类错误的 `Error` 方法返回英文，可以照常写入日志和用 `errors.Is` 判断；界面层通过 `Localizer.Error(err)` 按所选语言渲染整个错误链：

- 由 `NewError`、`Wrap` 创建的错误使用译文，`Wrap` 的原因跟在后面，分隔符也随语言变化（中文为全角冒号）；
- 只在被包装错误前面添加英文文本的错误（例如 `fmt.Errorf("start: %w", err)`）保留这段英文，被包装的部分仍然翻译；
- `errors.Join` 合并的错误逐个渲染，每个一行；
- 其他错误按其 `Error` 方法的返回值原样显示。

因此，并非所有错误都需要翻译：面向用户、说明原因或解决方法的错误使用 `l10n` 创建；只用于诊断的底层错误（系统调用、协议细节）保持英文，显示在翻译后的上下文之后。

跨越进程边界或写入文件的错误（agent 的事件流、状态查询和错误响应，以及 `state.json`）以 `l10n.Encode` 编码后传输，接收方用 `l10n.Restore` 还原，因此仍能按接收方所选的语言渲染整个错误链。同一位置还保留错误的英文文本，供阅读 JSON 的人和程序使用；只有英文文本（例如来自较早版本的 agent）时，`l10n.Restore` 按原文还原。编码只保留消息、模板参数、英文文本和错误链的结构，有以下限制：

- 解码后的错误不再保留 `Mark` 指定的类别，`errors.Is` 不能跨进程匹配这些哨兵错误。客户端需要判断的条件由 API 的错误代码表示，`api` 包根据错误代码恢复对 `api.ErrNotRunning`、`vm.ErrUnsupportedPath` 的匹配；
- 包含多个 `%w` 的错误（例如 `fmt.Errorf("%w: %w", a, b)`）和自定义类型的错误，只有在其文本恰好由被包装的错误按上述规则构成时（仅在前面添加英文，或由 `errors.Join` 逐行合并）才保留结构，否则按其 `Error` 方法返回的英文文本整体显示，其中被包装的错误也不再翻译。因此，需要翻译的原因应使用 `l10n.Wrap` 形成单一的错误链。

---

## 参考资料

1. Go Code Review Comments — Interfaces：https://go.dev/wiki/CodeReviewComments#interfaces
2. Lima 内部数据结构（hostagent 事件）：https://lima-vm.io/docs/dev/internals/
3. Kent Beck，Canon TDD：https://newsletter.kentbeck.com/p/canon-tdd
4. testing/synctest：https://pkg.go.dev/testing/synctest
5. testing/fstest：https://pkg.go.dev/testing/fstest
6. Organizing a Go module：https://go.dev/doc/modules/layout
7. go-i18n：https://github.com/nicksnyder/go-i18n
