# New conversation suggestions and shortcuts

Starting a conversation means choosing the directory whose files and
instructions the Agent sees. The console helps with that choice while the first
message is being written, and makes two things reachable from the keyboard.

A new conversation is a state of the main composer, not a separate dialog:
attachments, the account, model and effort menus, per-conversation drafts and
single-flight submission are the ones every other message uses.

The starting view shows the directory, device with its bound account, and
model with reasoning effort. The device picker shows accounts grouped under
their owning Node with the proposed working directory. Changing a binding
carries the unsent text and files, and counts as a manual project choice.
Single and parallel sends use the same composer.
An empty message offers the five most recently updated root conversations.
Typing replaces them with relevant continuations. Choosing a recent thread
opens it normally and leaves the new conversation draft in place.

## Entry points

| Action | Trigger |
| --- | --- |
| New conversation | `Alt+N`, **Mira ▾ → 新对话**, the existing **＋ 新对话** button, a project's **+** |
| Search conversations | `Ctrl+K` (`⌘K` on macOS): opens the sidebar if needed and focuses its search |
| Pick a suggested directory | `Alt+1` … `Alt+3` while the suggestions are visible |

A browser tab never delivers `Ctrl+N` to a page, hence `Alt+N`. An installed
app window does deliver the platform's own "new" chord (`Ctrl+N`, `⌘N`), which
is accepted as well. Shortcuts act only in the conversation view, never while a
modal dialog is open or an input method is composing, and leave the remote
terminal alone. macOS text fields use `Ctrl+K`/`Ctrl+N` for editing, so the
primary modifier there is `⌘`.

`Alt+N` from an open conversation starts in that conversation's directory and
focuses the editor once its draft has been read. Pressed again in an unsent new
conversation it only returns focus.

## Suggestions

While a new conversation is unsent, the area above the composer lists:

- up to three **directories**, each with the reason it is offered, plus a menu
  of every other known directory;
- up to four **earlier conversations** the draft may be continuing.

`GET /v1/conversations/suggest?storeId=…&q=<draft>` (administrator only)
returns the root conversations most similar to the draft: `engine`, `threadId`,
`title`, `nodeId`, `cwd`, `updatedAt` and `score`. The console sends at most the
first 600 characters, 250 ms after the last edit, and aborts superseded
requests.

Matching is lexical and uses no model. The Server keeps, per store, an
in-memory corpus of the newest 2000 unarchived root conversations of both
engines: the title and the first 400 characters of the first and of the last
user message, read from the conversation index. Text is reduced to lowercase
ASCII words and pairs of adjacent Han characters. A title match counts twice a
body match, rarer terms weigh more, and a conversation must share two known
terms with the draft (one when the draft has only one). The corpus is rebuilt
at most every 30 seconds, one build at a time, and is derived and disposable:
it holds no message text beyond token hashes, and deleting it loses nothing.

The console then orders directories: a directory the similar conversations
concentrate in, where the user came from, the other similar directories, the
machine's default directory, then recently used ones. Directories on a machine
that cannot run a conversation are left out.

## What may change the selection

The selected directory moves on its own only when at least three similar
conversations put 70% or more of their weight in one directory. Everything
else only reorders the candidates. In addition:

- only the user's own edits can move it, never a restored draft;
- a directory the user picked (a candidate, the menu, a project's **+**, the
  project dialog) is never replaced;
- a creation request that may already have reached the App Server keeps its
  directory, so a retry replays the same operation;
- sending never waits for suggestions, and a failed or unsupported suggestion
  read leaves the plain candidates.

Moving keeps the text, attachments, caret and (on the same machine and account)
the chosen model: the draft is re-keyed in place instead of being reloaded.
Changing the account of an unsent conversation keeps its draft the same way.

The thresholds come from a backtest on about 600 real conversations, predicting
each one's directory from its first message and earlier conversations only. The
correct directory was the one selected by default for 48% (39% when the
selection never moves), among the first two candidates for 72% and among three
for 84%. The automatic move fired 69 times and was right 83% of
the time; a looser rule (two conversations, 60%) fired twice as often at 70%.
Paths quoted in a draft were tested as a signal and rejected: of 29 moves they
caused, one was right.

## Continuing instead

Choosing an earlier conversation opens it and moves the draft into its editor,
after anything already drafted there. Nothing is sent, and the unsent new
conversation keeps no copy.

## Account and model

A new conversation uses the account of the most recent message sent on its
machine, not the account of whichever conversation was open. The browser
records the account of each message it sends (`mira.lastSendAccount`); without
a record for that machine, the most recently active listed conversation
decides. The model, effort and service tier then follow that account's last
settings as before, and all of them stay selectable.

## Boundaries

Suggestions stay off the message path. The console never rewrites or delays
the user's text, never injects an earlier conversation into a new one, and
shows why each directory is offered. A managing Agent that routes or rewrites
messages is deliberately not part of this.

## Tests

`views/conversation_suggest_test.go` (tokens, ranking, PostgreSQL corpus),
`TestConversationSuggestRouteIsAdminOnly`, `tests/new_conversation_test.mjs`
(candidate order) and `tests/new_conversation_browser.mjs` (shortcuts, moving
and manual choices, sending, continuation, failed reads, the narrow layout and
account selection).
