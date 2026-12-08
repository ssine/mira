# Antigravity 托管会话 v1

Mira Server 的 PostgreSQL 保存 Antigravity 托管会话的有序事件和原生恢复状态。Mira Node 通过反向通道接收控制请求，通过带 Node 身份的 HTTPS 请求向 Server 持久化。每次执行都在新的私有目录中启动 Google 的 `agy acp`。项目工作目录由用户选择，独立于临时运行目录。

## 配置与运行

在「Agent 账号」中选择 **Google Antigravity**、执行 Node 及认证方式。Gemini API key 可配置兼容服务地址。Google 登录使用官方 CLI 的浏览器授权流程，可粘贴授权码或回调地址。Node 保管账号密钥和刷新令牌。Server 记录绑定、认证类型、默认模型、就绪状态及公开的出口设置。

桌面 Node 上报 `antigravityRuntimeV1`。首次准备时，Node 下载固定的 Google Antigravity CLI 1.5.25，校验发行文件 SHA-512，并检查运行时版本。执行机需要支持 `node:sqlite` 在线备份的 Node.js 22.16 或更高版本。可用 `MIRA_NODE_AGY_NODE` 指向 Node.js，用 `MIRA_NODE_AGY_BINARY` 指向已安装的同版 AGY 绝对路径。账号可选择 Google 托管出口配置档。[官方认证说明](https://antigravity.google/docs/install/?tab=cli)

Mira 启动 AGY 时设置 `AGY_CLI_DISABLE_AUTO_UPDATE=true`。这样查询额度的 `agy usage --json` 也会跳过后台更新，托管版本随 Mira 发布升级。

Mira 为登录及执行设置 `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`。每个 Google 账号保留自己的 `antigravity-oauth-token`。登录成功后，Node 只从临时目录取走该文件。每个会话、模型探测和额度查询各用独立的原生目录，支持同时使用同一账号。短时文件锁保护账号令牌的比较与原子替换。worker 在运行期间同步原生刷新结果，结束时再次核对，旧副本不能覆盖已轮换的刷新令牌。已过期令牌的启动刷新通过账号专属锁协调。退出账号删除本地托管令牌。

共用对话页使用 ACP 协商的模型选项，可发送附件、查看工具活动与编辑、回答问题、在运行中追加输入或中断，再从另一浏览器打开。工具默认获准执行。Node 收到 ACP `session/request_permission` 时选择 `allow_once`，或使用可用的 `allow_always`，将原始请求和自动答复保存为 `permission` 事件后回复原生进程。`elicitation/create` 继续显示问答表单，等待用户输入。历史权限问答仍可回放。项目规则由原生 AGY 加载，Mira 的 Node 指令及 CLI 路径写入本轮私有 `GEMINI.md`。stdio MCP 适配器使用本轮的回环地址和临时凭据调用共享设备工具，Mira Node 身份留在父 worker。命令行可以使用 `mira conversation search <关键词> --engine antigravity` 和 `mira conversation read <会话 ID>`。

- **标题**：上报 `antigravityTitleV1` 的 Node 接受管理员 `POST /v1/antigravity/runtimes/{nodeId}/title` `{nodeAccountId,prompt,model?}`（`prompt` 不超过 64 KiB），在空临时目录内禁用全部工具权限运行一次无状态 ACP 请求，优先选用可用 Flash 模型与低思考档，返回 `{text}`。新建会话发出首条消息时自动生成标题，菜单支持重新生成；`PATCH /v1/antigravity/sessions/{id}` 支持 `expectedTitle` 并发比对（冲突返回 409），避免覆盖用户同时进行的手动重命名。
- **上下文压缩**：`agy 1.5.25` 触发自动压缩或手动 `/compact` 时会将检查点写入会话 SQLite `steps`（`step_type = 23`）。worker 在恢复后跳过历史步骤索引，于运行期间和轮次结束时捕获本轮新增检查点并持久化 `compaction` 事件（含触发方式、压缩前 token 及摘要），Web 与 CLI 读取投影结合后续 `usage_update` 展示压缩前后 token 及可折叠摘要。[Google ACP 文档](https://antigravity.google/docs/ide/extensions/acp/)
- **分支（整段或任意轮次结束位置）**：管理员 `POST /v1/antigravity/sessions/{id}/fork` `{requestId,lastTurnId?}`（按 `requestId` 幂等，参数不一致返回 409）从 `lastTurnId`（缺省取 `saved_turn`）沿 `base_turn` 因果链克隆已完成/已中断轮次的快照分块、事件和消息索引到独立新会话，并标记克隆轮次 `inherited = true`、记录 `forked_from_session_id`/`forked_from_turn_id` 且自动编号标题。后续首轮请求 `GET /v1/antigravity/storage/{turn}/base` 会得到 `fork: true`，worker 恢复快照后调用 ACP `session/fork` 生成独立原生会话 ID，并在打包新快照前清理旧 `base.nativeId` 文件。继承轮次不计入分支会话的总费用与用量统计（`scope: "fork"`）。

## 存储与恢复

1. 浏览器用不同的请求 UUID 创建会话和发起轮次。Server 在会话锁下记录轮次、账号、执行 Node、运行时实例和上一个已确认快照。相同请求体重试返回原来的 ID。同一 ID 的不同内容产生冲突。
2. Node 从 `GET /v1/antigravity/storage/{turn}/base` 读取已确认清单，从 `base/{ordinal}` 获取分块。在新目录校验大小、路径和摘要后，首轮调用 ACP `session/new`，续聊调用 `session/load`。只有新一轮的输出写入 Mira 的有序历史，加载时的原生回放不重复追加。
3. Node 使用 `POST events/{operationId}` 持久化 ACP 通知，保留未知字段。搜索索引提取用户与助手正文，网页和 CLI 通过各自的读取投影展示工具、问答及错误。运行中即可读取已送达事件。
4. 原生进程停止后，Node 对会话 SQLite 文件执行在线备份，将恢复所需的会话数据库、批注、会话工件按路径和长度打包，分为最长 1 MiB 的切片。切片通过 `PUT parts/{ordinal}` 上传，按会话及 SHA-256 去重。
5. `POST finish` 携带原生会话 ID、版本、分块数、总长度及有序分块摘要。Server 校验连续序号，在同一事务中写入完成回执、终止事件并推进可恢复版本。相同完成回执可重试。存储失败的轮次保留诊断和已收到的事件，下一次续聊从上一次确认点开始。

只有轮次绑定的 Node 能读取其恢复数据并上传，过期轮次不能覆盖后继轮次。Server 在调度结果不明时向原运行时核验。运行时登记待执行的轮次 UUID，并在确认停止前阻止延迟到达的启动消息。失联的实例保留占用，直到取得可信的退出记录。整个过程只重试存储或状态查询。

## 验证范围

常规回归覆盖轮次所有权、启动与对账的竞争、并发完成回执、追加输入重试、损坏分块、旧快照保护、CLI 读取、搜索以及三个引擎的账号与页面投影。

已在同一台 WSL 执行机上用官方 AGY 1.5.25、正式 Mira 接口和一次性 PostgreSQL 完成验证。第一轮命令生成随机值。清空该轮运行目录后，第二轮从数据库恢复原生工具历史并准确返回该值。重试发送后，命令仍只执行一次。真实 CLI 还完成了两个测试账号的隔离登录、Mira 设备工具调用、运行中追加和中断。Google OAuth 和 Gemini 模型服务使用本地替身。此次实验保留在仓库外，后续升级可按需复验。另以同一真实 Google 订阅并发完成两次短对话，核验各自回复和 PostgreSQL 恢复点，同时读取四个额度窗口。Windows、macOS 上的原生 AGY 对话仍待实机验收。
