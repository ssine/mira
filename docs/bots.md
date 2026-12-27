# Mira Bots、自动化与拍板收件箱

一个 Bot 保存一套可复用的执行目标、工作目录和持续指令。普通对话仍可直接创建。Bot 的业务知识保留在工作目录，Server 保存文件索引和配置快照。创建 Bot 不会启动模型、读取记忆文件或运行定时任务。

已有工作目录或知识库（如 `dao`）可直接复用。`contextFiles` 列出按需读取的相对或绝对路径，文件的维护由 Agent 和 Skill 负责。普通会话与 Bot 会话都能从通用 CLI 指引发现 `mira bot --help`。只有绑定会话会额外收到 `MIRA_BOT_CONTEXT_V1`，包含 Bot 身份、工作目录、文件索引、指令和常用操作。

按任务选择入口。仅运行命令可用[定时脚本](scheduled-scripts.md)，定时提醒一个已有会话可用[对话唤醒](conversation-wakes.md)。需要独立启动 Agent、预检、跟踪事项或提交拍板时，可在 Bot 中配置自动化。

## Web 和 Android 控制台

在对话侧栏打开「待我处理」或展开 Bots。角标只统计当前待拍板的事项，未读和建议关注单独处理。控制台在前台每 15 秒更新角标，回到前台时刷新当前页面。普通对话仍可用「＋ 新对话」直接创建。

| 链接 | 用途 |
| --- | --- |
| `/?view=inbox` | 默认显示待我拍板，可按 Bot 或普通对话筛选。另有建议关注、进行与等待、稍后提醒和已结束四组 |
| `/?view=inbox&decision=<UUID>` | 打开指定卡片，已回答的卡显示答案和处理进度 |
| `/?view=bot&bot=<slug 或 UUID>` | 查看事项、对话、自动化、记忆与配置 |
| `/?view=bot&bot=<slug 或 UUID>&item=<UUID>` | 打开事项详情，可开始推进、结案或重新打开 |

宽屏同时展示列表和详情，默认打开第一项。窄屏点进卡片后才标记已读。查看详情只推进实际看到的版本。拍板时可更改预选项、编辑允许修改的草稿、补充意见或进入关联对话。未提交的编辑仅保留在当前页面内存中。稍后 24 小时会保留问题，忽略会取消事项并撤回卡片。

控制台的 `record` 提交会将事项标为完成。`reply` 提交后可查看投递状态。目标不可用、投递失败或取消时，选择接收会话或新建所属 Bot 的专项对话补发。并发回答冲突时重新显示服务端最新决定。窄屏有下一张待拍板卡时自动切换，需要补发时保留当前卡。

在 Bot 主页进入已有主对话，或发送首条消息创建主对话或专项对话。「对话」默认隐藏静默会话。可在「记忆与配置」预览文件、管理挂载视图，在「编辑配置」选择执行节点、引擎、账号、模板及团队预设。归档后可从收件箱筛选该 Bot 再打开主页。「自动化」可管理规则、查看近 7 天的运行与费用摘要，按规则查看历史和预检输出。

## Web 与 CLI 操作对照

下表列出 `mira bot` 子命令。Bot 可用 UUID 或 slug 指定，其他对象用对应的 UUID。收件箱默认跨 Bot 展示，查询单个 Bot 的事项、决策或收件箱时用 `--bot <id|slug>` 限定范围。

| 控制台操作 | CLI |
| --- | --- |
| 新建、查看、编辑 Bot，切换执行引擎或账号 | `create`、`list [--include-archived]`、`get`、`update <bot> --expected-revision N`，用 `--agent` 或 `--engine --node --account` 选择目标 |
| 暂停、恢复、归档、取消归档 | `pause`、`resume`、`archive`、`unarchive` |
| 查看归属、主对话、轮换主对话、专项对话、任务会话 | `self`、`chat <bot> --home`、`chat <bot> --new-home`、`chat <bot> --side`、`chat <bot> --task`、`conversations <bot> [--include-quiet]`。已有对话用 `mira conversation read` 或 `send` |
| 挂载、打开、编辑、排序、移除视图 | `view list`、`view add`、`view open`、`view replace`、`view remove` |
| 新增事项、跟进、结案、忽略、重开 | `item list/get/upsert/update/work/done/cancel/reopen`。稍后提醒用 `item update <id> --snooze-until <RFC3339>`，等待外部用 `--state waiting --waiting-reason <原因>` |
| 提问、回答、撤回、查看或补发决定 | `ask`、`decision list/get/answer/withdraw/dispatch`。对应「记录并结案」用 `decision answer <id> --close done` |
| 收件箱、角标、已读 | `inbox list/summary/read`。「进行与等待」合并 `--bucket active` 与 `--bucket waiting` 两组，各自分页。普通事项用 `--bot unbound` |
| 自动化规则、预检、立即运行、重跑、静默 | `auto list/get/create/update/pause/resume/delete/run/runs/rerun/noop`。手动运行或重跑可加 `--skip-precheck` |
| Bot 运行记录与费用 | `runs <bot>`、`stats <bot> --days 7` |

