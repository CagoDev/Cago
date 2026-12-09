# Cago 钩子设计

| 项目 | 内容 |
|---|---|
| 状态 | 草案（Draft） |
| 最后更新 | 2026-12-09 |

本文档描述虚拟机生命周期钩子的功能、执行约定和实现结构。虚拟机的生命周期、agent 进程模型和数据目录见 [architecture.md](architecture.md)，代码分层和测试策略见 [code-structure.md](code-structure.md)。

---

## 1. 概述

钩子是用户在虚拟机生命周期的固定时刻执行的命令。每个钩子在宿主机（host）或虚拟机（guest）中运行，用于首次启动时安装软件、每次启动时准备环境、启动前检查宿主机条件、停止后清理等。钩子也是以后插件和启动脚本功能的执行基础。

钩子由 agent 执行。agent 是虚拟机生命周期的唯一执行者，无论虚拟机由 CLI 还是 TUI 启动，钩子都在同一处、以同一顺序执行。

钩子以用户的权限执行，能做什么完全由用户决定。Cago 负责按约定的时刻、环境和时间限制执行钩子，并报告结果，不限制钩子的内容。

## 2. 挂载点

| 挂载点 | 时刻 | 运行位置 | 是否阻塞 | 失败的后果 |
|---|---|---|---|---|
| `pre-start` | agent 取得虚拟机的锁、完成准备工作（检查 QEMU、扩展磁盘）之后，启动 QEMU 之前 | host | 阻塞启动 | 启动失败，不启动 QEMU |
| `first-boot` | cloud-init 完成之后、虚拟机进入运行状态之前；每台虚拟机只成功执行一次（见 §3） | host、guest | 阻塞进入运行状态 | 启动失败；下次启动时重新执行 |
| `boot` | 每次启动，在 `first-boot` 之后、虚拟机进入运行状态之前 | host、guest | 阻塞进入运行状态 | 启动失败 |
| `ready` | 虚拟机进入运行状态之后，在后台执行 | host | 不阻塞 | 记录日志 |
| `pre-stop` | 用户请求停止运行中的虚拟机时，在断开与虚拟机的连接之前 | host、guest | 受停止的时间预算限制（§8） | 记录日志，停止照常进行 |
| `post-stop` | QEMU 退出之后，无论退出的原因；虚拟机状态变为已停止之前 | host | 受停止的时间预算限制（§8） | 记录日志 |

各挂载点的语义：

- 在虚拟机进入运行状态之前执行的钩子全部完成后，`cago -d` 的会话才开始。会话因此总能使用钩子准备好的环境。
- 在虚拟机进入运行状态之前执行的 host 钩子不能通过 `cago -d` 操作同一台虚拟机：CLI 等待虚拟机进入运行状态，而虚拟机在等待该钩子结束。需要通过 CLI 操作虚拟机的 host 钩子应挂在 `ready`。
- 启动过程中收到停止请求时，正在执行的钩子被终止（host 钩子终止其进程树，guest 钩子关闭其会话）。此时虚拟机尚未进入运行状态，不执行 `pre-stop`；`post-stop` 照常执行。
- `pre-stop` 只在用户请求停止时执行。虚拟机自行关机或崩溃时不执行 `pre-stop`，只执行 `post-stop`。
- `ready` 钩子在停止开始时被终止。
- `post-stop` 在 agent 仍持有虚拟机的锁时执行，因此不会与下一次启动重叠。agent 进程被强制结束时，`post-stop` 不会执行。
- `post-stop` 在每次启动的最后都会执行，包括 QEMU 从未启动的情况（例如 `pre-start` 阻止了启动），以及停止超时、QEMU 可能仍在运行的情况（之后 QEMU 随 agent 退出而终止）。

### 2.1 阻止启动

`pre-start`、`first-boot` 和 `boot` 中的钩子可以阻止启动。钩子以非零退出码结束即表示阻止；在结束前把原因写入环境变量 `CAGO_HOOK_MESSAGE` 指定的文件，Cago 会向用户显示该原因：

