# Antigravity 托管会话 v1

Mira Server 的 PostgreSQL 保存 Antigravity 托管会话的有序事件和原生恢复状态。Mira Node 通过反向通道接收控制请求，通过带 Node 身份的 HTTPS 请求向 Server 持久化。每次执行都为 Google 的 `agy acp` 指定私有的原生状态目录。项目工作目录由用户选择，与原生状态目录分开。

## 配置与运行

在「Agent 账号」中选择 **Google Antigravity**、执行 Node 及认证方式。Gemini API key 可配置兼容服务地址。Google 登录使用官方 CLI 的浏览器授权流程，可粘贴授权码或回调地址。Node 保管账号密钥和刷新令牌。Server 记录绑定、认证类型、默认模型、就绪状态及公开的出口设置。

桌面 Node 上报 `antigravityRuntimeV1`。首次准备时，Node 下载固定的 Google Antigravity CLI 1.5.25，校验发行文件 SHA-512，并检查运行时版本。会话 worker 作为 `mira antigravity-worker` 纯 Go 子进程内建在 Mira 二进制中（内置纯 Go SQLite 在线备份与 zstd），不再依赖宿主机 Node.js。可用 `MIRA_NODE_AGY_BINARY` 指向已安装的同版 AGY 绝对路径。账号可选择 Google 托管出口配置档。[官方认证说明](https://antigravity.google/docs/install/?tab=cli)

Mira 启动 AGY 时设置 `AGY_CLI_DISABLE_AUTO_UPDATE=true`。这样查询额度的 `agy usage --json` 也会跳过后台更新，托管版本随 Mira 发布升级。

Mira 为登录及执行设置 `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`。每个 Google 账号保留自己的 `antigravity-oauth-token`。登录成功后，Node 只从临时目录取走该文件。每个会话、模型探测和额度查询各用独立的原生目录，支持同时使用同一账号。短时文件锁保护账号令牌的比较与原子替换。worker 在运行期间同步原生刷新结果，结束时再次核对，旧副本不能覆盖已轮换的刷新令牌。已过期令牌的启动刷新通过账号专属锁协调。退出账号删除本地托管令牌。

### 托管命令的家目录

从 Mira 1.1.4 开始，Linux 和 WSL 上的托管回合通过 `agy acp --gemini-dir <会话目录>/home/.gemini` 保留现有的原生会话、指令、设置和 Google 令牌路径。`HOME`、数据和缓存目录继承执行 Node 的用户环境。由此，同一用户在终端、Codex 和 AGY 中运行的命令可以共用 `~/.volcengine` 等配置。旧会话目录里第三方工具的文件不会自动迁入用户家目录。

AGY 1.5.25 还会在 `XDG_CONFIG_HOME/antigravity` 下读写或删除 `credential-user-scope`。Mira 为 ACP 进程单独设置 `XDG_CONFIG_HOME`，通过私有 `BASH_ENV` 初始化文件在 `run_command` 的非交互 Bash 中恢复原变量和用户的 Bash 初始化文件。升级 AGY 时需复查命令壳和凭据路径。登录、刷新令牌、查询额度、模型探测、标题生成、本地 `mira agy` 启动器及其他平台继续使用各自的私有家目录。

### 会话交互

共用对话页使用 ACP 协商的模型选项：`describe` 优先读取 `configOptions` 中的基础 `model` 列表并按模型探测各自的 `thought_level` 可选档位（含不支持思考强度的模型，如 Orchestrator）；旧会话或账号中遗留的带档位后缀变体 ID（如 `gemini-4-neon-xhigh`）在前端与 worker 均自动规范到基础模型与对应思考档，且切换模型时同步刷新 `thought_level` 配置项。可发送附件、查看工具活动与编辑、回答问题、在运行中追加输入或中断，再从另一浏览器打开。工具默认获准执行。Node 收到 ACP `session/request_permission` 时选择 `allow_once`，或使用可用的 `allow_always`，将原始请求和自动答复保存为 `permission` 事件后回复原生进程。`elicitation/create` 继续显示问答表单，等待用户输入。历史权限问答仍可回放。项目规则由原生 AGY 加载，Mira 的 Node 指令及 CLI 路径写入本轮私有 `GEMINI.md`。stdio MCP 适配器使用本轮的回环地址和临时凭据调用共享设备工具，Mira Node 身份留在父 worker。命令行可以使用 `mira conversation search <关键词> --engine antigravity` 和 `mira conversation read <会话 ID>`。

- **标题**：网页与协作派工在创建新会话时启用[后台自动命名](#后台自动命名)。对话菜单支持取消、重新生成和手动改名。
- **上下文压缩**：`agy 1.5.25` 触发自动压缩或手动 `/compact` 时会将检查点写入会话 SQLite `steps`（`step_type = 23`）。worker 在恢复后跳过历史步骤索引，于运行期间和轮次结束时捕获本轮新增检查点并持久化 `compaction` 事件（含触发方式、压缩前 token 及摘要），Web 与 CLI 读取投影结合后续 `usage_update` 展示压缩前后 token 及可折叠摘要。[Google ACP 文档](https://antigravity.google/docs/ide/extensions/acp/)
- **分支（整段或任意轮次结束位置）**：管理员 `POST /v1/antigravity/sessions/{id}/fork` `{requestId,lastTurnId?}`（按 `requestId` 幂等，参数不一致返回 409）从 `lastTurnId`（缺省取 `saved_turn`）沿 `base_turn` 因果链克隆已完成/已中断轮次的事件和消息索引到独立新会话，按需复制目标轮次增量基线链及紧凑 v2 快照分块（并重映射 `delta_base_turn`，跳过目标之前冗大的旧版 `raw-v1` 快照），标记克隆轮次 `inherited = true`、记录 `forked_from_session_id`/`forked_from_turn_id` 且自动编号标题。后续首轮请求 `GET /v1/antigravity/storage/{turn}/base` 会得到 `fork: true`，worker 恢复快照后调用 ACP `session/fork` 生成独立原生会话 ID，并在打包新快照前清理旧 `base.nativeId` 文件。继承轮次不计入分支会话的总费用与用量统计（`scope: "fork"`）。
- **节点本地会话缓存与侧栏状态**：上报 `antigravitySessionCacheV1` / `antigravitySessionCacheStatusV1` 的 Node 为每个会话保留可淘汰的本地目录 `runtimes/antigravity/sessions/<sessionId>/`（默认容量 4 GiB，可通过 `POST /v1/antigravity/runtimes/{nodeId}/cache-status` 与 `cache-configure` 读写，`maxBytes: 0` 关闭）。每轮开始前先移除 `cache-meta.json` 并按服务端权威 `saved_turn` 与 `contentSha256` 校验本地 SQLite 打包摘要：命中则免下载直接续聊并保留本地 `brain/` 目录，失配/失败/分支则清空后从服务端重建；轮次结束在 `finish` 成功后才原子写回 `cache-meta.json`，并在同步完 Google 令牌后删除缓存目录中的临时 `antigravity-oauth-token` 副本。管理员 `GET /v1/antigravity/sessions/{id}/cache` 将节点缓存与服务端 `saved_turn` 核对后投影到侧栏圆圈。
- **子 Agent 映射（`antigravitySubagentsV1`）**：上报 `antigravitySubagentsV1` 的 Node 在轮次执行期间定期与轮次结束时扫描 `brain/<childNativeId>/.system_generated/logs/transcript.jsonl`，结合原生 SQLite `steps` 中的 `invoke_subagent` 元数据（`Role`/`TypeName`/`conversationId`）与子会话首条消息的 `sender`，按 `step_index` 增量镜像到 `POST /v1/antigravity/storage/{turn}/subagents`（不把 `brain/` 打进 checkpoint）。worker 同时按父/子 SQLite `callId` 自动过滤 `agy` 混入主会话 ACP 流的子 Agent 工具调用，并为 `invoke_subagent` 卡片附带确定性子对话 ID 与角色标题。服务端通过 `mira_agy_subagents` / `mira_agy_subagent_events` 暴露侧栏子树（`GET /v1/antigravity/conversations?view=children&parentThreadId=...`）、只读子对话分页（`GET /v1/antigravity/sessions/{id}/history?subpath=subagent/<nativeId>`）、CLI 读取（`mira conversation read` 的 `children` 与子对话直读）及子 Agent 用量与费用汇总（`tokenUsageSummary.subagents`、`costEstimate.subagentAmount`）。
- **用量与费用读投影（迁移 65）**：服务端通过可重建表 `mira_agy_session_usage` 与 `mira_agy_subagent_usage`（配合局部事件索引 `mira_agy_events_usage_idx` 等）物化会话及子 Agent 的 `costEstimate`、`tokenUsage` 与 `tokenUsageSummary`，在轮次开始、计价相关事件写入（`user`/`steer_ack`/`result`/`finished`/`config_option_update`）、子 Agent 同步及分支创建时写通更新。`GET /v1/antigravity/conversations`（含根列表与 `view=children`）及单会话摘要核对水位与当前价格表指纹后直接返回投影，命中零事件扫描，失配或清空后在单次 `REPEATABLE READ` 只读快照中自愈重建；流式正文/工具事件不触发失效。

## 后台自动命名

网页在有首条文本时向 `POST /v1/antigravity/sessions` 传入 `autoTitle: true`。Server 在创建协作参与者时也为文本任务启用该选项。两者先保留首条消息的开头作为临时标题。旧版客户端未传此参数时仍可自行生成。旧会话、分支和仅附件的网页新会话不自动命名。

迁移 64 给 `mira_agy_sessions` 增加两个可空字段和一个待处理时间索引。已有行和旧 Server 的插入默认不参与。新会话启用时将 `auto_title_attempts` 设为零，首轮预留与首条事件在同一事务设置 `auto_title_after`。首轮确认执行或结束后，Server 的两个后台消费者从首条事件读取消息、模型和所属轮次的 Node、账号。标题任务不另存消息，不依赖浏览器。领取时将下次可领取时间推迟两分钟，释放行锁后再调用模型。Server 停止后，未提交结果的任务可在此时间后恢复。恢复任务只生成标题，不重发会话输入。

Node 需上报 `antigravityTitleV1`。它在空临时目录中禁用工具，优先使用可用的 Flash 模型和低思考档。Node 等待 80 秒，worker 限时 85 秒，Server 每次等待最多 90 秒。要求返回 `{"title":"简短标题"}`，也接受简短的单行纯文本，最终保留至多 36 个 Unicode 字符。调用失败或输出无效时，后台等 15 秒再用首轮模型试一次，未指定模型则沿用快速模型选择。两次都失败会保留临时标题。会话摘要通过 `autoTitleStatus` 返回 `pending`、`failed` 或空串。

管理员可用 `POST /v1/antigravity/runtimes/{nodeId}/title` 发送 `{nodeAccountId,prompt,model?,normalize?}`。发往 Node 的 prompt 至多 64 KiB。旧请求仍返回 `{text}`。新网页手动重试时使用最近至多八条正文和 `normalize: true`，Server 返回校验后的 `{title}`，格式错误返回 502。网页为两次请求和准备过程预留 210 秒。

`PATCH /v1/antigravity/sessions/{id}` 支持 `{title,expectedTitle?}`，原标题不符返回 409。写入标题或提交 `{cancelAutoTitle:true}` 会清除后台任务，正在生成的结果不会覆盖手动保存的标题。已发出的模型调用可能仍会结束。标题写入不改变对话活动时间。

## 存储与恢复

从 1.1.5 起，Node 接受轮次后，如果在交给 worker 前无法创建目录、打开账号网关或启动进程，
会直接用现有的 `POST finish` 提交失败原因。仅本机监听端口冲突会附带端口号，原始代理错误和凭据不进入历史。
若 10 秒内未收到确认，仍由 Server 对账。失败不会推进会话快照，也不会自动重发用户输入。

1. 浏览器用不同的请求 UUID 创建会话和发起轮次。Server 在会话锁下记录轮次、账号、执行 Node、运行时实例和上一个已确认快照。相同请求体重试返回原来的 ID。同一 ID 的不同内容产生冲突。
2. Node 从 `GET /v1/antigravity/storage/{turn}/base` 读取已确认清单与 `chain`（含格式 `raw-v1` / `zstd-v2` / `delta-v2` 与 `contentSha256`）。命中本地校验缓存时直接复用；未命中或分支时通过 `GET chain/{chainTurnId}/{ordinal}`（或旧版 `base/{ordinal}`）拉取关键帧与前向补丁，逐级校验大小、路径与 SHA-256 后，首轮调用 ACP `session/new`，续聊调用 `session/load`（分支首轮调用 `session/fork`）。只有新一轮的输出写入 Mira 的有序历史，加载时的原生回放不重复追加。
3. Node 使用 `POST events/{operationId}` 持久化 ACP 通知，保留未知字段。搜索索引提取用户与助手正文，网页和 CLI 通过各自的读取投影展示工具、问答及错误。运行中即可读取已送达事件。
4. 原生进程停止后，Node 仅对 `conversations/*.db`（纯 Go SQLite 在线备份）与 `annotations/*.pbtxt` 打包（不再将 `brain/` 写入数据库，避免大文件与 `scratch/` 符号链接污染），使用内置纯 Go `zstd` 压缩或基于上一轮基线生成前向字节级差分 `delta-v2`（链长达到 64 或累计增量超过完整压缩体积 2.5 倍时自动生成新的 `zstd-v2` 关键帧），按最长 1 MiB 切片通过 `PUT parts/{ordinal}` 上传并按会话及 SHA-256 去重。
5. `POST finish` 携带原生会话 ID、版本、格式、可选 `deltaBaseTurn`、`contentSha256`、分块数、总长度及有序分块摘要。Server 校验连续序号与增量链合法性，在同一事务中写入完成回执、终止事件并推进可恢复版本。相同完成回执可重试。失败轮次（含对账判停）在 `finish` 事务内立刻回收已上传的 `mira_agy_parts` 及无引用的孤儿 `mira_agy_chunks`，保留诊断与已收到事件，下一次续聊从上一次确认点开始。

只有轮次绑定的 Node 能读取其恢复数据并上传，过期轮次不能覆盖后继轮次。Server 在调度结果不明时向原运行时核验。运行时登记待执行的轮次 UUID，并在确认停止前阻止延迟到达的启动消息。失联的实例保留占用，直到取得可信的退出记录。整个过程只重试存储或状态查询。

## 验证范围

常规回归覆盖轮次所有权、启动与对账的竞争、并发完成回执、追加输入重试、损坏分块、旧快照保护、CLI 读取、搜索以及三个引擎的账号与页面投影。

已在同一台 WSL 执行机上用官方 AGY 1.5.25、正式 Mira 接口和一次性 PostgreSQL 完成验证。第一轮命令生成随机值。清空该轮运行目录后，第二轮从数据库恢复原生工具历史并准确返回该值。重试发送后，命令仍只执行一次。真实 CLI 还完成了两个测试账号的隔离登录、Mira 设备工具调用、运行中追加和中断。Google OAuth 和 Gemini 模型服务使用本地替身。此次实验保留在仓库外，后续升级可按需复验。另以同一真实 Google 订阅并发完成两次短对话，核验各自回复和 PostgreSQL 恢复点，同时读取四个额度窗口。Windows、macOS 上的原生 AGY 对话仍待实机验收。
