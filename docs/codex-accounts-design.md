# Codex 账号管理

一个 Mira Node 管理多个模型账号，各自使用独立的 Codex App Server、认证环境和派生 SQLite 目录。
PostgreSQL 仍是所有账号共享的唯一权威对话库。SQLite 不保存权威会话，也不与 Codex Desktop 共用。
默认最多同时运行或准备四个账号，通过 `MIRA_NODE_MAX_CODEX_RUNTIMES` 可调整为 1–128。
每个 Node 最多保存 128 个账号配置。

本地 DeepSeek/vLLM 的 Responses 接入可参考独立的
[DeepSeek Recipe 服务示例](../examples/deepseek-service/README.md)：模型协议与 API key
校验属于模型应用，Mira 继续使用通用端口站点和独立 Codex 账号。

## 使用与凭据

在 Web 的「账号」页或 Node 账号列表新增账号。创建和继续对话时分别选择执行 Node 和账号；
连接、模型目录、标题生成和额度都使用明确选中的账号。原有安装保留为该 Node 的默认账号。
`mira codex` / `mira claude` 可从终端选择本机账号，并在 Server 不可用时离线运行，见
[本机账号启动器](local-account-launchers.md)。

| 类型 | 凭据方式 |
| --- | --- |
| ChatGPT | 启动账号后发起设备码登录，支持查看进度、取消和退出；组织须允许设备码登录。 |
| OpenAI API | 通过账号详情的 API key 登录配置；不提供 ChatGPT 套餐额度。 |
| 自定义 Responses 服务商 | 配置 base URL、API key 或 provider 引用的环境变量，无需官方登录。 |
| 已有 Codex home | 指定 Node 上的绝对路径，读取原 config.toml/auth.json，包括 TOML 内的 bearer token。 |

托管账号凭据保存在 Node 身份目录下受保护的 `accounts/<binding>/profile.json`，经认证通道瞬时
转发，不进入 PostgreSQL、desired state、审计记录或浏览器持久存储。URL 不接受内嵌密码或查询参数。
接管已有 home 保留原文件，provider 仍由原文件管理；修改 provider 应编辑原文件或另建托管账号。
Node 拒绝自己的重复 home 绑定，但不能检测另一套安装或外部 Codex 进程的占用。

额外账号继承基本 OS、代理、证书环境，以及 provider 引用和显式列出的变量；不继承默认账号的
provider 覆盖参数或无关 API 密钥。环境文件逐行使用 KEY=VALUE，不执行 shell 或变量展开。
文件值覆盖继承值，受保护的账号环境和密钥最后覆盖。每个配置文件最多 256 KiB，页面只显示来源
和变量名，不返回值。CODEX_HOME 和 MIRA_* 为保留名称，账号密钥使用专门的内部注入路径。

修改配置须先停止账号。登录、退出检查全部已加载对话，包括子任务；有任务时拒绝修改凭据。
Node 的通知缓存不作为停止依据：停止或替换运行实例前，先阻止新的执行请求，再分页核验
App Server 中全部已加载对话的状态。漏收完成通知不会让空闲账号永久无法停止；实际运行的
子任务、未确认的执行请求、凭据操作和对话交接仍阻止停止。查询失败或状态变化时保留实例并
报告原因；进程退出后清理其执行标记，旧实例的迟到通知不能污染新实例。
浏览器或反向通道断开时，已发送的本地执行请求仍短暂排空响应；超时或本地连接故障时保留
未确认状态，不把断线当成请求完成。
会话切换与历史兼容处理只检查当前对话树，其他主对话可以继续运行。
未完成登录断开后会结束其空闲实例，避免后台继续改写凭据。

删除账号前必须停止实例并取得 Node 的停止报告。删除只停用并隐藏该 Node 的绑定，保留本地凭据、
原始会话和费用归属；默认绑定保留删除标记，重连不会重新创建。历史主会话仍可切换到其他账号继续，
已确认停止并删除的旧绑定即使 Node 离线也可交接。其他离线账号仍按原规则检查。
Web 只列出已配置的 Claude 账号，不自动生成「Node 默认配置」选项；已有历史和后端兼容入口保留。

ChatGPT 登录账号在输入栏提供 Fast 开关，API key 和自定义服务商不显示。Fast 使用原生 App Server
`serviceTier: "priority"`，关闭时显式发送 `null`。每个对话从 canonical settings 恢复自己的设置；
新对话从 PostgreSQL 查该 Node 账号最近主会话的模型、思考强度和 Fast，不受侧栏分页影响。
没有历史时使用账号原始配置。设置随下一次发送生效；Fast 的可用性和额度消耗由 OpenAI 决定。
完整 `thread_settings_applied` 快照缺少 tier 表示 Standard，旧 `turn_context` 缺少 tier 不表示重置。