```powershell
# vms/work/hooks/check-vpn.ps1
if (-not (Test-Connection vpn.example.com -Count 1 -Quiet)) {
    Set-Content $env:CAGO_HOOK_MESSAGE "VPN 未连接"
    exit 1
}
```

| 钩子的结果 | 处理 | 显示给用户的信息 |
|---|---|---|
| 退出码为 0 | 继续 | — |
| 退出码非零，原因文件非空 | 阻止启动 | `钩子 check-vpn（pre-start）阻止了启动：VPN 未连接` |
| 退出码非零，原因文件为空或不存在 | 阻止启动 | `钩子 check-vpn（pre-start）失败，退出状态 1：`，后接钩子输出的末尾部分（没有输出时不带冒号和输出） |
| 超时，或无法执行 | 阻止启动 | `钩子 check-vpn（pre-start）超过 10m0s 仍未结束`，或 `启动钩子 check-vpn（pre-start）：` 后接无法执行的原因 |

原因文本取原因文件的前 1 KiB，去掉首尾空白，控制字符（包括换行）替换为空格。原因文本按原样显示，不翻译；它前面的说明文字按界面语言翻译。被阻止时，`cago -d` 以退出码 125 退出（见 [architecture.md](architecture.md) §2.5），失败原因与其他启动失败一样记录在 `state.json` 中。

`ready`、`pre-stop` 和 `post-stop` 不能阻止任何操作：`ready` 执行时虚拟机已经在运行，停止则必须在可预期的时间内完成。这些挂载点的钩子写入的原因只记录在日志中。

guest 钩子的退出码和原因来自虚拟机。宿主机一侧的条件检查（网络、凭据、其他程序的状态）应当使用 host 钩子。

## 3. 首次启动

`first-boot` 中的钩子在每台虚拟机的生命周期内只成功执行一次。这一判定由宿主机上的标记文件 `data/<名称>/first-boot-pending` 决定：

1. 创建虚拟机时，Cago 写入该文件（空文件）。
2. 启动时，agent 在 cloud-init 完成之后检查该文件。文件存在时，依次执行 `first-boot` 中的钩子；全部成功后删除该文件。没有 `first-boot` 钩子时直接删除该文件。
3. 文件不存在时，不执行 `first-boot` 中的钩子。

由此得到以下行为：

- `first-boot` 中的钩子失败或被中断时，标记文件保留，下次启动时重新执行全部 `first-boot` 钩子。这类钩子应当可以重复执行。
- 删除标记之后，同一次启动中 `boot` 钩子的失败不会使 `first-boot` 钩子重新执行。
- 虚拟机首次启动之后再添加的 `first-boot` 钩子不会执行。需要重新执行时，重建虚拟机。
- 钩子功能出现之前创建的虚拟机没有标记文件，不会执行 `first-boot` 钩子。
- 标记只存在于宿主机上，与虚拟机内部的状态无关。

## 4. 配置文件

钩子配置在 `vms/<名称>/hooks.yaml` 中。该文件是可选的，不存在时虚拟机没有钩子。

```yaml
version: 1
pre-start:
  - name: check-vpn
    host: ["pwsh", "-NoProfile", "-File", "hooks/check-vpn.ps1"]
first-boot:
  - name: install-node
    guest: |
      set -e
      curl -fsSL https://deb.nodesource.com/setup_22.x | sudo bash -
      sudo apt-get install -y nodejs
    timeout: 20m
boot:
  - name: start-docker
    guest: sudo systemctl start docker
ready:
  - name: notify
    host: ["pwsh", "-NoProfile", "-Command", "Write-Host ready"]
```

`hooks.yaml` 遵循配置文件的通用规则（[architecture.md](architecture.md) §4.8.2）：包含 `version` 字段，严格解析，不支持多文档、锚点、别名、合并键和标签。

