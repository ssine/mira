# Agent 账号出站隔离验证

Mira 1.0.161 的账号网关按供应商规则分流。遵循代理配置的程序会经过账号网关，其中可以记录 TCP 连接。本目录独立构建，测试使用临时地址、进程和账号标签，可以复现系统强制隔离距离上线还缺哪些能力。

## 目标

```mermaid
flowchart LR
  E[账号的原生引擎进程] --> G{操作系统出站限制}
  G -->|唯一允许的公网访问入口| A[本机账号网关]
  G -->|其他直连或代理故障| F[失败]
  A --> P[该账号的独立代理]
  P --> V[供应商和其他公网目的地]
  A --> J[连接时间和收发字节数]
  E -->|执行用户命令| C[普通工具进程]
  C -->|内网、WSL、宿主机和一般公网| D[正常网络]
  C -->|供应商流量| A
```

出差时只需能连接账号选定的独立代理。各账号可以使用同一代理，也可以分别配置。网关应对引擎流量默认使用账号出口。普通工具继续使用原有网络。两者即使请求同一个域名，也可能需要不同的处理。域名可从代理握手中取得。每条 HTTPS 请求的时间和 HTTP/2 流的边界不能从一个加密 TCP 连接还原。

## Linux 和 WSL

`run-linux.sh` 需要 Go、可编译 BPF 的 Clang、Linux 头文件、iproute2 和有权限的 sudo。脚本在独立的网络与挂载命名空间中启动本地接收端。两个模拟账号并行运行，IPv4 分流测试给每个账号分配独立的 cgroup 和网关。WSL 的内核 PID 和当前 PID 命名空间可能不同，测试使用当前命名空间的 PID 作比较。

```sh
./experiments/agent-egress/run-linux.sh
./experiments/agent-egress/run-linux.sh delegated
./experiments/agent-egress/run-linux.sh native /absolute/path/to/claude /absolute/path/to/codex /absolute/path/to/agy
```

第二组测试把同一可执行文件硬链接到引擎与普通工具两个路径。它在专用 cgroup 中按实际执行文件所在目录识别角色。引擎只允许 TCP 到指定 IPv4 回环端口。测试覆盖 IPv4、IPv6、未连接的 UDP、本地解析服务使用的 Unix 套接字，以及创建原始网络或虚拟机通信套接字。BPF 链接固定在临时 bpffs 中。测试关闭加载器的句柄，然后关闭代理。普通子命令在两种状态下都应能够访问自己的接收端。

`delegated` 额外让普通用户用 `clone3(CLONE_INTO_CGROUP)` 启动测试引擎。这要求该用户在源与目标 cgroup 的共同祖先有相应权限。WSL 的用户服务下验证通过。Home Server 的现有 Mira 系统服务使用 `Delegate=no`，普通用户在其中启动测试返回权限错误。在同一机器临时建立 `Delegate=yes` 的专用服务后，普通用户从引擎第一条指令开始处于受限 cgroup，代理在线和中断、普通子命令联网的测试全部通过。为发行版接入，需要在不提升引擎权限的前提下准备 cgroup，管理重启和回收，并覆盖 CLI、托管会话、登录及凭据续期的实际启动路径。

`native` 需要三个真实 ELF 可执行文件的绝对路径和 Python 3。AGY 安装有 shell 启动器时，传入它执行的原生二进制。测试使用普通用户、临时空 HOME、合成 API key 和只有回环网卡的网络命名空间。网关只接收测试请求并返回 401。WSL 上实际用 Claude Code 2.1.341、Codex 0.170.0-mira.4 和 AGY 1.5.25 发起模型调用，网关分别收到 Messages、Responses 和 GenerateContent 请求。关闭网关后，三个客户端报错或重试到 20 秒测试时限。一个普通工具已确认可达的备用监听端在两阶段共收到零次引擎直连。此用例验证模型请求的网络路径，生产中的流式模型应答、授权工具、更新后的辅助进程和生命周期仍需分别覆盖。

## Windows

从本目录交叉构建测试程序，或在 Windows 上使用原生 Go 工具链。将程序和构建时保存的 SHA-256 交给管理员 PowerShell 运行。

```sh
GOOS=windows GOARCH=amd64 go build -o fixture.exe .
sha256sum fixture.exe
```

```powershell
.\run-windows.ps1 -Fixture .\fixture.exe -Sha256 <构建时的摘要>
```

程序在 Program Files 下的临时目录创建两个测试镜像。WFP 规则只匹配其中的引擎镜像，允许它连接本机测试代理，其余 IPv4、IPv6 和 UDP 流量由内核阻断。关闭 WFP 会话与代理后重新验证。UDP 接收端实际收到的包数决定是否通过，发送系统调用本身可能成功。

脚本给随机的 `.test` 子域添加临时 NRPT 规则，将系统解析请求送到本机测试服务器。即使 WFP 已阻断引擎的网络连接，普通 Win32 进程仍可通过 Windows DNS Client 取得该服务器的响应，代理关闭后同样如此。测试也创建临时的 AppContainer 和 LPAC 配置，分别检查解析、网关连通性和普通子命令。Windows 实机通过原生进程创建接口启动普通子命令，并分别连接网关外的回环端口和经授权的另一台内网主机。该主机通过普通 Windows 进程的 TCP 阳性对照。以下为同一次测试中的接收结果。

| 受测引擎的策略 | 引擎连账号网关 | 引擎直连内网主机 | 引擎的系统 DNS 查询抵达测试服务器 | 普通子命令连其他回环端口 | 普通子命令连内网主机 |
| --- | --- | --- | --- | --- | --- |
| WFP + AppContainer，无网络能力 | 成功 | 阻断 | 未收到 | 成功 | 失败 |
| WFP + AppContainer，授予公网和内网能力 | 成功 | 阻断 | 收到 | 成功 | 成功 |
| WFP + LPAC，无网络能力 | 失败 | 阻断 | 未收到 | 子进程创建被拒绝 | 子进程创建被拒绝 |

复测时可设置 `MIRA_FIXTURE_PEER` 为自有机器的数字 IP 和 TCP 端口。省略时只做本机测试。每次 DNS 查询使用新名称，排除旧缓存。测试仅传输合成流量。

要同时保留引擎的 DNS 隔离和普通工具的内网访问，需要把获准的工具调用放在独立的执行边界，或实现并验证等效的系统隔离。交付前需验证真实 CLI、托管会话、续期、引擎升级、网关故障、普通工具访问工作目录和网络。测试仅对临时镜像和测试域应用策略。

Windows 的系统解析与子进程行为见 [Microsoft DNS 客户端说明](https://learn.microsoft.com/en-us/windows-server/networking/dns/queries-lookups) 和 [Microsoft AppContainer 文档](https://learn.microsoft.com/en-us/windows/win32/secauthz/appcontainer-for-legacy-applications-)。