## 路由与额度

CodexAccount 是逻辑账号，NodeAccount 将其关联到 Node 的本地配置。可经创建接口的 accountId
关联已有逻辑账号；关联不会同步密钥。默认绑定保持旧 desiredAppServer/reportedAppServer 兼容，
额外绑定分别保存 desired/reported state。

对话侧栏列出全部已批准 Node 的账号，按去除首尾空格后的名称去重；同名账号使用最近一次
有效额度快照，不相加剩余百分比。离线 Node 的已知快照仍可查看。列表每五分钟读取全 Node
快照，打开详情时可刷新所选运行账号；不会为了读取余额而启动账号或对话。
未登录、未配置且没有额度的自动生成“默认账号”仅作为兼容绑定保留，不出现在余额列表中；
有登录快照、配置或凭据变更记录的默认账号以及用户命名的离线账号仍然显示。

未提供额度时，侧栏直接显示最近七天的估算费用，同时最多读取两个账号；手机在对话页面
可见时即预取费用，收起侧栏不取消该读取，实时 Node 账户订阅仍只在侧栏展开时启用。详情
改为每日估算费用：每个本地日历日一根柱，叠加每小时聚合的日内累计
曲线，跨日从零开始。`GET /v1/codex/accounts/cost-history?name=...&range=24h|7d|30d&timezone=...`
为管理员只读接口，其中 `24h` 在费用视图表示今天。名称聚合跨 Node 绑定，费用直接读取
PostgreSQL 当前 generation 的 canonical token_count，复用对话标准 API 价格估算。
先按执行事件的 turn ID 确定账号；缺少 turn 事件的已绑定子会话按请求时间查询当时绑定。
不会把切换前的请求归给当前账号，也不重复计算 fork 复制的历史、重复 token_count 或子会话。
历史请求缺少执行事件时，读取当时的 session_meta/thread_settings_applied provider，仅在它
与现有账号名称及 Node 报告的 provider 别名具有唯一对应关系时回补归属，并标记为部分估算。
精确执行事件始终优先；多个账号共用的 provider 不猜测归属。原生记录缺少 rollout timestamp
时使用数据库记录时间，导入历史优先恢复原始来源时间；来源也缺少时间时不计入导入当天。
没有可确定归属、有效请求时间或价格的历史不能作为完整账单回填；空记录保持未知，部分估算
保留标记。它不表示套餐扣减或自定义服务商的实际账单。后台按页增量解析历史，接口从派生明细按小时
聚合；回填进度与计价完整性分别报告，不改写历史。

费用由后台增量投影提供，详情见 [费用统计架构](account-cost-projection.md)。Schema 31 新增
可丢弃、可重建的 PostgreSQL 请求费用明细与每个会话的解析检查点。单个后台 worker 按公平
顺序处理会话，每页最多 1024 条计费相关原始记录，明细和游标原子提交；重启、取消和丢失
提交响应不重算已完成页。generation、fork 来源、导入来源和解析/价格版本改变时重建。
费用 HTTP 请求不再读取 canonical 正文，只聚合按时间索引的费用明细；账号归属仍按实时
执行元数据解析，迟到执行事件、重命名和 provider 唯一性变化不要求重读原始历史。

Server 按账号、范围、时区和本地日期合并并缓存查询，最多 64 项、两次并发，正常一分钟，
后台未追平时五秒。过期金额先返回并刷新，查询失败保留旧结果并三十秒重试。响应保留
`cache` 新鲜度契约，并增加全局 `projection` 进度及失败会话数。回填中的金额标记部分估算，
空结果保持未知；网页显示后台汇总进度。删除 canonical 会话级投影会级联删除费用派生表，
旧 Server 可以忽略新表，既有 schema 和 canonical 提交协议不变。

输入栏的账号选择在附件按钮左侧；窄屏单行布局将其隐藏，仍可通过右侧会话详情选择账号，
两个控件保持同步。

运行账号每五分钟独立采样，保存实际额度窗口和重置信息。凭据版本变化使旧身份样本失效，
普通进程重启不割断身份统计。自定义服务商不提供套餐额度时明确显示不支持；不会把 token 用量
或 API 等价费用当作套餐扣减，也不会把多 Node 的剩余百分比相加。

