# Mira 多 Agent 协作

## 开始一次协作

新建或打开一条主对话，点输入框旁的「模板」，选择「自动协作」。在模板里逐行指定参与者，也可以直接加载已保存的常用组合。每行可以选账号、模型、思考强度和支持的 Fast 模式。当前输入框选中的账号负责主持。确认「下次发送时启用」，像平常一样发送任务。

用户这次发送的原始 Prompt 就是所有参与者的课题。主持人先判断是否需要单独的工作目录，再将同一课题完整交给每个编号独立完成一次。即使两个编号使用相同账号，也会分别创建对话。主持人的分析不占参与名额。第一批独立成果返回后，主持人协调交流、交叉评审和补查，决定何时收尾，并按用户最新要求整合出一份完整方案。

模板也能单独使用。编辑一份不含 `{{selected_agents}}` 的模板并取消「邀请多个 Agent 协作」，即可把它用作普通对话的持续指令。内置模板可以另存，保存的模板可编辑或删除。已经启用的对话保留当时的正文和参与者配置。

```mermaid
sequenceDiagram
  participant U as 用户
  participant H as 主持对话
  participant S as Mira Server
  participant W as 参与对话
  U->>H: 原始消息
  loop 每个指定的参与者
    H->>S: create --original 课题ID，可选独立工作目录
  end
  S->>S: 持久化请求，按目标排队
  S->>W: 通过执行 Node 启动指定回合
  W-->>S: 回合结束
  S-->>H: 仅已订阅的请求返回一次任务通知
  H->>S: 按需读取成果
  H-->>U: 汇总、交付或说明仍待解决的问题
```

## 用户控制

- 侧边栏按创建关系分组。参与者在其他目录或节点工作时，仍列在创建它的对话下。只有协作子对话的目录不会单列为 Workspace。同目录的普通对话照常显示，项目计数只统计顶层对话。如果主持对话已删除或单独归档，子对话会在自己的工作目录下保留入口。
- 主持人执行时，侧边栏保留原有的淡蓝色。主持人空闲时，只要还有委派任务或完成通知在处理中，背景就变为更浅的蓝色。收起子对话不影响显示。协作结束后，未读对话恢复淡绿色，已读对话恢复普通背景。
- 打开「协作中」可以查看请求、进入某条对话、并排查看最近八条新建对话。从并排视图点「单独打开」即可发消息修正要求或让主持人收尾。
- 「暂停派工」保留队列，正在执行的任务可以继续。暂停期间新的派工请求会被拒绝。「恢复派工」继续投递。
- 「停止协作」取消待投递请求、停发回调，并尝试中断主持人当前回合及各项委派正在执行的匹配回合。已经产生的文件或外部效果会保留。协作元数据和各引擎的会话历史分别保存。
- 浏览器关闭后，Server 继续处理队列。执行 Node 需要在线。普通用户输入保持原样。网页通过回合 ID 单独标注 Agent 来源和系统通知。

## 模板与原文

[内置主持模板](../node/internal/miraserver/collaboration_prompt.txt) 要求首轮逐个编号用 `--original <课题ID>` 交付原始课题。主持模板、课题 ID、参与者列表和数量提示均不进入参与者的首条消息。后续用户补充按原话转交，主持人的补充另列。主持人可在需要时安排独立成果目录，Mira 沿用现有的检索和读取权限。

| 变量 | 取值 |
| --- | --- |
| `{{selected_agents}}` | 本次选定的配置编号、引擎、模型和思考强度 |
| `{{cwd}}` | 配置时选定的工作目录 |
| `{{current_conversation_id}}` | 当前对话 ID。新建 Codex 对话首次启动前可用 `mira conversation self` 获取 |

每次启用多人模板并提交任务时，网页会生成一个课题 UUID。模板和带有这个 ID 的示例命令一起进入主持对话的运行时指令，用户消息保持原样。Codex 在启动或恢复时加载，Claude Code 和 Antigravity 在启动回合时加载。主持人负责发起每次委派。普通追问不会生成新课题。

Server 按主持对话和课题 ID 读取该次提交的原文、附件引用、参与者编号和默认工作目录。正文保留首尾空白和换行。假设主持人先后收到课题 A、B，即使 B 更换了参与者，用 A 的 ID 补发 `a2` 仍会将 A 的原文交给 A 名单中的第二位参与者。

带附件的原文委派限定在同一 Node。参与者复用首次上传的文件引用，独立工作目录需能访问这些路径。若配置响应丢失，在同一页面上用相同的文本和文件重试会沿用原课题 ID 和上传路径。重新启用模板会创建新课题。后续自定义任务仍可用 `--stdin`。

## CLI

Agent 使用运行时提供的 Mira 绝对路径。下列例子省略安装目录。`$topic_id` 取自主持指令中的具体命令。`agent list` 显示当前配置，普通终端使用 `agent list` 返回的真实账号 ID。

```sh
mira agent list --json
mira conversation self --json
mira conversation create --agent a1 --original "$topic_id" --notify-on-complete --json
mira conversation create --agent a2 --original "$topic_id" --cwd "$prepared_workspace" --notify-on-complete --json
mira conversation send "$conversation_id" --message "请核对升级风险。" --json
mira conversation send "$conversation_id" --steer --message "保留已通过验收的部分，只修改新增逻辑。" --json
mira conversation wait "$request_id" --timeout 30m --json
mira conversation read "$conversation_id" --no-tools
mira conversation cancel "$request_id"
```