### CLI 快速开始

示例省略运行时提供的 Mira CLI 绝对路径。先用 `mira agent list --json` 选择可用的 Agent，工作目录必须位于目标 Node。可用 `mira template list` 和 `mira agent presets` 查看模板和团队。

```sh
mira bot create --slug office --name 办公 --agent "$agent_id" --cwd "$workspace" \
  --instructions "按工作目录中的原则跟进事项。" --context-file MEMORY.md --json
mira bot chat office --message "列出今天需要跟进的工作" --json
mira bot conversations office --json
mira bot chat office --side --message "独立调研本周的交付计划" --json
mira bot get office --json
mira bot update office --expected-revision "$revision" --agent "$new_agent_id"
mira bot chat office --new-home --message "继续跟进本周安排"
```

- `--agent` 使用当前会话的 Agent 列表。也可指定 `--engine`、`--node` 和 `--account`。Antigravity 需要账号。切换引擎时清除原有账号、模型、推理强度和快速模式。仅切换节点时清除原有账号。可在同一请求指定新值。更换执行环境后，新建会话使用新配置。既有会话保留创建时的快照、执行归属和历史。
- `chat` 默认使用 Home。没有 Home 时创建一个。轮换成功后原 Home 变成 Side。新 Home 创建期间并发请求会收到冲突响应。创建失败时原 Home 仍保留。每次 `--side` 或 `--task` 都开启一条独立主会话。
- `chat` 返回排队回执。可用 `mira conversation wait "$request_id"` 查询该 Node 提交的任务，或从 `bot conversations` 查看实际会话 ID。托管会话可加 `--notify-on-complete` 订阅一次完成回调。
- 托管主会话运行 `mira bot self --json` 可查看归属。普通终端可在该会话对应的执行 Node 加 `--conversation UUID`。普通对话没有 Bot 归属，查询返回 404。
- `pause` 仍允许手动聊天。`archive` 隐藏 Bot 并拒绝新聊天。`unarchive` 恢复到暂停状态，`resume` 恢复活跃。归档或删除原生会话会清理活跃 Home、暂停引用它的 reuse 规则。恢复原生会话不会自动恢复旧 Home 或计划。
- `mira bot --help` 列出全部选项。所有写命令支持 `--request-id UUID`。网络响应丢失时在同一 Node 使用相同 ID 和原始参数重试。相同 ID 的不同操作会返回冲突。

## 挂载视图

```sh
mira bot view add office --name 报告 --node "$node" --path "$report_path"
mira bot view add office --name 工作台 --site "$site_id" --path /work/
mira bot view add office --name 文档 --url https://example.org/docs
mira bot view list office --json
mira bot view open office "$view_id" --json
mira bot view open office "$html_view_id" --website --json
mira bot view remove office "$view_id" --expected-revision "$revision"
```

`view open` 返回 `id/kind/name/url`，不在执行节点启动浏览器。文件视图保存 Node ID 和绝对路径。网页点击打开文件阅读器，CLI 给出控制台文件工作区地址。HTML 入口或目录可加 `--website` 取得网站加载页地址。进入加载页后，已登录的管理员浏览器才会申请[临时预览授权](../protocol/file-preview-v1.md)。CLI 回执中不含预览凭据。记忆文件也可通过 `mira file read --node <节点> --path <绝对路径>` 读取。

[Port Site](../protocol/port-sites-v1.md) 保存站点 UUID 和可选站内路径。打开时查询当前站点地址并在同一站点源下解析路径，保留查询和片段。站点和外部 HTTP(S) 链接在网页中通过新窗口打开，沿用各自的访客认证。不要把临时授权链接或密钥存进配置。

