# Mira Bots 的身份、会话和视图

一个 Bot 保存一套可复用的执行目标、工作目录和持续指令。普通对话仍可直接创建。Bot 的业务知识保留在工作目录，Server 保存文件索引和配置快照。创建 Bot 不会启动模型、读取记忆文件或运行定时任务。

## CLI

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

- `--agent` 使用当前会话的 Agent 列表。也可指定 `--engine`、`--node` 和 `--account`。Antigravity 需要账号。更换执行环境后，新建会话使用新配置。既有会话保留创建时的快照、执行归属和历史。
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
mira bot view remove office "$view_id" --expected-revision "$revision"
```

文件视图仅保存 Node ID 和绝对路径，打开时通过现有文件预览申请临时授权。站点保存 Port Site UUID 与可选路径。站点和外部 HTTP(S) 链接由客户端在新窗口打开，沿用各自的访客认证。不要把临时授权链接或密钥存进配置。视图的显示顺序由数组顺序决定。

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

## 持久化和恢复

Schema 68 新增八张表。身份、会话、视图在本阶段启用。其余表预留给事项、决策、自动化、运行和通知。会话关联以创建请求预留，原生会话 ID 在首轮开始前和协作创建记录一起提交。独立创建的 `source_id` 为空，完成通知地址单独保存。一次协作发送临时携带的根 ID 不影响 Bot 归属。

Server 重启时仅通过引擎的精确创建回执补齐绑定。缺少回合回执时保留 `unknown`，检查历史后再继续。旧版 Server 可使用原有表和协议。它无法注入 Bot 指令，回滚时需留意已排队或正在执行的 Bot 请求。
