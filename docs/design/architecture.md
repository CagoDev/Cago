# Cago 架构设计

| 项目 | 内容 |
|---|---|
| 状态 | 草案（Draft） |
| 最后更新 | 2026-12-08 |

本文档描述 Cago 当前版本的功能、架构和关键技术决策。网络出口策略（强制代理、域名白名单等）的设计见 [network-policy.md](network-policy.md)，不在本文档范围内。

文中的标注含义如下：

- **[已核实]**：结论来自「参考资料」一节列出的一手资料。
- **[待验证]**：需要通过原型或实测确认。

---

## 1. 概述

Cago 是一个面向 AI Agent 的本地虚拟机管理器，优先支持 Windows。

AI Agent 工具（如 Claude Code、Codex）直接在宿主机上运行时，可能在工作目录之外创建文件，或者读取与当前任务无关的文件。Cago 为 Agent 提供独立的 Linux 虚拟机：虚拟机只能看到用户进入时所在的目录，Agent 在虚拟机内的操作不会影响宿主机的其他部分。

## 2. 功能

### 2.1 功能范围

| 功能 | 入口 |
|---|---|
| 查看虚拟机列表及其状态 | TUI |
| 新建虚拟机 | TUI |
| 修改虚拟机配置（CPU、内存、磁盘大小） | TUI |
| 删除虚拟机 | TUI |
| 启动、停止虚拟机 | TUI |
| 进入虚拟机终端 | TUI，或命令行 `cago -d <名称>` |
| 在虚拟机内执行一条命令 | 命令行 `cago -d <名称> -- <命令> [参数...]` |

以下功能不在当前版本范围内：指定任意宿主机目录挂载、网络代理与访问策略、用户自定义的虚拟机初始化配置、多发行版镜像。

### 2.2 命令行

| 命令 | 行为 |
|---|---|
| `cago` | 打开 TUI |
| `cago -d <名称>` | 进入指定虚拟机的终端，并自动挂载当前目录（见 §2.4） |
| `cago -d <名称> -- <命令> [参数...]` | 自动挂载当前目录，在虚拟机内执行命令，命令结束后退出（见 §2.5） |

标准输入或标准输出不是终端时（例如在脚本中运行），`cago` 不打开 TUI，而是输出帮助信息，并以非零状态码退出。

`--` 之后的全部内容都作为命令及其参数传给虚拟机，Cago 不解析其中的任何选项。

### 2.3 进入与退出虚拟机

| 进入方式 | 初始目录 | 挂载 |
|---|---|---|
| 从 TUI 进入 | 虚拟机内用户的主目录（`~`） | 不挂载 |
| 在终端执行 `cago -d <名称>` | 当前目录在虚拟机内对应的路径 | 自动挂载当前目录 |

- 目标虚拟机未运行时，Cago 先启动虚拟机，并显示启动进度。
- 在虚拟机内执行 `exit`（或以其他方式结束 Shell）后，返回进入前的终端或 TUI。
- 结束会话不会停止虚拟机。虚拟机继续运行，再次进入时无需等待启动；停止虚拟机通过 TUI 操作。
- 修改正在运行的虚拟机的配置时，新配置在虚拟机下次启动时生效，TUI 会提示需要重启。
- 删除正在运行的虚拟机时，TUI 先请求确认，然后停止并删除虚拟机。

### 2.4 自动挂载当前目录

执行 `cago -d <名称>`（无论是否带 `--` 命令）时，Cago 将当前目录（包括其中的全部子目录和文件）以读写方式挂载到虚拟机内，并在该路径下打开 Shell 或执行命令。

**路径映射规则**与 WSL 相同：盘符转为小写，作为 `/mnt/` 下的一级目录，其余部分保持不变。

