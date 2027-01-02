# 本机账号启动器

Node 上配置好的 Codex、Claude 和 Antigravity 账号可以直接从终端启动，并在 Mira Server 不可用时继续工作。
启动器只依赖 Node 身份目录中的本地文件，不需要 Server、Web 登录或额外 CLI 凭据；
Server 可达时额外注入 Mira 指令（见下文）。

```bash
mira agy --account <selector> --continue  # 用 AGY 继续当前工作目录的上一次本地对话
mira accounts                      # 列出本机 Codex / Claude / Antigravity 账号（离线可用）
mira claude                        # 交互选择 Claude 账号后启动 Claude Code
mira claude --account <selector> -p "..."
mira codex                         # 交互选择 Codex 账号；Server 可达时写入 PostgreSQL
mira codex --account <selector> --offline exec "..."
```

## 选择账号

- 不传 `--account` 时，终端里会列出该引擎的全部账号，输入编号、selector 或名称；直接回车
  重复上次的选择（`*` 标记，记录在 `accounts/cli-recent.json`）。这只是“最近使用”，不是默认账号。
- 只有一个账号时直接使用它。非终端（脚本、Agent）且有多个账号时失败并列出可用 selector，
  不会猜测。
- selector 可以是 Node 账号 UUID、至少 4 位的唯一 UUID 前缀、精确账号名称（不区分大小写）、
  Claude 订阅登录邮箱，或 `local`（尚未接收 Server 账号列表时的本机 Codex home）。
- 被 Mira 停用、未登录或缺少 API key 的账号会显示原因，不能被选中。
- Mira 选项必须写在引擎参数前；`--` 或第一个未知参数之后的内容原样传给对应的原生 CLI。

## 账号环境与代理

启动器复用托管运行时的账号环境：

| | Codex | Claude |
| --- | --- | --- |
| 配置目录 | 账号自己的 `CODEX_HOME` | 账号私有的 `CLAUDE_CONFIG_DIR` |
| 凭据 | `auth.json`、托管 `profile.json` 与环境文件 | 订阅 OAuth 或 API key / Bedrock |
| 默认参数 | `never`、`danger-full-access`；非官方 API 服务商或开启明文兼容时额外附加 `features.mira_plaintext_context=true` 与 `agents.max_threads=1000` | 账号 model、effort |
| 代理 | 账号 egress | 账号 egress |

三种引擎的 CLI 与托管会话均使用账号的独立代理。本机 Node 在线时，CLI 通过 Unix 套接字或 Windows 命名管道租用同一账号入口。Mira 内建 HTTP 和 SOCKS 入口，按配置连接 HTTP 或 SOCKS5 上游。相同的上游和凭据共享转发后端，各账号分别记账。显式配置 `MIRA_NODE_SING_BOX` 可继续使用指定的外部 sing-box。最后一次使用结束后，Node 短暂保温再回收。远端 Server 离线不会影响本机租用；本机 Node 未运行时，CLI 启动私有网关并在退出时回收。

Claude 启动器与托管会话共享固定版本的原生 CLI 缓存。首次启动会按操作系统、架构和 Linux libc 下载官方平台包，校验 SHA-512 和 CLI 版本后原子写入缓存。已有安装可以使用显式的 `MIRA_NODE_CLAUDE_BINARY`、已准备的本地原生包、旧 SDK 中的 CLI 或 `PATH` 上的 `claude`。缓存可离线复用。

启动器与 Web 托管会话共享同一个账号目录，不复制凭据：OAuth refresh token 轮换后，复制出来的
另一份凭据会失效。不要在启动的会话里 `/logout` 或重新登录，凭据变更应在 Mira 账号页完成。

## 会话保存位置

- **Codex，Server 可达**：使用 Mira PostgreSQL ThreadStore，并带上账号绑定，与 Web 会话一致。
- **Codex，Server 不可达或 `--offline`**：启动时提示后回退到离线模式，rollout 保存在该账号
  `CODEX_HOME/sessions`。`--online` 要求 Server 可达，否则失败而不回退。
