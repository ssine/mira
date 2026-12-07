# Account quota history

Mira Server samples the Codex **weekly remaining percentage**, next reset timestamp and available
reset count every five minutes, even when no browser is open. This is subscription quota, not a
currency balance. History begins when schema 20 is deployed; there is no upstream historical backfill.

Only approved, online Nodes with an already running App Server are sampled. Two readers run at most
at once, each with a 20-second deadline. A dedicated reverse-channel tunnel sends only `initialize`,
`initialized`, `account/read` (`refreshToken: false`) and `account/rateLimits/read`. It does not start
a runtime/thread/turn, dispatch tools or process conversation broadcasts. Cancellation, revocation,
replacement and shutdown close the tunnel. Identity is checked again after reading limits; a switch
during sampling discards that sample.

Schema 20 adds `mira_account_quota_samples`. Observations are inserted with typed quota fields and
only the account type, email and plan name; credentials, upstream error text and raw account payloads
are never stored. Samples are scoped to Node plus a hash of the reported Codex home/binary. Different
Nodes remain separate even if the email matches, because App Server does not expose a reliable
workspace identity in the account response. History reads span runtime hashes on the same Node,
so changing the binary path during an upgrade preserves the latest account's earlier observations.
Samples for other accounts become gaps; returning to an account restores its earlier observations.
The stored runtime hashes and original samples remain unchanged.

The latest persisted timestamp enforces the five-minute interval across restarts. A PostgreSQL
advisory lock coalesces concurrent workers and a unique five-minute slot prevents duplicate writes.
Read failures create an observation without a quota; offline periods are not filled. Missing weekly
windows stay unknown and genuine zero values stay zero. Retained observations are not automatically
deleted. Chart views are rebuilt directly from these rows, independently of conversation persistence.

`GET /v1/nodes/:nodeId/account-history?range=24h|7d|30d` is administrator-only and reads PostgreSQL.
There is no browser write endpoint. Its bounded window contains at most 8,641 observations, including
gaps. Responses use `Cache-Control: no-store`; the account UI keeps a five-minute in-memory cache per
Node, installation, account and range, cleared on logout. Empty results expire after 30 seconds;
explicit range selection always revalidates, and aborted requests cannot overwrite newer responses.
Existing live account reads keep their own five-minute cache.

The account details popover shows a height-limited step chart. A step indicates the new observed
value at the sample time, not an exact consumption/reset time. Failed samples and time gaps exceeding
2.5 sample intervals break the line. Clicking, hovering or using arrow/Home/End keys shows the sample
time and remaining percentage in a label beside the active point. Hover labels disappear on pointer
leave; touch labels stay after a tap. The chart has no permanent sample detail row. Timestamps use
the browser's local timezone. A single sample is shown as a point, and empty history never invents
past data.

Validation: `go test ./internal/miraserver/accountsampler ./internal/miraserver/views` from `node/`,
the opt-in PostgreSQL integration tests, and `tests/account_sidebar_browser.mjs` cover quota normalization, read-only transport,
concurrent/restarted sampling, identity/runtime changes, history authorization, gaps, cache behavior,
keyboard/pointer interaction, mobile layout and light/dark themes.

## Plan period end

The account popover shows one "本期结束" line for subscription accounts; sidebar rows do not. It is the
end of the current billing period, not a promise that the plan stops: neither login records whether
auto-renewal is on. Text turns amber within seven days and red within 24 hours.

- **Codex**: the Node reads `auth.json` of the account's Codex home and reports only
  `reportedAppServer.subscription` `{startsAt, endsAt, checkedAt}` (Unix ms) from the ChatGPT login
  token's claims. The file is checked at most every 30 seconds and parsed when it changed. Tokens and
  identity claims stay on the Node; API-key logins, free plans and keyring-only credentials report
  nothing. Among Nodes that share an account name, the most recently refreshed token wins. Codex
  refreshes the token itself, so a passed end shows "等待更新" until then. No extra upstream request.
- **Claude**: the native profile has only the subscription start, returned as `usage.subscribedAt`
  beside the plan windows. The browser estimates the next monthly renewal (UTC, clamped to the month's
  last day) and marks it "约". Annual or cancelled plans make the estimate wrong, so an administrator
  may set `planPeriodEndsOn` (`PATCH /v1/claude/accounts/:id`, `YYYY-MM-DD`, empty clears; schema 52).
  That day wins until it has passed in the browser's timezone, then the estimate returns.

One Claude account is often logged in on several Nodes. Logins under one account name form one row,
online Nodes first. The browser shows the first login whose usage can be read now and asks the next
one only when an earlier login fails or returns a stored result; if none can be read, the newest
stored result is kept. `usage.accountKey` is a one-way hash of the native account and organization
IDs: logins known to differ never stand in for each other, and unknown keys (older Nodes) rely on the
name. Reading plan usage also starts a Claude runtime that is stopped after a Node restart, waiting at
most eight seconds; a failed preparation is retried at most every 30 minutes.

Older Nodes report neither field; the line then shows "未提供" or the manual day.

## Google Antigravity

A desktop Node with `antigravityUsageV1` reads a configured Google login through
the account's egress using the pinned native `agy usage --json` command. It can
read quota during a turn. The command makes no model request. Google reports
remaining fractions and reset times for each model group and window. Mira keeps
zero balances and displays missing or epoch reset times as unknown.

Schema 54 stores these observations in `mira_agy_account_usage_samples`, keyed
by account, login generation and five-minute slot. The Server samples enabled
accounts on connected Nodes and shares reads with the account popover. A failed
read can display the most recent observation from the same login, marked stale.
Reauthentication starts a new history. Gemini API keys have no subscription series.

Administrator endpoints are `GET /v1/antigravity/accounts/:id/usage` and
`GET /v1/antigravity/accounts/:id/usage-history?range=7d&window=gemini-weekly`.
History supports 24h, 7d and 30d and includes a catalog of windows observed
in that range. The step line shows the selected model group's remaining percentage. A dashed
line shows the pace that spends 100% evenly over its five-hour or seven-day
window. Changing the displayed history range clips the line to that range.
The line uses Google's reported reset time or an observed refill to full.
Small balance increases within a window and moving deadlines while idle do
not restart it. A window with no known duration or cycle has no reference line.