编辑或排序时，从 `view list --json` 的 `data.data` 取得数组，从 `data.revision` 取得 Bot 版本。用 `mira bot view replace office --expected-revision "$revision" --file views.json` 提交完整的 `{"views":[...]}`，保留各视图的 ID。

## 事项和拍板

下面是一条从发现问题到结案的路径。示例中的 `item_id` 取自 upsert 回执的 `id`，`decision_id` 取自 ask 回执的 `id`。每一步可加 `--json`，供 Agent 读取结构化结果。

```sh
mira bot item upsert --bot office --key report-42 --title 跟进周报 \
  --summary "本周报告已生成" --done-means "确认后归档" --tag 周报
mira bot item work "$item_id" --message "核对文案，有需要我决定的内容请提问"
```

`work` 返回协作排队回执，将事项置为 working，清掉等待原因和稍后提醒时间。已有活跃负责人会话时直接排队发送。若负责人为空或会话已归档、删除，所属 Bot 创建独立的 Task 主会话，不占 Home 的协作名额。绑定在首轮启动前完成，重启恢复也用同一流程。排队期间手动改派的负责人优先。普通事项可以用 `item update --owner-conversation` 指定活跃会话。

在任务会话中提出问题后，Agent 可以结束本轮。人从收件箱阅读并回答，Agent 收到回复后执行后续工作。

```sh
mira bot ask "$item_id" --title 确认周报 --question "采用哪个版本？" \
  --option 'short:简版*' --option 'full:完整版' --draft-stdin --draft-label 导语 \
  --ref https://example.org/reports/42 --badge 本周 --notify push < intro.txt
mira bot inbox summary
mira bot inbox list --bucket needs_you --bot office
mira bot decision get "$decision_id"
mira bot decision answer "$decision_id" --option short --draft-stdin \
  --comment "按这个版本归档" --expected-revision "$decision_revision" < revised.txt
mira bot item done "$item_id" --result "简版已归档"
```

- `ask` 省略事项 ID 时会在同一事务里创建轻量事项。普通托管对话也可直接用 `mira bot ask --title "是否继续？"`。CLI 从 Codex、Claude 或 Antigravity 读取当前会话 ID，Server 核对来源 Node 并推断 Bot。普通终端可显式传 `--source-conversation UUID`。无 Bot 的普通会话默认自己负责。
- 默认 `reply`，回复目标依次选显式的 `--reply-conversation`、事项负责人、本次请求的来源会话、Bot 的活跃 Home。发卡时需要可用目标。回答时也可覆盖目标。答案与 `[Mira 用户决策]` 消息在同一事务提交，后续动作由收到消息的 Agent 和 Skill 执行。Server 不直接调用业务命令。
- `--record` 只记答案，无需会话，不调用模型。比如 `mira bot ask --record --title "归档提醒"`，随后 `mira bot decision answer "$decision_id" --close done` 静默关单。`--close` 也可用 `cancelled`。
- 同一事项只能有一张 open 卡。`--supersede` 使旧卡进入 superseded，`decision withdraw` 主动撤卡，关单也会自动撤卡。三种路径及回答都会在同一事务里登记撤回旧提醒。已读只影响未读标记，未回答的卡仍需处理。
- 选项末尾 `*` 表示推荐。`--multi` 开启多选，回答时重复 `--option ID`。草稿默认可编辑，`--editable=false` 禁止改写，省略回答草稿时采用原文。`--draft-stdin` 保留空格和换行。写命令可用 `--file` 或 `--stdin` 传完整 JSON 对象，显式参数覆盖对应字段。`item work --stdin` 读取原始任务文字。
- `--notify` 默认 badge。none 和 badge 不入队手机推送。push 对每个已订阅的 Android 设备创建 `warning` 级别的通用提醒，最多展示 Bot 名，不带事项、问题、草稿或答案正文。深链取配置中的 HTTPS 控制台源，指向 `/?view=inbox&decision=<id>`。没有可用 HTTPS 源时省略链接，没有设备时仍可建卡。已尝试投递的提醒按原 delivery ID 排队撤回，未尝试的直接取消。撤回帧携带 `targetKind: "alert"`，只移除对应提醒。当前 Android 客户端在控制台内打开同源链接，外部 HTTPS 链接交给系统浏览器。实际显示和撤回取决于客户端支持和设备连接。

### 去重、再开与补发

