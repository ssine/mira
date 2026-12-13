# Conversation token usage

Conversation list/detail responses expose `tokenUsage` with `inputTokens`, `cachedInputTokens` and
`outputTokens`. The source is the existing canonical `metadata_updates/<threadId>/token_usage`
projection, which Codex updates from `TokenCount.info.total_token_usage`. These are cumulative
provider-reported counters for that thread. Cached input is included in input, not added to it.
This compatibility field follows upstream thread/fork history semantics and remains local to the
thread. The Web display instead uses the server's `tokenUsageSummary`: its `total`, `self` and
`subagents` values include each thread's own usage exactly once, across all descendant levels and
including archived children. This is independent of which rows the browser has loaded or expanded.
`hasSubagents` on list rows signals that the Web must wait for the aggregate instead of briefly
presenting the parent's local counters as its total.

The summary arrives with the opt-in cost/statistics response. Token and cost totals share one bounded
descendant walk and the same incremental history projection; ordinary list reads do not calculate
whole-tree statistics. Fork counters subtract the inherited cumulative baseline at the durable
child-owned `thread_settings_applied` boundary. A missing boundary or a counter reset makes those
counts unavailable rather than counting copied history again. Token aggregation uses cumulative
counters independently of pricing, so an unknown model or missing per-request price does not discard
known token usage. Metadata-only cumulative updates remain visible. Each component preserves zero,
partial and unavailable values; partial totals carry a marker and sums beyond JavaScript's exact
integer range remain unavailable instead of being rounded.

Older imported histories may not have a metadata projection. The read-only fallback selects the
latest usable canonical `event_msg/token_count` cumulative snapshot in the active generation and
through the thread's observed item count. It never adds cumulative snapshots or sums `last_token_usage`.
Missing fields are unknown, and real zero values remain zero. Out-of-range or malformed counts are
not coerced into numbers. No requests to a model or a running Node are needed.

Schema 21 adds a partial event lookup index only. Raw events stay untouched. The fallback validates
candidate structure in Go because PostgreSQL JSON extraction can reject canonical JSON that
contains escaped NUL. Its cache is bounded and keyed by store, thread, generation and immutable item
count. Metadata updates bypass that cache, so updates without new history items still become visible.
All values can be reconstructed from existing canonical metadata/history after a projection rebuild.

The conversation details panel shows all three exact aggregate numbers and an own/descendant
breakdown. The sidebar's existing second line
shows a compact `125k in · 8k out` summary when the row has enough width; its hover text includes the
exact cached-input count. Narrow rows hide only the compact summary. Polling updates text in place,
keeps selection/status and row height stable, and rejects older generation/item-count responses.
Unknown input/output does not produce a misleading zero summary. Sidebar prices use `· $0.75`
(`*` marks a partial estimate, with a full explanation on hover). Compact rows use `125k↑ 8k↓`.
Row options use right-click, long press or the keyboard menu shortcut, leaving usage and cost
unobscured. Desktop sidebar width is
resizable from 240 to 480 px, supports keyboard arrows/Home/End and persists as a local preference;
mobile retains its existing gesture drawer. Recency labels use only time today, weekday within seven
calendar days, and date for older conversations (including the year when different).

Validation: `go test ./internal/miraserver/views` from `node/`, its opt-in PostgreSQL integration test,
and `tests/thread_token_usage_browser.mjs` cover cumulative snapshots, imported
history, zero/unknown, raw NUL, subagents, generation replacement, metadata-only updates, projection
rebuilds, API authentication, responsive layout and live updates of both views.

## Model and API-equivalent cost

List/detail reads now expose `model` from canonical model metadata, with a bounded, batched fallback
through the latest `turn_context` or `thread_settings_applied` record. Schema 22 adds partial indexes
for this lookup and for cost events. Neither feature mutates canonical history; generation changes
invalidate the caches and projection rebuilds preserve their inputs.

