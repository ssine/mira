# Google Antigravity CLI 接入计划

接入计划 · 2026-12-06 已完成单机存储与恢复 PoC

Google 将 Gemini CLI 的个人用户迁往 **Antigravity CLI**，可执行文件名为 `agy`。2026 年 6 月 18 日的变更覆盖原免费个人入口和 Google AI Pro、Ultra。Google 的公告为部分企业许可和付费 API key 保留了 Gemini CLI 入口。Mira 的第三个会话引擎建议选 Antigravity，标识为 `antigravity`。[Google 迁移公告](https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/)

Mira Node 可以充当 **Agent Client Protocol（ACP）客户端**，在用户选择的工作目录启动 `agy acp`，通过标准输入输出交换 JSON-RPC。Google 的 ACP 文档描述了文本、工具调用、文件 diff、权限请求、运行中追加指令、取消和重开会话。模型与思考级别由当前账号和客户端协商。[Google ACP 集成指南](https://antigravity.google/docs/ide/extensions/acp/)

## 托管会话的存储约定

**Mira PostgreSQL 是 Antigravity 托管会话的唯一权威来源。** 首版由数据库保存有序的会话历史，以及从每个已确认轮次继续原生会话所需的完整状态。执行 Node 上的会话 SQLite 文件可以作为运行时工作副本，清空后必须能通过 Mira Server 从数据库重建。账号凭据由 Node 管理，项目文件由工作区管理。

数据库提交是“本轮已保存、可继续”的确认点。Server 在同一会话版本下校验历史边界与配套的原生恢复数据，两者齐备后才发布可恢复版本。保存失败时保留上一个已确认版本，并让客户端看到本轮保存失败或结果待核实。重复提交只重试持久化，工具执行仍按原轮次对账。

## 单机 PoC 结果

在 WSL 上用 Google 官方 Linux amd64 `agy 1.5.25`（已核对发行清单的 SHA-512）、PostgreSQL 17.8 和同一工作区验证。每次启动都使用独立的用户目录和只有回环网络的网络命名空间。无状态本地 Gemini API 替身提供固定的工具调用，并从收到的原生工具历史中提取答案。ACP、命令执行和会话恢复均由真实 `agy` 完成。

1. 第一轮通过 `run_command` 生成随机值，工具在外部只登记执行次数和结果摘要。助手在本轮仅回复已完成。进程退出后，用 SQLite Backup API 为 `conversations/<原生会话 ID>.db` 生成一致性快照。
2. 使用仓库外的 Go overlay 给 Mira Server 挂载临时测试路由，通过真实 HTTP 入口和测试 Node 的认证，将本轮 ACP 记录及原生快照提交到一次性 Mira 数据库。删除整个原用户目录。只有会话 ID 的空目录收到 ACP 错误 `-32002 Session not found`。
3. 第二个空目录从 Mira Server 取回已确认版本，只还原这一个会话数据库文件，再以同一工作目录和原生 ID 执行 `session/load`。ACP 回放了用户消息、工具调用和助手回复，第二轮准确返回上轮工具结果。两轮合计执行工具 **1 次**。
4. HTTP 验证还覆盖了无凭据访问、相同操作重试、同一操作 ID 内容冲突和快照摘要错误。另一次分块写入实验中，448 KiB 快照拆为七块，中途断开事务后仍可恢复上一个版本，重试成功后仅新增一个版本。

此次覆盖单个根会话、同一 CLI 版本和相同工作目录。个人 Google 登录、原生子会话和工作区路径变化仍待分别验证。测试路由、CLI 二进制和昂贵的原生测试程序均放在仓库外。产品接入从 Node 运行时、正式存储接口和共用会话页继续。

## 交付顺序

### 1. 在一个隔离工作区验证原生协议

- 对官方发行版记录版本、来源和摘要。先用 Gemini API key 打通握手与两轮对话，使用 ACP 的 `gemini-api-key` 认证方式，并验证 CLI 的 `modelProvider: "gemini"` 和 `GEMINI_API_KEY` 组合。个人 Google 账号另测 `agy acp --login` 的远程验证码流程，以及同一操作系统用户下两个 Mira 账号的密钥环隔离。[Google 认证说明](https://antigravity.google/docs/install/?tab=cli)
- 让 Agent 修改一次临时文件。记录脱敏后的工具调用、diff、权限答复、运行中追加消息和取消事件。退出进程，再用原生会话 ID 和原工作目录重开，让第二轮引用第一轮的工具结果。记录加载历史与继续执行各自返回的事件，供后续回归复用。
- Google 文档描述了按工作目录组织的会话和本机 SQLite 存储。先验证能否通过公开接口保存和还原原生状态。若需使用 SQLite，则在写入停止后取得包含已提交 WAL 内容的一致性快照，识别同一会话所需的其他文件和原生子会话，并验证恢复数据与账号凭据可以分开保存。[原生会话管理](https://antigravity.google/docs/cli/conversations/)
- 根会话恢复采用上面的单机 PoC。后续引入原生子会话或新格式时，针对具体差异复用同机双目录方法。

### 2. 接入 Node 运行时、账号和 Mira 工具

- 在桌面 Node 增加独立 Antigravity 运行时，管理经过验证的 `agy` 版本、账号环境、进程树、取消和退出。Node 按实际能力上报支持情况，Server 通过现有反向通道下发控制。首轮覆盖 Linux/WSL 与原生 Windows，Android 继续提供设备能力。
- 从现有账号页配置 API key 和经隔离验证的 Google 登录。密钥与登录状态由执行 Node 持有，Server 记录账号绑定、认证类型和就绪状态。登录、刷新和模型请求沿用账号出口配置。
- 用本机 stdio MCP 适配器把 `home_nodes` 接到现有 `/v1/agent-tools`。复用工具目录、权限检查、输出上限和图片类型。通过经验证的原生规则入口注入 Node 的 Developer instructions 和 Mira CLI 绝对路径，并保留项目自己的 `AGENTS.md`。可在同一个测试 Node 上读取临时文件，验证目录发现和调用转发。[设备工具协议](../protocol/agent-tools-v1.md) · [Google MCP 文档](https://antigravity.google/docs/mcp/?tab=cli)

### 3. 接入 Server 存储和共用会话页

- 给 Antigravity 独立的会话、轮次和事件存储，关联 Mira 会话 ID、原生 ID、Node、账号、工作目录及运行时版本。通过与上一版 Server 兼容的扩展迁移加入这些表。保留原生会话记录及未知字段，网页显示和搜索由这些记录重建。将恢复数据分块传入 PostgreSQL，校验摘要后，在同一事务中发布历史边界、恢复数据引用和轮次保存状态。认证交换走独立控制通道。[Claude 会话协议](../protocol/claude-sessions-v1.md)
- 复用现有运行中轮次预留、所有权检查、请求去重和断线重连语义。写入回执丢失时使用同一操作 ID、同一请求体重试存储。启动或工具执行结果不明时保留待核实状态，通过原执行 Node 对账，避免再次投递产生副作用。
- 改造目前写死 Codex/Claude 的账号选择、会话分页和发送分派，接入项目侧栏、会话搜索以及 `mira conversation read/search`。同一页面展示实时文本、工具 diff、权限答复、追加指令、中断与重开。附件沿用执行 Node 上的文件路径。模型选择器使用 ACP 返回的选项。[Web 会话设计](web-console-design.md) · [会话索引](conversation-index.md)

### 4. 验收恢复与兼容性

- **首版恢复验收**。按上述同机双目录 PoC 验证正式存储接口能恢复原生上下文并保持工具执行次数。用轻量数据库测试模拟所有权变更，断言过时写入被拒绝。
- **故障验收**。覆盖浏览器刷新、重复提交、Node 重启、恢复数据损坏、数据库提交失败与回执丢失。发布前故障应保留上一可恢复版本，提交成功但回执丢失应返回原结果。换浏览器后能读到同一段已保存历史。用同名的三个引擎账号测试选择、分页、搜索与归属。
- 常规回归使用小型协议样本，覆盖提交、读取、校验和失败语义。真实 CLI 的恢复实验按需在发布或升级时运行。平台相关的账号登录和进程生命周期按各自实现验收。发布前回归已有 Codex/Claude 会话、旧 Node 的能力协商、数据库回滚、Web 内嵌资源同步和仓库基线检查。

The managed Go worker inherits the Node's network environment for events,
checkpoints and restore. It passes the account proxy to the native Antigravity
process, including account usage and token-refresh probes. Short-lived
title and usage operations receive only the configuration they need.
