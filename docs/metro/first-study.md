# Mira 的对话、动态与设备

2026 年 12 月 12 日 · 15 款产品的设计对照

我会让左栏保留项目和对话的固定位置。离开一段时间后，用「动态」找需要回复的问题和未读结果。准备发送前，在输入框旁确认这条消息会在哪台机器、用哪个账号执行。

## 三个值得放在一起看的界面

### T3 Code 让对话旁边的空间按需出现

[官方界面图](https://t3.codes/docs/_astro/right-panel.CedQnPqG_ZY8UFu.webp)里，左栏是一组对话，顶部把搜索、文件夹和新建压在同一行。右侧打开后，终端、文件、Diff 和另一段对话都可以陪着主对话显示。真正值得学的是用户可以决定什么时候需要第二个工作面。

它也有两种组织思路。实验性的 Working 分组把还在执行的对话放到一起，结束、失败或需要输入时再送回 Active 顶部。实验性的按项目分组会停用这个自动分区。[对话组织说明](https://t3.codes/docs/thread-sidebar)和[列表行布局源码](https://github.com/pingdotgg/t3code/blob/main/apps/web/src/components/sidebar/sidebarRowLayout.ts)还展示了它如何应对标题、分支和机器名争抢宽度。

**给 Mira 的选择**　同一个项目下常有多个类似的长中文标题。保留项目分组，行内优先给标题和需要人介入的状态。让多次打开的对话位置稳定。只在「动态」里按紧急程度排列。

### Orca 把监控和处理分开

[官方界面图](https://media.orca.dev/docs/posters/orca-split-screen.jpg)中，最左侧是全局工具，接着是项目与工作树，中央可以并排放终端与文档，最右侧还有文件树。宽屏开发很合适，整套布局搬到手机上会让寻找正文多出好几步。

[Agents feed](https://orca.dev/docs/activity)汇总各工作树的事件，点一下可以回到对应窗格。它的实验性 Activity 收件箱会排除仍在运行的工作与已派出的子任务。另一个细节是[额度追踪](https://orca.dev/docs/agents/usage-tracking)在状态栏就有入口。

**给 Mira 的选择**　把等待答复、结束未读和状态待确认分开。正常运行只显示数量，点开才看详情。输入区保留当前账号额度，点开可以横看各台设备。子 Agent 的常规进度留在父对话里。

### Raft 用颜色分区，用原消息串起结果

先看[任务界面图](https://docs.raft.build/assets/07-task-under-request.CDax-phe.png)，再看[动态界面图](https://docs.raft.build/assets/09-activity-view.DeD2Hjgr.png)。黄色集中在顶栏、窄导航和选中行，列表区是很淡的暖色，正文保持白色。高饱和度只占小面积，所以界面有辨识度，段落也有安静的背景。

一条消息可以产生多项任务。任务各有讨论区，进度和中途交接留在里面，最终结果回到原请求。动态按对话聚合，点进去定位第一条未读。[任务机制](https://docs.raft.build/zh-cn/features/collaboration/tasks/) · [动态与未读](https://docs.raft.build/zh-cn/stay-on-top-of-things/)

**给 Mira 的选择**　多发时，在原问题下面给每个 Agent 留一行，写明状态和一句结果。需要比较时再进入现有并排视图。普通单人对话可以省去频道、头像和成员栏。

## 另外十二个样本

以下按使用情境选取。产品名链接到官方说明或发布记录。最后一列是对 Mira 的建议。

| 产品 | 观察到的交互 | 值得试的变化 |
|---|---|---|
| [VS Code Agents](https://code.visualstudio.com/docs/agents/run/sessions/organize-sessions) | 实验性 Inbox 以待处理、运行中、暂缓等状态组织会话，保留原分组 | 保留项目树，临时切到动态看要处理的事。读过与处理完分开 |
| [OpenCode](https://opencode.ai/changelog?area=desktop) | Inbox 可以调整运行中会话的位置，也为未发送草稿提供分组 | 草稿标记能防止漏发。普通对话无需一直显示已完成 |
| [Claude Code Desktop](https://code.claude.com/docs/en/desktop#organize-and-find-sessions) | 桌面端的分组和排序可从列表标题进入，后台任务有自己的面板 | 搜索保留可见图标，低频排序操作进菜单。触屏也有明确入口 |
| [Cursor](https://cursor.com/changelog/3-4) | 工具细节有精简、平衡、详细三档，文件可铺满工作区 | 让工具记录按需展开。正文保持舒适字号，不随工具密度缩小 |
| [Google Antigravity](https://antigravity.google/docs/artifacts/) | 侧面审阅区可以展示计划、代码差异、浏览器录制和交互内容 | 给最近的文件和成果一个按需打开的清单，能回到产生它的消息。HTML 继续用 Mira 的隔离预览 |
| [Paradev](https://paradev.com/changelog/2026-11-01-right-pane-workspaces-list)（[原 Superset](https://paradev.com/blog/a-new-name)） | 工作区列表支持 Needs me、Working 和按主机或项目保存筛选 | 机器多起来时，给动态增加设备筛选。日常不在左栏堆筛选器 |
| [cmux](https://cmux.com/docs/notifications) | 快捷键直达最近未读，默认抑制子 Agent 的完成提醒 | 允许键盘直接跳到下一条待答。子任务完成合并提醒 |
| [Conductor](https://www.conductor.build/changelog/0.35.0-workspace-status) | 可以按待办、执行、审阅和完成组织工作区 | 开发项目可以标记待审阅。日常对话无需强制套用 PR 流程 |
| [Vibe Kanban](https://www.vibekanban.com/) | 看板把规划、并行执行和审阅放在一起 | 批量任务多时才有必要使用看板。官方已[宣布收尾并转向社区维护](https://www.vibekanban.com/blog/shutdown)，这里仅作为设计案例 |
| [Codex Remote](https://developers.openai.com/blog/mastering-codex-remote-for-engineering) | 官方工作流用置顶、重命名和归档管理在途对话，支持手机上检查改动和追加指令 | 手机从通知直达问题和关联改动，回复后回到上次浏览处 |
| [Happy](https://happy.engineering/mobile-app/) | 手机可回应权限请求、停止、切模型和查看文件，执行留在电脑 | 窄屏优先保证答复、停止和执行位置可达，其他信息在详情里展开 |
| [Paseo](https://github.com/getpaseo/paseo) | 桌面、网页和手机连接一台或多台机器，手机也可访问完整工作空间 | 手机和桌面保留同一套会话与设备关系。次要入口收起，能力仍能找到 |

样本来自公开文档、源码和官方演示。三个重点产品另看了官方界面原图。开源项目参考公开仓库关注度，例如 [T3 Code](https://github.com/pingdotgg/t3code)、[Orca](https://github.com/stablyai/orca)、[OpenCode](https://github.com/anomalyco/opencode) 和 [cmux](https://github.com/manaflow-ai/cmux)。星标只能反映开发者关注度，这份对照不推算活跃用户或市场排名。

## 配色与阅读

上一版浅色把正文设为纯白，侧栏是 #F3F4F7，强调色从暮光的紫色换成了蓝色。去掉深色后，面积最大的两块几乎都成了中性灰白，选中项也缺少明显的重心。第二稿把上一版原浅色保留下来，方便在同一布局里判断配色本身。

| 方案 | 看哪里 | 可能的代价 |
|---|---|---|
| 藤雾 | 淡紫侧栏、实紫选中行和微紫纸面。先读长段落，再看能否立刻找到当前对话 | 如果侧栏比正文更吸引注意，先降侧栏饱和度 |
| 暖纸 | 象牙纸面、墨棕正文和赭色强调 | 整体更像阅读器，和暮光的联系较弱 |
| 暮光＋纸白 | 深紫侧栏与暖白正文，原来的暮光识别度最高 | 左右明暗差最大，长时间阅读时可能分散注意 |
| 原浅色、暮光 | 同一段文字、同一字号的两个参照 | 保留个人偏好，避免把白天和夜间绑成一种选择 |

浅底深字在一些[校对实验](https://pubmed.ncbi.nlm.nih.gov/17510822/)中表现更好。[亮度控制实验](https://pubmed.ncbi.nlm.nih.gov/19562598/)提示屏幕整体亮度会影响结果。校对速度、主观舒适和长期阅读体验需要分别判断。

## 这轮可以实际试什么

1. 在同一段对话上切换配色，先比较原浅色和藤雾，再试暮光＋纸白。留意你第一眼看到的是正文、选中项还是输入框。
2. 展开工具调用，滚到中间，打几个字。点输入区的账号，再点设备名。回到对话，检查草稿、展开状态和阅读位置。
3. 打开左下角的动态，找出需要回复的问题。再找出仅仅是离线的任务。两者需要不同的动作。

原型用固定示例演示导航和阅读。草稿仅在本页内存中保留，刷新后清空。动态数字不随阅读变化，没有接入真实机器、发送、登录或账号切换。