| 字段 | 规则 |
|---|---|
| 顶层键 | `version` 和六个挂载点的名称。每个挂载点的值是钩子的列表，按书写顺序执行 |
| `name` | 必填。字符规则与虚拟机名称相同：1 至 32 个字符，只包含小写字母、数字和 `-`，以小写字母开头。在整个文件内唯一 |
| `host` | 宿主机上执行的命令，argv 数组，不经过 Shell。第一个元素是程序：绝对路径按原样使用；包含路径分隔符的相对路径相对于 `vms/<名称>/` 解析；不含路径分隔符的程序名在 `PATH` 中查找。程序名不在当前目录中查找 |
| `guest` | 虚拟机内执行的脚本，由 `bash` 执行。不能为空，不超过 64 KiB |
| `timeout` | 可选，Go 时长格式（如 `30s`、`20m`、`1h30m`），不小于 1 秒 |

每个钩子必须且只能有 `host` 和 `guest` 中的一个，且运行位置必须是该挂载点允许的（§2）。

`timeout` 的默认值和上限：

| 挂载点 | 默认值 | 上限 |
|---|---|---|
| `pre-start`、`first-boot`、`boot`、`ready` | 10 分钟 | 2 小时 |
| `pre-stop`、`post-stop` | 15 秒 | 15 秒 |

agent 在每次启动时、准备工作完成后读取 `hooks.yaml`，修改在虚拟机下次启动时生效。文件无法解析时启动失败，错误信息包含文件路径和出错的位置，并记录在 `state.json` 中。

## 5. 执行

同一挂载点中的钩子依次执行，一个钩子失败后，同一挂载点中后面的钩子不再执行。

| | host 钩子 | guest 钩子 |
|---|---|---|
| 执行方式 | 直接创建进程。CLI 以 `CREATE_NO_WINDOW` 方式启动 agent，agent 因此拥有一个不可见的控制台；钩子进程继承该控制台，因此不打开控制台窗口 | 通过新的 SSH 连接执行 `bash -lc 'exec bash -c "$1"' bash <脚本>`：登录 Shell 加载环境配置（如 `PATH`）后，由非登录的 bash 替换它执行脚本。登录 Shell 退出时会执行 `~/.bash_logout`，Debian 中该文件调用的 `clear_console` 在没有终端时失败，使用 `set -e` 的脚本的退出码会因此变为 1，所以脚本不在登录 Shell 中执行。环境变量以赋值前缀的形式放在命令之前；不分配 PTY |
| 身份 | 当前 Windows 用户 | 虚拟机用户 `cago`（可以使用 `sudo`） |
| 工作目录 | `vms/<名称>/` | `/home/cago` |
| 标准输入 | 空 | 空 |
| 标准输出、标准错误 | 追加到 `data/<名称>/logs/hooks.log` | 同左 |
| 环境变量 | agent 进程的环境变量，加上 §7 中的变量；同名时以 §7 为准 | 只有 §7 中的变量（以及登录 Shell 自身设置的变量） |
| 结束 | 超时或被终止时，终止钩子进程及其创建的全部进程 | 超时或被终止时，关闭该会话 |

`hooks.log` 中每个钩子的输出前后各有一行由 agent 写入的说明，包含挂载点、钩子名称、时间和结果。

host 钩子的进程放入一个为该次执行创建的 Job Object，超时或被终止时关闭该 Job Object，从而终止整棵进程树。钩子正常结束时不关闭该 Job Object：钩子在后台启动的进程（例如 `ready` 钩子启动的常驻程序）继续运行，直到虚拟机停止时随 agent 一起终止。这些进程继承了钩子的标准输出和标准错误；钩子结束后，agent 继续读取并丢弃其中的内容，因此后台进程写入不会出错，但其输出不再记录到 `hooks.log`，需要保留时由钩子自行重定向。钩子的 Job Object 和 agent 自身的 Job Object 都允许进程以 `CREATE_BREAKAWAY_FROM_JOB` 方式脱离，因此钩子通过 `cago` 启动的其他虚拟机，其 agent 不受影响；其他进程不请求脱离，仍留在其中。钩子进程在启动后才加入该 Job Object，在此之前的极短时间内创建的子进程不在其中；这些进程仍属于 agent 自身的 Job Object，随 agent 退出而终止。