The composer reads `config/read` with the project's cwd and every page of `model/list` on a short,
read-only App Server connection. It shows the effective configured default (or the catalog default
when no model is configured), including configured models absent from the catalog. Model fields alone
are cached by Node/cwd for five minutes. Browsing the picker never starts/resumes a thread. Its first
row is reserved for the full-width message input; attachment, model, advertised reasoning effort and
send/stop controls share a compact second row. Model and effort options use styled, keyboard-accessible
popover menus instead of platform-native selects. A model selection applies to `thread/start` and the
next `turn/start`; effort uses the new thread's config and `turn/start.effort`, which also updates later
turns. Neither changes the Node's saved config. Each compatible Node card owns the low-frequency
"刷新模型" action, which invalidates that Node's browser catalog and can prepare its stopped runtime.
Node/project changes discard stale responses.

`GET /v1/codex/threads/:id?storeId=personal&includeCost=1` opts into `costEstimate` and
`tokenUsageSummary`; ordinary list reads
do not scan cost history. The sidebar requests the same opt-in detail endpoint only for visible rows,
with at most two concurrent reads, bounded browser caching, and a ten-second refresh floor for an
thread. Descendant-only changes refresh both aggregate token counts and costs even when the parent's
own counters stay fixed. Unchanged history is not repeatedly scanned. The detail panel requests this while open and refreshes on usage/history
changes. Its server projection reads canonical events in pages of 256
and incrementally processes appended events in a bounded cache. Each subagent retains its own
contribution; parent estimates include the entire descendant tree. A fork remains its own thread but contains a copied history prefix so Codex can continue
with the same context. Its cost projection reads inherited cumulative counters only as a baseline and
starts pricing after the child-owned `thread_settings_applied` boundary appended by `thread/fork`.
The inherited prefix therefore contributes context/token totals but no estimated spend to the child.
The boundary is durable in the child and does not depend on the source thread continuing to exist.
An older or imported fork without that boundary reports unavailable instead of pricing copied history.
Transcript reads opt into the same cached projection and attach estimates only to assistant turns on
the requested page. The final assistant message in each completed turn shows that turn's compact
estimated cost beside its total elapsed time. Zero, partial and unavailable estimates remain distinct;
the tooltip states that the value uses Standard API prices rather than ChatGPT plan deductions.

DeepSeek `DeepSeek-V4.1-Flash`, `deepseek-flash` and the self-hosted
`DeepSeek-V4.1-Flash-Alt` use the official **standard peak**
USD rates verified on 2026-12-10: $0.30 per million uncached input tokens, $0.006
per million cached input tokens, and $1.20 per million output tokens, including
reasoning. These self-hosted API-equivalent estimates deliberately do not switch
to off-peak rates with the clock. Their source is
https://api-docs.deepseek.com/quick_start/pricing/ and their basis is
`standard-peak`; mixed-model totals preserve all pricing sources. Unknown or
historically missing cache counts are not reconstructed from global hit ratios.

The estimate uses the dated Standard USD prices in `node/internal/miraserver/views/cost.go`, sourced from
https://developers.openai.com/api/docs/pricing and the corresponding model pages. It prices each new
`last_token_usage` snapshot against its recorded model context/settings, deduplicating repeated
cumulative snapshots. Ordinary input excludes cache reads/writes; reasoning output is already included
in output. Long-context multipliers use the individual request's input length, never cumulative thread
input. Integer nanodollars avoid per-request rounding loss. Missing history, unknown model prices and
metadata ahead of history produce partial/unavailable estimates, not invented zero costs.

