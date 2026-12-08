# Cago 网络出口策略设计

| 项目 | 内容 |
|---|---|
| 状态 | 草案（Draft），尚未实现 |
| 最后更新 | 2026-12-08 |

本文档描述为每个虚拟机配置上游代理和访问策略的设计。虚拟机网络的基础结构见 [architecture.md](architecture.md) §4.3。

文中标注 **[已核实]** 的结论来自「参考资料」一节列出的一手资料。

---

## 1. 目标

- 每个虚拟机可以单独配置上游代理。配置后，虚拟机的全部出站流量都必须经过该代理，虚拟机内部的任何配置（包括 root 权限下的修改）都无法绕过。
- 可以按域名限制虚拟机能够访问的目标。
- 记录每个虚拟机的出站连接，包括目标域名、时间和流量。

## 2. 设计

### 2.1 自行实现 TCP 转发

gvisor-tap-vsock 提供的 TCP 转发器（`forwarder.TCP`）直接从宿主机发起连接，没有提供替换拨号逻辑的接口 [已核实]，无法满足"强制经过上游代理"的要求。因此，启用代理时，Cago 继续复用 gvisor-tap-vsock 的 `tap`、`dhcp` 和 `types` 包，但基于 gVisor 的 `tcp.NewForwarder` 自行实现 TCP 转发。已有其他项目采用同样的组合方式 [已核实]。

```
虚拟机 virtio-net ──stream──▶ tap.Switch ──▶ gVisor 网络栈
                                             ├─ DHCP（复用 gvisor-tap-vsock）
                                             ├─ DNS（自行实现，fake-IP）
                                             ├─ TCP 转发（自行实现）──▶ 策略判定 ──▶ 拨号器
                                             │                                    ├─ 直连
                                             │                                    ├─ SOCKS5
                                             │                                    └─ HTTP CONNECT
                                             └─ UDP：默认丢弃（DNS 除外）
```

### 2.2 DNS 与域名策略

DNS 采用 fake-IP 方式：虚拟机查询域名时，DNS 服务从保留地址段（例如 `198.18.0.0/15`）中分配一个地址作为应答，并记录地址与域名的对应关系。TCP 转发器收到连接后，根据目标地址还原出原始域名，用于：

- 按域名匹配白名单；
- 将域名（而非 IP 地址）交给上游代理解析，避免 DNS 查询绕过代理；
- 在出站日志中记录域名。

### 2.3 默认策略

| 流量 | 处理方式 |
|---|---|
| 配置了代理时的 TCP 出站连接 | 全部经过上游代理 |
| 宿主机回环地址、网关地址 | 拒绝 |
| 启用白名单时直接访问 IP 地址 | 拒绝 |
| UDP（包括 QUIC） | 丢弃，客户端通常会退回到 TCP |
| IPv6 | 不启用 |

### 2.4 上游代理协议

Cago 支持 SOCKS5 和 HTTP CONNECT 两种上游协议，分别使用 `golang.org/x/net/proxy` 和自行实现的 HTTP CONNECT 拨号器。

需要使用其他代理协议（例如 Shadowsocks）时，推荐的方式是由宿主机上已有的代理客户端提供 SOCKS5 或 HTTP 端口，Cago 将流量转交给该端口。如果以后需要在 Cago 内直接支持更多协议，可以评估以下项目的拨号实现：

| 项目 | 许可证 | 说明 |
|---|---|---|
| [xjasonlyu/tun2socks](https://github.com/xjasonlyu/tun2socks) | MIT | 基于 gVisor，将 TUN 流量转交给代理，结构与本设计最接近 |
| [MetaCubeX/mihomo](https://github.com/MetaCubeX/mihomo) | MIT | 支持的代理协议最多，但作为库引入时依赖较多 |

## 3. 安全考虑

| 威胁 | 防护措施 |
|---|---|
| 绕过代理直接访问网络 | 虚拟机只连接用户态网络栈，所有出站连接都经过拨号器 |
| DNS 查询绕过代理 | fake-IP DNS，域名交由上游代理解析；虚拟机无法访问外部 DNS 服务器 |
| 访问宿主机本地服务 | 拒绝访问网关和回环地址 |
| 数据外泄 | 域名白名单限制可访问的目标 |

## 参考资料

- gvisor-tap-vsock forwarder 包：https://pkg.go.dev/github.com/containers/gvisor-tap-vsock/pkg/services/forwarder
- 组合使用 gvisor-tap-vsock 组件的示例：https://github.com/simular-ai/agent-s/blob/c07f2b0596a40f9e8988212b52320c980444682a/app/macos/SandboxNetworkRuntime/network.go
- gVisor：https://github.com/google/gvisor