同一 Bot 中相同 `externalKey` 命中活动事项时只合并传入字段。普通事项按来源会话分开去重。没有 key 时新建事项。若没有活动事项，但在 `suppressDays` 内有同 key 的 cancelled 记录，返回 `{"skipped":true,"reason":"recently_cancelled","item":{…}}`，调用方应结束本次处理。默认 14 天，`--suppress-days 0` 关闭抑制。`--reopen` 可重新打开最近关闭的同 key 事项。按 ID 操作可用 `item cancel`、`item reopen` 或 `item update`。

`answered` 表示已保存答案。实际投递进度看 `replyRequestId` 和 `deliveryStatus`。目标在回答前已归档或删除时，保留答案并返回 `deliveryUnavailable: true`。这时或旧投递已明确 failed、cancelled 时可以补发。以下两条任选一条。已排队、运行中、成功或结果未知的投递不能重复派发。record 决策也不允许补发。

```sh
mira bot decision dispatch "$decision_id" --reply-conversation "$conversation_id"
mira bot decision dispatch "$decision_id" --new-side
```

## HTTP 契约

以下路径以 `/v1/bots` 为前缀，`{bot}` 可用 UUID 或 slug。Browser 使用管理员 Cookie，写请求附带 CSRF。CLI 使用已批准的 Node 身份。两端共享 trusted 路由。写请求传 JSON 对象，包含 `requestId` UUID。回执、权限来源和仅含元数据的审计记录在同一事务提交。写入来源为 `admin_web` 或 `cli`。

| 方法和相对路径 | 语义 |
| --- | --- |
| GET 根路径 | 返回 `data`，可加 `?includeArchived=1` |
| POST 根路径 | 创建 Bot，必填 `slug`、`name`、`defaultAgent`、`cwd` |
| GET /{bot} | 当前配置、版本和状态 |
| PATCH /{bot} | 合并提交的字段，包括 `defaultAgent` 的子字段。配置修改需要 `expectedRevision`，只切换状态时可省略 |
| GET /self?sourceId={conversationId} | 查询当前主会话的归属 |
| POST /{bot}/conversations | 提交 `message`，可带 `role`、`newHome`、`cwd`。完成通知使用 `notify: true` 和 `sourceId` |
| GET /{bot}/conversations | 返回 `data` 和 `nextCursor`，支持 `includeQuiet=1`、`limit`、`before`。尚未绑定的创建请求会话 ID 为空 |
| GET /{bot}/views | 返回 `data` 与 Bot 的 `revision` |
| POST /{bot}/views | 追加一个带 `name`、`kind` 的视图。file 用 `nodeId/path`，site 用 `siteId/path`，url 用 `url` |
| PUT /{bot}/views | 用 `views` 数组和 `expectedRevision` 替换、编辑或排序 |
| DELETE /{bot}/views | 按请求体中的 `id` 移除视图 |

配置中的 `defaultAgent` 复用团队目标格式，含 `engine/nodeId/nodeAccountId/model/effort/fast`。可选字段为 `description`、`templateId`、`presetId`、`instructions`、`contextFiles`、`views`、`status`、`pinned` 和 `sortOrder`。可选文本用空字符串清除，列表用空数组清除。状态、聊天和单个视图操作也接受 `expectedRevision`。版本过期时返回 409。

### Item、Decision 和 Inbox

以下路径以 `/v1` 为前缀，沿用相同的鉴权、请求回执和审计机制。对已有事项发卡时 `expectedRevision` 指事项版本。回答、撤回和补发时它指决策版本。并发回答仅一次生效，使用不同请求 ID 再次提交返回 409 和 `current`。CLI 的 `--json` 错误输出在 `error.current` 中提供这份状态。使用同一身份和同一请求 ID 原样重试得到原回执，最新执行态通过 GET 查询。