| 宿主机路径 | 虚拟机内路径 |
|---|---|
| `E:\Project\Cago_dev` | `/mnt/e/Project/Cago_dev` |
| `C:\Users\alice` | `/mnt/c/Users/alice` |
| `D:\` | `/mnt/d` |

规则说明：

- 挂载的目录由用户进入时所在的位置决定，Cago 不限制可以挂载的目录。在磁盘根目录或用户主目录下执行 `cago -d`，会挂载整个磁盘或整个主目录。
- 挂载保持到虚拟机停止为止。多个会话进入同一目录时共用同一个挂载。
- 当前目录已经位于某个已挂载目录之内时，直接使用已有的挂载，不再重复挂载。
- 宿主机上无权读取的文件（例如 `System Volume Information`），在虚拟机内表现为权限不足，不影响挂载中的其他文件。
- 文件访问不会越出挂载的根目录：指向挂载目录以外的符号链接和目录联接（junction）不会被跟随。
- 网络路径（UNC 路径，如 `\\server\share`）不在当前版本的支持范围内。在这类路径下执行 `cago -d` 时，不挂载目录，Shell 在主目录下打开，并输出提示。

### 2.5 执行命令

`cago -d <名称> -- <命令> [参数...]` 在虚拟机内执行一条命令，命令结束后 Cago 随之退出。例如：

```
cago -d work -- claude
cago -d work -- npm test
echo hello | cago -d work -- cat
```

| 项目 | 规则 |
|---|---|
| 工作目录 | 与 `cago -d <名称>` 相同：自动挂载当前目录，命令在虚拟机内对应的路径下执行 |
| 执行方式 | 通过登录 Shell（`bash -lc`）执行，以便加载 `PATH` 等环境配置。每个参数按 POSIX Shell 规则单独转义，参数中的空格和特殊字符原样传递 |
| 终端（PTY） | 标准输入和标准输出都是终端时分配 PTY，交互式程序可以正常使用；否则不分配 PTY，标准输出与标准错误分别传递，输出内容不含终端控制字符 |
| 标准输入 | 原样转发到虚拟机内的命令 |
| 退出码 | 见下表 |

退出码的约定与 `docker run` 相同，以便调用方区分命令本身的结果和 Cago 自身的错误：

| 退出码 | 含义 |
|---|---|
| 0–124 | 虚拟机内命令的退出码 |
| 125 | Cago 自身的错误，例如虚拟机不存在、启动失败、连接失败 |
| 126 | 命令无法执行（由虚拟机内的 Shell 返回） |
| 127 | 找不到命令（由虚拟机内的 Shell 返回） |
| 128+N | 命令被信号 N 终止 |

命令行参数在到达 Cago 之前，已由 Windows 按其规则拆分。早于 7.3 的 PowerShell 在向外部程序传递含引号的参数时存在已知问题，这不在 Cago 的处理范围内。

## 3. 相关项目

| 项目 | 与 Cago 的关系 |
|---|---|
| [Lima](https://lima-vm.io/) | 设计上最接近的项目，本文多处参考了它的实现。Lima v2.3 提供了只挂载项目目录（`--mount-only`）、同步后审阅修改（`limactl shell --sync`）、MCP 工具和 TUI 菜单 [已核实]。在 Windows 上，Lima 提供 `qemu`、`wsl2` 和实验性的 `hcs` 驱动；其中 `hcs` 驱动目前不支持文件挂载和端口转发，同一时间只能运行一个实例，并且需要管理员权限 [已核实]。 |
| Podman machine | 同样通过多种后端管理 Linux 虚拟机。其后端接口的设计在 [code-structure.md](code-structure.md) 中作为反例讨论。 |
| [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock) | 基于 gVisor 的用户态网络栈，Lima 和 Podman 都在使用。Cago 使用它实现虚拟机网络（见 §4.3）。 |
| WSL2 | Windows 自带的 Linux 环境。所有发行版共享同一个虚拟机、内核和网络环境，并且默认挂载宿主机的全部磁盘，因此不作为 Cago 的后端。 |

## 4. 设计

### 4.1 进程模型

Cago 不使用中心化的守护进程，而是为每个运行中的虚拟机启动一个独立的 **agent 进程**。这一模型参考了 Lima 的 hostagent [已核实]。

```
cago.exe（CLI / TUI，无状态）
   │  命名管道 \\.\pipe\cago-<数据目录哈希>-<名称>
   ▼
cago.exe agent <名称>（每个虚拟机一个，生命周期与虚拟机一致）
   ├─ QEMU 子进程（通过 Job Object 绑定，agent 退出时 QEMU 随之终止）
   ├─ 用户态网络栈（gvisor-tap-vsock）
   ├─ 到虚拟机的 SSH 连接（用于目录挂载）
   └─ SFTP 服务（为每个挂载提供宿主机文件访问）