guest 钩子的原因文件位于虚拟机的 `/tmp` 下，文件名由 agent 随机生成。钩子结束后，agent 读取并删除该文件；钩子超时后，agent 通过新的连接删除该文件。钩子因停止请求而被终止时，agent 不再清理该文件，以免延长停止；`/tmp` 在虚拟机重启时清空。host 钩子的原因文件位于 `data/<名称>/` 下，钩子结束后由 agent 读取并删除；钩子失败、超时或被终止时同样删除。

## 6. 进度与错误

启动过程中执行 `first-boot` 和 `boot` 钩子时，agent 发出启动进度事件，阶段为 `running-hooks`，并带有钩子名称。事件的 JSON 形式为 `{"stage":"running-hooks","hook":"install-node"}`；其他阶段不带 `hook` 字段。CLI 和 TUI 显示正在执行的钩子名称。

`running-hooks` 是在已有阶段之后追加的新阶段。较早版本的 CLI 不能解析这一阶段，只在 CLI 降级而较新版本的 agent 仍在运行时出现。

钩子失败、阻止启动和超时的错误使用 `l10n` 声明（见 [code-structure.md](code-structure.md) §7.4），可以按界面语言显示，并通过事件流和 `state.json` 跨进程传递。

## 7. 环境变量

钩子通过环境变量获得执行时的信息。以下变量是钩子与 Cago 之间的约定：变量只增加，不改名或删除；需要改名或删除时，提升 `hooks.yaml` 的 `version`。

所有钩子都有的变量：

| 变量 | 含义 | 示例 |
|---|---|---|
| `CAGO_HOOK` | 挂载点 | `boot` |
| `CAGO_HOOK_NAME` | 钩子名称 | `start-docker` |
| `CAGO_HOOK_MESSAGE` | 原因文件的路径（§2.1） | `C:\Users\alice\.cago\data\work\hook-message-3f2a`、`/tmp/cago-hook-message-3f2a` |
| `CAGO_VM` | 虚拟机名称 | `work` |
| `CAGO_FIRST_BOOT` | 本次启动是否为首次启动（§3），`1` 或 `0` | `1` |
| `CAGO_VM_CPUS` | `vm.yaml` 中的 CPU 数 | `2` |
| `CAGO_VM_MEMORY` | `vm.yaml` 中的内存大小，格式与该文件相同 | `4GiB` |
| `CAGO_VM_DISK` | `vm.yaml` 中的磁盘大小，格式与该文件相同 | `20GiB` |

只有 host 钩子有的变量：

| 变量 | 含义 |
|---|---|
| `CAGO_EXE` | `cago.exe` 的绝对路径，供 `ready` 钩子调用 `cago -d` |
| `CAGO_HOME` | 数据目录 |
| `CAGO_VM_CONFIG_DIR` | `vms/<名称>/` |
| `CAGO_VM_DATA_DIR` | `data/<名称>/` |
| `CAGO_VM_LOG_DIR` | `data/<名称>/logs/` |
| `CAGO_GUEST_USER` | 虚拟机用户名，`cago` |
| `CAGO_GUEST_HOME` | 虚拟机用户的主目录，`/home/cago` |

只有 `post-stop` 钩子有的变量：

| 变量 | 含义 |
|---|---|
| `CAGO_STOP_REASON` | 停止的原因：`requested`（用户请求停止）、`guest-shutdown`（虚拟机自行关机）、`failed`（启动失败或崩溃） |
| `CAGO_ERROR` | 失败原因的英文文本；没有失败时为空 |

## 8. 停止的时间预算