start/resume/turn 入口检查 binding/runtime，追加执行事件并更新可重建路由。切换只锁住当前
对话树，在旧实例中检查这棵树空闲、逐个退出并等待持久化和事件处理完成，再恢复目标账号。
同账号其他对话及其进程保持运行。旧 Node 离线或这棵树仍有任务时拒绝接管，并返回具体对话 ID；
thread/unsubscribe 并不证明线程已卸载。账号选择器的待选账号与已提交绑定明确区分。

从主会话切换账号时，Server 将当前 generation 的整棵父子树作为交接单位，包括关闭或归档的
子会话；普通 fork 保持独立。等待涉及的旧实例确认指定对话树卸载后，在同一事务中更新所有成员的账号、
运行实例和执行事件，随后才允许目标进程继续。子 Agent 不能单独切到与主会话不同的账号；
从子会话发起跨账号恢复会提示先打开主会话。新建子 Agent 继续使用所在 App Server 的凭据。

Node 或 Codex App Server 重启后，定时唤醒和排队的协作消息可以从主会话恢复原账号的对话树。
Server 在交接前和提交前核对每个需要迁移的成员，只允许同一 Node、同一账号绑定和同一代历史
从已知旧实例交接给新实例。自动投递不能把用户已切换的账号改回去，也不能单独迁移子会话。

0.153.1-mira.10 在 ThreadStore 的读取边界将恢复用的服务商投影为当前托管账号的服务商，
保留子 Agent 原有模型及原始元数据、加密历史和持久化 diff。父会话恢复后可直接 followup_task
唤醒旧子 Agent，无须在客户端逐个恢复。旧 runtime 未确认支持账号协议 2 时拒绝整树切换，
避免仅更新路由而使用错误服务商；空账号通过只读 thread/list 完成协议探测。

切换后的旧 runtime 写入会被拒绝，已提交但丢失响应的 operation UUID 仍可重放原收据。
此机制不替代项目尚未实现的通用 writer lease、网络分区 fencing 和外部 CLI 生命周期协调。

## 加密上下文恢复

默认完整保留推理和压缩项，按 Codex 原语义继续。明确的模型错误 invalid_encrypted_content，
以及网关拒绝加密历史的 unknown_reasoning_pool 都触发同一恢复提示。Codex 只保留错误文案时，
也识别已知的 `encrypted history has no known compatibility pool`、
`history belongs to different compatibility pools` 及其 HTTP 409 包装。
普通 409、认证错误或工具输出里的同名文本不会触发。可切回原账号，或确认输入兼容处理。
根据 canonical type 判断 reasoning、
compaction/context_compaction 和 compacted checkpoint，不依赖 cmp_ 等 ID 前缀。

自动恢复或用户手动确认后，只过滤恢复时的模型输入。如果是推理则省略旧的加密推理项；如果压缩检查点也
不兼容则从保存的完整压缩前消息重建输入，并提示输入可能变长。缺少完整来源、未知加密项或
加密工具结果时拒绝自动处理。原始历史、导出、fork 和持久化 diff 不过滤、不删除、不换 generation。
确认时只卸载当前对话树；同一账号进程下一次恢复会读取已确认策略，其他对话不受影响。

确认绑定于 thread/generation/NodeAccount/credential revision 和冻结的历史前缀；新产生的加密
推理继续保留。其他账号不继承该决定。确认 operation UUID 支持响应丢失重放；手动确认本身不重发失败的 turn 或工具。

所有新旧对话默认开启自动恢复，可在「会话详情 → 自动处理不兼容上下文并重试」单独关闭。
设置保存在 PostgreSQL，按 thread/generation 隔离；fork 和新 generation 使用默认开启。
Server 保存模型错误并结合轮次完成记录触发恢复；页面关闭后，broker 保持正在执行轮次的
监听直到结束，继续处理工具请求与错误。支持的 canonical error 也在历史提交时补录。错误必须属于当前
账号、凭据版本、generation 和最近结束的轮次；归档、删除、用户已继续或关闭开关时停止。
恢复复用上述完整性检查与对话树卸载，再通过普通 App Server broker 恢复历史，保留模型、
思考强度和权限设置，并用空 `turn/start.input` 重新生成。不会插入「继续」或重发用户消息，
已保存的消息和工具结果保留在上下文中。

