# 从 mira.pro 的 Compare 看 Mira 该做什么

[回到设计存档](README.md) · 2026-12-13 · mira.pro 是另一个产品。参考的是公开文档、产品案例和演示，没有登录验证付费功能。

[Compare 目录](https://mira.pro/compare) 当时有 14 篇直接对比、1 篇综合横评和 3 篇其他产品间的对比。逐表统计共 145 项，厂商自评领先 89 项、持平 33 项、落后 23 项。各表选择的标准不一致，不能据此计算独立排名。下面记录对 Mira 有用的设计问题。

## 最有价值的五个观察

| 来源 | 观察 | 对 Mira 的启发 |
| --- | --- | --- |
| [T3 Code 对话侧栏](https://t3.codes/docs/thread-sidebar) | 正在工作的线程可暂时折起。完成、失败或需要回答时回到前面。完成、暂缓和归档是不同操作 | 让动态负责排序，先保留项目树中的稳定位置。测试用户是否真的偏好自动移动 |
| [Orca 活动中心](https://orca.dev/docs/activity) | 实验性收件箱排除正常运行的子任务，问题可在浮层中回答，读过与处理完有区别 | 区分需要答复、结束未读和状态未知。手机处理后保持原有阅读位置 |
| [Raft 协作演示](https://raft.build/) · [Agent 记忆](https://docs.raft.build/features/agents.md) | 同一个请求可以延伸成任务、验收和团队经验 | 让多段会话共享一个成果，记录接受或否决方案的原因和后来改变的条件 |
| [Devin Bots 案例](https://devin.ai/blog/introducing-devin-bots) | 长期负责一项目标的 Bot 会委派、核对结果、汇总需要人的决定 | 从一次性“整理历史”发展到“持续关注某件事”。同一问题集中处理，避免多个 Agent 分别通知 |
| [mira.pro 工作台](https://mira.pro/docs/workbench) · [Bot](https://mira.pro/docs/bots) · [目标与自动化](https://mira.pro/docs/orchestrate) | 聊天、执行会话、事项、目标、成果和自动化可以分别存在。结果回到提出请求的地方 | 后台可以有这几种对象。读者日常仍然可以从一次普通对话开始，不需要新增七个导航入口 |

## 保留的比较入口

| 设计问题 | 对照材料 | 下一次要看什么 |
| --- | --- | --- |
| 怎样同时推进多件事 | [T3 Code](https://mira.pro/compare/t3-code) · [Conductor](https://mira.pro/compare/conductor) · [Raft](https://mira.pro/compare/raft) | 对话、独立执行环境、协作与验收分别在哪一步出现 |
| 谁负责长期跟进 | [Devin](https://mira.pro/compare/devin) · [OpenClaw](https://mira.pro/compare/openclaw) | 持续职责、事件触发、暂停和退出条件 |
| 怎样获得工作上下文 | [Grok Bot](https://mira.pro/compare/grok-bot) · [Cowork](https://mira.pro/compare/claude-cowork) · [二者对比](https://mira.pro/compare/grok-bot-vs-claude-cowork) | 会议、消息、文档如何更新同一事项 |
| 怎样审阅交付物 | [Manus](https://mira.pro/compare/manus) · [Antigravity](https://mira.pro/compare/antigravity) | 直接打开成果，查看差异、验证经过与原始来源 |
| 如何保留直接操作 | [Cursor](https://mira.pro/compare/cursor) · [Windsurf](https://mira.pro/compare/windsurf) · [Cursor 与 Claude Code](https://mira.pro/compare/cursor-vs-claude-code) | 需要第二个操作面时再展开，保护正文空间 |
| 如何维持原生能力 | [Claude Code](https://mira.pro/compare/claude-code) · [Codex](https://mira.pro/compare/codex) · [OpenCode](https://mira.pro/compare/opencode) · [Claude Code 与 Codex](https://mira.pro/compare/claude-code-vs-codex) | 保留引擎差异、账号与执行位置。并排比较时允许追问某一列 |
| 如何取舍产品边界 | [九款产品横评](https://mira.pro/compare/best-ai-agent-workspaces) | 在控制台、团队协作和个人助手之间，优先个人阅读和判断效率 |

Orca 还有单独的专题文章，值得连着读。[与 T3 Code 的比较](https://mira.pro/writing/orca-vs-t3-code)介绍了两种组织方式。[多 Agent 调度](https://mira.pro/writing/agent-orchestration-orca-t3-code-mira)讨论谁来拆任务、谁来接收阻塞问题。[移动端](https://mira.pro/writing/phone-apps-orca-t3-code-mira)和[外部数据](https://mira.pro/writing/live-data-for-agents-orca-t3-code-mira)分别讨论跨端接续与数据接入。

对 Mira，下一次最值得比较的是同一件真实工作在三种界面中的表现。第一种打开按时间排列的对话列表，第二种打开静态主线摘要，第三种只展示自上次阅读以来发生的变化、证据和可执行动作。比较找到关键变化所需的时间、打开的对话数和误判次数。