`pre-stop` 中的全部钩子共用 15 秒，`post-stop` 中的全部钩子共用 15 秒。超出预算时，正在执行的钩子被终止，后面的钩子不再执行，停止照常进行。

agent 停止虚拟机的最长时间因此为：`pre-stop` 15 秒、停止虚拟机（`StopTimeout`，默认 60 秒）、`post-stop` 15 秒，以及结束 API 服务的 5 秒，共 95 秒。CLI 和 TUI 等待停止完成的时间为 2 分钟。

## 9. 代码结构

钩子功能不引入新的包，依赖规则（[code-structure.md](code-structure.md) §3.2）不变。

| 包 | 职责 |
|---|---|
| `vm` | 钩子的领域定义：挂载点、钩子、按挂载点分组的钩子列表；名称、运行位置、超时、命令和脚本的校验。`running-hooks` 阶段和进度事件中的钩子名称 |
| `store` | `hooks.yaml` 的读取和解析；首次启动标记的创建、检查和删除 |
| `app` | 创建虚拟机时写入首次启动标记；转发带钩子名称的启动进度；等待停止的时间 |
| `agent` | 在生命周期的各个时刻执行钩子：host 钩子的进程管理、guest 钩子的远程执行、原因文件、时间限制、日志、进度事件和错误 |
| `platform` | Job Object（已有），用于终止 host 钩子的进程树 |
| `cmd/cago` | 读取 agent 进程的环境变量和可执行文件路径，传给 `agent` |
| `cli`、`tui` | 显示正在执行的钩子 |

执行钩子的逻辑目前只有 `agent` 一个使用方，因此放在 `agent` 包内，不单独建包（[code-structure.md](code-structure.md) §1.1）。

## 10. 测试

钩子的测试按 [code-structure.md](code-structure.md) §6 的分层进行：

| 层 | 内容 |
|---|---|
| `vm` | 表驱动测试：挂载点与运行位置的组合、名称、超时的默认值与范围、命令和脚本的校验 |
| `store` | `hooks.yaml` 的版本、未知字段、YAML 特性限制、缺失文件；首次启动标记的创建、检查和删除 |
| `agent`（虚拟机替身，`synctest`） | 各挂载点的时机和顺序、首次启动只执行一次、阻止启动和原因、超时、启动中停止、`ready` 不阻塞、停止的时间预算、进度事件、环境变量、日志、原因文件的删除 |
| `agent`（真实进程） | host 钩子的进程创建、工作目录和相对路径、环境变量、退出码、原因文件，以及超时后终止整棵进程树。被执行的程序是测试程序自身（以辅助进程模式运行） |
| 虚拟机契约测试 | 带环境变量赋值前缀的 `bash -lc` 命令，以及原因文件的读取和删除，在虚拟机替身和真实虚拟机上的行为一致 |
| `systemtest` | `cago -d -- <命令>` 在钩子完成后才执行命令；钩子阻止启动时的退出码与原因显示；创建虚拟机时写入首次启动标记 |
| 端到端测试 | 在生命周期用例的虚拟机上配置 `first-boot`、`boot`、`pre-start` 和 `post-stop` 钩子，验证首次启动、重启后 `first-boot` 不再执行、`pre-start` 阻止启动 |

agent 的大部分测试在 `synctest` 中运行，而 `synctest` 中无法等待真实的外部进程。因此，agent 创建 host 钩子进程的函数可以在测试中替换为进程内的实现，方式与挂载的启动函数相同；真实的进程创建由上表中“真实进程”一层和端到端测试覆盖；`systemtest` 同样在 `synctest` 中运行，因此只包含 guest 钩子。

测试产生的文件都位于 `t.TempDir()` 或端到端测试的运行目录下。测试结束后检查数据目录中没有残留的原因文件；真实进程的测试检查钩子创建的全部进程都已退出；端到端测试中的钩子进程位于测试的 Job Object 内，由已有的残留进程检查覆盖。
