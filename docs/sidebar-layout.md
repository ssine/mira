# Conversation sidebar layout

The Mira menu in the conversation sidebar offers three layouts. This is a browser
preference, independent of screen orientation, device type and thread state.

| Preference | Effective layout |
| --- | --- |
| Auto (default) | Docked at a viewport width of 1100 CSS pixels or more; drawer below it |
| Docked | Docked at 720 CSS pixels or more; temporary drawer below it |
| Drawer | Overlays the conversation at every width |

The 720px minimum leaves 480px for the conversation beside the minimum 240px
sidebar. The effective sidebar width is clamped to the available space, up to
480px. Temporary clamping and drawer fallback preserve the user's preferred width
and layout. The menu explains when a docked preference temporarily uses a drawer.

The drawer header contains the Mira menu, search and new conversation.
Ctrl+K (⌘K on macOS) opens and focuses search. Escape clears a query first,
then closes the empty search box and restores focus. A query temporarily
replaces the tree with matches. Visible results include token and price
summaries even when ordinary rows are compact. The optional usage preference
also controls per-turn metrics, comparison metrics and sidebar spend.
The footer always offers Activity (`Alt+A`). Its list covers loaded, unarchived
conversations. Filter by attention, unread or running state, or match title,
project, machine and model. Counts can overlap. The selected preview uses a
timeline projection, preserves the underlying scroll position and never
acknowledges a read. On narrow screens switch between list and preview.
Checkboxes select two to six conversations across filters for comparison.

The sidebar button controls visibility without changing the preference. Choosing
a layout from the menu keeps the sidebar visible. Resizing into an overlay closes
it; returning to a docked layout restores its last expanded/collapsed state in the
page. Changing width without changing the effective layout preserves visibility.
A fresh page starts with docked sidebars expanded and drawers closed.

Layout and width use `mira.sidebar.layout` and `mira.sidebar.width` in localStorage.
Unknown layout values fall back to Auto. Storage failures retain usable in-memory
controls, and a layout change in another tab is applied through the storage event.

CSS columns, the backdrop, resize handle, swipe gestures, navigation auto-close
and conversation read visibility all follow the effective layout. The right-hand
details panel keeps its own 1100px breakpoint: forcing a left drawer must not
reserve a phantom third column. Docked sidebars do not intercept the conversation's
gesture for opening details. Resizing or changing layout cancels an active drag.

Conversation rows use their full width for the title, status, usage and cost.
Open a row's options with right-click, a stationary 500ms touch/pen press, or
Shift+F10/the menu key while focused. Moving 8px, scrolling, multiple contacts or
cancelling the contact cancels a pending long press; releasing a successful long
press does not also select the conversation. The current conversation retains
its visible options button in the top-right corner of the conversation pane.

`tests/sidebar_layout_browser.mjs` covers layout selection, geometry, persistence,
fallback/restore, manual collapse, width clamping, conversation navigation, right
details, keyboard use and unavailable storage. The existing shell, swipe and
token-usage browser regressions also exercise the shared controls.
`tests/thread_menu_browser.mjs` covers row options, keyboard access, long presses,
gesture cancellation and unobscured costs in desktop and touch layouts.