| 方法和相对路径 | CLI 与请求字段 |
| --- | --- |
| GET /bots/items 或 /bots/{bot}/items | `item list` 按 `state` 过滤，默认 open，可选 needs_you、suggested、planned、working、waiting、snoozed、closed、all |
| GET /bots/items/{id} | `item get` 附带 `openDecision` 和最近最多 20 条 `decisionHistory` |
| POST /bots/items/upsert 或 /bots/{bot}/items/upsert | `item upsert` 可传 `botId`、`externalKey`、`sourceConversationId`、`sourceRunId`、`suppressDays`、`reopen` 及可编辑字段，新建需要 `title` |
| PATCH /bots/items/{id} | `item update/done/cancel/reopen` 可编辑 `title, summary, doneMeans, state, waitingReason, priority, tags, references, snoozeUntil, resultNote, ownerConversationId`。时间用 RFC3339，时间和负责人可传 null 清除 |
| POST /bots/items/{id}/work | `item work` 可传 `message` |
| POST /bots/items/{id}/decisions 或 /bots/decisions | `ask`，后者允许省略 `itemId`，可传 `botId, sourceConversationId, sourceRunId, supersede` |
| GET /bots/decisions 或 /bots/decisions/{id} | `decision list/get`，列表支持 `itemId` 和 `status=open/answered/withdrawn/superseded/all`，默认 all |
| POST /bots/decisions/{id}/answer | `decision answer` 接收 `selected` 字符串数组和可选的 `draft, comment, replyConversationId, closeItem` |
| POST /bots/decisions/{id}/withdraw | `decision withdraw` 撤回 open 卡 |
| POST /bots/decisions/{id}/dispatch | `decision dispatch` 可指定 `replyConversationId` 或 `newSide: true` |
| GET /inbox | `inbox list` 按 `bucket` 过滤，默认 needs_you，支持 all |
| GET /inbox/summary | `inbox summary` 返回 `global` 和 `byBot` |
| POST /inbox/read | `inbox read` 传 `itemId, itemRevision` 或 `decisionId, decisionRevision`。两组一起传时须属同一事项。只推进到客户端实际看过的版本，拒绝未来版本 |

发卡支持以下 JSON 字段。`question` 省略标题时作为标题，同时提供标题时并入 `context`。`decisionKey` 在同一事项的全部历史中唯一，替换旧卡时使用新 key 或省略。引用仅保存元数据，URL 使用不含凭据的 HTTP(S) 地址。

```json
{
  "decisionKey": "report-v2",
  "title": "确认周报",
  "context": "两个版本均已核对",
  "recommendation": "先用简版",
  "choice": {
    "mode": "single",
    "options": [{"id": "short", "label": "简版"}, {"id": "full", "label": "完整版", "description": "含明细"}],
    "recommended": ["short"]
  },
  "draft": {"label": "导语", "text": "本周进度", "editable": true},
  "allowComment": true,
  "badges": ["周报"],
  "references": [{"type": "url", "url": "https://example.org/reports/42"}],
  "submitLabel": "确认版本",
  "resolveMode": "reply",
  "notifyLevel": "badge"
}
```

列表返回 `data`、`nextCursor`，用 `cursor` 续页，`limit` 默认 50，范围 1–100。大量草稿会缩小单页条数，是否还有下一页以 `nextCursor` 为准。列表和汇总可按 `bot=<id|slug|unbound>` 过滤。事项列表只含当前卡摘要，详情和收件箱有完整卡片。两种列表的条目均包含 `bot` 摘要、`openDecision`、`needsYou`、`unread` 和最近回复的 `replyRequestStatus`。有 open 卡就有 `needsYou`，与已读无关。事项按原状态查询，收件箱每条只落入一个分组，优先顺序为 closed、snoozed、needs_you、suggested、waiting、active。稍后提醒到期后自动回到应在的组。汇总中 `working` 对应 active，含 planned 和 working，`closedRecent` 统计最近 7 天，`unreadItems` 独立统计事项或当前卡有未读版本的条数。

```sh
mira bot inbox read --item "$item_id" --item-revision "$item_revision" \
  --decision "$decision_id" --decision-revision "$decision_revision"
mira bot item list --state needs_you --bot unbound
mira bot decision list --item "$item_id" --status all
```

## 自动化

Bot 主页的「自动化」和 CLI 直接使用同一套规则。新建默认暂停。先用「立即运行」验证一次，再启用定时计划。Bot 暂停或归档期间不自动触发。暂停不会中断执行中的模型回合，归档后也不能手动运行。