- **Antigravity** 使用固定版本的原生 AGY，首次按需准备。支持 Google 登录或 Gemini API key。相同账号和工作目录的 `--continue`、`--conversation` 使用原生历史。CLI 会话保存在执行机。Google CLI 与托管令牌同步器看到同一份可原子替换的账号令牌。
- **Claude**：始终只写该账号目录下的原生 transcript，不镜像到 PostgreSQL，Web 中看不到。

离线会话是 Server 故障时的应急路径，不是第二个权威存储。它们不会自动合并回 PostgreSQL。

## Mira 指令注入

Server 可达时，启动器向 `GET /v1/nodes/{本机 Node ID}/launcher-instructions`（只接受本 Node 凭据，
3 秒超时）取回与托管会话完全相同的两段 Developer 指令：Mira CLI 用法（含 `conversation read`）
和该 Node 配置的 Developer instructions 文件。文本由 Server 渲染，两种入口不会分叉。

- **Codex**：作为 `-c developer_instructions=...` 放在启动器默认参数里，位于用户参数之前；内容是
  账号 config override（若有）或 `CODEX_HOME/config.toml` 中原有的 `developer_instructions`
  加上 Mira 两段（旧的 Mira 段先去掉）。显式 `-c developer_instructions=...` 仍然整体覆盖它。
- **Claude**：用 `--append-system-prompt` 追加；用户自己的 `--append-system-prompt` 会合并到同一个
  参数里。用户给了 `--append-system-prompt-file` 时不注入并提示。
- 指令文件读取失败只提示并跳过该段（托管会话则会拒绝请求），CLI 段照常注入。
- Server 不可达、Codex `--offline`，或传入 `--no-mira-instructions` 时不注入：这些指令里的能力
  （跨 Node SSH、文件、读对话）都需要 Server。Claude 启动器因此多一次最长 3 秒的探测。

## 本地账号索引

账号名称、启用状态以及 Codex 的 desired 配置（config overrides、环境文件、继承变量、Codex 路径）
保存在 Server。Node 每次收到 Server 确认的 desired state 后，把启动所需的部分写入
`<identity-dir>/accounts/local-index.json`（Unix 权限为 0600，仅在内容变化时重写）。Windows LocalSystem 写入时，为受保护的安装身份 ACL 中明确获准读取的个人用户提供索引只读权限。

- 它是可丢弃的缓存，不是权威数据；Server 不可达时不会被改写。
- Server 在注册和心跳响应中附带 `claudeAccounts` 和 `antigravityAccounts`（仅 ID、名称、启用状态），用于给 Claude 账号显示名称。
  旧 Server 不返回该字段时保留已缓存的名称。
- 索引出现之前创建的账号仍能从 `accounts/<id>/` 目录发现，只是没有名称。

## 范围

- Android Node 不支持本机 Agent 启动器。
- Server 侧的“Node 默认账号”仍然存在（旧安装的 App Server 实例）。启动器不依赖它：
  在菜单里它只是一个普通条目。


### 账号网关端口

每个账号的 `account-egress/<id>/config.json` 用 `listenPort` 固定网关端口。引擎和工具分别监听
`127.0.0.1` 和 `127.0.0.2` 的同一端口。修改代理时保留端口，避免破坏已准备的系统规则。
分配新端口前，Node 和独立 CLI 都读取已配置账号的端口，包括当前未启动的账号。
共享代理、ThreadStore 转发、App Server、Supervisor 控制接口和 Windows SSH 临时监听均避开这些端口。
如果其他程序占用固定端口，账号启动会失败，释放端口后即可重试。

### 查看账号网关连接