```

采用这一模型的原因：

- **故障隔离**：一个虚拟机的 agent 出现故障，不影响其他虚拟机。
- **无需安装系统服务**：在 Windows 上注册系统服务需要管理员权限，agent 进程则由普通用户启动。
- **生命周期清晰**：停止虚拟机等同于结束对应的 agent 进程。

agent 和 CLI 是同一个可执行文件，通过隐藏的子命令区分。CLI 在需要时以脱离终端的方式启动 agent，并等待其报告就绪。TUI 通过读取各虚拟机的状态文件，并检查对应的 agent 管道能否连接，来汇总虚拟机状态。

**命名管道的名称**包含数据目录（`CAGO_HOME`）绝对路径的哈希值。这样，使用不同数据目录的 Cago 实例（例如测试环境与用户环境）之间，即使虚拟机同名也不会冲突。

**脱离终端的 Job Object**：Windows Terminal、VS Code 等终端会把其中运行的进程放入一个 Job Object，并在终端关闭时结束其中的全部进程。为了让虚拟机在终端关闭后继续运行，CLI 启动 agent 时请求脱离当前的 Job Object（`CREATE_BREAKAWAY_FROM_JOB`）。当前 Job Object 不允许脱离时，agent 保留在其中 [待验证：各终端的 Job Object 设置]。

agent 通过命名管道向 CLI 提供以下操作：

| 操作 | 说明 |
|---|---|
| 查询状态 | 返回虚拟机状态（启动中、运行中、停止中） |
| 确保挂载 | 确保宿主机上的某个目录已挂载到虚拟机内的指定路径 |
| 连接 SSH | 建立到虚拟机 22 端口的连接，并通过管道交给 CLI |
| 停止 | 关闭虚拟机，随后 agent 退出 |

### 4.2 虚拟化后端

当前版本使用 QEMU，在 Windows 上使用 WHPX 加速。QEMU 的分发方式见 §4.7。

- 启动方式：SeaBIOS（`bios-256k.bin`）。发行版 cloud image 同时支持 BIOS 启动，因此不依赖 UEFI NVRAM。
- 运行方式：无头运行（`-display none`）。分发的 QEMU 可能包含图形界面支持，未指定时 QEMU 会打开窗口。
- QEMU 以 `CREATE_NO_WINDOW` 方式启动控制台版本，标准错误输出写入虚拟机的日志文件。
- WHPX 不可用时回退到 TCG（纯软件模拟），并向用户提示性能影响。

代码结构上，QEMU 相关的实现集中在单独的包中（见 [code-structure.md](code-structure.md)），以便以后接入其他后端。

### 4.3 网络

虚拟机的网卡只连接到 agent 进程内的用户态网络栈，不连接宿主机的任何物理或虚拟网卡。

当前版本直接使用 gvisor-tap-vsock 的 `virtualnetwork` 包，由它提供虚拟交换机、DHCP、DNS 和 TCP/UDP 转发 [已核实]。TCP/IP 协议本身由 gVisor 的 netstack 实现。Cago 在此基础上只做以下配置：

- **去掉访问宿主机本地服务的地址映射**。gvisor-tap-vsock 默认将网关段中的一个地址映射到宿主机的 `127.0.0.1`，使虚拟机可以访问宿主机上监听本地端口的服务。Cago 不启用这一映射。
- **SSH 连接在进程内建立**。agent 通过网络栈直接连接虚拟机的 22 端口，宿主机上不开放任何监听端口。
- **QEMU 与网络栈的连接**：QEMU 通过 `-netdev stream` 连接到 agent 在 `127.0.0.1` 随机端口上的监听。agent 只接受第一个连接，随后立即关闭监听，防止宿主机上的其他进程接入虚拟机网络 [待验证：Windows 版 QEMU 是否可以改用 AF_UNIX]。

虚拟机可以直接访问外部网络，不经过代理。代理与访问策略的设计见 [network-policy.md](network-policy.md)。

### 4.4 进入虚拟机

- 使用 `golang.org/x/crypto/ssh`。CLI 通过 agent 获得到虚拟机 22 端口的连接，在 CLI 一侧完成 SSH 握手、PTY 分配和窗口大小同步。
- 使用 `golang.org/x/term` 将控制台切换为 raw 模式。Windows 没有 `SIGWINCH` 信号，CLI 以固定间隔检测窗口大小，变化时发送 `window-change` 请求。
- Shell 以登录 Shell 方式启动，以便加载用户的 `PATH` 等环境配置。
- 从 TUI 进入时，TUI 暂时交出终端，SSH 会话结束后再恢复界面。
- 执行命令（§2.5）时，是否请求 PTY 由 CLI 根据标准输入和标准输出是否为终端决定。不请求 PTY 时，SSH 会话的标准输出和标准错误分别转发。命令的退出状态从 SSH 的 `exit-status` 或 `exit-signal` 消息中获得，并按 §2.5 的约定转换为退出码。

#### 4.4.1 SSH 密钥

Debian cloud image 没有预设的用户和密码，需要在首次启动时通过 cloud-init 写入登录凭据。Cago 使用密钥认证：

- Cago 首次运行时生成一对 ed25519 密钥，存放在 `~/.cago/ssh/`。私钥不离开宿主机，只允许当前用户读取。
- 创建虚拟机时，公钥通过 cloud-init 写入虚拟机用户的 `~/.ssh/authorized_keys`。
- 虚拟机内的用户名固定为 `cago`，主目录为 `/home/cago`。不使用宿主机的用户名，因为宿主机用户名可能包含 Linux 用户名不允许的字符（例如空格、非 ASCII 字符或大写字母）。
- 首次连接时，Cago 记录虚拟机的 SSH 主机密钥，此后每次连接都进行核对。
- Cago 不读取也不修改用户的 `~/.ssh/` 目录。

### 4.5 目录挂载

QEMU 的 9p 文件共享目前不支持 Windows 宿主机：相关补丁已于 2023 年提交，但尚未合并 [已核实]。virtiofsd 只能在 Linux 宿主机上运行。因此当前版本使用 reverse-sshfs，与 Lima 在 Windows 上采用的方式相同 [已核实]：

1. agent 通过 SSH 在虚拟机内执行 `sshfs`，使其以标准输入输出作为数据通道运行，而不是自行连接 SFTP 服务器 [待验证：Debian 13 中 sshfs 对应的选项名为 `slave` 还是 `passive`]。
2. agent 将这条 SSH 会话的标准输入输出连接到进程内的 SFTP 服务（基于 `github.com/pkg/sftp` 的 request server）。
3. SFTP 服务只允许访问该挂载的根目录及其子路径，并负责将 Windows 路径、权限和错误转换为 SFTP 语义。

这一方式复用已有的 SSH 连接，不需要网络栈提供额外的服务，也不需要虚拟机连接宿主机。

挂载依赖虚拟机内核的 FUSE 支持 [待验证：Debian `genericcloud` 镜像使用的 cloud 内核是否包含 FUSE 模块]。在大量小文件的场景下（例如 `node_modules`），sshfs 的性能可能明显低于本地磁盘 [待验证]。

### 4.6 镜像与初始化

#### 4.6.1 基础镜像

当前版本只提供 **Debian 13（trixie）**，使用官方 `genericcloud` 变体的 amd64 qcow2 镜像 [已核实]：

| 变体 | 大小（amd64 qcow2） | 说明 |
|---|---|---|
| `genericcloud` | 328 MB | 去除了实体硬件驱动，适用于虚拟机；包含 cloud-init。**Cago 使用此变体** |
| `generic` | 418 MB | 包含实体硬件驱动 |
| `nocloud` | 390 MB | 不包含 cloud-init，无法注入登录凭据 |

- Cago 固定使用一个带日期的具体构建，并记录其 sha512（Debian 官方提供 `SHA512SUMS`）。不使用会随时更新的 `latest` 目录。
- 镜像下载到 `~/.cago/images/`，下载时校验 sha512，并支持断点续传。缓存的组织方式参考 Lima 的下载缓存 [已核实]。

#### 4.6.2 虚拟机磁盘

每个虚拟机的系统盘是以基础镜像为 backing file 的 qcow2 文件（`qemu-img create -b`），创建虚拟机时不需要复制整个镜像。磁盘大小在创建时指定，修改时只允许增大。

#### 4.6.3 首次启动

首次启动通过 cloud-init NoCloud 数据源初始化。Cago 生成 `cidata.iso`，其中包含 `user-data`、`meta-data` 和 `network-config`，完成以下操作：

- 创建用户 `cago`，并写入 SSH 公钥；
- 安装 `sshfs`。

这些配置由 Cago 内部生成，不对用户开放。由于需要安装软件包，虚拟机首次启动时必须能够访问网络。

agent 通过轮询 SSH 是否可用，并检查 cloud-init 是否执行完毕，来判断虚拟机是否就绪。

### 4.7 QEMU 的分发

Cago 只使用随 Cago 分发的 QEMU，不使用宿主机上已安装的 QEMU，也不在 `PATH` 或 `%ProgramFiles%` 中查找 QEMU。这样可以：

- 由 Cago 统一控制 QEMU 的版本和补丁，保证行为可复现；
- 避免宿主机上 QEMU 的版本或配置影响 Cago；
- 不需要管理员权限，也不修改宿主机环境。

QEMU 的源码和构建配置位于 [CagoDev/QEMU](https://github.com/CagoDev/QEMU)（分支 `whpx-nested-fix`）。该分支基于上游 QEMU 11.1.93（11.2 RC），并包含两个尚未进入上游的 WHPX 补丁：

| 补丁 | 解决的问题 |
|---|---|
| `whpx: i386: only do partition reset when exposed` | Windows 11 之前的系统和 Windows Server 2022 没有提供 `WHvResetPartition` |
| `whpx: i386: make nested virtualisation init failure non-fatal` | 在部分较老的 CPU 上，WHP 报告支持嵌套虚拟化，但实际无法启用 |

构建在 `fedora-win64-cross` 容器中交叉编译，配置为 `--target-list=x86_64-softmmu --enable-whpx --enable-slirp --enable-tools`，版本标识为 `cago-whpx-nested`。

分发方式：

1. 以免安装的压缩包形式发布到 GitHub Release。
2. 每个 Cago 版本固定对应一个 QEMU 版本，并记录其 sha256。
3. QEMU 安装在 `~/.cago/runtime/qemu/<版本>/` 下。Cago 在使用前校验文件的 sha256，并确认 `-version` 的输出中包含版本标识。
4. 上游合并上述补丁后，改为基于上游源码构建，仍由 Cago 自行构建和分发。

#### 4.7.1 现有安装程序的分析

对 CI 产物 `qemu-setup-dd974ecfdb.exe`（sha256 `d95b1b66…abea2`）的检查结果：

| 项目 | 结果 |
|---|---|
| 解包方式 | 可以用 7-Zip 直接解包，共 195 个文件，解包后 507 MB（安装程序 72 MB） |
| 版本 | `QEMU emulator version 11.1.93 (cago-whpx-nested)`；加速器 `tcg`、`whpx` |
| 调试信息 | `qemu-system-x86_64.exe` 为 81 MB，其中约 52 MB 是 DWARF 调试段，没有 strip |
| DLL 依赖 | 由于构建时启用了 GTK 和 SDL，`qemu-system-x86_64` 在导入表中直接依赖 51 个 DLL（共 67 MB），无法只删 DLL 来精简；`SDL3.dll` 不在任何 exe 的导入表中 |
| 无关文件 | 其他架构的固件（aarch64、riscv64、loongarch64 的 edk2 镜像共 224 MB，以及 ppc、sparc、hppa、hexagon 等固件）、`qemu-io.exe`、键盘映射、图标、NSIS 自身的 `$PLUGINSDIR` |
| 缺失文件 | `share/firmware/60-edk2-x86_64.json` 引用了 NVRAM 模板 `edk2-i386-vars.fd`，但安装程序中没有这个文件，因此无法使用可写 NVRAM 的 UEFI 启动 |

解包得到的文件可以用于开发，但不适合直接作为分发包。

#### 4.7.2 分发包的构建要求

分发包应当在 CI 中由专门的步骤生成，不从安装程序中解包。不需要修改 QEMU 源码，但需要调整构建配置：

- 关闭图形界面相关功能（GTK、SDL、VNC、OpenGL 等），只保留无头运行所需的功能，从而去掉大部分 DLL 依赖。具体的 configure 选项需要实测确认 [待验证]。
- 对 exe 和 DLL 执行 strip。
- 只收录 x86_64 目标所需的固件：`bios-256k.bin`（SeaBIOS）、`edk2-x86_64-code.fd` 和 `edk2-i386-vars.fd`（UEFI）、`kvmvapic.bin`、`linuxboot_dma.bin`、`efi-virtio.rom`。
- 只收录 `qemu-system-x86_64.exe` 和 `qemu-img.exe`，不需要 `qemu-system-x86_64w.exe`。
- 收录许可证文件：`COPYING`、`COPYING.LIB`、`edk2-licenses.txt`，并在 Release 说明中注明对应的源码提交。
- 生成文件清单和 sha256，供 Cago 校验。

### 4.8 配置与数据目录

#### 4.8.1 目录结构

所有配置和数据默认存放在 `~/.cago`（Windows 上为 `%USERPROFILE%\.cago`）下。设置环境变量 `CAGO_HOME` 可以更改该位置。

配置与数据分开存放：`vms/` 下只有用户可编辑的配置，`data/` 下是由 Cago 维护的磁盘、状态和日志。

```
~/.cago/
├── config.yaml              # 全局配置
├── vms/                     # 虚拟机配置
│   └── <名称>/
│       └── vm.yaml
├── data/                    # 虚拟机数据
│   └── <名称>/
│       ├── disk.qcow2       # 系统盘
│       ├── cidata.iso       # cloud-init 数据
│       ├── state.json       # 运行状态，仅由 agent 写入
│       ├── known_hosts      # 虚拟机的 SSH 主机密钥
│       └── logs/
├── images/                  # 基础镜像缓存
├── runtime/
│   └── qemu/<版本>/         # 随 Cago 分发的 QEMU
├── ssh/                     # Cago 使用的 SSH 密钥
└── run/                     # 锁文件
```

这样划分的原因：

- 配置目录可以单独备份、用版本控制管理或分享，不会带上体积较大的磁盘文件。
- 用户编辑配置时，不会与 agent 写入的状态文件发生冲突，也不会误改磁盘等数据文件。

#### 4.8.2 配置文件

- 每个虚拟机的配置放在 `vms/<名称>/` 目录下。当前版本只有 `vm.yaml` 一个文件；以后增加的配置按用途使用固定的文件名（例如 `network.yaml`），除 `vm.yaml` 外均为可选文件，缺失时使用默认值。不采用"目录下所有文件按顺序合并"的方式，以便出错时可以直接定位到具体文件。
- 虚拟机配置不继承全局配置，每个虚拟机的配置都是完整的。
- 每个配置文件独立写入：先写入临时文件，再通过重命名替换原文件，避免写入中断时留下损坏的文件。
- 每个配置文件都包含 `version` 字段，用于在格式变化时进行迁移。

`vm.yaml` 示例：

```yaml
version: 1
cpus: 2
memory: 4GiB
disk: 20GiB
```

#### 4.8.3 虚拟机名称

虚拟机名称同时用作目录名，因此限定为：小写字母、数字和 `-`，以小写字母开头，长度不超过 32 个字符。只允许小写字母，可以避免 Windows 文件名不区分大小写造成的冲突（`Work` 与 `work`）。

此外，Windows 保留的设备名（`con`、`prn`、`aux`、`nul`、`com1`–`com9`、`lpt1`–`lpt9`）虽然符合上述字符规则，但不能用作目录名，因此也不能用作虚拟机名称。

#### 4.8.4 权限

`ssh/` 目录只允许当前用户访问：在 Windows 上通过 ACL 移除其他用户和组的访问权限；在 macOS 和 Linux 上设置权限为 `0700` / `0600`。

## 5. 代码结构

代码的分层、包划分、依赖规则和测试策略见 [code-structure.md](code-structure.md)。

## 6. 依赖

| 用途 | 依赖 | 说明 |
|---|---|---|
| 参数解析 | 标准库 | 当前版本只有 `-d` 一个选项，不需要命令行框架 |
| TUI | `charm.land/bubbletea/v2`、`charm.land/lipgloss/v2`、`charm.land/bubbles/v2`、`github.com/charmbracelet/huh` | Bubble Tea v2 已发布 [已核实] |
| YAML | `github.com/goccy/go-yaml` | `gopkg.in/yaml.v3` 已停止维护 |
| 日志 | `log/slog` | agent 以 JSON Lines 格式输出日志 |
| SSH | `golang.org/x/crypto/ssh` | 进入虚拟机、目录挂载、密钥生成 |
| 终端 | `golang.org/x/term` | raw 模式与终端尺寸 |
| Windows API | `golang.org/x/sys/windows` | Job Object、ACL、进程创建 |
| 命名管道 | `github.com/Microsoft/go-winio` | CLI 与 agent 之间的通信 |
| 网络栈 | `github.com/containers/gvisor-tap-vsock`（Apache-2.0）、`gvisor.dev/gvisor`（Apache-2.0） | 使用 `virtualnetwork` 包 |
| SFTP | `github.com/pkg/sftp`（BSD-2-Clause） | 使用 request server |
| QMP | 自行实现 | 协议简单，自行实现便于控制连接方式；备选 `github.com/digitalocean/go-qemu/qmp` |
| ISO9660 | `github.com/kdomanski/iso9660` | 生成 cloud-init 数据盘 [待验证：维护状态] |
| 发布 | GoReleaser | |

外部程序：随 Cago 分发的 QEMU（`qemu-system-x86_64.exe`、`qemu-img.exe`）。

Go 模块路径为 `github.com/CagoDev/cago`。各依赖的具体版本在引入时确定，并通过 `go.mod` 固定。

## 7. 安全模型

**基本假设：虚拟机内部的一切都不可信。** 访问控制在宿主机一侧的 agent 进程中执行，不依赖虚拟机内部的配置。

| 关注点 | 当前版本的处理 | 执行位置 |
|---|---|---|
| 宿主机文件的可见范围 | 只有用户执行 `cago -d` 时所在的目录会被挂载；从 TUI 进入时不挂载任何目录 | `agent` |
| 越出挂载目录 | SFTP 服务拒绝挂载根目录以外的路径，不跟随指向外部的符号链接和目录联接 | `mount` |
| 访问宿主机本地服务 | 不启用网关到宿主机回环地址的映射 | `netstack` |
| 宿主机其他进程接入 | 网络连接点只接受一个连接；SSH 不在宿主机上监听端口；命名管道只允许当前用户访问 | `netstack`、`platform` |
| 登录凭据 | 私钥只保存在宿主机上，只允许当前用户读取；连接时核对虚拟机的主机密钥 | `guestssh`、`platform` |

Cago 提供安全的默认行为，但不限制用户主动开放的范围。例如，用户在磁盘根目录下执行 `cago -d` 时，Cago 会按用户的选择挂载整个磁盘。

## 参考资料

- Lima 驱动接口：https://github.com/lima-vm/lima/blob/master/pkg/driver/driver.go
- Lima 内部数据结构：https://lima-vm.io/docs/dev/internals/
- Lima v2.3 发布说明：https://www.cncf.io/blog/2026/11/08/lima-v2-3-native-on-windows-vmnet-on-linux-and-menu-tui/
- Lima HCS 驱动：https://lima-vm.io/docs/config/vmtype/hcs/
- Lima AI Agent 文档：https://lima-vm.io/docs/examples/ai/
- lima-vm/sshocker（reverse-sshfs 实现）：https://github.com/lima-vm/sshocker
- Podman machine 配置与 VMProvider：https://github.com/containers/podman/blob/main/pkg/machine/vmconfigs/config.go
- gvisor-tap-vsock：https://github.com/containers/gvisor-tap-vsock
- QEMU 9p 文档：https://wiki.qemu.org/Documentation/9p
- Debian 13 cloud image：https://cloud.debian.org/images/cloud/trixie/
- CagoDev/QEMU：https://github.com/CagoDev/QEMU