The 2026-12-13 table adds [GPT-6.3 Astra](https://developers.openai.com/api/docs/models/gpt-6.3-astra).
Standard input, cache read, 30-minute cache write and output cost $8/$0.40/$10/$40
per million tokens. Above 272,000 input tokens, the entire request uses
$16/$0.80/$20/$60 per million tokens. Codex reports a single cache-write count,
so the estimate uses the 30-minute rate.

The 2026-12-10 table adds GPT-6.2 Astra and Sol. Per million tokens, Standard
input, cache read, 30-minute cache write and output cost $8/$0.40/$10/$40 for
[Astra](https://developers.openai.com/api/docs/models/gpt-6.2-astra) and
$2/$0.10/$2.50/$10 for [Sol](https://developers.openai.com/api/docs/models/gpt-6.2-sol).
For a request above 272,000 input tokens, input and cache rates double and the
output rate increases by 50%.

The 2026-10-04 price table includes `gpt-6.1-sol`, `gpt-6-sol` and `gpt-6-luna`. Sol 6.1
cache reads cost 5% of its input rate; Sol 6 and Luna cache reads cost 10%. Prices are part of the
account projection revision, so a price-table update automatically rebuilds older checkpoints and
account entries from canonical usage, including requests previously marked `unknown_model`.

This is equivalent API model-token spend at the stated current Standard price, not a historical invoice
or ChatGPT plan deduction. Tool fees, service tiers, regional pricing and other billing adjustments are
excluded. Token-count events do not identify the server-executed model. In runtime 0.153.1-mira.7,
`ModelReroute` notifications are transient and not persisted, so a temporary server reroute cannot be
reconstructed from history. `complete` means all recorded usage was priced on this basis, not that the
result is an actual bill. Manual model changes are retained in context/settings and priced separately.

The details panel shows a direct dollar amount, the sidebar separates its compact amount from the
token summary with a middle dot, and completed-turn footers show the per-turn amount; none adds an
approximation sign.

Additional validation: the Go views tests, `thread_models_browser.mjs` and
`thread_token_usage_browser.mjs` cover pricing, model changes, cache writes, long-context thresholds,
cache/rebuild/generation behavior, authentication, mixed-model cost display, default/model selection,
project races and live updates. Browser execution uses simulated Node RPCs and sends no real model calls.

## Turn output rate

The final assistant message of a finished turn also shows `输出 N tok/s`, between the elapsed time
and the cost. It is an end-to-end rate: the turn's reported output tokens (reasoning included)
divided by the time the turn spent outside tool execution. Queueing, retries and time to first token
count as model time on purpose, because waiting for the provider is part of the experience; history
of neither engine can separate them reliably, and no provider reports prefill or decode speed.
The hover text states both operands.

- **Codex**: `/costs` adds `outputRate {outputTokens, activeMs}` to a turn's estimate. Tokens are the
  sum of that turn's per-request `last_token_usage.output_tokens` in the cost projection, priced or
  not. Time comes from the conversation index: the turn's lifecycle span minus the union of its tool
  intervals, the same evidence as the timeline. A turn with incomplete request usage, an unfinished
  turn or an index that has not caught up within one second carries no rate.
- **Claude**: the browser derives the same pair from the events it already loaded. The SDK `result`
  supplies the main loop's `usage.output_tokens` and `duration_ms`; tool intervals run from the
  assistant event holding a `tool_use` to the matching `tool_result`. Subagent execution is tool time
  and subagent tokens are not counted. A turn whose first event is not loaded shows no rate until
  older pages arrive. Assistant events carry mid-stream usage snapshots and are never summed.
  A steered turn has one `result` per SDK turn, each with its own duration and usage; the footer and
  the rate both follow the latest one, subtracting only tools that ran since the previous result.

The rate is a display projection without storage or migration. Spans under one second show nothing.
Tools that run while the same response is still streaming hide that part of the generation, so the
rate can read slightly high for such turns. Measured on the Home Server history of 2026-11-29 against
per-request spans (1,508 Codex and 1,065 Claude turns), the hidden share was 0.29% and 0.19% of model
time; no turn exceeded 20%. Canonical Codex records in PostgreSQL usually carry no envelope timestamp,
so intervals use each record's persisted time. A Claude turn that compacts its context spends model
time whose tokens the result does not report, and reads low.