执行机将经过账号回环代理的 TCP 连接写到
`account-egress/<账号 ID>/connections.jsonl`，并保留一份 `.1` 轮转文件，每份约 4 MiB。
CLI 与 Node 写入同一账号目录。每行包含起止时间、账号、目标主机名和端口（能从 CONNECT
或 HTTP 绝对地址读出时）、网关两端转发的字节数与错误类别。只记录元数据，字节计数含代理握手。
网关状态的 `lostFlowRecords` 表示本管理器发生的队列、连接容量或写盘损失。
网关只统计经过入口的连接。系统拒绝事件和可得的域名证据单独记录，HTTPS 隧道内的多个请求共用连接统计。

## 系统出站限制与连接历史

账号的自动模式会在启动前验证拦截规则。内核能力或启动身份权限不足时，终端和账号连接历史显示「仅代理配置」，忽略代理的请求可能直连。选择「必须强制代理」会在无法验证规则时拒绝启动。规则状态异常时两种模式都阻止启动。系统出站拦截仅限制已登记的执行引擎二进制本身（`codex`、`claude`、`agy` 及直属的 Claude worker 根进程），引擎入口一律使用选定上游；引擎拉起的其他工具子进程全部放行，可直接使用本机网络，若走账号回环网关则按工具通道按供应商域名分流。原版引擎继续自行执行工具。系统 DNS 使用原有解析路径。

Windows 在原用户的受限令牌中增加账号专属的限制 SID。原生子进程继承标记，WFP 阻断规则限定在已登记的执行引擎可执行文件本身（启动探针使用单独的探针 SID），其余工具子进程直接使用本机网络。规则保留原有防火墙的阻断决定。安装规则需要管理员权限；现有的 LocalSystem Node 可在 CLI 租用入口时为管道对端的实际 Windows 用户登记引擎并准备规则。每次启动都用该用户的实际令牌校验结果。

Linux 与 WSL 使用 cgroup v2、BPF LSM、BTF、bpffs，以及 IPv4、IPv6 和 Unix socket 的 cgroup 钩子。Node 和引擎继续以原用户运行。管理员可以运行 `mira egress-guard-setup --help` 查看一次性准备命令。systemd 安装可以使用仓库的 `scripts/install-egress-guard.sh`，参数依次为已验证的发行镜像、可信 SHA-256、账号出口目录、委派的 cgroup 父路径、UID、GID。它从受管理员保护的副本运行同一个 Mira 程序，通过 path 和 timer 单元在配置变化和重启后准备规则。更新此副本时重新使用新发行镜像及其校验值。Nix 管理的服务在拥有该主机的配置仓库中声明相应单元。WSL 普通终端默认位于 systemd 用户树之外。若账号规则位于本用户委派的 cgroup，前台 Mira 会在权限检查失败时请求用户管理器创建临时 scope，再重试内核检查。终端、工作目录和文件描述符保持可用。

在「账号 → 网络连接」可按时间、节点、域名/IP 和结果筛选，也可合并已显示的重复拒绝。代理握手提供确切域名；WSL 可将同一进程普通 UDP DNS 答案在 TTL 内关联到拒绝 IP。Windows 单独列出已标记进程的 DNS 查询；事件没有 TTL。短命进程、加密解析和缓存命中可能没有 DNS 记录。Node 优先写入有界本地日志，Server 恢复后按游标补传，去重写入 PostgreSQL。日志轮转、采集不可用和记录缺失分别显示。记录不含请求正文、代理凭据、URL 路径或查询参数。

配置账号代理时，在线 Codex CLI 与 App Server 通过同一个账号网关回传历史。
每个运行实例使用自己的短期凭据，退出后撤销。Node 按原来的网络配置连接 Mira Server。
离线 Codex CLI 仍使用本地历史。Claude 的原生订阅模型别名由 Claude Code 解析。
账号索引可以包含 App Server 上一次使用的存储配置。CLI 读取索引时会跳过这些存储项，并按本次在线或离线模式选择历史存储。