```sh
mira bot auto create office --name 工作日晨检 --cron '0 9 * * 1-5' --tz Asia/Shanghai \
  --precheck /work/bin/check-inbox --precheck-arg=--since-last --precheck-stdout \
  --precheck-timeout 30 --missed coalesce_one --max-runs-per-day 3 \
  --message '根据 {{precheck_output}} 更新事项。需要决定时用 bot ask --notify push，无事回复 NO_REPLY。'
mira bot auto create dev --name 研发巡检 --every 1h --mode reuse --file ./review-prompt.txt
mira bot auto create dev --name 单次复查 --at 2027-03-09T11:30:00+08:00 --message '复查待办部署'
mira bot auto create dev --name 手动巡检 --manual --message '检查最近的失败任务'
mira bot auto list --bot office
mira bot auto get "$rule_id"
mira bot auto run "$rule_id"
mira bot auto runs "$rule_id" --limit 10
mira bot auto update "$rule_id" --expected-revision "$revision" --max-failures 3
mira bot auto resume "$rule_id"
mira bot runs office --limit 20
mira bot stats office --days 7
mira bot auto pause "$rule_id"
mira bot auto rerun "$run_id" --skip-precheck
mira bot auto delete "$rule_id"
```

- `--message`、`--stdin` 和 `--file` 三选一，后两者直接读 UTF-8 提示词，保留换行。创建时可显式传 `--enable`，更新可用 `--disabled`。配置更新需提供规则的 `--expected-revision`。启停、删除、运行和重跑也可指定版本。所有写操作都支持 `--request-id`，重试同一请求要保持参数一致。
- 规则可沿用 Bot 的 Agent、模板和预设，也可用 `--agent` 或 `--engine --node [--account]`，配合 `--model --effort --fast`、`--template`、`--preset` 覆盖。更新 Agent 或预检时传入完整对象，`--clear-agent` 和 `--clear-precheck` 清除覆盖，模板和预设可留空。仍有活动运行时只允许启停。删除保留历史，不能再重跑该规则。
- `fresh` 默认每次建立独立根会话，不占用 Home 的协作名额。`reuse` 在首次真正调用模型时建立专属会话，之后向该会话继续发送，沿用其执行配置。归档或删除专属会话会暂停规则，恢复会话不会恢复规则。每轮任务头带规则名、运行 ID 和原始 UTC 计划时间。手动重跑采用当前规则配置，保留最初的计划时间。

### 触发、预检与静默

Cron 采用五段表达式和显式 IANA 时区。`--every` 接受至少 60 秒的整秒时长，`--at` 用带时区的 RFC3339。`--manual` 没有定时触发。每条规则最多一个活动运行，重叠记作 `skipped_overlap`。可用 `--max-runs-per-day` 限制每天的尝试次数，默认 0 不限。按规则时区的日历日统计，未指定时使用 UTC。手动运行、重跑和已执行的预检都计数，离线、重叠和因超限取消的不计。

`--missed skip` 跳过已经错过的时点，调度检查保留 30 秒容差。默认 `coalesce_one` 将积压合并为一次。节点离线记 `skipped_offline`，合并模式只保留最早的计划时间，重连后为它创建一次系统重跑并直接前进到未来。不会逐个回放错过的周期。

预检通过执行节点的受管进程能力直接启动绝对路径，参数逐个传递，不隐式调用 shell。可重复传 `--precheck-arg`，网页使用 JSON 字符串数组。目录默认沿用工作目录，也可传 `--precheck-cwd`。超时默认 60 秒，范围 1–3600 秒，按进程轮询观察。历史只保留输出末尾最多 64 KiB。不要在输出中包含密钥。

| 结果 | 行为 |
| --- | --- |
| 退出 0 | 创建或续聊。仅在指定 `--precheck-stdout` 时用 stdout 末尾最多 8 KiB 替换 `{{precheck_output}}`，否则替换为空串 |
| 退出 1 | `skipped_precheck`，无会话、无模型调用，清零连续失败 |
| 其他退出码、确认的启动失败或超时 | `precheck_failed`，计入连续失败 |
| 无法确认是否启动、进程失联无法核实、投递为 `unknown` | `unknown`，立即暂停，检查执行情况后再决定是否手动重跑 |

`--skip-precheck` 可用于一次手动运行或重跑。Server 在预检通过前不创建协作请求。重启后沿用原进程 ID 和输出游标，无法证明启动结果时不会自动再次启动。预检失败与模型运行失败累计到阈值（默认 3）时自动暂停，生成排查事项与 `record` 拍板卡。确认提醒只关单，需单独恢复规则。