- `--original <课题ID>` 只供主持人使用，必须显式指定 ID。Mira 按课题 ID 和参与者编号确定请求 ID。重试同一条命令会返回原请求的回执，修改输入会被拒绝。每个课题的所有编号入队后，Server 清除该课题的暂存原文和附件引用。停止协作或删除主持对话时，清除这个主持对话下所有课题的暂存内容。
- `create` 创建一条普通主会话。同一 Node 默认继承调用者的工作目录，其他情况需提供目标节点上的绝对路径 `--cwd`。只有自动创建的回执会附带 `remainingCreates`。一次协作共用 32 个新建名额，主持对话、引擎原生子 Agent、已有对话和续聊均不占用。确认创建失败会释放预留名额。已创建的对话结束后仍计数。
- `send` 按对话 ID 排队续聊。`queued` 表示还在等候，等目标空闲后才会开启新回合。发送者信息单独放在正文前。它保留原创建关系，接收方在该回合新建的对话计入本次委派所在的协作。
- 需要马上修正正在执行的任务时，用 `send --steer`。它绕过待发队列，只向提交时正在执行的回合追加输入。支持 Codex、Claude Code 和 Antigravity，执行节点需要支持对应引擎的追加功能。回执中的 `turnId` 表示运行时已接收，模型可能要到下一次处理输入时才读到。空闲、离线或回合已切换时不会自动排队或另起回合。已经排队的其他消息保持原样。
- 追加不改变原回合的协作归属。`wait` 和 `--notify-on-complete` 跟踪该回合的结果。若原请求已订阅通知，追加时通常无需再订阅。取消追加请求只停止跟踪，无法撤回已送达的内容，也不会中断被追加的回合。
- `wait` 接受一个或多个请求 ID。CLI 超时仅结束本地等待。普通消息需要恢复丢失的提交响应时，使用相同的 `--request-id` 与原始输入重试。请求 ID 重用时更改输入会被拒绝。
- 要撤回排队消息，在发起请求的 Node 上运行 `conversation cancel <请求ID>`，一次只处理一条。Server 处理取消时如果请求还在 `queued`，就清除正文并返回 `cancelled`。普通任务一旦进入 `dispatching` 就可能已经送达，取消会尝试中断它启动的回合。已产生的外部效果会保留。
- `--notify-on-complete` 可用于 `create` 或 `send`。回合结束时向调用者投递一次系统消息，包含请求 ID、目标对话、回合和状态。原文委派的回执和通知还会标明课题 ID。通知会等待调用者空闲，自身不会再订阅通知。
- 原发起对话用 `wait` 等到全部所列请求结束后，Server 撤回对应的待发通知。仍有请求未完成时，轮询或超时不会消耗通知。其他对话和普通终端查询也不会撤回通知。已开始执行的通知回合照常继续。普通停止只结束当前回合，要取消整组待办与回调，请用「停止协作」。

## 归属与持久化

Codex、Claude Code、Antigravity 分别使用 `CODEX_SESSION_ID`、`CLAUDE_CODE_SESSION_ID`、`MIRA_CONVERSATION_ID`。Antigravity 由 Worker 启动时注入 Mira 主会话 ID。命令、脚本和原生子 Agent 依赖进程环境的正常继承。缺失身份时按普通终端处理，不能订阅返回通知。冲突或非法身份会报错。身份只提供归属线索，Server 用已批准 Node 的凭据验证权限并核对来源对话的执行节点。网页配置和控制操作要求管理员会话及 CSRF 校验。

迁移 63 添加模板、协作、课题和请求表。跨引擎创建关系独立于 Codex 原生子线程图、账号交接和 fork。Server 在根记录上串行预留名额，先绑定目标对话再启动首个回合。内置的投递器沿用 Web 的 Codex 代理以及 Claude Code、Antigravity 各自的会话创建与启动流程。普通消息和系统通知按目标依次投递。

迁移 69 增加 `steer` 请求类型。CLI 通过独立的 `POST /v1/collaboration/steer` 投递，旧 Server 会拒绝这个操作。Server 在同一事务中登记请求并取得投递权，按目标回合 ID 调用 Codex 的 `turn/steer` 或原生 Worker 的 `steer`。追加请求不会进入普通投递队列。运行时确认后，Server 按原回合 ID 跟踪结束状态。回执不确定时检查历史，不自动重放。

请求可处于 `queued`、`dispatching`、`running`、`completed`、`cancelled`、`failed` 或 `unknown`。投递后清除队列里的正文。重启后继续处理排队请求，按准确回合凭据恢复已启动任务。缺少投递凭据时进入「待确认」，先检查目标历史，避免自动重放工具副作用。永久删除会话会清除对应模板快照和相关待投递正文。

## 旧版多发功能

模板是唯一的协作入口。客户端不再批量新建对话或广播追问。并排视图根据协作创建记录加载。旧版多发的对话仍可单独打开，旧批次不再分组。模板选择器继续使用 `mira_agent_presets` 中的常用组合。

本版移除 `/v1/conversation-batches` 的读写接口，保留迁移 60 原文及旧表，供上一版 Server 回滚使用。待回滚目标也已停用此接口时，将[清理 SQL](../node/internal/miraserver/foundation/pending/drop_conversation_batches.sql) 注册为下一版顺序迁移并校验摘要。测试在独立数据库执行清理 SQL，验证旧对话、常用组合和原文委派可继续使用。

## 验证

`node --test tests/collaboration_test.mjs` 覆盖课题 ID 的生成与重试、侧边栏层级和分页查询。为独立的临时 PostgreSQL 设置 `MIRA_HISTORY_UPLOAD_TEST_DATABASE_URL` 后，运行 `go -C node test -race ./internal ./internal/miraserver -run '^TestCollaboration' -count=1`。集成测试使用真实的数据库、HTTP 和 WebSocket，以及模拟引擎响应的测试 Node。
