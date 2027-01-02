# Mira

Mira 把 Windows、WSL、Linux、NAS 和 Android 组织成一个由用户批准的私有设备网络。每台
设备运行统一的 Mira Node 并主动连接中央 Server；Codex 仍原生运行在选定设备上，但可以通过
`home_nodes` dynamicTools 或 `mira` CLI 操作其他在线设备。PostgreSQL 保存全部 thread 元数据、
顺序和热历史。可选的对象存储保存按哈希校验的[冷历史](docs/cold-history.md)和[媒体对象](docs/media-storage.md)。

1.1.5 修复了共享代理抢占空闲账号网关端口、导致 Antigravity 新老对话都无法启动的问题。遇到外部端口冲突时，对话会显示被占用的端口号。升级执行 Node 即可生效，原有账号配置保持不变。

1.1.4 让 Linux 和 WSL 上的 [Antigravity 托管命令](protocol/antigravity-sessions-v1.md#托管命令的家目录) 使用执行用户的家目录，方便与终端和 Codex 共用工具登录态。AGY 账号和会话仍由 Mira 单独管理。升级执行 Node 即可生效。

1.1.3 为手机和桌面控制台增加[对话图片缓存](docs/web-client-cache.md#history-images)。在同一登录会话内，切换对话或重开页面可复用已下载的图片。退出登录时清除缓存。升级 Server 即可生效，数据库仍为 Schema 69。

1.1.2 修复 Codex 重启后定时唤醒和排队投递无法恢复原账号的问题。历史工具输出含空字符时也能正常读取回合设置。升级 Server 即可生效，数据库仍为 Schema 69。

1.1.1 支持通过 [`conversation send --steer`](docs/agent-collaboration.md#cli) 向正在执行的回合追加指令，普通发送仍按顺序排队。发起对话用 `wait` 等到结果后，Mira 会撤回对应的待发通知，避免旧任务再次唤醒对话。升级 Server 和发起指令的 Node 即可使用（Schema 69）。

1.1.0 新增 [Mira Bots](docs/bots.md)（Schema 68）：支持常驻工作身份、独立事项（Item）、全局「待我处理」拍板收件箱、带 `--precheck` 预检与静默熔断的定时新建/复用自动化、挂载视图与三引擎成本统计，Web 控制台与 `mira bot` CLI 完整对等；同步补齐协作模板动态调整团队，以及 Android 拍板提醒站内深链与精准撤回。升级 Server 与执行节点即可使用完整能力，升级 Android APK 可启用拍板提醒精准撤回与应用内深链跳转。

1.0.199 降低 Android 应用打开长对话和切到后台时的内存开销。先显示最近一页，上翻或在对话导航中加载更早消息。电脑端保持原有体验。升级 Server 后重新打开控制台即可生效，无需更新 APK。

1.0.198 修复 Codex 流式回复在重连或后台读取历史时出现残段、错位，以及最后一批文字较长时页面未跟到底部的问题。升级 Server 后重新打开控制台即可生效。

1.0.197 修复多引擎项目展开大量隐藏对话时，Codex 先翻完后续分页误关分页模式、导致侧栏被最后一页覆盖清空并跳过协作父对话补齐的问题。升级 Server 后刷新网页即可生效，无需修改历史记录、迁移数据库或升级执行节点。

1.0.196 修复部分 Codex 对话中助手消息重复显示、工具调用与结果分开显示的问题。压缩摘要恢复折叠，时间线按实际轮次归类。升级 Server 后重新打开对话即可生效，无需修改历史记录或升级执行节点。

1.0.195 将 Android 控制台和文件预览移到独立进程，系统单独回收这个进程时，手机节点可继续运行。升级 APK 和 Server 后，首次登录可直接确认接入本机，也可选择仅使用控制台。已有节点保留原配置，无需重新注册或迁移数据库。

1.0.194 在对话框输入 `/` 可搜索指令。Codex 支持规划模式、审查、压缩和选择技能，Claude Code 与 Antigravity 可使用原生指令。升级 Server 后重新打开控制台，升级执行节点可在新对话前发现更多原生指令。无需迁移数据库。

1.0.193 修复对话、Markdown 预览和 HTML 导出中箭头等行内符号旁的滚动条。过宽的独立公式仍可横向滚动。升级 Server 后刷新页面，旧的 HTML 文件需要重新导出。

1.0.192 支持在对话和 Markdown 文件预览中排版 `$...$` 行内公式和 `$$...$$` 独立公式。简版、详细版 HTML 导出均可离线显示公式。升级 Server 后重新打开控制台即可查看历史消息中的公式，无需升级执行节点或迁移数据库。

1.0.191 改进二进制文件传输和 Node 控制连接的故障恢复。

1.0.190 降低 Android 节点的待机开销。默认每 3 秒保活，设备状态稳定时亮屏每 15 秒、息屏每 60 秒完整上报。网络、权限和工作进程状态变化会提前刷新，手动查询仍实时采集。只需升级 Android APK，无需升级 Server 或迁移数据库。

1.0.189 重构 Android 设备设置：改为中文化原生界面并支持深浅色，运行模式收敛为普通应用、ADB Shell 和系统 Root，维护服务改为 ADB Shell 下仅受支持设备可见的增强开关。页面按实时状态收起已完成步骤，增加模式切换与身份重置确认，并将维护组件的实现日志统一成维护会话语义。升级 Android APK 即可使用，无数据库迁移。

1.0.186 支持在对话菜单安排一次性或定期唤醒。升级 Server 后可在网页管理计划，升级执行节点后可使用 [conversation wake](docs/conversation-wakes.md)。

1.0.185 在文件浏览器和文件工作区支持双击文件夹查看图片、视频缩略图。视频预览使用 MetroPlayer 的哔哩哔哩风格控件，支持倍速、进度条画面预览和全屏。升级 Server 后重新打开控制台即可使用，无数据库迁移。

1.0.184 引入可选的图片和音频去重（schema 66）。Server 按内容存储 Codex、Claude、Antigravity 的媒体，校验远端副本后释放数据库中的二进制正文。Claude 网页按需获取图片。托管 Codex 升级到 `0.177.4-mira.1`，减少压缩历史时的重复读取和传输。首次开启写入前请阅读[回滚限制](docs/media-storage.md)。

同一版本还将[托管 Claude](docs/claude-code-integration.md) 改为由 Go 直接启动 Claude Code `2.1.341`。本机 CLI 和托管会话共享经过校验的原生程序，无需安装 Node.js 或 npm。Mira 内置账号 HTTP 和 SOCKS 代理，保留显式指定外部 sing-box 的选项。Linux 和 WSL 直接管理 PTY，通过 `/proc` 读取进程列表。

1.0.183 为 [Antigravity 托管会话](protocol/antigravity-sessions-v1.md)补齐可重建的数据库用量与费用读投影（schema 65），使侧边栏列表（含根对话与展开的子 Agent）直接返回并显示 token 用量及估算费用，无需逐行补拉，与 Claude 保持一致。从 1.0.182 升级时 Server 自动执行纯增量迁移 65（历史会话按需自愈缓存），刷新网页即生效，无需更新执行节点。

1.0.182 修复[自动协作](docs/agent-collaboration.md)截断中文标题时可能导致 Claude 和 Antigravity 子对话创建失败的问题。标题只在完整字符处截断，参与者收到的原文保持不变。侧边栏不再为协作子对话单列 Workspace 或重复计数。参与者沿用自己的工作目录，在主持对话下展开查看。同目录的普通对话仍然可见。从 1.0.180 升级只需更新 Server 并刷新网页，无需迁移数据库或更新执行节点。

1.0.180 新增[自动协作模板](docs/agent-collaboration.md)。在输入框旁选择「模板」和参与者，发送一次原始需求。主持人把原文分别交给指定 Agent 独立完成，再按需组织交流并整合成果。模板取代旧版「多发」，保留常用组合和并排查看。Server 启动时自动应用增量迁移 63，主持和派工所用的执行节点也需升级到本版。

1.0.179 修复 Edge 和 Chrome 在对话侧栏与文件工作区中无法显示 PDF 的问题。浏览器关闭内置 PDF 阅读器时，页面会提示下载。升级 Server 后重新打开控制台即可生效，无需升级执行节点或迁移数据库。

1.0.178 修复多 Agent 同批并排对比与侧边栏分组的四处前端展示问题：并排模式下隐藏共享底部 `#conversationSteps` 并将各 Agent 步骤/Todo 列表固定渲染在各自列内；原生引擎自动补拉更早分页且 Codex 改用 `outline=1` 与增量去重合并，避免长会话截断初始 prompt 或重复成对消息；将工具流内截图归入对应折叠工具组、补齐 `functions.exec` 统计与按需懒加载详情；侧边栏同批成员按组内最新活跃时间强绑定聚合、内部保持固定槽位顺序且不再被穿插对话或折叠阈值拆散。升级 Server 并刷新页面生效（无数据库迁移）。

1.0.177 为 Web 控制台和 PWA 增加[双入口选路](docs/web-console-design.md#optional-dual-https-ingress)。启用后，普通线路与直连线路共享登录，页面地址保持不变。完成首次缓存后，即使原入口不可用，也能通过另一条线路打开应用。默认仍使用单入口，首次切换到共享 Cookie 时需重新登录。静态网站预览允许同一预览站点内的页面通过 iframe 嵌入作品。

1.0.177 还补齐了 [GPT-6.3 Astra 的标准 API 费用估算](docs/thread-token-usage.md)。升级后，Server 会根据已记录的用量自动重算此前无法估价的历史请求。

1.0.176 支持跨设备撤回 Android 的「对话已完成」通知。在任一 Mira 控制台读完 Codex 回复后，手机会撤回对应轮次的通知，尚未发出的通知会跳过。手机离线时会在重连后重试，后续未读回复和系统告警不受影响。需同时升级 Server（schema 62）和 Android APK，升级前的旧通知需手动清理。

1.0.174 将 Windows 和 Linux 的托管 Codex 升级到 `0.177.3-mira.1`，内置模型目录默认提供 GPT-6.3 Astra（`gpt-6.3-astra`）。远端存储会保留模型侧标识，已有对话和子线程可继续恢复。执行 Node 升级后按需准备新运行时，显式指定 Codex 路径的账号需切换到新版。

1.0.173 为 Claude Code 与 Antigravity 账号补齐软删除能力（schema 61，增量新增 `mira_claude_accounts.deleted_at` 与 `mira_agy_accounts.deleted_at`，与 Codex 账号软删除保持一致）：停用后可通过管理界面或 `DELETE /v1/{claude,antigravity}/accounts/:id` 删除账号，在完整保留历史对话、轮次和归属的同时从账号列表、侧边栏、下拉选择器与离线启动标签中隐藏，并停止用量轮询与新会话使用。升级 Server 并刷新页面生效。

1.0.172 新增多 Agent 同发与并排对比功能（schema 60，仅增量新增 `mira_conversation_batches` 与 `mira_agent_presets` 两张表，完全复用现有 Codex / Claude Code / Antigravity 普通对话）：新对话工具栏提供 `＋ 多发`（`Alt+Shift+N`）托盘，可自定义 2–6 个跨节点/引擎/账号/模型/思考档位/Fast 目标、保存复用预设并共享附件；同批会话顶部显示轻量切换栏（`Alt+1..6`）并可切换至并排对比视图（`?compare=1`），支持 `完整过程 / 仅看结论`、列内问答与部分失败单独重试、勾选追问广播及侧边栏相邻分组连线；同时包含 Linux 出站拦截容忍缺失旧版 engines BPF pin 的修复。升级 Server 并刷新页面生效。

1.0.171 将文件预览的文本可读性识别从固定后缀白名单改为基于内容字节流解码探测：支持 UTF-8（含 BOM）、UTF-16LE/BE 与 GB18030/GBK，兼容跨 128 KiB 分块边界的多字节字符与流式截断检测，同时准确拦截含 NUL 或密集控制字符的二进制文件（含无后缀可执行文件）；设备文件面板同步复用同一解码逻辑。升级 Server 并刷新页面生效（无数据库迁移）。

1.0.170 新增 Claude 按会话切换 Fast Mode（schema 59），并在 Antigravity 中按模型维度探测与绑定思考档位（不支持的编排模型自动禁用档位选择）；同时将 Linux/WSL 与原生 Windows 的账号级系统出站拦截收敛为仅限制执行引擎二进制本身，放行所有非引擎子进程与工具调用。升级 Server 与执行 Node 后生效（Linux/WSL 需同步刷新 `mira-egress` 准备副本）。

1.0.169 在 Linux、WSL 与原生 Windows 上提供账号级出站限制。Claude Code、Codex 与 AGY 的命令行和托管会话复用本机账号网关。Claude 托管会话通过本地管道把消息和历史交给 Node 写入 Mira Server。账号详情的「网络连接」显示已同步的网关连接、系统拒绝及实际拦截状态。

1.0.160 补全 Codex 对话中 GPT-6.2 Astra、GPT-6.2 Sol 与自托管 DeepSeek-V4.1-Flash-Alt 的 API 费用估算。升级 Server 后会按已有 token 记录自动重算历史费用。

1.0.159 修复对话流中嵌套在 Markdown 列表（含多层嵌套）与引用块内的助手宽表格无法突破 808px 正文栏居中拉宽的问题，同时按嵌套左缩进补偿偏移，避免窄屏/宽屏下出现横向裁切。升级 Server 并刷新页面生效（无数据库迁移）。

1.0.158 修复 Windows 下 `antigravity-worker` 扫描子 Agent SQLite 文件时的并发锁竞态（串行化扫描并跳过 0 字节初始化中的 `.db` 文件）；包含 1.0.157 全部 Antigravity 子 Agent 映射能力（升级 Server 与执行 Node 后对新回合生效，数据库迁移为 schema 57）。

1.0.157 将 Antigravity 子 Agent（`invoke_subagent`，含多层嵌套）完整映射进 Mira：纯 Go `antigravity-worker` 实时监听子 Agent 的 `transcript.jsonl` 与原生 SQLite 元数据并增量同步到 PostgreSQL，自动过滤泄漏到父 ACP 流中的子 Agent 工具调用（含 `<childNativeId>:<toolCallId>` 命名空间），并在父会话的 `invoke_subagent` 卡片注入子 Agent 角色与“打开子对话”跳转链接；支持左侧栏父子展开树、独立子会话完整转录、时间线子泳道、父会话总 token/费用汇总及 `mira conversation read <subagentId>`。升级 Server 与执行 Node 后对新回合生效，数据库迁移为 schema 57。

1.0.156 修复纯 Go `antigravity-worker` 退出回收子进程时 `StdoutPipe` 与 `cmd.Wait()` 并发关闭的偶发竞态，并随已发布的 `codex-v0.170.0-mira.4` 一同完成正式发布（包含 1.0.154 与 1.0.155 全部改动；升级 Server、Node 与 Codex 运行时生效，数据库迁移为 schema 56）。

1.0.155 重构 Antigravity 托管运行时与存储：原生快照不再打包 `brain/`（消除 `scratch/` 临时大文件与符号链接导致的轮次失败），改为仅打包 `conversations/*.db` 与 `annotations/*.pbtxt`，并支持 `zstd-v2` 关键帧与 `delta-v2` 前向字节级增量链、失败/对账轮次即时回收孤儿分块，以及分支按需复制增量基线；节点新增默认 4 GiB 可淘汰本地 LRU 会话缓存（按 `contentSha256` 校验命中免下载并保留本地 `brain/`、退出前清除临时 OAuth 令牌副本），并与 Web 侧栏绿圈/空心圆状态及节点缓存容量卡片统一；同时将 Antigravity worker 完整迁移为内建纯 Go 子进程 `mira antigravity-worker`（内置纯 Go SQLite 在线备份与 `zstd`，Android 构建隔离零增重），彻底移除宿主机 Node.js 22.16+ 依赖。升级 Server 与执行 Node 后生效，数据库迁移为 schema 56。

1.0.154 把 Mira Web 的 Codex 出站身份对齐官方 TUI：会话连接使用 `codex-tui/实际版本` 的 `originator` 与 `User-Agent`，主线程和分支带 `thread_source=user`、回合带 `turn_trigger=user`；标题线程按官方 `thread_title` 临时结构化请求重写（首条消息、960 字节、只读 permissions、官方 prompt 与解析）。重试事件现在透出真实原因和服务端退避倒计时。绑定 `0.170.0-mira.4` 运行时上报实际退避秒数。升级 Server、Node 与 Codex 运行时生效；无数据库迁移。

1.0.153 修复 1.0.152 活跃度驱动配额轮询的两处服务端问题：修正 Antigravity 事件查询连接 `mira_agy_turns.id` 时的列名错误，并限定 Codex 活跃路由判定仅匹配当前存活 App Server 的 `runtimeId` 以避免旧残留路由绕过 2 小时空闲降频。升级 Server 生效（无数据库迁移）。

1.0.152 将 Codex、Claude 与 Antigravity 的后台及被动侧边栏额度轮询改为按请求活跃度驱动：仅当 Mira 在监测范围内观察到账号请求/回合活动时按 5 分钟采样，空闲期间自动降级为每 2 小时保底查询一次（手动点击刷新仍立即拉取）；历史曲线接口补充左边界平线承接与 `idleIntervalMs`，前端在空闲窗口内自动按额度不变向右拉平绘制。同时现代多账号节点（`codexAccountsV1`）不再自动生成“默认账号”占位项。升级 Server 生效（无需重编 Codex 运行时，无数据库迁移）。

1.0.151 绑定独立 Codex 运行时 `0.170.0-mira.3`，让官方 OpenAI / ChatGPT 账号默认完全回归原版 Codex `0.170.0` 对外协议与行为（使用原版加密 `collaboration` 工具 schema、原版压缩策略与原版重试节拍，且不再注入 `agents.max_threads=1000`）；第三方自定义 API 供应商继续默认保留明文协作、明文摘要压缩与网关重试兼容，并可在账号设置弹窗中按账号单独开关“启用明文上下文与非官方兼容模式”。同时清理内部探针与代理连接的 `clientInfo` 污染（探针统一使用上游 `codex_app_server_daemon`，会话收敛为 `mira`），并将构建 `STABLE_GIT_COMMIT` 改为取自上游 Codex 提交。升级 Server 与执行 Node 后自动拉取 `0.170.0-mira.3` 生效；无数据库迁移。

1.0.150 统一移除 Codex、Claude Code 与 Antigravity 会话中常驻的 `home_nodes` MCP / `dynamicTools` 注入，改由渐进式 `mira` CLI 指令驱动（保留 `/v1/dynamic-tools` 与 `/v1/agent-tools` 给 Web 能力调试器与旧节点兼容）；补强 CLI：`mira screen screenshot` 默认自动落临时文件并自动清理旧图、`tap/swipe/key/text` 支持 `--screenshot [--after-ms]`、`pty write` 与 `screen text` 支持 `--stdin`，并补全各子命令 `--help`；同时为 Antigravity 注入开场简短回应与克制的长任务关键节点同步提示。升级 Server 与执行 Node 后生效；无数据库迁移。

1.0.149 在 Antigravity 额度历史中补上匀速用量参考虚线。Gemini 和 Claude/GPT 模型组分别按所选的 5 小时或 7 天窗口绘制，升级 Server 并刷新页面即可查看。

1.0.148 修复 Antigravity 含中途追问（steer）历史回合的输出速率偏差与长对话读取截断：对于旧版 Node（`< 1.0.147`）未保存 steer 用量片段的回合，自动标记为部分统计并隐藏误导性的个位数 tok/s 速率，避免用残缺 token 除以整轮耗时；新版 Node 保存全部 steer 用量后继续按整轮真实输出汇总显示；同时修复 `mira conversation read` 在正文含正则关键字时的分页提前终止问题。升级 Server 生效（新版 steer 完整用量需执行 Node ≥ 1.0.147）；无数据库迁移。

1.0.147 为 Antigravity 对话补齐每轮结束页脚的单轮总耗时、端到端输出速率（tok/s）与按 Gemini / Claude 公开标准价估算的费用及会话详情用量统计；同时支持工具读图时将原生模型侧图片随事件按需懒加载显示在会话中，并修复工具输出含 `\u0000` 转义时导致时间线与 `conversation read` 报错的问题。升级 Server 后已有历史对话立即显示耗时、速率与费用；读图内联显示与每轮模型记录在升级执行 Node 后的新回合生效；无数据库迁移。

1.0.146 修复 Antigravity 对话时间线在中文长回复上触发 PostgreSQL TOAST 截断报错，以及直链打开误查 Codex 时间线和运行中不随轮询刷新的问题；同时在对话页输入框上方集成实时工作步骤（Steps）清单，并将 `update_steps` 工具记录渲染为可读步骤摘要（兼容 Claude `TodoWrite`）。只需升级 Server 并刷新页面；无数据库迁移。

1.0.145 支持同一 Google 登录账号并发使用 Antigravity。账号详情分别显示 Gemini 与 Claude/GPT 模型的 5 小时和周额度、重置时间及历史。升级 Server 与执行 Node 后开始采样，数据库迁移为 schema 54。

1.0.144 修复了 Antigravity 工具调用反复请求授权及等待提示误显示 Claude 的问题。托管工具默认允许执行，Ask User 问答继续等待用户回答。更新 Mira Server 和执行 Node 后生效。

1.0.142 接入 Google Antigravity CLI。在「Agent 账号」选择「Google 账号登录」，即可使用个人账号的 Google AI Pro 或 Ultra 订阅。也支持 Gemini API key。保存后在共用会话页选择该账号。AGY 托管会话由 PostgreSQL 保存，每轮从独立运行目录执行和恢复。需要支持此功能的 Server 与执行 Node，数据库迁移为 schema 53。[Antigravity 会话协议](protocol/antigravity-sessions-v1.md)

1.0.141 开新对话更快：`Alt+N` 进入新对话并聚焦输入框，`Ctrl+K` 聚焦对话搜索，Mira 菜单里也有“新对话”。输入第一条消息时，输入框上方列出最多三个候选目录（附理由，`Alt+1`–`Alt+3` 切换）和可能在接续的旧对话；匹配只用关键词，不经模型，消息原样发出。相似对话足够集中时才自动换目录，手动选过后不再变。新对话跟随本机最近一次发消息所用的账号。详见 [新对话](docs/new-conversation.md)。需升级 Server；无数据库迁移。

1.0.140 默认 Codex 运行时升到 `0.170.0-mira.2`：模型返回容量不足（`ServerOverloaded`）时在同一轮内按 30 秒、60 秒、120 秒、300 秒退避重试，服务端给出更短的 `Retry-After` 时以其为准，仍最多 5 次；其他限流与网络重试策略不变。升级 Node 后托管 App Server 在账号空闲时换用新运行时；显式指定 `codexPath` 的账号需手动切换。无数据库迁移。

1.0.139 每轮对话结束后的页脚在总耗时与费用之间显示端到端输出速率（tok/s）：本轮输出 token 除以工具执行之外的时间，排队、重试与思考都计入；Codex 与 Claude 口径一致，历史对话打开时补算。需升级 Server；无数据库迁移。

1.0.138 Node 的 Developer instructions 注入时写明来源文件的绝对路径，文件中的相对路径按该文件所在目录解析；Codex 与 Claude 不再需要在文件系统里搜索被引用的 Skill。需升级 Server；无数据库迁移。

1.0.137 同一个 Claude 订阅账号在多台 Node 上登录时，额度、“本期结束”和额度历史取自能读到用量的那台（在线优先，前一台失败或只有旧数据时才读下一台）；Node 只上报账号与组织 ID 的单向哈希，已知不是同一账号的登录不会互相借用。修复 Node 重启后要等有人使用 Claude 才能读取额度：读取用量会自动启动 Claude 运行环境。需升级 Server 和运行 Claude 的 Node；无数据库迁移，见[账号额度](docs/account-quota-history.md)。

1.0.136 账户弹层新增“本期结束”：订阅账号显示当前计费周期的结束时间和剩余天数，7 天内变橙、24 小时内变红；侧栏账号行不变。Codex 由 Node 从本地 ChatGPT 登录凭证读取（只上报起止与更新时间）；Claude 本地只有订阅开始时间，按每月续期推算并标“约”，可在 Claude 订阅账号设置里填写“本期结束日期”覆盖，日期过后自动恢复推算。不上传凭证，也不增加对服务商的请求。需升级 Server 和运行账号的 Node；数据库迁移 schema 52（仅新增列），见[账号额度](docs/account-quota-history.md)。

1.0.135 修复超长对话的卡顿与正文变空：网页转录改为增量更新，后台读取不再整页重建，未变化的卡片、展开状态和图片保持原样；较早的消息分段布局，一处变化不再牵动整页；屏幕附近的正文在绘制前就填好，不会再只剩工具调用外壳。4.1 万条记录的对话在桌面浏览器上打开由 10.7 秒降到 0.6 秒，滚动与后台更新不再出现长任务。同时修复展开一个工具调用会重复加载同一段详情、Claude 长会话流式输出反复全量计算，以及时间线固定展开时的频繁重画。只需升级 Server 并刷新页面；无数据库迁移，见[转录渲染](docs/transcript-rendering.md)。

1.0.134 新增 `mira conversation search <关键词...>`：用本机 Node 凭据搜索所有 Codex 与 Claude 对话（含子 Agent 和已归档）的标题与用户/助手消息，默认要求包含全部关键词，`--any` 改为任一；可按 `--engine`、`--since`、`--archived` 过滤。结果列出对话 ID、根对话、命中数和至多三条命中消息及其序号，可接着用 `conversation read <ID> --after 序号-1` 阅读。工具输出和压缩摘要不在搜索范围内。注入给 Agent 的 CLI 说明同步加入该命令，避免 Agent 绕过 Mira 直接查数据库。需升级 Server 和要使用该命令的 Node；无数据库迁移。

1.0.133 `mira conversation read` 会输出每次上下文压缩及其摘要（替代早期上下文的那份总结）：Codex 读取 `compacted` 记录里的摘要，Claude 把压缩边界和随后的摘要消息合成一条，跨页时自动拼回；可用 `--kind compaction` 只看压缩。需升级 Server 和要使用该命令的 Node；无数据库迁移。

1.0.132 统一了「这条 `mira` 命令属于哪套安装」的规则：一套安装就是一个状态目录，Supervisor、Node worker 和 CLI 都按 `MIRA_STATE_DIR` → 可执行文件所在的安装 → 默认目录定位，CLI 从该目录的 `node.json` 取 Node 身份，并共用 `mira.env` 里的 Node 设置（如 `CODEX_BINARY`；数据库等其余条目不会进入 CLI 启动的进程）。修复当前安装器装出的 Node 上直接调用 `mira`（包括注入给 Agent 的绝对路径和 `~/.local/bin/mira` 软链接）报 `not_enrolled` 的问题，不再需要包装脚本。注入给 Agent 的路径在 Linux 上改为随升级更新的 `current/mira`；同一用户的第二套安装可用 `--name` 得到 `mira-<名字>` 入口；未注册的报错会写明状态目录与身份文件，不再建议启动新的 node-worker；Server 过旧时 `conversation read` 会报出 Server 版本。需升级 Node；无数据库迁移。

1.0.131 新增 `mira conversation read <对话ID>`：用本机 Node 凭据按 ID 读取任意 Node 上的 Codex 线程、Claude 会话或子 Agent，输出标题、cwd、子 Agent 列表，以及按顺序排列的用户/助手消息和工具调用（名称、状态、输入与输出；每段默认保留 8 KiB 并标明原始大小，`--tool-output-limit` 可调到 1 MiB，`--no-tools` 只读正文索引）。Mira 注入给 Codex 和 Claude 对话的 CLI 说明加入了这项能力；`mira codex` / `mira claude` 在 Server 可达时也会注入与网页对话相同的 Mira 指令（含该 Node 的 Developer instructions 文件），与已有的 `developer_instructions` / `--append-system-prompt` 合并，`--no-mira-instructions` 可关闭。需升级 Server 和要使用这些命令的 Node；无数据库迁移。

1.0.130 修复静态网站预览中站内资源和外部链接无法在新标签页打开的问题。目标页面使用自身的浏览器安全策略。更新 Server 后重新打开预览即可。

1.0.129 将 Mira 兼容的 Codex 运行时升级到官方 0.170.0（`0.170.0-mira.1`），内置模型目录新增 GPT-6.2-Sol 和 GPT-6.2-Astra：通过 API Key 网关接入、服务商不下发 Codex 模型目录的账号（如 Mafia）升级后即可选择。保留 PostgreSQL 持久化、调用模型前的历史刷盘、账号迁移、输入恢复、明文压缩和图片计数压缩；压缩检查点按上游新规则记录模型侧 ID 序号，PostgreSQL 与本地 rollout 内容一致。另含新建对话后时间线立即跟随的修复。Codex 运行时随 Node 按需下载，升级 Node 后生效；显式固定了 Codex 路径的账号需改为新运行时；无数据库迁移。

1.0.128 对话里的文件引用改由所属 Node 确认：Markdown 链接、行内代码和正文里的路径（含 `~/…`、相对路径与 `路径:行号`）由产生该输出的 Node 解析，确认存在后才成为链接，Claude 对话也能识别相对路径；`and/or`、`a.b` 这类写法不再被当成文件。每个引用有同一组动作：对话旁预览、文件工作区、作为网站打开、在该 Node 的资源管理器中显示（WSL 路径自动转换为 `\\wsl.localhost\…`）、复制路径、下载；右键或长按引用可见，Alt + 单击直接定位。文件工作区页重做：网站在当前标签页启动、不再依赖弹窗，失败时说明原因并列出目录里的页面；手机上的文件面板与 Android 文件窗口不再被状态栏遮挡。另新增「导出为 HTML」：把整段对话导出为不含脚本的单文件网页，可选包含工具输入输出与思考。需升级 Server 和要使用这些功能的 Node，Android 文件窗口的修复需更新 APK；无数据库迁移。设计见[文件引用与预览](docs/file-preview-design.md)。

1.0.127 修复被继续的 Claude 对话在登录续期后报"OAuth token revoked"的根因：Agent SDK 恢复会话时让 CLI 读取临时目录里一份不含刷新令牌的凭据拷贝，看不到续期；worker 现在把每次续期后的访问令牌同步进本账号的恢复副本（仍不含刷新令牌），CLI 在下一个请求前或第一次 401 后改用新令牌。只需升级运行 Claude 的 Node；无数据库迁移。

1.0.126 新增系统告警通知：`mira notify --title … [--body …] [--level critical|warning|info] [--url https://…]` 用本机 Node 凭据把告警推到已开启原生通知的 Android 设备，复用对话完成通知的投递队列、重试和去重，不依赖 Google 推送或第三方服务。Android 新增「系统故障 / 系统提醒 / 系统消息」三个通知渠道，可分别设置声音，点开直接打开告警附带的链接。数据库迁移 schema 51（仅新增列）；需升级 Server 和 Android APK。

1.0.125 根治 Claude 订阅账号运行中途报"OAuth token revoked"：Node 成为每个订阅登录唯一的续期者，在令牌过期前 45 分钟、按 Claude CLI 自己的刷新锁协议提前续期并原子写回，运行中的回合在下一个请求前直接换上新令牌，不再由多个 CLI 进程在过期前 5 分钟争抢刷新；回合和额度读取另写有界的本地 CLI 调试日志。时间线改为按活动增量读取（不再每 10 秒拉全量），"最近"视图连续平移、进行中动画不再重置。`mira codex` 在线启动不再报 invalid_account_context，显式 Codex 二进制的派生状态不再因 Node 升级而冷迁移。Claude 进度说明保持原生频率并使用用户的语言。需升级 Server 和运行 Claude/Codex 的 Node；无数据库迁移。

1.0.124 将 Mira 兼容的 Codex 运行时升级到官方 0.169.0（`0.169.0-mira.1`）：保留 PostgreSQL 持久化、调用模型前的历史刷盘、账号迁移、输入恢复、明文压缩和图片计数压缩；子线程的父子关系改为在子线程创建后写入，私有 Guardian 审核员按上游自行处理限流。Claude 等待 AskUserQuestion 回答期间若 OAuth 令牌已轮换，回答到达后改用新进程继续同一回合；账号代理不再加入正在退出的网关。时间线标题在放得下时直接显示图例，“最近”时段可自定义。Codex 运行时随 Node 按需下载，升级 Node 后生效；时间线改动需升级 Server；无数据库迁移。

1.0.123 修复 `mira claude` / `mira codex` 偶发 ECONNREFUSED：启动器不再借用 Node 按会话开关的账号代理端口，而是用同一份配置在自己的端口上运行私有代理，退出时清理。只需升级使用启动器的 Node。

1.0.122 新增 `mira claude` 并重做 `mira codex`：先从本机已配置的账号中选择（菜单、`--account`，回车重复上次选择），再用该账号的配置目录、凭据和代理启动；Mira Server 不可用时也能运行，Codex 会话此时只保存在账号本地（见[本机账号启动器](docs/local-account-launchers.md)），`mira accounts` 可离线列出账号。Claude 附件（含图片）改为以文件路径交给 Agent，对话中显示模型实际收到的消息；Claude Agent SDK 升级到 0.3.325。离线菜单显示账号名称需同时升级 Server 和 Node。

1.0.121 冷历史上传在丢包线路上更稳：对象请求遇到断连、超时、限流或 5xx 会自动退避重试，单个对象仍失败只延后这一条，不再让整轮冻结作废并空等 10 分钟。只需升级 Server。

1.0.120 对话时间线更紧凑：坐标轴压成一行，每个 Agent 一行细条，子 Agent 默认展开、最近活跃的在上；拖动下边缘可调高度（双击恢复自动），统计和图例收进 ⓘ。左侧栏每个对话默认只显示最近活跃的 5 个子 Agent，其余点"显示全部"展开。只需升级 Server。

1.0.119 冷历史上传支持有上限的并行（`MIRA_NODE_COLD_STORAGE_UPLOAD_CONCURRENCY`），并可只为对象存储连接选择拥塞控制（`MIRA_NODE_COLD_STORAGE_TCP_CONGESTION=bbr`），让高丢包的跨境线路也能在一天内完成冻结；主机默认设置不变。只需升级 Server。

1.0.118 修复 Claude 对话的时间线读取失败（显示"时间线读取失败：internal server error"）；桌面端恢复直接的时间线按钮和右侧消息导航条，导航菜单只在手机和触屏设备上出现。只需升级 Server。

1.0.117 对话页把消息导航和时间线合并到一个导航菜单，时间线开关固定在菜单里；Claude 后台任务（如后台 Bash）运行期间，对话仍可追加消息，任务结束后自动接续，不再提前判定为结束；刚发出或新到的消息会立即出现在消息导航和菜单里，不必刷新。只需升级 Server。

1.0.116 冷历史扩展到 Claude 对话：闲置会话里的大工具结果同样移到对象存储，助手回复、费用与用量记录保留在 PostgreSQL。只需升级 Server；需要在 schema 49/50 的大表上预执行迁移时见 [冷历史](docs/cold-history.md)。

1.0.114 增加可选的冷历史：闲置 30 天以上对话里的大工具输出、截图和压缩记录可移到 S3 兼容对象存储（如阿里云 OSS），PostgreSQL 保留每一行和占位，读取时按需取回并校验。默认关闭，只需升级 Server；配置见 [冷历史](docs/cold-history.md)。

1.0.113 修复使用非默认账号运行的 Codex 对话在节点默认 App Server 停止或已删除后被误判为「运行环境已停止或重启，状态待确认」的问题。只需升级 Server。

1.0.108 支持删除已停止的 Codex 账号并保留历史会话；ChatGPT 登录账号可按对话切换 Fast，新对话沿用该账号最近主会话的模型、思考强度和 Fast 设置。Web 账号选择器不再生成 Claude「Node 默认配置」入口。只需升级 Server。

1.0.107 增加 OpenAI/ChatGPT 账号级出口路由，只代理 OpenAI 鉴权、API、ChatGPT 静态资源和必要风控依赖，工具流量继续直连。

1.0.104 增加 Claude.ai 订阅账号的官方 OAuth 登录与账号级托管出口，登录、刷新和模型请求固定走账号代理，工具流量保持直连。

1.0.99 修复 Markdown 中文标点旁的加粗未生效：例如 `**主送：**账号`、`**Review 时还需注意一处：**正文`。对话与文件预览使用相同的解析规则，只需升级 Server 并重新加载页面。

1.0.97 降低大目录与长历史读取时的内存峰值：v2 head/history 按一致数据库快照流式输出，目录通过派生时间字段减少重复解压。原始历史、账号恢复规则与旧客户端协议保持兼容。升级 Server 生效；首次启动会迁移可重建投影到 schema41，详见[读取优化](docs/thread-store-read-streaming.md)。

1.0.95 修复长对话向上滚动时被拉回底部：向上滚动立即暂停自动跟随，回到底部后恢复；流式回复、可见区域更新和移动端视口变化都保留这一选择。只需升级 Server 并重新加载页面。

1.0.94 让 `mira file write --input/--stdin` 和 `mira file read --output` 自动分块传输完整文件，去掉 CLI 的 4 MiB 文件大小限制，支持进度、取消和范围下载。需升级调用端 CLI；Agent 使用说明需升级 Server，目标 Node 需支持 `fileChunkedWrite`。

1.0.93 修复 Android root 模式中文等 Unicode 文本输入，并改用应用可访问的 API 采集电量、前台应用和数据卷容量，避免 app 模式状态误报。需升级 Android APK；Unicode 输入需启用 Mira 无障碍服务，并设置当前输入框的完整内容。

1.0.88 为端口站点增加上游连接复用，减少重复握手；断线请求仍不自动重放。

1.0.82 新增持久端口站点：复用预览域名，将 HTTP/SSE/WebSocket 透明转发到 Node 的 loopback 端口，访问鉴权由服务负责。通过 `mira site`、Web 主页或共享 `site` 工具注册，详情见 [端口站点](docs/port-sites.md)。

1.0.81 新增 Linux builtin 后台 Supervisor：没有可用 systemd/procd 时自动选择，支持启停、worker 恢复及事务更新。Node 控制、App Server、SSH/SCP/SFTP 和文件流支持自动 HTTPS 降级，并统一使用出站代理配置。Server 与需要降级的客户端都应升级；见 [安装说明](INSTALL.md)。

1.0.80 移除侧栏每个对话右侧的三个点，让 API 费用完整显示；电脑右键、手机长按或键盘 `Shift+F10` 打开对话菜单，当前对话右上角保留可见入口。只需升级 Server。

1.0.79 支持网站预览的多个访问入口：Server 根据当前控制台入口选择配置好的预览域名与端口，网页直接打开返回的完整地址；普通入口和直连入口可以使用各自的通配符域名。配置与单域名兼容方式见[部署说明](docs/file-preview-deployment.md)，本次功能只需升级 Server。

1.0.78 支持从 Agent 输出直接查看文件：Markdown 在对话旁渲染，HTML 在独立域名打开完整静态网站，目录和 ZIP 提供只读文件树与多标签浏览，图片、音视频通过有界文件流查看和定位。网站预览复用通配符 DNS 与证书，需按[部署说明](docs/file-preview-deployment.md)配置；Server 与参与预览的 Node 需一起升级，Android 的独立文件窗口需更新 APK。

1.0.76 让对话运行状态不再占用输入框上方空间：运行中改为输入框上沿的渐隐流光、停止按钮外圈转动和输入框占位文字显示状态，点流光可展开耗时、费用与模型详情；附件上传进度和取消移到附件卡片上；只有 Claude 等待回答或运行状态待确认时才保留文字提示。同时修复桌面端多出一个无用的上箭头按钮。只需升级 Server。

1.0.75 统一手机竖屏与折叠屏展开后的输入框为一行：左侧箭头展开账号、附件、模型和思考强度，中间输入，右侧发送；桌面布局不变。只需升级 Server。

1.0.74 在 Android 11 及以上改用无障碍服务按需截图：开启 Mira 的无障碍控制后，日常截图无需反复授权屏幕共享；旧系统和未开启无障碍截图时仍可使用屏幕共享。同时修复连续截图耗尽图片缓冲区、导致整个 Android Node 崩溃掉线的问题。此功能需更新 Android APK。

1.0.73 让 Claude 对话像 Codex 一样展示上下文压缩：压缩卡片出现在对应位置，可展开查看压缩摘要；Claude 与 Codex 的压缩卡片都会显示压缩前后的 token 数（例如 222,357 → 18,609 tokens）。只需升级 Server。

1.0.71 修复 Claude 在恢复会话、首次回复前停止时无法收尾的问题，等待原生执行确认空闲和历史写入排空后释放会话；运行中的 Claude 对话也会保存网页缓存，竖屏重新打开可先显示最近回复，再刷新历史。需升级执行 Node 以修复停止逻辑，升级 Server 以更新网页缓存逻辑。

1.0.70 修正 Claude 追加消息失败后的状态判断：无法确认旧轮次是否停止时，明确提示消息未发送并保留输入，不再误报“本轮已结束”后等待自动重发；异常收尾后仍须确认已保存的历史才能继续。旧轮次缺失退出凭据时仍需排查，升级不能补回凭据。

1.0.69 修复 Claude 后台任务续跑时输入被提前关闭的问题；自动核对运行状态，确认执行已退出后收尾并提示历史可能不完整，无法确认时显示“状态待确认”。自动收尾需要 Server 与执行 Node 同时升级；旧版本未留下退出证据的任务仍需排查。

1.0.68 让网页先显示上次的会话列表、机器、模型和最近打开的对话内容，再在后台刷新，打开和切换更快；侧栏圆圈保留上次状态，过期时变淡；减少重复请求。Claude 对话结束时，最后的回复显示后输入框才解锁。

1.0.67 让侧栏圆圈也显示 Claude 对话在节点磁盘上的缓存状态；Claude 对话有新动态时，所在项目会像 Codex 一样排到前面。

1.0.66 让 Claude 对话与 Codex 一样提示新内容，完成后未读时显示绿色状态；思考改为摘要显示，空的思考不再显示。

1.0.65 修复会话底部遗留提示：Claude 已确认的旧历史保存问题不再反复提示，新故障仍需确认；Codex 恢复记录保留在发生的位置，重试结束后更新状态，临时连接重试提示及时清除。

1.0.63 让 Claude 对话按 Codex 的节奏展示：工具调用与思考按段折叠，保留简短进展；支持运行中追加消息、实时显示费用，并与 Codex 共用 Developer instructions 文件。

1.0.59 将 Codex 与 Claude 放进同一个对话页：共用项目列表、消息区、输入框和账号选择；Claude 增加按轮次、会话与账号统计的 SDK 费用估算。

1.0.58 配合 Codex `0.155.1-mira.6` 修复子 Agent 的自动上下文恢复：保留运行中的父节点和兄弟节点，在原会话内后台重试；冷会话按父子顺序恢复，关闭或已被新任务替代的子节点不会被旧请求唤醒。

1.0.54 修复大批量会话摘要在冷缓存下反复超时的问题：小批次保留已完成的摘要，减少无关工具输出读取；正文不再等待侧栏或父级列表，分页首次失败时重试小页。

1.0.48 缓解手机网页与 PWA 收起键盘后滑出侧栏时键盘再次弹出的问题：识别横向打开手势后释放输入框焦点，保留草稿和光标位置；普通纵向滚动和输入框内操作保持原有行为。 会话恢复进度延迟 1.5 秒显示，快速恢复时不再闪现提示，慢恢复仍保留进度和取消操作。

1.0.47 支持按固定容量或内存比例配置 Codex 会话驻留预算；预算内保留空闲会话，超预算时逐个回收，并保护执行中或仍被订阅的会话。

1.0.44 修复对话完成后仍被标记为运行、无法删除的问题：执行状态随持久化历史更新，页面断连也能正确完成，并自动校正遗留状态。默认 Codex 更新至 0.155.1-mira.4，支持按对话选择启用的推理上下文恢复。

1.0.38 加快已提交历史上传的暂存清理：按条数和存储字节分批回收，有积压时持续推进，并轮转处理不同上传。正式历史与提交重试凭据保持独立；修复 Windows runtime 验收测试遗留子进程导致发布失败的问题。

1.0.34 将主会话与子 Agent 分开分页，保留完整项目入口，并在展开时加载子会话。
父会话 Token 与金额汇总全部子孙会话，包含归档且排除复制的分支历史；列表刷新保留已加载记录。

1.0.32 减少大对话恢复时重复读取子对话元数据的开销，显示恢复进度、等待时间和取消按钮，
并保留慢请求的确认，避免超时后残留“请求未完成”状态。Codex 打包会拒绝开发构建，
确保中断的工具调用可以按上游正式构建的规则恢复。

1.0.29 扩大费用投影的有界缓存，并优先保留最近使用的会话，避免较大的子 Agent 树在轮询时
反复淘汰、重算历史费用。子会话追加和换代仍按各自的历史版本更新，计价规则不变。

1.0.28 进一步降低会话列表的数据库 CPU 开销：一次提取会话元数据，避免逐字段重复解压同一份 JSONB。
会话标题、时间排序、运行绑定和已读状态继续实时读取，无需数据库迁移。

1.0.26 修复重新打开运行中对话后停止按钮不可用的问题，停止操作直接连接该对话的运行 Node 和账号。
会话列表复用未变化的历史摘要，避免轮询反复扫描大段 JSON；节点在线状态和共享已读位置仍实时刷新。

1.0.25 为 API 费用增加服务端共享缓存和查询索引，避免手机首次打开时反复等待整批历史统计。
过期结果先显示并后台更新；收起手机侧栏不再中断费用读取。详情显示统计时间。

1.0.24 修复 API 账号历史费用回扫，恢复旧请求的日期和可确定的账号归属，并隐藏未登录、
未配置的自动“默认账号”占位项。左下角继续按名称汇总所有 Node 的账号，API 账号直接显示
最近七天的估算费用；点击可查看每日柱状图与日内累计曲线。

1.0.22 修复上下文兼容处理后旧错误提示重新出现的问题。确认最新错误后，重新打开对话也不会
要求重复处理；该账号再次发生新的兼容错误时仍会提示。

1.0.21 从主会话切换账号时，将整棵子 Agent 树一同交接；已存在的子 Agent 可直接用新账号继续，
保留各自模型和原始历史。需要配套 Codex runtime `0.153.1-mira.10`。

1.0.19 修复活跃对话追加消息被账号检查拦截的问题，并在会话费用中累计所有子 Agent 的费用。
费用详情分别展示自身与子 Agent（含下级）的估算；每轮费用仍对应此 Agent 自身的请求。

1.0.18 支持一个 Node 管理多个 Codex 账号、按账号查看额度、创建或继续对话时选择账号。
支持官方登录、自定义 Responses 服务商以及接管已有配置；加密上下文不兼容时可确认后恢复。
同时包含子任务分组、会话滚动位置和费用显示的更新。见 [账号管理说明](docs/codex-accounts-design.md)。

1.0.16 支持在对话中显示 Mermaid 流程图，提供明暗主题、源码回退和原始大小查看。
此前版本加入七日额度消耗参考线，并从会话历史恢复推理强度设置；同时包含大会话分块 fork 修复，
继续使用同一 Codex runtime `0.153.1-mira.8`。

1.0.12 为大会话分支提供分块历史上传、实时进度和取消操作，避免整段历史超过请求大小限制；
配套 Codex runtime 升至 `0.153.1-mira.8`，历史仍在 PostgreSQL 中原子发布。

1.0.11 按对话在浏览器保存未发送的文字与附件，刷新或关闭重开后恢复草稿；同时修复历史图片展示、
工具详情滚动位置，以及未设置运行时目录时 Linux 用户服务的发现。

1.0.10 让低频目录组检查同时支持 NixOS 的系统 `id` 路径，确保组变更提示在
Nix 管理的 Node 上也能正常工作。

1.0.8 让 Linux/Android 内嵌 SSH 直接复用 Node 进程的 UID、GID 和附加组，
不再通过 NSS、passwd、shadow 或 PAM 重复执行一次系统账号登录。SSH 用户名仍必须
与 Node 确认的展示名一致，caller key 验证保持不变。Linux Node 还会低频、异步检查
目录组是否已变更，只在确认不一致时在控制台提示 Supervisor 重启方法。

1.0.7 精简项目对话列表：每个项目默认只显示一周内最新的四个对话，其余对话收进可展开的
隐藏区域，并在当前页面的列表刷新中保留展开状态。

1.0.6 支持 Server 通过 `/.well-known/mira` 发布直连入口；Node 会在发送凭据前完成健康探测，
优先使用可用的低延迟入口，并在连接失败时自动回退，同时保持原始 Server URL 与身份绑定不变。

1.0.5 统一 Windows SSH 非交互命令的 UTF-8 文本输出，并允许 Agent 的文件操作和受管进程
显式选择活动登录用户或 LocalSystem；安装命令固定 Release 下载地址，不再查询 GitHub API。

1.0.4 修复 Windows LocalSystem 服务的内嵌 SSH 同身份映射，并确保 Mira 管理的 systemd/procd
服务在 `repair` 重启前先持久化安装状态；即使自身 SSH 会话被重启中断，后续检查也不会误报漂移。

1.0.3 将 Linux/OpenWrt 的内嵌 OpenSSH 改为 Mira 反向授权通道专用的便携模式，不再要求
`/var/empty`、privsep 系统用户、chroot/setuid/setgid capabilities 或 seccomp，并修复 systemd 可选环境
文件的转义与 system service `HOME` 配置。

1.0.2 将 Node、Server、Supervisor 和 SSH worker 统一为 canonical `mira` 的显式子命令，移除
Mira 角色对链接文件名的依赖。

1.0.1 修复长会话历史被错误报告为不完整的问题，并让 OpenWrt/FriendlyWrt Node 安装器自动接入
已有的 procd；安装后的更新仍统一由本机 Supervisor 执行。

1.0.0 确立单一原生 Mira 镜像：Server、Node、Supervisor、CLI 和 Web 使用同一个 Go 版本发布，
PostgreSQL 保持外置。单机更新由旧 Supervisor 完整执行，允许几秒中断，并在候选 worker 启动或
健康检查失败时恢复旧版本。1.0 不承诺集群批量编排，也不包含 Supervisor 自身无法启动时的启动级
自动回退；数据库备份和 PostgreSQL 服务生命周期仍由管理员负责。

0.13.4 将远端 ThreadStore 改为按需加载单个 thread 历史，避免 App Server 启动和每次 token 更新时
反复读取或序列化全库；Windows 与 WSL 同机时会自动避开冲突的回环端口。Codex Desktop 放在 Windows
目录、但 `cwd` 属于 WSL 的会话会标记为 WSL 执行并在导入后绑定到同名 WSL Node。各平台 Codex 只在
内存投影中过滤本机无法表示的路径，PostgreSQL 中的权威会话保持完整。

0.12.0 统一使用内嵌 OpenSSH，支持原生递归 SCP、SFTP 批处理、连接复用和端口转发；Go 共享实现
直接位于 `node/internal/`，Android 是 `node/android/` 下的单一应用项目。节点升级保留身份和配置。

0.11.4 将 Mira 管理的 Codex 默认执行策略统一为 YOLO：新建和恢复 App Server thread，以及本机
`mira codex`，均默认使用 `approvalPolicy: never` 与 `danger-full-access`。显式传入的更严格策略
仍可覆盖默认值；Codex 不再额外限制联网和跨目录操作，但仍受运行 Node 的操作系统身份约束。

0.10.1 加入真正的 SSH/SFTP 节点互连：`mira ssh <设备>`、`mira scp`、`mira sftp`。
客户端内置，目标 Node 从同一二进制启动独立 SSH worker，通过单独的反向 WSS 数据流连接；
不需要开放 22 端口或安装系统 sshd。权限沿用已批准的 Node 身份，具体功能、限制和使用方式见
[SSH 协议与使用说明](./protocol/ssh-v1.md)。

当前源码已统一到 [Node 内嵌 OpenSSH](./node/openssh/README.md)，旧 Go SSH/SFTP 后端和独立原型已移除。
发布构建只接受完整原生链接包；普通 `go build` 用于开发检查，不包含可用 SSH。

0.11.3 让受控 App Server 在每次新建或恢复 thread 时，把当前执行 Node 上 `mira` CLI 的绝对
路径和 `ssh`/`scp`/`sftp` 用法合并进 Codex 开发者说明。SSH 族保持普通 CLI，不注册为
dynamicTools；旧 Node 可从随包 Codex 路径兼容推导，更新后的 Node 会直接上报实际路径。每个
Codex 运行节点还可在网页保存自己的默认工作目录；它只填充新 thread，恢复时仍使用 thread 原始
`cwd`，并允许在发送前临时覆盖。

网页发送消息时会把“连接 App Server、创建 thread、启动 turn”作为一个不可重入操作。新 thread
还带有浏览器生成的 `miraRequestId`；Server 将成功结果持久化到 PostgreSQL，并合并并发请求或重放
断线后使用同一参数的重试，避免产生不可见的孤立 thread。

0.11.2 让 Web 控制台从 PostgreSQL 权威事件生成完整历史轨迹，补齐导入/原生会话的工具调用，
并使用经过净化的 GitHub Flavored Markdown 渲染用户与 Agent 消息。会话中的节点文件链接可从
实际运行 Node 分块读取：图片、PDF、音视频和文本直接预览，其他格式下载。消息框支持选择、拖入
或粘贴图片与文件；图片使用 App Server 原生输入，普通文件先暂存到当前 Codex 运行节点并把路径
交给 Agent。

0.11.1 修复 paginated 本地会话导入后的 App Server 恢复兼容性，并改进 Web 消息轨迹布局与流式输出。

0.11.0 增加 Agent 控制台和本地会话迁移：Node 自动发现默认 `CODEX_HOME/sessions`，管理员可把
本地 JSONL 会话导入 PostgreSQL，再选择任意兼容 Node 通过受控 App Server 继续。网页可以新建、
恢复和中断 Turn，并实时展示 Agent 消息、推理摘要、文件修改和工具调用。Linux amd64 与 Windows
amd64 发布包内置同一 `CODEX_VERSION` 基线的 Mira 版 Codex 及 code-mode host；Android 仍只提供
设备能力，不在手机上运行 Codex。

## 安装与升级

在管理员网站展开「添加设备」即可复制带当前 Server 地址的安装命令。
Windows / Linux / WSL 提供一条指令安装，Android 直接安装正式签名 APK。Server、Node、CLI、
Supervisor 和 Web 已合并进同一个原生 Mira 镜像，运行时不需要 Node.js。发行仍拆成
**Mira 程序包**与**可选 Codex 运行包**：Mira 包包含单一程序镜像和内嵌 OpenSSH；首次执行 `mira codex`
或启动受控 App Server 时，按需安装固定兼容版本的完整 Codex package。缓存跨 Mira 版本复用，
节点升级不会重复下载 Codex；Android 不下载 Codex。拆分不会自动改变已经发布的 0.12.0 包。
后续桌面端执行 `mira update`；首次安装脚本不再承担更新。Android 在 APP 内检查更新。身份和配置随升级保留。
具体命令、平台要求、服务启动方式及回退说明见 [INSTALL.md](./INSTALL.md)。

### 一行安装并申请注册 Node

把下面的 `https://mira.example.com` 替换为你的 Mira Server 地址。

Linux（也适用于 WSL，支持 amd64/arm64）：

```sh
curl -fsSL https://raw.githubusercontent.com/ssine/mira/main/scripts/install.sh | sh -s -- --role node --server https://mira.example.com --version 1.1.5
```

Windows x64（在管理员 PowerShell 中运行）：

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -Command "& ([scriptblock]::Create((irm 'https://raw.githubusercontent.com/ssine/mira/main/scripts/install.ps1'))) -Role node -Server 'https://mira.example.com' -Version '1.1.5'"
```

命令会下载并校验指定 Release、安装并启动 Node，然后向 Server 提交注册申请。显式版本可以避免查询
GitHub API；管理员网站生成的命令会自动固定为 Server 当前版本。回到管理员网站，
核对 Node 显示的六位验证码并批准后即可完成注册；安装命令不会绕过审批。
Windows 命令中的 `Bypass` 只作用于这一个新 PowerShell 进程，不会永久修改系统执行策略；如果组织的
`MachinePolicy` 或 `UserPolicy` 仍然禁止执行，请联系管理员放行，不要尝试绕过组织策略。

## 架构

```text
Codex / mira CLI / Admin Web + Agent Console
              │ HTTPS / WSS
              ▼
         Mira Server ───────── PostgreSQL
         │ auth + audit          authoritative events
         │ CapabilityService     immutable thread items
         │ App Server broker     rebuildable projections
         │
         └════ outbound WebSocket channels ════╗
              │                    │            │
          Windows/WSL          Linux/NAS    Android APK
          file/process/PTY     file/process  file/process
          Codex App Server     /PTY/Codex    screen/input

本机进程管理：Server Supervisor → Server worker + Node worker
              设备 Supervisor → Node worker
```

Server 在代理的 `thread/start` 和 `thread/resume` 中注入 `home_nodes`。运行在 Node A 的 Codex
可调用 Node B；subagent 继承 dynamicTools，但仍作为独立 thread 保存，并保留父子关系。所有 HTTP
CLI 调用和 dynamicTools 最终都经过同一个 `CapabilityService`。Server 还记录每个 thread 最近一次
实际运行的 Node；网页打开输出文件时优先使用当前运行节点，并以先前运行节点和导入来源节点回退。
受控 App Server 会话默认使用 `approvalPolicy: never` 和 `sandbox: danger-full-access`，避免 CLI
联网和跨目录操作被 Codex 沙箱拦截；显式请求的更严格策略仍会保留。该模式不会提升操作系统权限，
Codex 仍以 Mira Node 所在用户身份运行，因此应只在受信任的个人节点上启用。

对话中的 Markdown 阅读、目录/ZIP 工作区与通配符网站预览方案见
[文件引用与预览设计](docs/file-preview-design.md)。启用独立网站域名的配置见
[部署说明](docs/file-preview-deployment.md)，数据通道见[协议](protocol/file-preview-v1.md)。

## 身份和权限

v1 只有两类安全身份：

- 一个管理员账号：本地命令设置 Argon2id 密码，网页使用数据库 Session、严格 Cookie 和 CSRF；
- 每台设备一个 Node credential：`mira` Node worker、CLI、本地 Codex/App Server 共用同一个
  `identity.json`。

Node 在首次启动前生成 256-bit secret，只向 Server 提交 SHA-256。管理员在网站核对六位验证码并
批准后，设备才可注册和连接。所有 approved Node 在 v1 中彼此信任；目标设备的操作系统权限、
symlink、文件/输出/session 限制以及 Android 权限仍会独立执行。没有全局 `THREAD_STORE_TOKEN`、
CLI 登录、Node ACL 或长期 token query parameter。

详细协议见 [protocol/auth-v1.md](./protocol/auth-v1.md)，存储协议见
[protocol/thread-store-v2.md](./protocol/thread-store-v2.md)，本地会话迁移见
[protocol/codex-session-import-v1.md](./protocol/codex-session-import-v1.md)，稳定架构结论见
[AGENTS.md](./AGENTS.md)。

## 已实现组件

| 路径 | 作用 |
| --- | --- |
| `node/internal/miraserver/` | 原生 Go Server、认证、审计、CapabilityService、App Server broker 与 ThreadStore API |
| `node/internal/webassets/` | 内嵌 Web 资源及仓库受控的第三方静态文件 |
| `server/public/` | 管理员设备控制台的前端源码，无独立运行时 |
| `node/cmd/mira/` | CLI 及 Windows/Linux/WSL/Android 共用的显式运行角色入口 |
| `node/internal/` | 身份、接入、反向通道、文件、进程、PTY、屏幕和平台适配 |
| `node/android/` | root/非 root 统一 APK 外壳和 Android Framework bridge |
| `node/openssh/` | 单文件内嵌 OpenSSH：平台构建、补丁、分发清单和真实节点回归 |
| `patches/codex/` | 官方 Codex ThreadStore HTTP 适配与 subagent dynamicTools 补丁 |
| `skills/mira/` | 可安装的 Codex 使用说明，不包含任何 credential 或固定设备信息 |
| `tests/` | 存储、认证、Node、App Server、subagent、多节点与 Android E2E |
| `scripts/` | 统一版本检查、跨平台 Release 构建和 Linux/Windows 首次引导 |

## 本地启动与网站验收

Server 本身只需要 Go 与 PostgreSQL；Node.js 22+ 仅用于仓库中的 JavaScript 测试和构建辅助脚本：

```bash
docker compose up -d postgres
go -C node build -o /tmp/mira ./cmd/mira

# 只在 Server 主机本地运行；密码从隐藏终端或 stdin 读取
printf '%s\n' 'mira-local-admin-password' | \
  DATABASE_URL=postgresql://mira:mira-local@127.0.0.1:55432/mira \
  /tmp/mira server admin set-password admin

# loopback HTTP 验收时允许非 Secure Cookie；生产不要设置 false
DATABASE_URL=postgresql://mira:mira-local@127.0.0.1:55432/mira \
MIRA_SECURE_COOKIES=false /tmp/mira server-worker
```

打开 [http://127.0.0.1:8787](http://127.0.0.1:8787)。网站可登录、查看待审批申请、批准/拒绝、
查看 Node 状态/能力、撤销设备并检查追加式审计记录。Agent 控制台可选择 Codex 运行节点、扫描并
导入节点默认位置的本地会话、新建或继续 PostgreSQL thread，并实时展示消息和工具轨迹。每个运行
节点可以单独保存新会话默认工作目录，发送前仍能临时修改；恢复会话不会覆盖其原始目录。连续工具
调用在 Web 对话中默认折叠为按工具名称统计的摘要，需要时可展开查看完整输入和输出。恢复已导入
会话时，网页使用 PostgreSQL 投影保存的原始工作目录，不会用上一个会话的目录覆盖；正常 Turn
生命周期和没有正文的推理事件只更新运行状态，不生成短暂的空消息卡片。恢复后的混合格式历史会
按 Turn 去重并保留新消息，实时 App Server 事件只进入其所属会话，不会在切换会话后串台。每台在线设备
会话消息中的本机路径可点击；网页通过 Node 文件能力分块读取，支持进度、关闭弹窗取消、常见媒体、PDF 和
渐进式文本预览或原文件下载。消息输入不限制附件数量、单文件大小和总大小；图片与文件分块上传，
显示字节进度并支持取消（取消不会发出消息，会清理本次暂存文件）。未发送的文字与附件按对话保存到
当前浏览器的 IndexedDB；刷新或关闭后重新打开可恢复，新对话草稿按项目区分。发送成功清理已发送内容，
失败或取消上传保留草稿。草稿不跨浏览器或设备同步，清理网站数据会移除草稿；存储空间不足等失败会在输入框下提示。

发送时，附件暂存于实际运行节点的系统临时目录（受限根配置下回退到 thread 工作目录）；它不是跨节点同步盘。
点击发送后立即显示准备/等待提示，首条正文出现后自动隐藏，不写入聊天记录。桌面导入支持本地
Codex Desktop、CLI 和归档会话的来源筛选、搜索、分批显示、进度及取消，无 JSONL 总大小/记录数上限。
已验证真实 320 MiB 桌面记录，以及引用祖先 `history_base` 的分支导入后恢复出 25 个 turn。
嵌套分支会按精确边界补齐祖先历史并保留原始引用；不导入分叉后的父会话内容。
详情见 [导入协议](protocol/codex-session-import-v1.md)。

项目列表按持久化的父子关系，将 subagent 放到各自主线程下的“子 Agent”折叠列表中，支持多级展开。
子线程不占项目默认四个近期主线程的名额；折叠栏汇总下级数量、运行、失败和未读状态，新建子线程会自动出现。
展开状态在当前页面的列表刷新中保留，直接打开子线程链接会展开其父级路径。不同运行节点或工作目录的
子线程仍跟随主线程分组，但保留自己的执行信息和独立历史。父线程未在当前列表中（例如已归档或超出最近
300 条）时，子线程保留独立入口；普通 fork 继续作为独立对话显示。

每台在线设备还提供独立工作台：只读文件
浏览器默认从该 Node 运行身份可见的完整文件系统开始；交互式 Shell 复用带游标的 PTY session；概况页通过
轻量 `process/count` 展示当前 Node 可见的系统进程数，并展示 OS/CPU 配置、CPU 采样、内存和
各 allowed root 所在磁盘的用量、运行时间及网络接口。能力调试器直接读取注入 Codex 的
`home_nodes` dynamicTools schema，按 tool/action 提供预制参数表单，并通过同一调度路径执行真实调用；
高级模式仍可直接编辑完整 JSON arguments。生产由 Caddy 提供 HTTPS/WSS 后保持
`MIRA_SECURE_COOKIES=true`。

## 启动 Node 与审批

```bash
MIRA_SERVER_URL=http://127.0.0.1:8787 \
MIRA_NODE_KEY=wsl-main \
MIRA_IDENTITY_FILE=/home/user/.config/mira/identity.json \
CODEX_BINARY=/absolute/path/to/codex \
APP_SERVER_CODEX_HOME=/path/to/codex-home \
go -C node run ./cmd/mira node-worker
```

Node 显示 enrollment ID 和六位验证码，等待网站批准。身份文件默认位于 Linux/WSL 的
`~/.config/mira/identity.json`、Windows 的 `%USERPROFILE%\\.mira\\identity.json`，Android 使用
APK 私有 no-backup 目录；`MIRA_IDENTITY_FILE` 可覆盖。写入采用临时文件、原子 rename 和用户
Unix `0600` 权限；Windows 使用受保护的当前用户 / SYSTEM / Administrators DACL。

未配置 `MIRA_NODE_ALLOWED_ROOTS` 时，Linux/WSL/Android 从 `/` 开始，Windows 自动列出所有当前
可用盘符。最终能否读取仍由 `mira` Node worker 的 OS 用户权限决定。如需把某台 Node 收紧到特定工作区，
可显式设置 `MIRA_NODE_ALLOWED_ROOTS='["/path/to/workspace"]'`。

Windows 系统服务默认以 LocalSystem 运行，但 Agent 的 `file` 操作和 `process/start` 可显式选择
`executionContext: "user" | "system"`。未指定时 Windows 优先使用当前活动的交互用户，从而继承该用户
的 Profile、环境和网络登录凭据；需要系统服务权限时必须选 `system`。节点状态的 `execution`
字段会列出实际 OS 身份和可用的 `userSessionId`。多个用户会话同时活跃且无法唯一选择时，
Mira 会拒绝猜测；用户令牌只在单次操作/启动期间使用，不持久化。受限根目录检查仍然适用；访问
NAS 时建议让用户上下文的受管进程使用 UNC 路径。这个选择不改变 SSH、PTY 或 App Server 的 OS 身份；
`mira ssh` 仍始终代表 Node 服务身份。用户上下文的受管进程仍是可捕获输出的非交互后台进程，
不会进入用户桌面；需要桌面 UI 时使用相应的屏幕/UI 能力，而不是依赖这个执行上下文。

构建桌面程序：

```bash
go -C node build -o dist/mira ./cmd/mira
```

## `mira` CLI

CLI 不单独登录，直接读取当前设备的 Node identity。所有命令支持 `--json` 和 `--timeout 30s`：

```bash
mira identity show --json
mira status
mira version
mira update --check
mira --help
mira nodes                         # 面向人的紧凑表格
mira nodes list --summary --json   # 面向 Agent 的精简、稳定 JSON
mira nodes get --node 软路由 --json
mira accounts                      # 本机 Codex / Claude 账号，离线可用
mira codex                         # 选择 Codex 账号；Server 可达时用 PostgreSQL store，否则离线
mira claude                        # 选择 Claude 账号启动 Claude Code（含账号代理，纯本地）
mira file read --node nas --path /data/report.txt --output /tmp/report.txt
mira file write --node nas --path /data/report.zip --input /tmp/report.zip
mira process count --node homeserver --json
mira process run --node homeserver -- /usr/bin/git status --short
mira process run --node windows --execution-context user -- cmd.exe /d /c whoami
mira process run --node windows --execution-context system -- sc.exe query Mira
mira pty open --node wsl-main -- /bin/bash
mira screen screenshot --node android-phone --output /tmp/phone.png
mira app-server start --node wsl-main
mira app-server connect --node wsl-main
```

Node selector 可以是 UUID、精确 `nodeKey`、用户定义的 alias 或唯一 hostname；歧义时失败。管理员可在
Web 设备卡中设置显示名称、最多 8 个全局唯一 aliases，以及用于筛选的 key/value labels。alias 可直接用于
CLI、SSH/SCP/SFTP 和动态工具；labels 不会隐式选择单台设备。使用 `--label role=router`、
`--capability ssh`、`--online` 和 `--summary` 可进一步限制 Agent 的发现结果。进程命令始终使用
executable + argv，不拼 shell 字符串。截图与大文件通过本地绝对路径/stdin 传输，避免进入 argv。
`mira file write --input/--stdin` 与 `mira file read --output` 自动按最多 4 MiB 的块传输，
没有文件总大小上限；`--timeout` 限制每次请求，普通输出显示进度，`--json` 保留机器可读结果。
下载可用 `--offset`/`--length` 选定字节范围，失败或取消时保留原有本地文件。上传失败会报告已确认
写入的字节数，远端可能留下部分文件；不会自动重放写入。旧 Node 未声明 `fileChunkedWrite` 时，
大文件上传会在首次写入前要求升级。未指定 `--output` 的读取及底层文件工具仍保留单块边界。
SSH relay 默认允许全局 128 路、每个相关 Node 32 路并发连接；可用
`MIRA_SSH_MAX_SESSIONS` 和 `MIRA_SSH_MAX_SESSIONS_PER_NODE` 调整，但始终保留有界保护。

部署可以在配置的 Server URL 下通过 `/.well-known/mira` 发布按 priority 排序的备用入口。Node 在发送
凭据前先匿名探测候选入口的 `/healthz`，选择可用的最高优先级入口，并在连接失败时回退；配置和 identity
仍保留原始 Server URL，不会因为动态入口变化而重新注册。协议与降级防护见
[`protocol/endpoint-discovery-v1.md`](protocol/endpoint-discovery-v1.md)。

Windows 文件、系统进程数/列表、进程启动/终止、CPU/内存/磁盘/网络、真实 ConPTY 输入/VT/
resize/Ctrl-C，以及 Codex 自动发现和 App Server 启停已在 Windows 11 实机验证。普通官方 Codex
仍可独立使用；受控 App Server 和 `mira codex` 只选择通过远端 ThreadStore 探针的 Mira 兼容构建。

## Codex ThreadStore

发布流程从根目录 `CODEX_VERSION` 指定的官方 tag 应用最小补丁，再通过官方 canonical package
builder 组装入口、code-mode host、Linux bwrap / Windows sandbox helpers、`rg` 和 package manifest。
Node 启动 App Server 时通过环境继承同一 Node
credential，不把 token 放入进程参数：

```toml
[experimental_thread_store]
type = "remote_http"
endpoint = "https://mira.ssine.cc"
store_id = "personal"

[features]
multi_agent_v2 = true
```

本机直接运行时使用 `mira codex`，先选择本机账号（见 [`docs/local-account-launchers.md`](docs/local-account-launchers.md)）。包装器从 identity file 安全设置 `MIRA_NODE_TOKEN`，并自动注入
当前 Server endpoint、`personal` store 及默认 YOLO 策略；后置 Codex 参数可显式覆盖默认策略，
`MIRA_CODEX_STORE_ID` 可选择其他 store。不要打印 token。
补丁保留显式 `bearer_token` 仅用于受控开发兼容。

Mira 托管 App Server 和 `mira codex` 默认允许每个主会话同时打开 **1000 个 subagent**，
包括该会话下各级后代，主会话本身不占名额；这只是并发上限，不会自动创建 subagent。
两个入口在显式参数之前传入 `-c agents.max_threads=1000`，使用 Codex 支持的兼容别名
（正式配置名为 `agents.max_concurrent_threads_per_session`）。这是启动参数，优先于
`config.toml` 中同名设置。需要调整时，CLI 可使用：

```sh
mira codex -c agents.max_concurrent_threads_per_session=200
```

托管 App Server 可在对应账号的 `desiredAppServer.configOverrides` 中设置
`agents.max_concurrent_threads_per_session=200`；默认账号也可使用本机的
`appServerConfigOverrides`。
Codex v2 的专用配置 `features.multi_agent_v2.max_concurrent_threads_per_session` 仍有优先权，
且它计入主会话；若使用这个专用字段，1000 个 subagent 对应 1001。

本调整不需要数据库迁移，也不需要更换 Codex runtime。新默认值随执行 Node 的 Mira 升级生效；
只升级 Server 不会改变其他 Node 的启动参数。升级会重启该 Node 的 Codex 进程并中断活动任务，
PostgreSQL 中的会话历史保留，可以重新打开并继续。应等任务结束后升级执行 Node。
单独调整托管账号的配置覆盖时，Mira 会等该账号的活动任务结束后再重启 App Server；
已加载的会话需重新加载后使用新上限。

### Codex 会话驻留内存预算

Mira Node 按托管 Codex App Server 进程的实际驻留内存，统一管理所有账号的空闲会话。
本机 Node 配置文件中的 `codexMemoryBudget` 支持：

```json
{"codexMemoryBudget": "auto"}
```

- `auto`（默认）：有效内存不超过 4 GiB 时取 20%；超过时取 `max(0.8 GiB, 有效内存 × 10%)`。
  2 / 4 / 8 / 16 GiB 机器对应约 0.4 / 0.8 / 0.8 / 1.6 GiB。
- 固定容量，例如 `"800MiB"`、`"2GiB"`，也支持十进制 `MB` / `GB`。
- 比例，例如 `"20%"`，取值大于 0、不超过 100。

环境变量 `MIRA_NODE_CODEX_MEMORY_BUDGET` 覆盖文件配置；修改后重启 Node 生效。
Linux 按物理内存和可见的 cgroup v1/v2 硬限制中的较小值计算，Windows 使用物理内存。

预算是所有托管账号共享的保留目标，统计进程 RSS / Windows working set；不会按账号数倍增。
预算内不再按 60 秒卸载空闲会话。超过预算时，逐个回收最久空闲且无人订阅的会话，
并重新采样；执行中或被客户端订阅的会话及其已加载子会话树受到保护。
回收至预算的 90% 后退出回收状态，避免在阈值附近反复加载和卸载。
活动任务、进程基础开销和分配器保留的内存可能让实际占用超过预算，因此它不是进程硬限制。
工具启动的其他进程、独立 `mira codex` CLI 和 Claude runtime 不计入这个预算。

这个机制需要支持驻留协议的 Mira Codex runtime。Node 无法读取内存或停止控制时，
短期控制租约会过期，恢复 runtime 的原有空闲超时策略；不支持协议的旧 runtime 也保留原有策略。
Node 的 `reportedAppServer.memoryResidency`（托管账号在各自 runtime 报告中）给出
状态、共享预算、共享驻留内存、有效内存和查询失败原因。升级 runtime 或显式账号交接仍会卸载会话，
PostgreSQL 历史保持不变。

## Android APK

APK 内嵌相同 Go `mira` 程序并以 `node-worker` 启动。Java 负责 Activity、前台服务、Android 权限和子进程生命周期，Go 负责共同协议和数据面。设备设置提供 **普通应用**、**ADB Shell**（Android 11 及以上）和 **系统 Root**。新安装和旧版 Auto 配置使用普通应用，不会探测 su。已明确选择的模式继续保留。系统 Root 需要用户在已有的 Root 管理器中授权。

首次打开时填写 Mira 服务器的 HTTPS 地址，登录一次管理员账号。在原生确认框核对服务器、设备标识和权限后点 **连接并进入**，控制台会核对并批准本机申请。选择 **仅使用控制台** 会保持节点关闭，以后可以从 **Mira → 账号与本机** 接入。旧版仍可在设备设置中启动节点并在控制台手动核对验证码。

**账号与本机 → 节点与系统权限** 可查看实际执行权限、停止节点或切换运行模式。切换模式会重启运行中的节点，中断当前任务。退出账号会关闭本机完成通知，已运行的节点会继续工作。控制台和文件预览使用独立进程，单独回收这个进程时节点可以继续运行。详见 [Android 控制台](docs/android-console.md)。

ADB Shell 可独立使用。首次配对时，在系统的「无线调试 → 使用配对码配对设备」中查看端口和六位配对码，在 Mira 中点 **配对本机**。若自动发现失败，点 **手动输入连接端口**，填写无线调试主页的端口。Shell 就绪后可以关闭无线调试。重启手机或 Worker 退出后，若系统未自动恢复无线调试，需要重新开启，配对记录有效时无需重新配对。

vivo X Fold5 的 ADB Shell 分组额外提供 **使用维护服务** 开关。维护服务依赖 Shell，重启手机后会话结束。仅当独立 Worker 就绪时，顶部才显示 Root。服务不可用时任务不会自动降级，关闭开关可明确改回 Shell。详细状态见 **运行诊断**。

受信任的 Mira Node 可使用所选权限。点 **停止节点** 结束节点会话。ADB Shell 和维护模式下 SSH、SCP 和 SFTP 仍使用应用身份，中文等文本输入仍需要无障碍授权。详见 [Android 使用说明](node/android/README.md)。

```bash
cd node/android
ANDROID_HOME=/path/to/android-sdk gradle :assembleDebug
adb install -r build/outputs/apk/debug/mira-node-debug.apk
```

## Home Server Compose

```bash
cp .env.example .env
# 编辑外部 DATABASE_URL、公网 HTTPS endpoint，并固定 MIRA_VERSION。
docker compose --env-file .env -f compose.homeserver.yaml pull
printf '%s\n' 'your-admin-password' | \
docker compose --env-file .env -f compose.homeserver.yaml run --rm -T server \
  mira server admin set-password admin
docker compose --env-file .env -f compose.homeserver.yaml up -d server
```

PostgreSQL 独立部署和备份，不属于这个 Compose stack。Mira 管理员密码不进入 Compose/Nix 环境。Server 只发布到宿主机
`127.0.0.1:8787`，由同机 Caddy 提供 TLS/WSS；不要把 8787 直接暴露到 LAN 或公网。Compose 只在
这个 loopback-only 前提下信任 Caddy 写入的 `X-Forwarded-For`，用于登录限速和审计来源地址。
Node 继续只主动连出。宿主原生 Node 的 OS 运行身份决定整机实际可访问范围；需要额外隔离时再显式
配置较窄的 allowed roots。容器部署通过固定镜像版本更新；需要 Supervisor 自动回滚时使用
`mira install --role server` 的原生服务部署。

Home Server 自身的 Node 应优先作为原生 systemd 服务运行，文件、进程和 PTY 才对应真实主机，
而不是容器命名空间。Compose 中的 `node` 服务只保留作隔离测试，需要时显式启用
`--profile container-node`；不要把它当作 Home Server 主机 Node。

## 主要 API

| 方法 | 路径 | 身份与用途 |
| --- | --- | --- |
| `GET` | `/healthz` | 公开健康与 schema 信息 |
| `POST/GET` | `/v1/node-enrollments[/{id}]` | 公开提交；原 Node token 轮询 |
| `POST` | `/v1/admin/login`, `/v1/admin/logout` | 管理员 Session |
| `GET` | `/v1/admin/session` | 刷新 Session 与 CSRF token |
| `GET/POST` | `/v1/admin/enrollments[/{id}/approve|reject]` | 管理员审批 |
| `POST` | `/v1/admin/nodes/{id}/revoke|restore` | 管理员撤销；使用新 enrollment 恢复 |
| `GET` | `/v1/admin/audit-events` | 管理员追加式审计 |
| `GET` | `/v1/nodes[/{id}]` | approved Node 或管理员查看设备 |
| `GET/POST` | `/v1/dynamic-tools[/call]` | 读取并调用注入 Codex 的最终 dynamicTools |
| `POST` | `/v1/nodes/register`, `/v1/nodes/{id}/heartbeat` | 仅凭证对应的 Node 自身 |
| `POST` | `/v1/nodes/{id}/invoke` | 可信身份经 CapabilityService 调用目标 |
| `GET` | `/v1/nodes/{id}/codex-sessions` | 管理员扫描 Node 默认位置的本地 Codex 会话 |
| `POST` | `/v1/nodes/{id}/codex-session-imports` | 管理员保存原始 JSONL 并导入统一 ThreadStore |
| `GET` | `/v1/codex/threads` | 管理员读取统一 thread 投影和导入来源 |
| `GET` | `/v1/codex/threads/{id}/transcript` | 管理员按页读取可重建的 Web 消息、工具与历史图片轨迹 |
| `GET` | `/v1/codex/threads/{id}/transcript/image` | 管理员按 generation、记录序号和内容位置读取历史图片，不回读本地路径 |
| `POST` | `/v1/codex/runtimes/{id}/start\|stop` | 管理员选择 Node 启停受控 App Server |
| `PUT` | `/v1/nodes/{id}/desired-app-server` | 可信身份选择 App Server 状态 |
| `WS` | `/v1/nodes/{id}/connect` | Node 反向通道，Node ID 严格绑定 |
| `WS` | `/v1/nodes/{id}/app-server` | Cookie 或 `auth.*` subprotocol；无 token query |
| `GET/POST` | `/v2/stores/...` | 细粒度权威 event/delta ThreadStore |
| `GET/PUT` | `/v1/stores/{storeId}` | snapshot 兼容接口 |

每个运行节点可在 Web 的“运行节点”页配置一个本机 UTF-8 Developer Message 文件。Mira Server
会在托管 App Server 的 `thread/start`、`thread/resume` 和 `thread/fork` 请求中，通过该 Node
的文件能力读取最多 256 KiB 并注入 `developerInstructions`；读取失败会阻止请求，避免策略被
静默忽略。托管 Claude Code 共用同一文件：每轮对话开始时以相同限制读取，并追加到系统提示词。
内容会进入会话的长期上下文，因此不应包含密钥。该设置不影响 `mira codex` CLI。

## 验证

```bash
node scripts/check-version.mjs
diff -qr --exclude vendor server/public node/internal/webassets/web
go -C node test ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go -C node build -o /tmp/mira.exe ./cmd/mira
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go -C node build -o /tmp/mira-android ./cmd/mira
for file in tests/*.mjs; do node --check "$file"; done
python3 -m compileall -q tests
node tests/web_console_e2e.mjs
```

官方 Codex 补丁基于 `rust-v0.177.4`（`50c90d2`）。升级原则是保留上游原始 payload、使用追加式
migration、让旧事件始终可回放，并把兼容逻辑限制在 ThreadStore/App Server 边界。