同一份有效历史连续出现 20 次兼容失败后停止（首次失败计入，最多额外重试 19 次）。
新用户消息、模型输出、推理、工具结果或压缩历史会重新计数；恢复设置、轮次生命周期和 token 计数不会。
计数来自持久错误记录，Server 重启不会清零。4 个有界 worker 在后台处理；每次自动尝试先保存唯一 failure 收据，多个
观察者不会重复提交。请求确认丢失、连接断开或服务重启后不盲目重放 `turn/start`，界面提示
检查状态后手动继续。该机制不承诺对模型后续选择的工具调用提供 exactly-once 保证。
兼容确认和自动尝试均独立于 canonical history；保留 generation，原始导出不变。

输入恢复需要 0.153.1-mira.9 或更新兼容 runtime。Server 根据具体 runtime 的协议观察确认支持，
旧包只保留输入并提示升级。fork 仍复制 canonical history，不能视为绕过加密兼容性的操作。

## 接口与存储

Schema 28 追加逻辑账号、Node 绑定、额度样本、执行事件/路由、兼容确认与 runtime 协议观察表。
Schema 34 追加对话自动恢复偏好与自动尝试收据；缺少偏好行表示开启。执行错误可由当前
generation 新追加的 canonical error 记录重建，导入或替换历史不触发自动执行。
Schema 29 将 Codex AgentGraphStore 的父子关系及 open/closed 状态保存在追加事件中，
关系索引可从事件重建；恢复只读取当前 generation 的关系，跨账号不再依赖本地 SQLite。
保留前一版 Server 的 SQL 契约，默认账号仍双写旧额度表。

- GET /v1/codex/accounts：全局列表。
- GET/POST /v1/nodes/:nodeId/codex-accounts：列出/创建；单个绑定可 PATCH 名称。
- DELETE /v1/nodes/:nodeId/codex-accounts/:bindingId：幂等删除已停止绑定，要求管理员和 CSRF；schema 46 保留删除时间和历史引用。
- GET /v1/nodes/:nodeId/codex-accounts/:bindingId/last-settings：最近主会话的 canonical 设置，不使用浏览器缓存。
- 绑定下的 quota、quota-history、configure、login、login-status、login-cancel、logout：额度和凭据管理。
- 既有 runtime start/stop 请求及 App Server WebSocket 接受 nodeAccountId；省略用默认账号，显式无效值不回退。
- GET/PUT /v1/codex/threads/:threadId/automatic-input-recovery：读取/更新自动恢复偏好与最近尝试状态；PUT 校验 generation，要求管理员与 CSRF。
- GET/POST /v1/codex/threads/:threadId/input-recovery：读取计划/确认，使用 storeId 和 nodeAccountId 限定范围。
- Node 报告 codexAccountsV1 和 codexThreadHandoffV1；appserver.open 携带 binding/runtime，
  accountThreads 指定交接范围。凭据管理仍使用账号全局锁；对话交接锁保持到路由事务完成。
- 0.153.1-mira.11 新增 mira/thread/unload，接收 threadId（根）与 threadIds（完整树，最多 4096），
  确认退出、事件排空和 ThreadStore flush 后返回相同 ID 集。重复调用可确认已卸载成员，
  不修改归档状态或持久化父子边。旧 Node/运行包明确提示升级，不回退为关闭整个账号。
- 历史兼容确认返回 reloadedThreadId，不再返回 retiredRuntimeId；旧确认收据仍按原格式重放。
- ThreadStore 请求发送 X-Mira-Accounts-Version、X-Mira-Codex-Account、X-Mira-Codex-Runtime。
  版本 1 支持账号身份与输入恢复；版本 2 增加目标账号服务商投影，需要 Mira 1.0.20 或更新 Server，
  Server 同时接受 1 和 2。认证仍以 Node 凭据为准，选择器不能冒充其他 Node；管理写操作仍要求管理员和 CSRF。
- POST /v2/stores/:storeId/agent-graph：upsert/status 写入或 children/descendants 查询。
  写入携带 operation UUID，支持原收据重放；关闭边阻断 open 后代查询，缺失边的状态更新为空操作。

## 迁移与验证

先更新 Server 和主 Node，再将旧账号专用 Node 的 Codex home 关联到主 Node。停止旧账号实例并
确认任务结束后才启用新的绑定，不自动搬迁凭据、改写旧会话或撤销旧 Node。保留原文件和身份以便回退。
Supervisor 负责版本更新；Nix 所有权不变，不执行 nixos-rebuild 或修改下游仓库。

测试覆盖环境隔离、PostgreSQL v1/v2 写入和收据、Web 账号选择/确认，以及真实 Node + Codex
App Server 对合成 Responses 服务商的切换和恢复。独立 Codex runtime 保持完整 canonical package。