自动化会话默认不推送普通完成通知。Agent 在当前托管会话内运行 `mira bot auto noop --detail '无变化'` 或最终只回复 `NO_REPLY`，本轮成功且未写入事项或拍板卡时标为静默。`fresh` 的静默会话默认从 Bot 对话列表隐藏，`conversations --include-quiet` 可查看。`reuse` 仅给本次运行标记 `quiet`，此前的工作仍可在列表找到。两种模式都保留规范历史和费用。需要人决定时用 `mira bot ask --notify push`。

### API 与归集口径

| 路径 | 操作 |
| --- | --- |
| `/v1/bots/{bot}/automations` | GET 列表，POST 创建。全局列表用 GET `/v1/bots/automations` |
| `/v1/bots/automations/{id}` | GET、PATCH、DELETE。启停用 PATCH 的 `enabled` |
| `/v1/bots/automations/{id}/run`、`/v1/bots/runs/{runId}/rerun` | POST，可传 `skipPrecheck` |
| `/v1/bots/automations/{id}/runs`、`/v1/bots/{bot}/runs` | GET，使用 `limit` 和 `cursor` 续页 |
| `/v1/bots/automations/noop` | POST，CLI 从三种引擎的环境变量取得 `sourceConversationId` |
| `/v1/bots/{bot}/stats?days=7` | GET，最近 1–90 天 |

`triggers` 按运行创建时间统计尝试次数，含手动和重跑。`scheduled` 仅计计划触发。`skipped` 包含预检无变化、离线、重叠及达到每日上限。`modelRuns` 统计启动了模型的自动化运行，决策补发或续聊不额外增加此数。`quiet` 单列静默成功，`failures` 汇总预检及运行失败，`unknown` 单列不确定态。新增事项和发起拍板按创建时间，完成事项按关闭时间，`needsYou` 为当前仍开放的决策数。费用按窗口内 Bot 直接绑定的全部会话去重，包含主对话和专项对话。Codex 使用当前代有效计费投影，Claude 使用非继承的 SDK 费用增量，Antigravity 使用非继承回合的价格估算。金额单位为美元。响应含各引擎金额和有数据的会话数，投影未就绪、定价缺失或未直接绑定的子会话可能造成缺口。

## 持久化和恢复

Schema 68 新增八张表。自动化和运行复用其中的 `mira_bot_automations` 与 `mira_bot_runs`。会话关联以创建请求预留，原生会话 ID 在首轮开始前和协作创建记录一起提交。独立创建的 `source_id` 为空，完成通知地址单独保存。一次协作发送临时携带的根 ID 不影响 Bot 归属。

Server 重启时仅通过引擎的精确创建回执补齐绑定。缺少回合回执时保留 `unknown`，检查历史后再继续。旧版 Server 可使用原有表和协议。它无法注入 Bot 指令，回滚时需留意已排队或正在执行的 Bot 请求。

## 验证

常规检查运行 `go -C node test ./...`。将 `MIRA_HISTORY_UPLOAD_TEST_DATABASE_URL` 指向**可创建和删除测试数据库的隔离 PostgreSQL**。执行以下命令覆盖 CLI、服务端、指令注入、通知、协作和调度。

```sh
go -C node test -race ./internal ./internal/miraserver/... \
  -run 'Test.*(Bot|Collaboration|Notification|Push|Alert|Schedul|Wake|DeveloperCLIInstructionInjection)' -count=1
```

单独验收业务链路可运行 `go -C node test -race ./internal/miraserver -run '^TestBotsEndToEnd$' -count=1 -v`。测试从当前源码编译 CLI，使用临时 Node 身份和回环 Server。按模拟时间调用调度器，模拟 Node 通过控制通道接收预检、模型和通知请求。无须已安装的 Node、模型账号或真实业务脚本。

- 办公场景覆盖挂载视图排序与移除、一次性网站授权和撤销、无变化跳过、独立 Task、双端并发回答、脱敏推送和精准撤回、等待与关单、14 天抑制及重开。
- 研发场景覆盖周期巡检、复用会话、故障拍板、连续失败暂停、静默关单、保留计划时间的重跑、费用去重及静默续聊。

前端运行 `node --test tests/bots_ui_test.mjs tests/pwa_notifications_test.mjs` 和 `python3 tests/android_notification_regression.py`。将 `MIRA_SERVER_URL` 指向临时 Server，再运行 `node tests/bots_browser.mjs`。浏览器测试使用真实管理员登录，模拟 Bot、文件和站点接口，覆盖三类视图的实际导航、普通会话切换、补发、冲突、窄屏连续拍板、规则管理与重跑。
