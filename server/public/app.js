import { miraFetch, routes, initializeRouteControls } from "./endpoint-router.js";
import { conversationPath, engineLabel, isNativeEngine } from "/engines.js";
import { installBots } from "./bots.js";
import { installWakes } from "/conversation-wakes.js";
import { SchedulesPanel } from "/schedules.js";
import { SitesPanel } from "/sites.js";
import { MiraSocket, configureMiraTransport } from "./mira-socket.js";
import { FileReader, FileWorkspace, detectTextChunk, encodingLabel, fileActions, isReadableText, mediaKind, renderFileActions, runFileAction } from "/file-preview.js";
import { FileLinks, defaultFileAction } from "/file-links.js";
import { ClaudeRuntime, claudeHistoryAcknowledgementRequired, claudeTrace } from "/claude.js";
import { antigravityTrace, summarizeSteps } from "/antigravity.js";
import { conversationPageReader, withCollaborationDirectory } from "/conversation-pages.js";
import { FitAddon } from "/vendor/xterm-addon-fit.js";
import { Terminal } from "/vendor/xterm.js";
import DOMPurify from "/vendor/dompurify.js";
import { decorateMarkdown, marked } from "/markdown.js";
import { renderMermaidImage } from "/trace-diagrams.js";
import { toolItemView, activitySummary, summarizeActivities, activityStatus, formatActivityDuration, formatOutputRate, formatTraceTimestamp as traceClock, reasoningText, reasoningParts, reasoningHeading } from "/trace-activity.js";
import { codexAction, commandList, installCommandMenu, nativeCommands, parseCommand, skillCommands } from "/composer-commands.js";
import { ComposerDrafts } from "/composer-drafts.js";
import { nativeAndroid } from "/android.js";
import { ClientCache } from "/client-cache.js";
import { ViewportRenderer } from "/viewport-renderer.js";
import { MessageRail, NavigationMenu, revealCard } from "/conversation-nav.js";
import { ConversationTimeline } from "/conversation-timeline.js";
import { ConversationSearch } from "/conversation-search.js";
import { NewConversationSuggestions, directoryName } from "/new-conversation.js";
import { conversationScroll } from "/conversation-scroll.js";
import { ReplyProgress, turnActivityPhase } from "/conversation-progress.js";
import { initializePwa, rememberAppRoute, clearAppRoute, createCompletionNotifications } from "/pwa.js";
import { generateThreadTitle, parseGeneratedTitle, titleMessages, titlePrompt } from "/thread-title.js";
import { interruptThread } from "/thread-interrupt.js";
import { AccountSidebar } from "/account-status.js";
import { CodexAccounts, accountNode, accountQuery } from "/codex-accounts.js";
import { AutomaticRecovery } from "/automatic-recovery.js";
import { RecoveryNotices, encryptedContextError, recoveryNoticeLabel } from "/recovery-notices.js";
import { AccountRecovery } from "/account-recovery.js";
import { compactTokenUsage, compactTokenCount, tokenCount, tokenUsageTitle, formatEstimatedCost, compactCost, threadTimestamp } from "/thread-usage.js";
import { historyImages } from "/history-image-cache.js";
import { TraceImages } from "/trace-images.js";
import { collectCodexTranscript, collectImages, embedDiagrams, exportedImages, exportFilename, exportMarkdownRenderer, renderConversationHtml } from "/conversation-export.js";
import { invalidateModelCatalog, readModelCatalog, readSkills } from "/thread-model.js";
import { splitProjectThreads } from "/thread-list.js";
import { ThreadPager, mergeThreadPages } from "/thread-pages.js";
import { Collaboration, sidebarTree } from "/collaboration.js";
import { ConversationComparison, AgentTargets } from "/conversation-batches.js";

const $ = (selector) => document.querySelector(selector);
const composerDrafts = new ComposerDrafts();
// Detect the host, including an unfolded phone with a desktop-sized viewport.
// A distinct key avoids even deserializing an older whole-conversation copy.
const androidReader = nativeAndroid();
const clientCache = new ClientCache({ budgetBytes: 256 * 1024 * 1024, entryBytes: 64 * 1024 * 1024 });
let composerDraftKey = null;
let composerDraftLoading = false;
let composerDraftEpoch = 0;
let composerSaveRevision = 0;
let composerDraftReadFailed = false;
let composerDraftRemoveKey = null;
let composerFocusWanted = false;

let completionNotifications;
let csrfToken = null;
configureMiraTransport({ csrf: () => csrfToken });
let csrfRefreshPromise = null;
let dashboardNodes = new Map();
let nodeMetadataTarget = null;

const claudeRuntime = new ClaudeRuntime(api);
const antigravityRuntime = new ClaudeRuntime(api, "antigravity");
function nativeRuntime(engine) { return engine === "antigravity" ? antigravityRuntime : claudeRuntime; }
let claudePollTimer = null, claudeHistoryJob = null, claudeLive = null;

const themeStorageKey = "mira.theme";
const agentThreadDrawerWide = window.matchMedia("(min-width: 1100px)");
// A 240px sidebar still leaves 480px for the conversation at this boundary.
const agentSidebarCanDock = window.matchMedia("(min-width: 720px)");
const sidebarLayoutStorageKey = "mira.sidebar.layout";
const validSidebarLayout = value => ["auto", "docked", "drawer"].includes(value) ? value : "auto";
let agentSidebarLayout = "auto";
try { agentSidebarLayout = validSidebarLayout(localStorage.getItem(sidebarLayoutStorageKey)); } catch { /* optional preference */ }
const sidebarShouldDock = () => agentSidebarLayout === "docked" ? agentSidebarCanDock.matches :
  agentSidebarLayout === "auto" && agentThreadDrawerWide.matches;
let agentSidebarDocked = sidebarShouldDock();
let agentSidebarDockedOpen = true;
let agentThreadDrawerOpen = agentSidebarDocked;
let resetAgentDrawerDrag = () => {};
let resetSidebarResize = () => {};
let browserRouteEpoch = 0;
let bots;
const botRouteKeys = ["bot", "item", "decision", "bucket", "tab"];

function writeBrowserRoute(view, threadId = null, { replace = false, compare = false, route = null } = {}) {
  if (!route) bots?.leave();
  const url = new URL(window.location.href);
  url.searchParams.delete("thread");
  url.searchParams.delete("claude");
  url.searchParams.delete("view");
  url.searchParams.delete("compare");
  for (const key of botRouteKeys) url.searchParams.delete(key);
  if (view === "agent" && threadId) {
    url.searchParams.set("thread", threadId);
    if (compare) url.searchParams.set("compare", "1");
  } else if (view !== "nodes") url.searchParams.set("view", view);
  if (route) for (const key of botRouteKeys) if (route[key]) url.searchParams.set(key, route[key]);
  if (url.href === window.location.href) return;
  browserRouteEpoch++;
  window.history[replace ? "replaceState" : "pushState"](null, "", url);
  rememberAppRoute();
}

async function restoreBrowserRoute() {
  const epoch = ++browserRouteEpoch;
  const url = new URL(window.location.href);
  const threadId = url.searchParams.get("thread") || url.searchParams.get("claude");
  const wantCompare = url.searchParams.get("compare") === "1";
  const view = threadId || url.searchParams.get("view") === "claude" ? "agent" : url.searchParams.get("view");
  rememberAppRoute();
  if (agent.sendPromise) {
    writeBrowserRoute("agent", agent.threadId, { replace: true, compare: conversationBatches.comparing });
    return;
  }
  if (view === "inbox" || view === "bot") {
    const entering = !bots.active;
    if (entering) {
      saveComposerDraft();
      saveOpenTranscript();
      agent.selectionEpoch++;
      closeClaudeLive();
      clearTimeout(claudePollTimer);
      conversationBatches.exitCompare({ updateRoute: false });
      $("#conversationDetails").close();
    }
    const route = { view };
    for (const key of botRouteKeys) route[key] = url.searchParams.get(key) || "";
    show("agentView", true);
    closeAgentThreadDrawerIfOverlaid();
    if (entering) {
      void refreshAgentNodes({ maxAgeMs: 15_000 }).catch(() => {});
      void loadAgentThreads().catch(() => {});
    }
    await bots.open(route);
    return;
  }
  bots?.leave();
  if (view === "agent") {
    show("agentView");
    await restoreClientSnapshots();
    if (epoch !== browserRouteEpoch) return;
    const list = loadAgentThreads();
    const nodes = refreshAgentNodes({ maxAgeMs: 15_000 });
    if (threadId) {
      // A slow sidebar must not hold the selected conversation's history.
      void list.catch(error => { if (epoch === browserRouteEpoch) toast(`会话列表暂未加载：${error.message}`); });
      // Cached node choices are enough to open the conversation; fresh ones follow.
      if (dashboardNodes.size) void nodes.catch(error => { if (epoch === browserRouteEpoch) toast(`节点列表暂未刷新：${error.message}`); });
      else await nodes;
    } else await Promise.all([nodes, list]);
    if (epoch !== browserRouteEpoch) return;
    if (threadId) {
      if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(threadId)) {
        setConversationNotice("会话链接中的 ID 无效。", "error");
        return;
      }
      await resumeAgentThread(threadId, { updateRoute: false });
      if (wantCompare && epoch === browserRouteEpoch) {
        await collaboration.refresh(true);
        if (epoch === browserRouteEpoch) await collaboration.compare(false);
      }
    } else {
      let project = null;
      try { project = await composerDrafts.read("personal:new-project"); } catch { /* The composer reports storage failures. */ }
      if (epoch !== browserRouteEpoch) return;
      newAgentThread({ updateRoute: false, project });
    }
  } else if (view === "runtime") {
    conversationBatches.exitCompare({ updateRoute: false });
    show("runtimeView");
    await restoreClientSnapshots();
    await Promise.all([refreshAgentNodes({ maxAgeMs: 15_000 }), loadAgentThreads()]);
  } else {
    conversationBatches.exitCompare({ updateRoute: false });
    stopAgentRecovery();
    show("dashboardView");
    await loadDashboard();
  }
}

function terminalTheme() {
  if (document.documentElement.dataset.theme === "dark") {
    return {
      background: "#17191c", foreground: "#e9edf2", cursor: "#6cb8f6", cursorAccent: "#17191c",
      selectionBackground: "#294b68", black: "#17191c", brightBlack: "#77818d",
      green: "#75c890", brightGreen: "#9acaac",
    };
  }
  return {
    background: "#1f2226", foreground: "#eef2f6", cursor: "#6cb8f6", cursorAccent: "#1f2226",
    selectionBackground: "#315b7b", black: "#17191c", brightBlack: "#83909d",
    green: "#72c98f", brightGreen: "#a0d9b3",
  };
}

function syncThemeControl() {
  const dark = document.documentElement.dataset.theme === "dark";
  document.querySelector('meta[name="theme-color"]').content = dark ? "#1f2226" : "#ffffff";
  const button = $("#themeToggle");
  button.setAttribute("aria-label", `切换到${dark ? "浅色" : "深色"}主题`);
  button.querySelector(".topbar-action-label").textContent = dark ? "浅色" : "深色";
  const agentButton = $("#agentThemeToggle");
  if (agentButton) agentButton.setAttribute("aria-label", `切换到${dark ? "浅色" : "深色"}主题`);
  if (workspace.terminal) workspace.terminal.options.theme = terminalTheme();
}

function toggleTheme() {
  const theme = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
  document.documentElement.dataset.theme = theme;
  try { localStorage.setItem(themeStorageKey, theme); } catch { /* unavailable storage */ }
  syncThemeControl();
}

const workspace = {
  node: null,
  status: null,
  roots: [],
  currentRoot: null,
  currentPath: null,
  previewReader: null,
  previewVersion: 0,
  folderClick: null,
  sessionId: null,
  ptyResizeSupported: false,
  cursor: 0,
  pollTimer: null,
  pollBusy: false,
  terminal: null,
  fitAddon: null,
  terminalDataDisposable: null,
  terminalResizeDisposable: null,
  terminalResizeObserver: null,
  terminalResizeFrame: null,
  terminalResizeTimer: null,
  inputBuffer: "",
  inputFlushTimer: null,
  inputWriteQueue: Promise.resolve(),
  dynamicNamespace: null,
  dynamicTools: [],
  selectedDynamicTool: null,
};

const agent = {
  socket: null,
  socketNodeId: null,
  socketAccountId: null,
  accountSelections: new Map(),
  // Where an unsent new conversation started, and whether the user picked that directory.
  newConversationOrigin: null,
  newConversationChosen: false,
  loadedThreadIds: new Set(),
  resumePromises: new Map(),
  runtimePromise: null,
  recoveryPromise: null,
  recoveryNotice: null,
  connectionWanted: false,
  resumeRequestedThreadId: null,
  residency: { entries: new Map(), running: 0 },
  cachedThreadIds: null,
  composerValue: "",
  socketInitialized: false,
  reconnectTimer: null,
  heartbeatTimer: null,
  reconnectAttempt: 0,
  lastSocketMessageAt: 0,
  selectionEpoch: 0,
  transcriptRequest: 0,
  liveRevision: 0,
  runtimeStartEpoch: 0,
  pending: new Map(),
  requestId: 0,
  threadId: null,
  turnId: null,
  persistedActivity: new Map(),
  tokenUsages: new Map(),
  costEstimates: new Map(),
  costRequests: new Map(),
  costRetryAfter: new Map(),
  costFrame: null,
  readStates: new Map(),
  readTimer: null,
  readRequest: null,
  liveActivity: new Map(),
  activityTimer: null,
  activityRequest: null,
  activityCheckedAt: 0,
  interruptRequests: new Set(),
  projectOpen: new Map(),
  projectHistoryOpen: new Map(),
  subagentOpen: new Map(),
  // Parents whose subagent list shows every child, not just the 5 most recent.
  subagentShowAll: new Set(),
  draftProject: null,
  menuThreadId: null,
  exportJob: null,
  rename: null,
  forkPromise: null,
  forkRequests: new Map(),
  forkTitleRequests: new Map(),
  showArchived: false,
  threadActionPromise: null,
  deleteTarget: null,
  activeTurns: new Map(),
  turnStateRequests: new Map(),
  turnThreads: new Map(),
  turnTimings: new Map(),
  turnActivity: new Map(),
  sessions: [],
  sessionNodeId: null,
  sessionScanEpoch: 0,
  sessionVisibleLimit: 40,
  threads: [],
  threadListRequest: 0,
  threadPager: null,
  // Acknowledged creations remain visible while the PostgreSQL list catches up.
  // These in-memory previews are replaced by canonical summaries on the next read.
  pendingThreadSummaries: new Map(),
  titleJobs: new Map(),
  untitledNewThreadIds: new Set(),
  transcriptThreadId: null,
  transcriptGeneration: null,
  transcriptItems: [],
  transcriptFinalAnswers: new Map(),
  transcriptCursor: null,
  transcriptTotal: 0,
  transcriptLoadingOlder: false,
  transcriptOlderError: null,
  transcriptTailVersion: null,
  transcriptActivityCount: null,
  transcriptGap: null,
  // A complete outline holds every message and tool skeleton of the thread;
  // it advances with ?after= reads and never pages older history.
  transcriptOutline: false,
  outlineUnsupported: false,
  pendingJump: null,
  transcriptReconciliations: new Map(),
  transcriptCostRequests: new Map(),
  toolDetailRequests: new Map(),
  // Ephemeral diagnostics, not a second transcript store. Keep failures across
  // history refresh/reconnect/selection until explicitly dismissed (or page close).
  diagnostics: new Map(),
  threadRuntimeNodeId: null,
  previousRuntimeNodeId: null,
  attachments: [],
  fileObjectUrl: null,
  sendPromise: null,
  replySubmission: null,
  uploadController: null,
  uploadState: null,
  statusPlaceholder: "",
  stepsOpen: new Map(),
  sessionImportController: null,
  newThreadRequestId: null,
  newThreadRequestSignature: null,
  modelChoice: null,
  modelCatalog: null,
  modelCatalogKey: null,
  modelCatalogJob: null,
  modelCatalogError: "",
  effortChoice: null,
  fastChoice: null,
  lastAccountSettings: null,
  lastAccountSettingsJob: null,
  threadReasoningEffort: null,
};

const transcriptPageSize = 60;
const nativeHistoryPageSize = 200;
// The exact last Server page with its matching older cursor. An arbitrary
// slice of merged rows can split images or tool fragments at a page boundary.
let androidTail = null;
const accountSidebar = new AccountSidebar($("#agentAccount"));
const messageRail = new MessageRail({ rail: $("#conversationRail"), scroller: $("#conversationScroll"),
  resolveCard: (key, materialize) => transcriptCardForKey(key, materialize), readingOffset: () => readingOffset() });
const conversationTimeline = new ConversationTimeline({
  root: $("#conversationTimeline"),
  onPinnedChange: pinned => { conversationNavigation?.reflectPinned(pinned); reflectTimelineButton(pinned); },
  // Focus whichever header control is shown on this screen.
  returnFocus: () => ($("#conversationTimelineToggle").offsetParent ? $("#conversationTimelineToggle") : $("#conversationNavToggle")).focus(),
  // With a cursor from the previous response, only what changed since.
  load: (threadId, cursor) => {
    const thread = agent.threads.find(item => item.threadId === threadId);
    const query = cursor ? `cursor=${encodeURIComponent(cursor)}` : "";
    return isNativeEngine(engineOf(threadId))
      ? api(`/v1/${engineOf(threadId)}/sessions/${encodeURIComponent(thread?.sessionId || threadId)}/timeline${query ? `?${query}` : ""}`)
      : api(`/v1/codex/threads/${encodeURIComponent(threadId)}/timeline?storeId=personal${query ? `&${query}` : ""}`);
  },
  onJump: (threadId, seq, role) => void openConversationAt(threadId, seq, role),
  onOpenThread: threadId => void openConversationAt(threadId, null, null),
});
const conversationNavigation = new NavigationMenu({
  toggle: $("#conversationNavToggle"), menu: $("#conversationNavMenu"), rail: messageRail, timeline: conversationTimeline,
  scroller: $("#conversationScroll"), readingOffset: () => readingOffset(),
});
if (androidReader) {
  const menu = $("#conversationNavMenu");
  const earlier = element("button", "history-load-button", "加载更早消息");
  earlier.type = "button";
  menu.querySelector(".nav-list-head").after(earlier);
  const reflect = () => {
    earlier.hidden = agent.transcriptCursor === null;
    earlier.disabled = agent.transcriptLoadingOlder;
    earlier.textContent = agent.transcriptLoadingOlder ? "正在加载…" : agent.transcriptOlderError ? "加载失败，点击重试" : "加载更早消息";
  };
  menu.addEventListener("beforetoggle", reflect);
  earlier.addEventListener("click", async () => {
    const loading = loadOlderAgentTranscript();
    reflect();
    await loading;
    reflect();
  });
}
// Desktop: a direct timeline button (the rail handles messages). Touch devices
// and narrow screens reach the same timeline through the navigation menu.
function reflectTimelineButton(pinned) {
  const button = $("#conversationTimelineToggle");
  button.setAttribute("aria-pressed", String(pinned));
  button.setAttribute("aria-label", pinned ? "收起时间线" : "显示时间线");
}
$("#conversationTimelineToggle").addEventListener("click", () => conversationTimeline.setPinned(!conversationTimeline.pinned));
reflectTimelineButton(conversationTimeline.pinned);
const conversationSearch = new ConversationSearch({
  input: $("#agentThreadSearch"), results: $("#agentSearchResults"), list: $("#agentThreadList"), api,
  onOpen: ({ threadId, itemSeq, role }) => {
    closeAgentThreadDrawerIfOverlaid();
    void openConversationAt(threadId, itemSeq, role);
  },
});
// Directory candidates and likely continuations for an unsent new conversation.
const newConversationSuggestions = new NewConversationSuggestions({
  root: $("#newConversationSuggest"), api, context: newConversationContext,
  onPick: retargetNewConversation, onContinue: hit => void continueFromSuggestion(hit),
});
const conversationBatches = new ConversationComparison({
  api,
  getCurrentThreadId: () => agent.threadId,
  getThread: threadId => agent.threads.find(t => t.threadId === threadId) ?? null,
  upsertThread: summary => {
    if (!summary?.threadId) return;
    if (isNativeEngine(summary.engine)) acceptClaudeSummary(summary);
    else {
      agent.pendingThreadSummaries.set(summary.threadId, summary);
      agent.threads = [...agent.threads.filter(t => t.threadId !== summary.threadId), summary];
      acceptThreadActivity(summary, Date.now());
      if (summary.readState) acceptThreadReadState(summary.threadId, summary.readState);
    }
  },
  readConversation,
  threadActivityState: threadId => {
    const activity = threadActivity(threadId);
    const read = agent.readStates.get(threadId);
    return { ...activity, unread: Boolean(read && read.latestItemSeq > read.readItemCount) };
  },
  interruptCodexThread: interruptThread,
  renderMarkdown: source => DOMPurify.sanitize(marked.parse(String(source ?? ""))),
  previewImage: openTraceImagePreview,
  onOpenThread: threadId => resumeAgentThread(threadId),
  onCompareChange: (active, focusThreadId, { updateRoute = false } = {}) => {
    if (active) {
      clearTimeout(claudePollTimer);
      closeClaudeLive();
      renderConversationSteps(null, null, null);
    } else if (agent.threadId) {
      void loadAgentTranscript(agent.threadId, null, { preserveLoaded: true }).catch(() => {});
    }
    if (updateRoute && (focusThreadId || agent.threadId)) {
      writeBrowserRoute("agent", focusThreadId || agent.threadId, { replace: false, compare: active });
    }
    syncConversationSendUi();
    renderThreadStates();
  },
  onRenderThreads: () => {
    renderAgentThreads();
  },
  onMarkRead: threadId => {
    const read = agent.readStates.get(threadId);
    if (!read || !(read.latestItemSeq > read.readItemCount)) return;
    const thread = agent.threads.find(t => t.threadId === threadId);
    const generation = isNativeEngine(thread?.engine) ? 1 : (thread?.generation ?? read.generation ?? 1);
    const itemCount = thread?.itemCount ?? read.latestItemSeq ?? 0;
    if (!(itemCount > 0)) return;
    const url = isNativeEngine(thread?.engine)
      ? `/v1/${thread.engine}/sessions/${encodeURIComponent(thread.sessionId || threadId)}/read`
      : `/v1/codex/threads/${encodeURIComponent(threadId)}/read?storeId=personal`;
    void api(url, { method: "POST", body: JSON.stringify({ generation, itemCount }), signal: AbortSignal.timeout(12_000) })
      .then(saved => { acceptThreadReadState(threadId, saved); renderThreadStates(); })
      .catch(() => {});
  },
  toast,
  cardEl: $(".conversation-card"),
  batchBarEl: $("#conversationBatchBar"),
  comparePaneEl: $("#conversationComparePane"),
});
const participantPicker = new AgentTargets({
  api, toast, container: $("#collabTargets"),
  getNode: nodeId => dashboardNodes.get(nodeId) ?? null,
  getCurrentNodeId: () => $("#agentRuntimeNode").value,
  getCurrentCwd: () => $("#conversationCwd").value.trim(),
  presetDialog: $("#agentPresetDialog"),
  presetForm: $("#agentPresetForm"),
  presetNameInput: $("#agentPresetName"),
  presetPreviewEl: $("#agentPresetPreview"),
});
const collaboration = new Collaboration({
  api, toast, batches: conversationBatches, participantPicker,
  isImage: file => nativeImageAttachment({ name: file.name, type: file.mime }),
  getThreadId: () => agent.threadId,
  getNode: () => dashboardNodes.get($("#agentRuntimeNode").value),
  openThread: id => resumeAgentThread(id),
  rerender: () => renderAgentThreads(),
  activityChanged: () => renderThreadStates(),
  syncComposer: () => syncConversationSendUi(),
  onStop: id => agent.loadedThreadIds.delete(id),
});
let accountNodesTimer = null, accountNodesController = null, accountNodesNextAt = 0;
const codexAccounts = new CodexAccounts($("#codexAccountsPanel"), { api, refreshNodes: refreshAgentNodes, notice: toast });
const accountRecovery = new AccountRecovery($("#conversationCompatibility"), { api, notice: toast,
  beforeApply: async () => {
    if (agent.sendPromise || agent.activeTurns.has(agent.threadId)) throw new Error("请等待本轮结束后再确认。");
    stopAgentRecovery(); closeAgentSocket();
  },
  afterApply: async ({ threadId, bindingId, retiredRuntimeId }) => {
    if (retiredRuntimeId) {
      if (retiredAccountRuntimes.size >= 32) retiredAccountRuntimes.delete(retiredAccountRuntimes.keys().next().value);
      retiredAccountRuntimes.set(bindingId, retiredRuntimeId);
    }
    if (agent.threadId === threadId && $("#conversationAccount").value === bindingId) await loadAgentTranscript(threadId);
  },
});

const recoveryNotices = new RecoveryNotices($("#conversationTrace"), { api, current: () => ({ threadId: agent.threadId, generation: agent.transcriptGeneration }) });
const automaticRecovery = new AutomaticRecovery($("#conversationAutomaticRecovery"), $("#conversationAutomaticRecoveryStatus"), { api, notice: toast });

const retiredAccountRuntimes = new Map();

function runtimeAccountSelection() {
  return document.body.dataset.view === "runtimeView" ? $("#agentRuntimeAccount").value : $("#conversationAccount").value;
}
function selectedAccountNode(nodeId = $("#agentRuntimeNode").value) {
  return accountNode(dashboardNodes.get(nodeId), nodeId === $("#agentRuntimeNode").value ? runtimeAccountSelection() : "");
}

function acceptClaudeSummary(thread) {
  agent.threads = mergeThreadPages(agent.threads, [thread]);
  acceptThreadActivity(thread);
  if (thread.engine === "claude" || Object.hasOwn(thread, "costEstimate")) rememberThreadCost(thread);
  if (thread.threadId === agent.threadId) {
    agent.threadRuntimeNodeId = thread.runtimeNodeId;
    agent.threadReasoningEffort = typeof thread.reasoningEffort === "string" && thread.reasoningEffort ? thread.reasoningEffort : null;
    setConversationTitle(thread.title || engineLabel(thread.engine) + " 会话");
  }
}

async function loadClaudeTranscript(threadId, options = {}) {
  const thread = agent.threads.find(t => t.threadId === threadId);
  const runtime = nativeRuntime(thread?.engine);
  if (!thread || agent.threadId !== threadId) return;
  if (claudeHistoryJob?.threadId === threadId && claudeHistoryJob.epoch === agent.selectionEpoch) return claudeHistoryJob.promise;
  clearTimeout(claudePollTimer);
  const epoch = agent.selectionEpoch, job = { threadId, epoch };
  claudeHistoryJob = job;
  job.promise = (async () => {
    const result = await runtime.history(thread, { older: !!options.prepend, poll: !!options.poll });
    if (!result || agent.threadId !== threadId || agent.selectionEpoch !== epoch) return;
    job.backlog = result.more;
    const activeBefore = agent.activeTurns.get(threadId) ?? null;
    if (!thread.subpath) {
      if (result.session.activeTurn) agent.activeTurns.set(threadId, result.session.activeTurn);
      else agent.activeTurns.delete(threadId);
      Object.assign(thread, { persistence: result.session.persistence,
        historyAcknowledgementRequired: result.session.historyAcknowledgementRequired });
    }
    if (!options.poll || activeBefore !== result.session.activeTurn || Date.now() - (thread._claudeReadAt || 0) > 10_000) {
      const summary = await readConversation(threadId);
      if (agent.threadId !== threadId || agent.selectionEpoch !== epoch) return;
      summary._claudeReadAt = Date.now(); acceptClaudeSummary(summary); renderThreadStates(); renderReplyProgress();
    }
    if (!options.poll || result.changed || activeBefore !== (result.session.activeTurn ?? null)) {
      paintClaudeTranscript(threadId, thread, result, options);
    }
    if (options.poll && result.changed && (!claudeLive || claudeLive.threadId !== threadId)) conversationTimeline.notify();
    // Saved history remains useful while a turn runs. Waiting for completion
    // leaves long-running conversations uncached every time they are reopened.
    if (!options.poll || result.changed || activeBefore !== (result.session.activeTurn ?? null)) saveOpenTranscript();
    // A turn can settle without new events; its footer still needs the final cost.
    if (!thread.subpath && (!options.poll || result.changed || activeBefore !== (result.session.activeTurn ?? null))) {
      scheduleTranscriptCosts(threadId, { trace: agent.transcriptItems, generation: 1, itemCount: currentAgentThread()?.itemCount });
    }
    syncActiveTurnUi();
    return result;
  })();
  try { return await job.promise; }
  finally {
    if (claudeHistoryJob === job) claudeHistoryJob = null;
    if (agent.threadId === threadId && agent.selectionEpoch === epoch && document.body.dataset.view === "agentView") {
      if (thread.engine === "claude" && !thread.subpath) openClaudeLive(threadId, thread);
      // A full page, or a durable signal that arrived during this read, means the
      // Server holds more events: catch up immediately. The live stream pushes
      // durable signals, so polling is only a fallback while it is connected.
      const behind = job.backlog || claudeLive?.threadId === threadId && claudeLive.durable > runtime.cursor;
      const live = claudeLive?.threadId === threadId && claudeLive.source.readyState === EventSource.OPEN;
      const active = agent.activeTurns.has(threadId) ||
        Boolean(thread.subpath && (thread.activity?.state === "running" || agent.activeTurns.has(thread.sessionId)));
      claudePollTimer = setTimeout(() => {
        if (document.hidden) return;
        void loadClaudeTranscript(threadId, { poll: true }).catch(error => setConversationNotice(`连接暂时中断，恢复后会继续加载：${error.message}`, "error"));
      }, behind ? 0 : live ? (active ? 5000 : 15000) : active ? 750 : 3000);
    }
  }
}

// One Server-Sent Events stream for the open root Claude conversation. It
// carries ephemeral streaming deltas and durable-progress signals; PostgreSQL
// reads remain the source of the transcript.
function closeClaudeLive() {
  if (!claudeLive) return;
  claudeLive.source.close();
  clearTimeout(claudeLive.paint);
  claudeLive = null;
}
function openClaudeLive(threadId, thread) {
  if (typeof EventSource !== "function" || document.hidden) return;
  if (claudeLive?.threadId === threadId && claudeLive.source.readyState !== EventSource.CLOSED) return;
  closeClaudeLive();
  const epoch = agent.selectionEpoch;
  const query = new URLSearchParams({ scope: "root", after: String(claudeRuntime.liveCursor || 0) });
  const live = { threadId, epoch, durable: 0, paint: null,
    originIndex: routes.active,
    source: new EventSource(routes.url(`/v1/claude/sessions/${encodeURIComponent(thread.sessionId)}/live?${query}`), { withCredentials: routes.enabled }) };
  claudeLive = live;
  const current = () => claudeLive === live && agent.threadId === threadId && agent.selectionEpoch === epoch;
  // Repaint at most every 100 ms; deltas only patch the running reply.
  const repaint = () => {
    if (live.paint || !current()) return;
    live.paint = setTimeout(() => {
      live.paint = null;
      if (!current() || !claudeRuntime.session || claudeRuntime.id !== threadId) return;
      const follow = traceNearBottom();
      paintClaudeTranscript(threadId, thread, claudeRuntime.current(thread), { poll: true });
      if (follow) scrollTraceToBottom();
    }, 100);
  };
  live.source.addEventListener("live", event => {
    if (!current()) return;
    let data; try { data = JSON.parse(event.data); } catch { return; }
    if (claudeRuntime.acceptLive(threadId, data.items || [])) repaint();
  });
  live.source.addEventListener("reset", () => { if (current()) { claudeRuntime.resetLive(); repaint(); } });
  live.source.addEventListener("durable", event => {
    if (!current()) return;
    let data; try { data = JSON.parse(event.data); } catch { return; }
    live.durable = Math.max(live.durable, Number(data.seq) || 0);
    conversationTimeline.notify();
    if (live.durable <= claudeRuntime.cursor) return;
    if (claudeHistoryJob?.threadId === threadId) return; // Its completion re-polls when behind.
    clearTimeout(claudePollTimer);
    void loadClaudeTranscript(threadId, { poll: true }).catch(() => {});
  });
  live.source.addEventListener("error", () => {
    if (routes.enabled && current() && live.source.readyState === EventSource.CONNECTING) {
      void routes.check().then(() => {
        if (!current() || routes.active === live.originIndex || live.source.readyState === EventSource.OPEN) return;
        closeClaudeLive();
        openClaudeLive(threadId, thread);
      });
    }
    // EventSource reconnects by itself, resuming after the last live ID. A
    // closed stream (for example an expired login) falls back to polling.
    if (live.source.readyState === EventSource.CLOSED && claudeLive === live) claudeLive = null;
  });
}

// Renders a Claude result into the open conversation. Polls and live repaints
// patch changed cards in place; full reads render the transcript.
function paintClaudeTranscript(threadId, thread, result, options = {}) {
  const follow = !options.prepend && traceNearBottom();
  const viewport = options.prepend ? { mode: "prepend", top: traceScroller().scrollTop, height: traceScroller().scrollHeight } : follow ? null : captureTraceViewport();
  const forms = new Map([...$("#conversationTrace").querySelectorAll("form[data-claude-question]")].map(form => [form.dataset.claudeQuestion, form]));
  const previous = agent.transcriptThreadId === threadId ? agent.transcriptItems : null;
  agent.transcriptThreadId = threadId; agent.transcriptGeneration = 1;
  const previousCosts = new Map(agent.transcriptItems.filter(i => i.turnCostEstimate).map(i => [i.key, i.turnCostEstimate]));
  const previousTimings = new Map(agent.transcriptItems.filter(i => Number.isFinite(i.turnElapsedMs)).map(i => [i.key, {
    turnElapsedMs: i.turnElapsedMs, turnCompletedAt: i.turnCompletedAt, turnOutputRate: i.turnOutputRate,
  }]));
  // Every read projects new objects. Keep those whose card would look the same,
  // so a live repaint only visits what changed.
  const known = new Map((previous ?? []).map(item => [item.key, item]));
  for (const [index, item] of result.trace.entries()) {
    item.turnCostEstimate ??= previousCosts.get(item.key);
    const priorTiming = previousTimings.get(item.key);
    if (priorTiming) {
      if (!Number.isFinite(item.turnElapsedMs)) item.turnElapsedMs = priorTiming.turnElapsedMs;
      item.turnCompletedAt ??= priorTiming.turnCompletedAt;
      item.turnOutputRate ??= priorTiming.turnOutputRate;
    }
    const same = known.get(item.key);
    if (sameClaudeItem(same, item)) result.trace[index] = Object.assign(same, item);
  }
  agent.transcriptItems = result.trace; agent.transcriptCursor = result.nextCursor;
  agent.transcriptTotal = result.trace.length; agent.transcriptActivityCount = currentAgentThread()?.itemCount;
  // Patching only ever appends to the flat tail; reconciling bundles it again.
  let cards = (options.poll || options.restored) && previous && $("#conversationTrace").children.length <= 2 * flatTailLimit ? patchClaudeTranscript(previous, result.trace) : null;
  if (cards) {
    // Question forms depend on the running turn even when unchanged.
    for (const item of result.trace) if (item.questionId && !cards.has(item.key)) cards.set(item.key, traceCard(item.key));
  } else {
    renderTranscript(null, { anchorBottom: follow, preserveViewport: viewport });
    cards = new Map([...$("#conversationTrace").querySelectorAll(".trace-card[data-trace-key]")].map(card => [card.dataset.traceKey, card]));
  }
  decorateClaudeCards(cards, result, forms, thread);
  renderConversationSteps(threadId, result.steps ?? null, result.session?.activeTurn ?? null);
  const progress = replyProgress.current(threadId);
  if (progress && (!result.session.activeTurn || result.trace.some(item => item.turnId === progress.turnId &&
    (item.questionState === "pending" || item.kind === "assistant" && item.body?.trim())))) replyProgress.finish(progress);
  renderReplyProgress();
  if (viewport) restoreTraceViewport(viewport); else if (follow) scrollTraceToBottom();
}

// Steer notes and question forms are added after Markdown cards render.
function decorateClaudeCards(cards, result, forms, thread) {
  const byKey = new Map(result.trace.map(item => [item.key, item]));
  for (const [key, card] of cards) {
    const item = byKey.get(key);
    if (!card || !item) continue;
    const body = card.querySelector(".trace-body");
    const steerNote = { queued: "等待加入本轮", cancelled: "本轮已结束，这条消息未被读取" }[item.steerState] || "";
    if (steerNote) card.dataset.steerState = item.steerState; else delete card.dataset.steerState;
    let note = card.querySelector(".trace-steer-state");
    if (steerNote && !note) card.append(note = element("div", "trace-steer-state"));
    if (note) { note.textContent = steerNote; note.hidden = !steerNote; }
    let subLink = card.querySelector(".trace-subagent-link");
    if (item.subagentThreadId) {
      if (!subLink) {
        subLink = element("a", "trace-subagent-link");
        subLink.textContent = "打开子对话 →";
        subLink.addEventListener("click", event => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
          event.preventDefault();
          const targetId = subLink.dataset.subagentThreadId;
          if (targetId) void selectAgentThread(targetId);
        });
        card.append(subLink);
      }
      subLink.dataset.subagentThreadId = item.subagentThreadId;
      subLink.href = `/?thread=${encodeURIComponent(item.subagentThreadId)}`;
      subLink.hidden = false;
    } else if (subLink) {
      subLink.hidden = true;
    }
    const q = result.questions.get(item.questionId);
    if (q) {
      const form = forms.get(q.questionId) || claudeQuestionForm(q, thread.sessionId);
      // A form is visible content even if the native event has no prose.
      body.hidden = false;
      card.classList.remove("trace-card-empty");
      if (form.parentNode !== body) body.replaceChildren(form);
      form.setActive(q.turnId === result.session.activeTurn);
    }
  }
}

// Cards by key. Entries are verified on use, so a stale one only costs a scan.
const traceCardIndex = new Map();
function indexedTraceCard(key) {
  const card = traceCardIndex.get(key);
  if (!card) return null;
  const group = card._miraToolGroup;
  if ((card.dataset.traceKey === key || card._miraLiveKey === key) && (card.isConnected ||
      group?.isConnected && group._miraEntries.get(card.dataset.traceKey)?.card === card)) return card;
  traceCardIndex.delete(key);
  return null;
}

function traceCard(key) {
  const indexed = indexedTraceCard(key);
  if (indexed) return indexed;
  const trace = $("#conversationTrace");
  const card = trace.querySelector(`[data-trace-key="${CSS.escape(key)}"]`);
  if (card) { traceCardIndex.set(key, card); return card; }
  for (const group of trace.querySelectorAll(".tool-group")) {
    const entry = group._miraEntries?.get(key);
    if (entry) return entry.card ?? materializeToolEntry(group, key, entry);
  }
  return null;
}

// The fields a Claude transcript card shows.
function sameClaudeItem(left, right) {
  return Boolean(left) && ["kind", "title", "body", "status", "turnId", "compactionSummary", "steerState", "questionId", "questionState", "completedAt", "turnElapsedMs", "turnCompletedAt", "turnForkable"]
    .every(field => left[field] === right[field]) && left.image?.url === right.image?.url && left.image?.href === right.image?.href &&
    ["activity", "turnCostEstimate", "turnOutputRate"].every(field => left[field] === right[field] || JSON.stringify(left[field]) === JSON.stringify(right[field]));
}

// A poll usually appends to the tail or finishes a running item. Update only
// those cards and return them by key; any other change rebuilds the transcript.
function patchClaudeTranscript(previous, next) {
  const trace = $("#conversationTrace");
  const nextKeys = new Set(next.map(item => item.key));
  const kept = previous.filter(item => nextKeys.has(item.key));
  const known = new Map(kept.map(item => [item.key, item]));
  let index = 0, appended = false;
  for (const item of next) {
    if (!known.has(item.key)) appended = true;
    else if (appended || kept[index++].key !== item.key) return null;
  }
  const cards = new Map([...trace.querySelectorAll(".trace-card[data-trace-key]")].map(card => [card.dataset.traceKey, card]));
  const groupedEntries = new Map([...trace.querySelectorAll(".tool-group")]
    .flatMap(group => [...group._miraEntries].map(([key, entry]) => [key, { group, entry }])));
  if (!kept.length || kept.some(item => !cards.has(item.key) && !groupedEntries.has(item.key))) return null;
  // Replaced stream text, for example, leaves the transcript.
  for (const item of previous) {
    const card = nextKeys.has(item.key) ? null : cards.get(item.key);
    const grouped = nextKeys.has(item.key) ? null : groupedEntries.get(item.key);
    if (grouped) {
      const { group, entry } = grouped;
      if (entry.row) { traceViewport().forget(entry.row); entry.row.remove(); }
      if (entry.card) traceViewport().forget(entry.card);
      group._miraEntries.delete(item.key);
      if (!group._miraEntries.size) group.remove(); else updateToolGroup(group);
      continue;
    }
    if (!card) continue;
    const group = card.closest(".tool-group");
    card.remove();
    if (group && !group.querySelector(".trace-card")) group.remove(); else updateToolGroup(group);
  }
  const tail = cards.get(kept.at(-1).key);
  if (![tail, tail?._miraToolGroup, tail?.closest(".tool-group"), groupedEntries.get(kept.at(-1).key)?.group].includes(trace.lastElementChild)) return null;
  const changed = new Map(), turns = new Set();
  for (const item of next) {
    if (known.get(item.key) === item) continue;
    changed.set(item.key, upsertTrace(item.key, item.kind ?? "tool", item.title ?? "事件", item.body ?? "", item.status ?? "", transcriptTraceOptions(item)));
    if (item.kind === "assistant") turns.add(item.turnId);
  }
  for (const turnId of turns) refreshTurnFooters(turnId);
  return changed;
}

function claudeQuestionForm(question, sessionId) {
  const form = element("form", "claude-question-form"); form.dataset.claudeQuestion = question.questionId;
  const fields = [];
  let active = true, sending = false, submitted = false;
  for (const [index, q] of (question.questions || []).entries()) {
    const field = element("fieldset", "claude-question-field");
    field.append(element("legend", "", q.header || `问题 ${index + 1}`), element("p", "claude-question-text", q.question));
    field.append(element("p", "claude-question-hint", !q.options?.length ? "请填写你的回答" : q.multiSelect ? "可多选，也可以自行填写" : "请选择一项，或自行填写"));
    const choices = [];
    for (const o of q.options || []) {
      const label = element("label", "claude-question-option"), choice = element("input");
      choice.type = q.multiSelect ? "checkbox" : "radio";
      choice.name = `choice-${question.questionId}-${index}`; choice.value = o.value ?? o.label;
      const text = element("span"); text.append(element("strong", "", o.label));
      if (o.description) text.append(element("span", "claude-question-description", o.description));
      label.append(choice, text); field.append(label); choices.push(choice);
    }
    const label = element("label", "claude-question-custom", "补充说明 / 其他答案"), input = element("textarea");
    input.name = `text-${index}`; input.rows = 2; label.append(input); field.append(label); form.append(field);
    fields.push({ question: q.key ?? q.question, valueType: q.valueType, optional: q.optional, choices, input });
    field.addEventListener("input", () => input.setCustomValidity(""));
    field.addEventListener("change", () => input.setCustomValidity(""));
  }
  const actions = element("div", "claude-question-actions"), send = element("button", "primary", "提交回答");
  send.type = "submit";
  const feedback = element("span", "claude-question-feedback"); feedback.setAttribute("role", "status");
  actions.append(send, feedback); form.append(actions);
  form.setActive = value => {
    active = value;
    for (const control of form.elements) control.disabled = !active || sending || submitted;
    form.setAttribute("aria-busy", String(sending));
    send.textContent = sending ? "正在提交…" : submitted ? "已提交" : "提交回答";
  };
  form.addEventListener("submit", async e => {
    e.preventDefault();
    if (!active || sending || submitted) return;
    if (agent.activeTurns.get(sessionId) !== question.turnId) { form.setActive(false); return; }
    const answers = [];
    for (const { question: text, valueType, optional, choices, input } of fields) {
      const selected = choices.filter(choice => choice.checked).map(choice => choice.value).join(", ");
      const answer = [selected, input.value.trim()].filter(Boolean).join("\n");
      if (!answer && optional) continue;
      input.setCustomValidity(answer ? "" : "请选择选项或填写答案。");
      if (!input.reportValidity()) return;
      answers.push([text, valueType === "boolean" ? answer === "true" : ["integer","number"].includes(valueType) ? Number(answer) : answer]);
    }
    sending = true; feedback.textContent = ""; feedback.classList.remove("error"); form.setActive(active);
    try {
      await nativeRuntime(engineOf(sessionId)).call(`sessions/${sessionId}/answer`, { expectedTurnId: question.turnId, questionId: question.questionId, answers: Object.fromEntries(answers) });
      submitted = true; feedback.textContent = "回答已发送，等待继续…";
    } catch (error) {
      feedback.textContent = `提交失败：${error.message}，可重试。`; feedback.classList.add("error");
    } finally { sending = false; form.setActive(active && agent.activeTurns.get(sessionId) === question.turnId); }
  });
  return form;
}

// Input sent while Claude runs joins that turn at its next tool boundary. When
// the turn is already finishing, its uploaded input starts the next turn instead.
async function steerClaudeTurn(thread, text, attachments, progress) {
  const runtime = nativeRuntime(thread.engine);
  let body = runtime.steerRequests.get(thread.sessionId);
  if (!body) {
    const node = dashboardNodes.get(thread.runtimeNodeId);
    if (thread.engine === "claude" && node && !node.capabilities?.claudeSteerV1) throw new Error("此执行节点升级后才能在 Claude 运行时追加消息，请等待本轮结束后再发送");
    const expectedTurnId = agent.activeTurns.get(thread.threadId);
    const uploaded = await prepareTurnInput(text, attachments, progress);
    body = { expectedTurnId, text: text || "请查看附件。", attachments: uploaded.nativeAttachments };
  }
  updateReplyProgress(progress, { threadId: thread.threadId, phase: "正在加入本轮…" });
  try {
    await runtime.steer(thread, body);
  } catch (error) {
    // Both codes mean the message did not join the turn. "Unknown" may be one
    // slow probe of a busy Node, so it gets the same short confirmation wait.
    if (error.code !== "turn_not_steerable" && error.code !== "execution_unknown") throw error;
    updateReplyProgress(progress, { phase: "正在确认上一轮结束，随后作为新一轮发送…" });
    const deadline = Date.now() + 120_000;
    let unknownSince = 0;
    for (;;) {
      const session = await runtime.call(`sessions/${thread.sessionId}`);
      if (!session.activeTurn) break;
      if (session.activeTurn !== body.expectedTurnId) throw new Error("消息未发送：会话已进入另一轮，请刷新后重试");
      // A finishing worker can disappear while we wait. Reconciliation requires
      // stop evidence; an execution that stays unknown fails within seconds.
      try {
        await runtime.call(`sessions/${thread.sessionId}/reconcile`, {});
        unknownSince = 0;
      } catch (error) {
        unknownSince ||= Date.now();
        if (error.code !== "execution_unknown" || Date.now() - unknownSince > 15_000) {
          error.message = `消息未发送：${error.message}`;
          throw error;
        }
        updateReplyProgress(progress, { phase: "运行状态待确认，正在重试…" });
      }
      if (Date.now() > deadline) throw new Error("消息未发送：Claude 仍在结束上一轮，请稍后重试");
      await new Promise(resolve => setTimeout(resolve, unknownSince ? 1500 : 750));
    }
    await loadClaudeTranscript(thread.threadId, { poll: runtime.cursor > 0 });
    return { text: body.text, attachments: body.attachments };
  }
  replyProgress.finish(progress);
  renderReplyProgress();
  await loadClaudeTranscript(thread.threadId, { poll: runtime.cursor > 0 });
  return null;
}

async function sendClaudeMessage(text, attachments, progress, template) {
  const runtime = nativeRuntime(conversationEngine());
  if (currentAgentThread()?.subpath) throw new Error("请在主会话中继续子 Agent 的工作");
  let input = null;
  const current = currentAgentThread();
  if (template && current && (runtime.turnRequests.has(current.sessionId) || runtime.steerRequests.has(current.sessionId))) {
    throw new Error("上一条消息仍待确认，请先取消本次模板并重试上一条消息");
  }
  if (current && !runtime.turnRequests.has(current.sessionId) &&
      (agent.activeTurns.has(current.threadId) || runtime.steerRequests.has(current.sessionId))) {
    input = await steerClaudeTurn(current, text, attachments, progress);
    if (!input) return;
  }
  const latest = currentAgentThread();
  if (claudeHistoryAcknowledgementRequired(latest) && !runtime.turnRequests.has(latest.sessionId) && !$("#claudeContinue").checked) {
    $("#claudeContinue").focus();
    throw new Error("部分历史可能未保存。请先勾选“已知晓，使用已保存的记录继续”，再发送消息。");
  }
  const node = selectedAccountNode();
  const nodeId = node?.nodeId, nodeAccountId = node?.nodeAccountId || "";
  if (!node || node.status !== "online") throw new Error("请选择在线的执行节点");
  const cwd = $("#conversationCwd").value.trim();
  if (!cwd) throw new Error("请填写执行节点上的项目目录");
  const requestedModel = selectedConversationModel() || "";
  const requestedEffort = selectedConversationEffort() || "";
  const requestedFast = conversationSupportsFast() ? conversationIsFast() : undefined;
  stopAgentRecovery(); closeAgentSocket({ preserveSubmission: true });
  updateReplyProgress(progress, { phase: `正在准备 ${engineLabel(runtime.engine)}…` });
  await runtime.prepare(nodeId, phase => updateReplyProgress(progress, { phase }));
  if (!agent.threadId) {
    if (!agent.newThreadRequestId) {
      agent.newThreadRequestId = crypto.randomUUID();
      agent.newThreadRequestSignature = JSON.stringify({ requestId: agent.newThreadRequestId, nodeId, nodeAccountId, cwd, title: text.slice(0, 100), model: requestedModel,
        ...(runtime.engine === "antigravity" && text.trim() ? { autoTitle: true } : {}) });
    }
    const session = await runtime.call("sessions", JSON.parse(agent.newThreadRequestSignature));
    const thread = await api(`${conversationPath(runtime.engine)}/${session.sessionId}`);
    agent.threadId = thread.threadId; acceptClaudeSummary(thread); runtime.reset(thread.threadId);
    // The created conversation becomes the timeline's subject (a pinned panel opens).
    conversationTimeline.select(thread.threadId);
    composerDraftRemoveKey = composerDraftKey; composerDraftKey = `personal:thread:${thread.threadId}`; saveComposerDraft();
    agent.newThreadRequestId = agent.newThreadRequestSignature = null;
    writeBrowserRoute("agent", thread.threadId, { replace: true });
    agent.draftProject = null; agent.projectOpen.set(projectForThread(thread).key, true);
    refreshAccountChoices(nodeAccountId); renderAgentThreads();
    updateReplyProgress(progress, { threadId: thread.threadId });
    // New Antigravity servers own the title request, even after this page closes.
    if (text.trim() && (runtime.engine === "claude" || !Object.hasOwn(thread, "autoTitleStatus"))) {
      agent.untitledNewThreadIds.add(thread.threadId);
    }
  }
  const thread = currentAgentThread();
  let body = runtime.turnRequests.get(thread.sessionId);
  if (!body) {
    input ??= { text: text || "请查看附件。", attachments: (await prepareTurnInput(text, attachments, progress)).nativeAttachments };
    body = { ...input, nodeId, nodeAccountId, cwd,
      model: requestedModel, effort: requestedEffort, continueAcknowledgedHistory: $("#claudeContinue").checked,
      ...(typeof requestedFast === "boolean" ? { fastMode: requestedFast } : {}) };
  }
  if (template) await collaboration.bind(template, thread.threadId, text, body.attachments);
  const result = await runtime.send(thread, body);
  agent.activeTurns.set(thread.threadId, result.turnId);
  if (body.model) {
    agent.modelChoice = body.model;
    thread.model = body.model;
  }
  agent.effortChoice = body.effort || null;
  agent.threadReasoningEffort = body.effort || null;
  thread.reasoningEffort = body.effort || "";
  if (typeof body.fastMode === "boolean") {
    agent.fastChoice = body.fastMode ? "priority" : "default";
    thread.serviceTier = body.fastMode ? "fast" : "default";
  }
  updateReplyProgress(progress, { threadId: thread.threadId, turnId: result.turnId, phase: `${engineLabel(runtime.engine)} 正在处理，等待回复…` });
  $("#claudeContinue").checked = false;
  if (text.trim() && agent.untitledNewThreadIds.delete(thread.threadId)) {
    void regenerateThreadTitle(thread.threadId, { automatic: true, firstMessage: text });
  }
  await loadClaudeTranscript(thread.threadId, { poll: runtime.cursor > 0 });
  void loadAgentThreads().catch(() => {});
}

$("#claudeReconcile").addEventListener("click", async () => {
  const thread = currentAgentThread();
  if (!isNativeEngine(thread?.engine) || thread.subpath || $("#conversationDetails").dataset.threadId !== thread.threadId) return;
  try { await nativeRuntime(thread.engine).call(`sessions/${thread.sessionId}/reconcile`, {}); await loadClaudeTranscript(thread.threadId, { poll: true }); }
  catch (error) { toast(error.message); }
});

function engineOf(threadId) { return agent.threads.find(t => t.threadId === threadId)?.engine || "codex"; }
function conversationEngine() { return agent.threadId ? engineOf(agent.threadId) : selectedAccountNode()?.engine || "codex"; }
async function readConversation(threadId, { includeCost = false, ...options } = {}) {
  const engine = engineOf(threadId);
  if (isNativeEngine(engine)) return api(`${conversationPath(engine)}/${encodeURIComponent(threadId)}`, options);
  for (const candidate of ["codex", "claude", "antigravity"]) {
    const query = candidate === "codex" ? `?storeId=personal${includeCost ? "&includeCost=1" : ""}` : "";
    try { return await api(`${conversationPath(candidate)}/${encodeURIComponent(threadId)}${query}`, options); }
    catch (error) { if (error.status !== 404 || candidate === "antigravity") throw error; }
  }
}
function refreshAccountChoices(preferred) {
  const node = dashboardNodes.get($("#agentRuntimeNode").value);
  const engine = agent.threadId ? engineOf(agent.threadId) : null;
  const previous = preferred ?? agent.accountSelections.get(node?.nodeId) ?? "";
  const codex = (node?.capabilities?.appServer ? node.codexAccounts?.length ? node.codexAccounts : node.capabilities?.codexAccountsV1 ? [] : [{ name: "默认账号", nodeAccountId: "", enabled: true, isDefault: true }] : []).filter(a => !a.deletedAt);
  const claude = (node?.capabilities?.claudeRuntimeV1 ? (node.claudeAccounts || []) : []).filter(a => !a.deletedAt);
  const agy = (node?.antigravityAccounts || []).filter(a => !a.deletedAt);
  for (const select of [$("#conversationAccount"), $("#agentRuntimeAccount"), $("#conversationDetailsAccount")]) {
    const accounts = select.id === "agentRuntimeAccount" ? codex : [...codex, ...claude, ...agy].filter(a => !engine || (a.engine || "codex") === engine);
    select.replaceChildren(...accounts.map(account => {
      const option = new Option(`${engineLabel(account.engine)} · ${account.name}`, account.nodeAccountId);
      option.disabled = !account.enabled || isNativeEngine(account.engine) && !account.configured; return option;
    }));
    const wanted = engine === "claude" && !previous ? "claude-default" : previous;
    select.value = accounts.some(a => a.nodeAccountId === wanted) ? wanted : accounts.find(a => a.isDefault)?.nodeAccountId ?? accounts.find(a => a.enabled)?.nodeAccountId ?? "";
  }
  if (node) agent.accountSelections.set(node.nodeId, $("#conversationAccount").value);
}

function selectConversationAccount(bindingId) {
  const nodeId = $("#agentRuntimeNode").value;
  agent.accountSelections.set(nodeId, bindingId); refreshAccountChoices(bindingId);
  stopAgentRecovery(); closeAgentSocket(); agent.modelChoice = null; agent.effortChoice = null;
  agent.fastChoice = null; agent.lastAccountSettings = null;
  agent.modelCatalog = null; agent.modelCatalogKey = null;
  syncAccountSidebar(); syncConversationSendUi(); void loadConversationModels();
  if (!agent.threadId && agent.draftProject) moveComposerDraft(`personal:new:${agent.draftProject.key}:${bindingId}`);
  if (agent.threadId) {
    const boundId = agent.threads.find(thread => thread.threadId === agent.threadId)?.nodeAccountId;
    const accounts = [...(dashboardNodes.get(nodeId)?.codexAccounts ?? []), ...(dashboardNodes.get(nodeId)?.claudeAccounts ?? []), ...(dashboardNodes.get(nodeId)?.antigravityAccounts ?? [])];
    const bound = accounts.find(account => account.nodeAccountId === boundId)?.name;
    const target = accounts.find(account => account.nodeAccountId === bindingId)?.name ?? "所选账号";
    setConversationNotice(`${bound ? `当前对话绑定：${bound}。` : ""}下次发送将尝试使用 ${target}；切换成功后才会更新绑定。`, "info");
  }
  accountRecovery.select(isNativeEngine(conversationEngine()) ? null : agent.threadId, bindingId);
}
const conversationDetailsWide = window.matchMedia("(min-width: 1100px)");
let conversationDetailsCloseTimer = null;
let resetConversationDetailsDrag = () => {};
const traceImages = new TraceImages($("#conversationTrace"), (href, signal) => api(href, { signal }), () => {
  const follow = traceNearBottom($("#conversationTrace"));
  return () => { if (follow) scrollTraceToBottom($("#conversationTrace")); };
}, openTraceImagePreview);

function syncAccountSidebar() {
  const visible = document.body.dataset.view === "agentView" && !document.hidden;
  const active = visible && agentThreadDrawerOpen;
  const node = selectedAccountNode();
  const offline = navigator.onLine === false;
  const signedOut = ["loginView", "setupView", "connectionView"].includes(document.body.dataset.view);
  const nodes = signedOut ? [] : [...dashboardNodes.values()];
  accountSidebar.setNodes(nodes.map(node => offline ? { ...node, status: "offline" } : node), active, offline && node ? { ...node, status: "offline" } : node, { summariesActive: visible });
  if (!active || offline) {
    clearTimeout(accountNodesTimer); accountNodesTimer = null;
    accountNodesController?.abort(); accountNodesController = null;
    if (signedOut) accountNodesNextAt = 0;
  } else if (accountSidebar.groups.length && !accountNodesTimer && !accountNodesController) {
    accountNodesTimer = setTimeout(() => { accountNodesTimer = null; void refreshAccountSidebarNodes(); }, Math.max(0, accountNodesNextAt - Date.now()));
  }
}

async function refreshAccountSidebarNodes() {
  if (accountNodesController) return;
  const controller = new AbortController(); accountNodesController = controller;
  accountNodesNextAt = Date.now() + ($("#agentAccountDetails").matches(":popover-open") ? 10_000 : 5 * 60_000);
  const deadline = setTimeout(() => controller.abort(), 15_000);
  try {
    await Promise.race([refreshAgentNodes({ maxAgeMs: 5_000 }), new Promise((_, reject) => controller.signal.addEventListener("abort", () => reject(new Error("aborted"))))]);
  } catch { /* Keep the last observations when the Server cannot be reached. */ }
  finally {
    clearTimeout(deadline);
    if (accountNodesController === controller) { accountNodesController = null; syncAccountSidebar(); }
  }
}

const replyProgress = new ReplyProgress();
let replyProgressTimer = null;
const traceStreamRenders = new WeakMap();

function readableErrorMessage(value, depth = 0) {
  if (depth > 6 || value === null || value === undefined) return "";
  if (typeof value === "string") {
    const text = value.trim();
    if (!text.startsWith("{") && !text.startsWith("[")) return value;
    try { return readableErrorMessage(JSON.parse(text), depth + 1) || value; } catch { return value; }
  }
  if (typeof value !== "object" || Array.isArray(value)) return "";
  return readableErrorMessage(value.error, depth + 1) ||
    readableErrorMessage(value.additionalDetails, depth + 1) ||
    readableErrorMessage(value.message, depth + 1) ||
    readableErrorMessage(value.detail, depth + 1);
}

function renderReplyProgress() {
  const entry = replyProgress.current(agent.threadId);
  const ticking = renderTurnActivity(entry);
  if (ticking && !replyProgressTimer) replyProgressTimer = setInterval(renderReplyProgress, 1000);
  if (!ticking && replyProgressTimer) { clearInterval(replyProgressTimer); replyProgressTimer = null; }
}

function formatElapsed(ms) {
  const seconds = Math.max(0, Math.floor(ms / 1000));
  return seconds < 60 ? `${seconds} 秒` : `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`;
}

function clearRetryCountdown(card) {
  if (card?._retryTimer) {
    clearInterval(card._retryTimer);
    card._retryTimer = null;
  }
}

function renderRetryCountdown(card, reason, retryAt) {
  const render = () => {
    const remaining = Math.max(0, Math.ceil((retryAt - Date.now()) / 1000));
    setTraceBody(card, `原因：${reason}\n${remaining > 0 ? `将在 ${remaining} 秒后自动重试` : "正在重新连接…"}`, "system");
  };
  clearRetryCountdown(card);
  render();
  card._retryTimer = setInterval(render, 1000);
}

// Routine run phases use the composer edge and input placeholder, without an
// extra status row. Real reasoning deltas switch the placeholder immediately;
// an empty reasoning item is not evidence that model generation has started.
function renderTurnActivity(entry) {
  const activity = threadActivity(agent.threadId);
  const turnId = entry?.turnId ?? activity.turnId ?? agent.activeTurns.get(agent.threadId);
  const phase = agent.turnActivity.get(turnId) ?? "working";
  const running = Boolean(["running", "unknown"].includes(activity.state) && phase !== "failed");
  const visible = Boolean(entry) || running;
  const unknown = !entry && activity.state === "unknown";
  const engine = engineLabel(engineOf(agent.threadId));
  const waiting = !entry && isNativeEngine(conversationEngine()) && agent.transcriptThreadId === agent.threadId &&
    agent.transcriptItems.some(item => item.turnId === turnId && item.questionState === "pending");
  const thinking = visible && !unknown && phase === "thinking";
  const text = thinking ? `${engine} 正在思考…` : entry ? (agent.uploadState ? "正在上传附件…" : entry.phase)
    : unknown ? activityLabel(activity, agent.threadId) : waiting ? `${engine} 等待你的回答`
      : phase === "replying" ? `${engine} 正在回复…` : phase === "tool" ? `${engine} 正在调用工具…` : `${engine} 仍在处理中…`;
  const startedAt = entry?.startedAt ?? agent.turnTimings.get(turnId)?.startedAt;
  const elapsed = visible && Number.isFinite(startedAt) ? formatElapsed(Date.now() - startedAt) : "";
  const stored = agent.persistedActivity.get(agent.threadId);
  const estimate = visible && turnId && stored?.turnId === turnId ? stored.costEstimate : null;
  const cost = estimate ? `本轮约 ${compactCost(estimate)}` : "";

  const zone = $("#conversationDropZone");
  zone.classList.toggle("status-active", visible && !unknown);
  zone.classList.toggle("status-unknown", visible && unknown);
  zone.classList.toggle("status-tool", visible && !entry && phase === "tool");
  const line = $("#conversationStatus");
  line.classList.toggle("hidden", !visible);
  if (!visible) setStatusDetails(false);
  const live = $("#conversationStatusLive");
  if (live.textContent !== (visible ? text : "")) live.textContent = visible ? text : "";

  const notice = $("#conversationActivity");
  const showNotice = visible && (unknown || waiting);
  notice.classList.toggle("activity-unknown", unknown);
  $("#conversationActivityText").textContent = visible ? text : "";
  if (notice.classList.contains("hidden") === showNotice) {
    const follow = traceNearBottom();
    notice.classList.toggle("hidden", !showNotice);
    if (follow) scrollTraceToBottom();
  }

  $("#conversationStatusTitle").textContent = text;
  const time = $("#conversationStatusTime");
  time.hidden = !elapsed;
  time.textContent = elapsed ? `已运行 ${elapsed}` : "";
  const costLabel = $("#conversationActivityCost");
  costLabel.hidden = !cost;
  costLabel.textContent = cost;
  costLabel.title = estimate?.note ?? "";
  const effort = $("#conversationEffortSelect").disabled ? "" : $("#conversationEffortLabel").textContent;
  $("#conversationStatusModel").textContent = [$("#conversationModelLabel").textContent, effort].filter(Boolean).join(" · ");

  agent.statusPlaceholder = visible ? [text, elapsed, cost && cost.replace("本轮", "")].filter(Boolean).join(" · ") : "";
  syncComposerPlaceholder();
  return visible && Boolean(elapsed);
}

function syncComposerPlaceholder() {
  const input = $("#conversationInput");
  const placeholder = agent.statusPlaceholder || `给 ${engineLabel(conversationEngine())} 发消息，输入 / 查看指令`;
  if (input.placeholder !== placeholder) input.placeholder = placeholder;
}

function setStatusDetails(open) {
  const line = $("#conversationStatus");
  line.setAttribute("aria-expanded", String(open));
  line.title = open ? "收起运行详情" : "查看运行详情";
  line.setAttribute("aria-label", line.title);
  $("#conversationStatusDetails").classList.toggle("hidden", !open);
}

function renderConversationSteps(threadId, steps, activeTurn) {
  const panel = $("#conversationSteps");
  if (!panel) return;
  const comparing = typeof conversationBatches !== "undefined" && Boolean(conversationBatches?.comparing);
  if (comparing || !threadId || threadId !== agent.threadId || !steps?.items?.length) {
    if (!panel.hidden) {
      const follow = traceNearBottom();
      panel.hidden = true;
      panel.dataset.stepsSignature = "";
      panel.dataset.stepsKey = "";
      $("#conversationStepsList").replaceChildren();
      if (follow) scrollTraceToBottom();
    }
    return;
  }
  const active = Boolean(activeTurn && steps.turnId === activeTurn);
  const summary = summarizeSteps(steps.items);
  const signature = JSON.stringify([threadId, steps.turnId || "", active, steps.items]);
  const toggleKey = `${threadId}:${steps.turnId || ""}:${active ? "running" : "settled"}`;
  if (panel.dataset.stepsSignature === signature && !panel.hidden) return;
  const follow = traceNearBottom();
  panel.dataset.stepsSignature = signature;
  panel.dataset.stepsKey = toggleKey;
  panel.dataset.active = String(active);
  panel.dataset.complete = String(summary.complete);
  panel.dataset.failed = String(summary.failed > 0);
  panel.style.setProperty("--steps-progress", `${Math.round(((summary.done + summary.skipped) / summary.total) * 100)}%`);
  const current = $("#conversationStepsCurrent");
  current.textContent = summary.current;
  current.title = summary.current;
  $("#conversationStepsSummary").textContent = summary.count;
  const iconText = { done: "✓", in_progress: active ? "" : "◦", pending: "○", skipped: "−", failed: "×" };
  const stateLabel = { in_progress: active ? "进行中" : "未完成", skipped: "已跳过", failed: "失败" };
  $("#conversationStepsList").replaceChildren(...steps.items.map((step) => {
    const row = element("li", "conversation-step");
    row.dataset.status = step.status;
    const icon = element("span", "conversation-step-icon", iconText[step.status] ?? "○");
    icon.setAttribute("aria-hidden", "true");
    row.append(icon, element("span", "conversation-step-title", step.title));
    if (stateLabel[step.status]) row.append(element("span", "conversation-step-state", stateLabel[step.status]));
    return row;
  }));
  const remembered = agent.stepsOpen.get(toggleKey);
  const wantOpen = remembered !== undefined ? remembered : (active || !summary.complete);
  panel._miraExpectedOpen = wantOpen;
  panel.hidden = false;
  panel.open = wantOpen;
  if (follow) scrollTraceToBottom();
}
$("#conversationSteps")?.addEventListener("toggle", () => {
  const panel = $("#conversationSteps");
  if (!panel || panel.open === panel._miraExpectedOpen) return;
  panel._miraExpectedOpen = panel.open;
  if (panel.dataset.stepsKey) agent.stepsOpen.set(panel.dataset.stepsKey, panel.open);
});

function activityLabel(activity, threadId) {
  if (activity.state === "running") return `${engineLabel(engineOf(threadId))} 正在运行`;
  if (activity.state === "failed") return "上轮运行失败";
  if (activity.state === "interrupted") return "上轮已中断";
  if (activity.reason === "offline") return "节点离线，运行状态待确认";
  if (activity.reason === "runtime") return "运行环境已停止或重启，状态待确认";
  if (activity.reason === "history") return "历史任务未记录结束，状态待确认";
  return "运行状态待确认，正在同步…";
}

function threadActivity(threadId) {
  const stored = agent.persistedActivity.get(threadId);
  const live = agent.liveActivity.get(threadId);
  let activity = stored ?? { state: "idle" };
  if (live) {
    const acknowledged = stored?.turnId === live.turnId &&
      (live.state === "running" || ["idle", "failed", "interrupted"].includes(stored.state));
    const newerTurn = stored?.turnId && stored.turnId !== live.turnId &&
      stored.turnId !== live.previousTurnId && (stored.generation > live.generation ||
        (stored.generation === live.generation && stored.itemCount > live.itemCount));
    activity = acknowledged || newerTurn ? stored : live;
    if (live.state === "running" && stored?.state === "unknown" && stored.checkedAt > live.observedAt) activity = stored;
  } else if (agent.activeTurns.has(threadId) && !stored) {
    activity = { state: "running", turnId: agent.activeTurns.get(threadId) };
  }
  const confirmedAt = Math.max(agent.activityCheckedAt, live && live.turnId === activity.turnId ? live.observedAt : 0);
  if (activity.state === "running" && (!navigator.onLine ||
    (confirmedAt && Date.now() - confirmedAt > 20_000))) return { ...activity, state: "unknown", reason: "connection" };
  return activity;
}

function recordLiveActivity(threadId, turnId, state) {
  if (!threadId) return;
  const stored = agent.persistedActivity.get(threadId);
  agent.liveActivity.set(threadId, { state, turnId, previousTurnId: stored?.turnId,
    generation: stored?.generation ?? 0, itemCount: stored?.itemCount ?? 0, observedAt: Date.now() });
}

function acceptThreadTokenUsage(thread, checkedAt = Date.now()) {
  if (!Object.hasOwn(thread, "tokenUsage") || !Number.isSafeInteger(thread.generation) || !Number.isSafeInteger(thread.itemCount)) return;
  const previous = agent.tokenUsages.get(thread.threadId);
  if (previous && (thread.generation < previous.generation || (thread.generation === previous.generation &&
      (thread.itemCount < previous.itemCount || (thread.itemCount === previous.itemCount && checkedAt < previous.checkedAt))))) return;
  agent.tokenUsages.set(thread.threadId, { usage: thread.tokenUsage, generation: thread.generation, itemCount: thread.itemCount, checkedAt });
  while (agent.tokenUsages.size > 1000) agent.tokenUsages.delete(agent.tokenUsages.keys().next().value);
}

function threadTokenDisplay(threadId, thread = agent.threads.find(thread => thread.threadId === threadId)) {
  const current = agent.tokenUsages.get(threadId), cached = agent.costEstimates.get(threadId);
  const key = JSON.stringify([threadId, current?.generation, current?.itemCount, current?.usage]);
  const summary = cached?.key === key ? cached.tokenUsageSummary : null;
  // A partial page cannot prove that a parent has no descendants. Until its
  // server summary arrives, never present the parent's own usage as the total.
  const needsSummary = thread?.forkedFromId || (thread?.hasSubagents ?? agent.threads.some(child => child.parentThreadId === threadId));
  return { usage: summary?.total ?? (needsSummary ? null : current?.usage), summary, pending: Boolean(needsSummary && !summary) };
}

function renderConversationTokenUsage(threadId) {
  const { usage, summary, pending } = threadTokenDisplay(threadId);
  const target = $("#conversationTokenUsageFacts");
  const key = JSON.stringify([threadId, usage, summary, pending]);
  if (target._miraUsageKey === key) return;
  target._miraUsageKey = key;
  navigationFacts(target, [
    [summary?.includesSubagents ? "合计输入 Token（含缓存）" : "累计输入 Token（含缓存）", pending ? "统计中…" : tokenCount(usage?.inputTokens)],
    ["其中缓存输入 Token", tokenCount(usage?.cachedInputTokens)],
    [summary?.includesSubagents ? "合计输出 Token" : "累计输出 Token", tokenCount(usage?.outputTokens)],
  ]);
  const components = $("#conversationTokenUsageComponents");
  components.hidden = !summary?.includesSubagents || !summary?.subagents;
  if (summary?.includesSubagents && summary.subagents) navigationFacts(components, [
    ["自身用量", `输入 ${tokenCount(summary.self.inputTokens)} · 缓存 ${tokenCount(summary.self.cachedInputTokens)} · 输出 ${tokenCount(summary.self.outputTokens)}`],
    [`子 Agent 用量（含下级，共 ${summary.subagentCount} 个）`, `输入 ${tokenCount(summary.subagents.inputTokens)} · 缓存 ${tokenCount(summary.subagents.cachedInputTokens)} · 输出 ${tokenCount(summary.subagents.outputTokens)}`],
  ]);
  $("#conversationTokenUsageNote").textContent = [
    pending ? "正在汇总会话用量…" : "",
    summary?.includesSubagents ? "包含自身及全部子 Agent，含已归档会话；复制的历史不重复计入。" : "",
    summary?.scope === "fork" ? "仅统计分支创建后新增的用量。" : "",
    usage?.status === "partial" ? "部分用量缺失，显示已统计部分。" : "",
    usage?.status === "unavailable" ? "缺少可确认的用量，暂无法统计。" : "",
  ].filter(Boolean).join(" ");
}

function acceptThreadActivity(thread, checkedAt = Date.now()) {
  acceptThreadTokenUsage(thread, checkedAt);
  if (thread.engine === "claude" || (thread.engine === "antigravity" && Object.hasOwn(thread, "costEstimate"))) rememberThreadCost(thread);
  if (thread.readState) acceptThreadReadState(thread.threadId, thread.readState);
  const incoming = thread.activity;
  if (!incoming) return;
  const previous = agent.persistedActivity.get(thread.threadId);
  if (previous && (incoming.generation < previous.generation ||
    (incoming.generation === previous.generation && (incoming.itemCount < previous.itemCount ||
      (incoming.itemCount === previous.itemCount && checkedAt < previous.checkedAt))))) return;
  agent.persistedActivity.set(thread.threadId, { ...incoming, checkedAt });
  const rowLabel = $("#agentThreadList").querySelector(`[data-thread-activity="${thread.threadId}"]`);
  if (rowLabel && thread.updatedAt) rowLabel.dataset.updatedAt = thread.updatedAt;
  const projection = agent.threads.find(item => item.threadId === thread.threadId);
  if (projection && Object.hasOwn(thread, "model")) projection.model = thread.model;
  const current = threadActivity(thread.threadId);
  if ((current.state === "running" || isNativeEngine(thread.engine) && current.state === "unknown") && current.turnId) {
    // A reload discards the page-local turn map, while PostgreSQL still knows
    // that this turn is running. Rehydrate it from the canonical projection so
    // the composer cannot offer another send in place of the stop control.
    const previousTurnId = agent.activeTurns.get(thread.threadId);
    if (previousTurnId && previousTurnId !== current.turnId) agent.turnThreads.delete(previousTurnId);
    agent.activeTurns.set(thread.threadId, current.turnId);
    agent.turnThreads.set(current.turnId, thread.threadId);
  } else if (["idle", "interrupted", "failed"].includes(current.state) && current.turnId &&
    agent.activeTurns.has(thread.threadId) && (!agent.activeTurns.get(thread.threadId) ||
      agent.activeTurns.get(thread.threadId) === current.turnId)) {
    // The open Claude conversation ends its turn from the events read, so the
    // composer never unlocks before the final records are shown.
    if (thread.engine === "claude" && thread.threadId === agent.threadId && !projection?.subpath && document.body.dataset.view === "agentView") {
      clearTimeout(claudePollTimer);
      void loadClaudeTranscript(thread.threadId, { poll: true }).catch(() => {});
      return;
    }
    agent.activeTurns.delete(thread.threadId);
    agent.turnThreads.delete(current.turnId);
    agent.turnTimings.set(current.turnId, { ...agent.turnTimings.get(current.turnId), completedAt: Date.now() });
  }
}

function renderThreadStates() {
  const threadsById = new Map(agent.threads.map(thread => [thread.threadId, thread]));
  for (const label of $("#agentThreadList").querySelectorAll("[data-thread-activity]")) {
    const id = label.dataset.threadActivity;
    const activity = threadActivity(id);
    const read = agent.readStates.get(id);
    const unread = Boolean(read && read.latestItemSeq > read.readItemCount);
    const row = label.closest(".agent-thread-row");
    const waiting = activity.state === "idle" && collaboration.waiting.has(id);
    row.dataset.state = activity.state;
    row.dataset.collaborating = String(waiting);
    row.dataset.unread = String(unread);
    const stateLabel = activity.state === "running" ? `进行中${unread ? " · 有新内容" : ""}`
      : activity.state === "failed" ? `执行失败${unread ? " · 未读" : ""}`
      : activity.state === "interrupted" ? `已中断${unread ? " · 未读" : ""}`
      : activity.state === "unknown" ? `状态待确认${unread ? " · 未读" : ""}`
      : unread ? `${activity.turnId && !waiting ? "已完成" : "有更新"} · 未读` : "";
    const thread = threadsById.get(id);
    if (thread?.engine === "antigravity") {
      // Transcript polling may have merged the new title before the next list refresh.
      const button = row.querySelector("button[data-thread-id]");
      const title = thread.title || "未命名会话";
      if (button && button.title !== title) {
        button.title = title;
        button.querySelector("strong").textContent = title;
      }
    }
    if (label.dataset.updatedAt) label.dataset.recency = threadTitleStatus(thread) || `${label.dataset.subagent === "true" ? "子对话 · " : ""}${threadTimestamp(label.dataset.updatedAt)}`;
    label.textContent = stateLabel || label.dataset.recency || "";
    label.dataset.state = activity.state;
    label.title = waiting ? "协作仍在进行" : activity.state === "idle" ? label.textContent : activityLabel(activity, id);
    const { usage, summary } = threadTokenDisplay(id, threadsById.get(id));
    const usageLabel = row.querySelector("[data-thread-token-usage]");
    if (usageLabel) {
      const compact = compactTokenUsage(usage), title = tokenUsageTitle(usage, summary);
      if (usageLabel.textContent !== compact) usageLabel.textContent = compact;
      usageLabel.dataset.compact = compact ? `${compactTokenCount(usage.inputTokens)}↑ ${compactTokenCount(usage.outputTokens)}↓${usage.status === "partial" ? "*" : ""}` : "";
      usageLabel.hidden = !compact;
      if (usageLabel.title !== title) usageLabel.title = title;
    }
    const price = row.querySelector("[data-thread-cost]");
    const entry = agent.costEstimates.get(id);
    const sameGeneration = Boolean(entry && entry.generation === agent.tokenUsages.get(id)?.generation);
    if (price) {
      price.hidden = !sameGeneration;
      if (sameGeneration) {
        price.textContent = `· ${compactCost(entry.estimate)}`;
        price.title = entry.estimate.amount == null ? "缺少模型、用量或价格，暂无法估算"
          : `${entry.estimate.status === "partial" ? "部分请求已计价（*）" : "API 估算"}：${formatEstimatedCost(entry.estimate.amount)} USD${entry.estimate.includesSubagents ? ` · 含 ${entry.estimate.subagentCount} 个子 Agent（含下级）` : ""}${entry.estimate.scope === "fork" ? " · 仅分支创建后" : ""} · Standard 公开价，非套餐扣费`;
      }
    }
  }
  for (const group of $("#agentThreadList").querySelectorAll("[data-subagent-parent]")) {
    let running = 0, unread = 0, failed = 0;
    for (const row of group.querySelectorAll("[data-thread-row]")) {
      if (row.dataset.state === "running") running++;
      if (row.dataset.state === "failed") failed++;
      if (row.dataset.unread === "true") unread++;
    }
    const status = group.querySelector(":scope > summary .thread-subagents-activity");
    status.textContent = [running && `${running} 进行中`, failed && `${failed} 失败`, unread && `${unread} 未读`].filter(Boolean).join(" · ");
    if (agent.threadPager?.enabled && status.textContent) status.textContent = `已展开：${status.textContent}`;
    status.title = agent.threadPager?.enabled ? "状态仅汇总当前展开的子 Agent；用量统计包含全部子 Agent。" : status.textContent;
  }
  if ($("#conversationDetails").open) {
    renderConversationTokenUsage($("#conversationDetails").dataset.threadId);
    void refreshConversationCost();
  }
  scheduleThreadRead();
  scheduleSidebarCosts();
  conversationBatches.renderBatchBar();
}

function rememberThreadCost(thread) {
  const previous = agent.costEstimates.get(thread.threadId);
  if (previous && (previous.generation > thread.generation || previous.generation === thread.generation && previous.itemCount > thread.itemCount)) return;
  agent.costEstimates.set(thread.threadId, { estimate: thread.costEstimate ?? {amount:null,status:"unavailable"}, generation: thread.generation, itemCount: thread.itemCount,
    tokenUsageSummary: thread.tokenUsageSummary,
    key: JSON.stringify([thread.threadId, thread.generation, thread.itemCount, thread.tokenUsage]), at: Date.now() });
  while (agent.costEstimates.size > 1000) agent.costEstimates.delete(agent.costEstimates.keys().next().value);
  clientCache.writeSnapshot("costs", [...agent.costEstimates].slice(-300));
}

const costRecheckMs = 5 * 60_000;

function scheduleSidebarCosts() {
  if (agent.costFrame || !agentThreadDrawerOpen || document.hidden || document.body.dataset.view !== "agentView") return;
  agent.costFrame = requestAnimationFrame(() => { agent.costFrame = null; loadVisibleSidebarCosts(); });
}

function loadVisibleSidebarCosts() {
  if (!agentThreadDrawerOpen || document.hidden || document.body.dataset.view !== "agentView") return;
  const bounds = $("#agentThreadList").getBoundingClientRect();
  for (const row of $("#agentThreadList").querySelectorAll("[data-thread-row]")) {
    if (agent.costRequests.size >= 2) break;
    const id = row.dataset.threadRow, usage = agent.tokenUsages.get(id);
    const cached = agent.costEstimates.get(id);
    // An estimate for the same usage snapshot stays valid; descendant usage can
    // still advance under a fixed parent history, so recheck those slowly.
    const age = Date.now() - (cached?.at ?? 0);
    if (!usage || cached && (cached.key === conversationCostKey(id) ? age < costRecheckMs : cached.generation === usage.generation && age < 30_000) ||
        agent.costRequests.has(id) || agent.costRetryAfter.get(id) > Date.now()) continue;
    if (row.closest("details:not([open])")) continue;
    const rect = row.getBoundingClientRect();
    if (!rect.height || rect.bottom <= bounds.top || rect.top >= bounds.bottom) continue;
    const job = readConversation(id, { includeCost: true, signal: AbortSignal.timeout(15_000) });
    agent.costRequests.set(id, job);
    void job.then(thread => {
      // Reject stale generations; a newer token snapshot can briefly lead history.
      const current = agent.tokenUsages.get(id);
      if (current && (current.generation > thread.generation || current.generation === thread.generation && current.itemCount > thread.itemCount)) return;
      rememberThreadCost(thread);
    }).catch(() => {
      agent.costRetryAfter.set(id, Date.now() + 30_000);
      while (agent.costRetryAfter.size > 1000) agent.costRetryAfter.delete(agent.costRetryAfter.keys().next().value);
    }).finally(() => { agent.costRequests.delete(id); renderThreadStates(); });
  }
}

function acceptThreadReadState(threadId, state) {
  if (!Number.isSafeInteger(state.generation)) return;
  const previous = agent.readStates.get(threadId);
  if (previous && previous.generation > state.generation) return;
  const same = previous?.generation === state.generation;
  agent.readStates.set(threadId, {
    generation: state.generation,
    latestItemSeq: Math.max(same ? previous.latestItemSeq : 0, state.latestItemSeq ?? 0),
    readItemCount: Math.max(same ? previous.readItemCount : 0, state.readItemCount ?? 0),
  });
}

function visibleReadPosition() {
  if (bots?.active || document.hidden || !document.hasFocus() || document.body.dataset.view !== "agentView" ||
      (!agentSidebarDocked && agentThreadDrawerOpen) ||
      agent.transcriptGap || agent.transcriptLoadingOlder || agent.transcriptThreadId !== agent.threadId) return null;
  const generation = agent.transcriptGeneration, itemCount = agent.transcriptActivityCount;
  const state = agent.readStates.get(agent.threadId);
  if (!state || state.generation !== generation || !Number.isSafeInteger(itemCount) ||
      itemCount <= state.readItemCount || state.latestItemSeq <= state.readItemCount) return null;
  // These read layout or search the page; scrolling asks only while unread.
  if (!traceNearBottom(null, 24) || document.querySelector("dialog[open]")) return null;
  return { threadId: agent.threadId, generation, itemCount };
}

function scheduleThreadRead() {
  const position = visibleReadPosition();
  if (!position) { clearTimeout(agent.readTimer); agent.readTimer = null; return; }
  if (agent.readTimer || agent.readRequest) return;
  // A foreground paint and a short dwell prevent selection alone from reading
  // unseen content. Only acknowledge the canonical snapshot actually displayed.
  agent.readTimer = setTimeout(async () => {
    agent.readTimer = null;
    const current = visibleReadPosition();
    if (!current || current.threadId !== position.threadId || current.generation !== position.generation) return;
    const native = agent.threads.find(t => t.threadId === position.threadId && isNativeEngine(t.engine));
    const operation = api(native ? `/v1/${native.engine}/sessions/${encodeURIComponent(native.sessionId)}/read`
      : `/v1/codex/threads/${encodeURIComponent(position.threadId)}/read?storeId=personal`, {
      method: "POST", body: JSON.stringify({ generation: position.generation, itemCount: position.itemCount }), signal: AbortSignal.timeout(12_000),
    });
    agent.readRequest = operation;
    try {
      const saved = await operation;
      acceptThreadReadState(position.threadId, saved);
      renderThreadStates();
    } catch { /* Keep unread until acknowledged; the next poll/focus retries. */ }
    finally { if (agent.readRequest === operation) agent.readRequest = null; }
  }, 800);
}

function scheduleThreadActivity(delay = threadActivity(agent.threadId).state === "running" ? 2_000 : 5_000) {
  clearTimeout(agent.activityTimer);
  if (document.hidden || document.body.dataset.view !== "agentView") return;
  agent.activityTimer = setTimeout(() => void refreshThreadActivity(), delay);
}

async function refreshThreadActivity() {
  void collaboration.refresh().catch(() => {});
  void collaboration.refreshActivity();
  void refreshConversationResidency();
  if (agent.activityRequest) return agent.activityRequest;
  const checkedAt = Date.now();
  const listRequest = agent.threadListRequest, archived = agent.showArchived, selectionEpoch = agent.selectionEpoch;
  const stale = () => document.body.dataset.view !== "agentView" || listRequest !== agent.threadListRequest ||
    archived !== agent.showArchived || selectionEpoch !== agent.selectionEpoch;
  const operation = (async () => {
    try {
      const pager = threadPager();
      // A failed/unfinished first page says nothing about server support.
      // Retry that small page instead of falling back to 300 cold summaries.
      if (!pager.state("roots").checkedAt) {
        await loadAgentThreads();
        return;
      }
      if (pager.enabled) void refreshThreadHeads(pager, stale);
      const signal = AbortSignal.timeout(12_000);
      let response;
      if (pager?.enabled) {
        // Poll only the current conversation and rows visible in the sidebar.
        // Head reads discover new work without replacing pagination cursors.
        const ids = new Set(agent.threadId ? [agent.threadId] : []);
        const bounds = $("#agentThreadList").getBoundingClientRect();
        if (agentThreadDrawerOpen) for (const row of $("#agentThreadList").querySelectorAll("[data-thread-row]")) {
          if (ids.size >= 100) break;
          if (row.closest("details:not([open])")) continue;
          const rect = row.getBoundingClientRect();
          if (rect.height && rect.bottom > bounds.top && rect.top < bounds.bottom) ids.add(row.dataset.threadRow);
        }
        const query = new URLSearchParams({ storeId: "personal", view: "refresh", limit: "100", archived: archived ? "1" : "0" });
        for (const id of ids) if (!isNativeEngine(engineOf(id))) query.append("id", id);
        response = await api(`/v1/codex/threads?${query}`, { signal });
        if (stale()) return;

      } else response = await api(`/v1/codex/threads?storeId=personal&limit=300&archived=${archived ? 1 : 0}`, { signal });
      if (stale()) return;
      const rows = response.data ?? [];
      const selected = agent.threadId;
      if (selected && !rows.some(thread => thread.threadId === selected)) {
        rows.push(await readConversation(selected, { signal }));
      }
      if (stale()) return;
      agent.activityCheckedAt = Date.now();
      for (const thread of rows) acceptThreadActivity(thread, checkedAt);
      // New subagents appear while their parent is still running. Ordinary
      // activity polls keep existing rows, focus and menus in place.
      if (mergeAgentThreadSummaries(rows, response.removed)) renderAgentThreads();
      const current = rows.find(thread => thread.threadId === agent.threadId);
      if (pager?.enabled) void refreshThreadHeads(pager, stale);
      // A read-only window may have no App Server subscription (including CLI
      // threads on another Node). Follow the canonical history in every window.
      // Avoid interrupting older-page loads or resetting a reader's position.
      if (current && !isNativeEngine(current.engine) && Number.isSafeInteger(current.itemCount) && !agent.transcriptLoadingOlder &&
          (agent.transcriptGap || agent.transcriptGeneration !== current.generation || agent.transcriptActivityCount !== current.itemCount)) {
        // Windows without an App Server subscription learn of new records here.
        conversationTimeline.notify();
        await syncPersistedTranscript(current.threadId, signal);
      }
    } catch { /* Keep the last known state; stale running states become unknown. */ }
    finally {
      syncActiveTurnUi();
      scheduleThreadActivity();
    }
  })();
  agent.activityRequest = operation;
  try { await operation; }
  finally { if (agent.activityRequest === operation) agent.activityRequest = null; }
}

async function refreshThreadHeads(pager, stale) {
  if (pager.refreshing) return;
  pager.refreshing = true;
  try {
    if (Date.now() - pager.state("roots").checkedAt >= 10_000) await pager.load("roots", "", true);
    if (stale()) return;
    const expanded = [...$("#agentThreadList").querySelectorAll("details[data-subagent-parent][open]")]
      .filter(group => !group.parentElement.closest("details:not([open])"))
      .map(group => group.dataset.subagentParent)
      .sort((a, b) => pager.state("children", a).checkedAt - pager.state("children", b).checkedAt);
    if (agentThreadDrawerOpen) for (const id of expanded.slice(0, 2)) {
      if (Date.now() - pager.state("children", id).checkedAt >= 10_000) await pager.load("children", id, true).catch(() => {});
      if (stale()) return;
    }
  } catch { /* Navigation retries independently of the active transcript. */ }
  finally { pager.refreshing = false; }
}

function observeTurnActivity(method, params) {
  const turnId = params.turn?.id ?? params.turnId;
  if (!turnId) return;
  if (method === "turn/completed") { agent.turnActivity.delete(turnId); return; }
  if (agent.turnTimings.get(turnId)?.completedAt) return;
  const phase = turnActivityPhase(method, params);
  if (phase) agent.turnActivity.set(turnId, phase);
  if (phase === "failed") {
    recordLiveActivity(notificationThreadId(params), turnId, "failed");
    renderThreadStates();
  }
}

function updateReplyProgress(entry, values) {
  replyProgress.update(entry, values);
  renderReplyProgress();
}
const nodeFileChunkBytes = 4 * 1024 * 1024;

const imageSessionChannel = typeof BroadcastChannel === "function" ? new BroadcastChannel("mira.images.session") : null;
imageSessionChannel?.addEventListener("message", () => { void clearHistoryImages(false); });

function clearHistoryImages(notify = true) {
  if (notify && historyImages.session) imageSessionChannel?.postMessage("clear");
  traceImages.clear();
  conversationBatches.compareImages?.clear();
  if (agent.fileObjectUrl) {
    $("#nodeFileDialog").close();
    resetNodeFileDialog();
  }
  return historyImages.clear();
}

async function acceptAdminSession(token) {
  if (token === csrfToken && historyImages.session) return;
  csrfToken = token;
  await historyImages.authenticate(token);
}

function isAdminSessionExpired(error) {
  return error.status === 401 && error.code === "authentication_required";
}

async function refreshAdminCsrf() {
  if (!csrfRefreshPromise) {
    csrfRefreshPromise = (async () => {
      const response = await miraFetch("/v1/admin/session", { credentials: "same-origin" });
      let body = {};
      try { body = await response.json(); } catch { /* empty response */ }
      if (!response.ok || typeof body.csrfToken !== "string") {
        const error = new Error(body.error ?? "暂时无法验证登录状态，请稍后重试");
        error.status = response.status;
        error.code = body.code;
        if (isAdminSessionExpired(error)) void clearHistoryImages();
        throw error;
      }
      await acceptAdminSession(body.csrfToken);
      return csrfToken;
    })().finally(() => { csrfRefreshPromise = null; });
  }
  return csrfRefreshPromise;
}

async function api(path, options = {}, retryCsrf = true) {
  const headers = { ...(options.body ? { "content-type": "application/json" } : {}), ...(options.headers ?? {}) };
  const mutation = !["GET", "HEAD"].includes(options.method ?? "GET");
  if (csrfToken && mutation) headers["x-mira-csrf"] = csrfToken;
  const response = await miraFetch(path, { credentials: "same-origin", ...options, headers });
  let body = {};
  try { body = await response.json(); } catch { /* empty response */ }
  if (!response.ok && response.status === 403 && body.code === "invalid_csrf" && mutation && retryCsrf) {
    await refreshAdminCsrf();
    return api(path, options, false);
  }
  if (!response.ok) {
    const error = new Error(body.error ?? `HTTP ${response.status}`);
    error.status = response.status;
    error.code = body.code;
    if (isAdminSessionExpired(error)) void clearHistoryImages();
    error.current = body.current;
    throw error;
  }
  return body;
}

function element(tag, className, text) {
  const value = document.createElement(tag);
  if (className) value.className = className;
  if (text !== undefined) value.textContent = String(text);
  return value;
}

function clear(value) {
  value.replaceChildren();
  return value;
}

function show(view, botPage = false) {
  if (!botPage) bots?.leave();
  if (view !== "workspaceView" && document.body.dataset.view === "workspaceView") clearPreview();
  if (view !== "agentView") clearTimeout(claudePollTimer);
  closeSidebarPopovers();
  if (view !== "agentView") $("#conversationDetails").close();
  for (const id of ["loginView", "setupView", "connectionView", "dashboardView", "workspaceView", "agentView", "runtimeView"]) {
    $("#" + id).classList.toggle("hidden", id !== view);
  }
  const authenticated = ["dashboardView", "workspaceView", "agentView", "runtimeView"].includes(view);
  completionNotifications?.setAuthenticated(authenticated);
  bots?.setVisible(view === "agentView", authenticated, botPage);
  if (!authenticated) accountSidebar.clear();
  $("#logoutButton").classList.toggle("hidden", !authenticated);
  $("#globalNav").classList.toggle("hidden", !authenticated);
  $("#globalNodes").classList.toggle("active", ["dashboardView", "workspaceView"].includes(view));
  $("#globalNodes").setAttribute("aria-current", ["dashboardView", "workspaceView"].includes(view) ? "page" : "false");
  $("#globalAgent").classList.toggle("active", view === "agentView");
  $("#globalAgent").setAttribute("aria-current", view === "agentView" ? "page" : "false");
  $("#globalRuntime").classList.toggle("active", view === "runtimeView");
  $("#globalRuntime").setAttribute("aria-current", view === "runtimeView" ? "page" : "false");
  document.body.dataset.view = view;
  scheduleThreadActivity();
  document.title = view === "agentView" ? `${$("#conversationTitle").textContent} · Mira` : "Mira";
  if (view === "agentView") {
    setAgentThreadDrawer(agentThreadDrawerOpen, { focus: false });
    if (!botPage && agent.threadId && isNativeEngine(engineOf(agent.threadId))) void loadClaudeTranscript(agent.threadId, { poll: true }).catch(() => {});
  }
  else if (!agentSidebarDocked) setAgentThreadDrawer(false);
  syncAccountSidebar();
  scheduleThreadRead();
}

function syncSidebarLayout({ selected = false } = {}) {
  const docked = sidebarShouldDock();
  let open = agentThreadDrawerOpen;
  if (selected) open = true;
  else if (docked !== agentSidebarDocked) open = docked && agentSidebarDockedOpen;
  if (docked !== agentSidebarDocked) resetSidebarResize();
  agentSidebarDocked = docked;
  $(".chat-shell").classList.toggle("sidebar-docked", docked);
  for (const button of document.querySelectorAll("[data-sidebar-layout]")) {
    button.setAttribute("aria-checked", String(button.dataset.sidebarLayout === agentSidebarLayout));
  }
  $("#agentSidebarLayoutNotice").hidden = agentSidebarLayout !== "docked" || docked;
  setAgentThreadDrawer(open, { focus: selected });
}

function setAgentThreadDrawer(open, { focus = true } = {}) {
  const drawer = $("#agentThreadDrawer");
  const backdrop = $("#agentThreadDrawerBackdrop");
  const toggle = $("#agentThreadDrawerToggle");
  if (!drawer || !backdrop || !toggle) return;
  resetAgentDrawerDrag();
  if (open && !agentThreadDrawerOpen && !agentSidebarDocked) $("#conversationInput").blur();
  if (!open) closeSidebarPopovers();
  agentThreadDrawerOpen = open;
  if (agentSidebarDocked) agentSidebarDockedOpen = open;
  syncAccountSidebar();
  drawer.closest(".chat-shell").classList.toggle("sidebar-open", open);
  drawer.classList.toggle("open", open);
  drawer.toggleAttribute("inert", !open);
  drawer.setAttribute("aria-hidden", String(!open));
  const overlay = open && !agentSidebarDocked;
  backdrop.classList.toggle("open", overlay);
  backdrop.tabIndex = overlay ? 0 : -1;
  toggle.setAttribute("aria-expanded", String(open));
  toggle.setAttribute("aria-label", open ? "关闭会话侧边栏" : "打开会话侧边栏");
  if (open && focus) $("#agentNavMenuToggle").focus({ preventScroll: true });
  else if (!open && document.body.dataset.view === "agentView" && document.activeElement && drawer.contains(document.activeElement)) {
    toggle.focus({ preventScroll: true });
  }
  scheduleThreadRead();
  if (open) scheduleSidebarCosts();
}

function installSidebarResize() {
  const handle = $("#agentSidebarResize"), shell = $(".chat-shell");
  let desired = 300, drag = null;
  try { const saved = localStorage.getItem("mira.sidebar.width"); if (saved !== null && Number.isFinite(Number(saved))) desired = Number(saved); } catch { /* optional preference */ }
  const apply = (width = desired) => {
    const max = Math.max(240, Math.min(480, innerWidth - 480));
    const actual = Math.round(Math.max(240, Math.min(max, width)));
    shell.style.setProperty("--sidebar-width", `${actual}px`);
    handle.setAttribute("aria-valuenow", String(actual));
    handle.setAttribute("aria-valuemax", String(max));
    return actual;
  };
  const save = width => { desired = apply(width); try { localStorage.setItem("mira.sidebar.width", String(desired)); } catch { /* optional preference */ } };
  handle.addEventListener("pointerdown", event => {
    if (event.button !== 0 || !agentSidebarDocked) return;
    event.preventDefault(); handle.focus(); handle.setPointerCapture(event.pointerId);
    drag = { id: event.pointerId, x: event.clientX, width: $("#agentThreadDrawer").getBoundingClientRect().width };
    shell.classList.add("sidebar-resizing");
  });
  handle.addEventListener("pointermove", event => { if (drag?.id === event.pointerId) apply(drag.width + event.clientX - drag.x); });
  const finish = event => {
    if (drag?.id !== event.pointerId) return;
    if (event.type === "pointerup") save(Number(handle.getAttribute("aria-valuenow"))); else apply();
    drag = null; shell.classList.remove("sidebar-resizing");
    if (handle.hasPointerCapture(event.pointerId)) handle.releasePointerCapture(event.pointerId);
    scheduleSidebarCosts();
  };
  for (const name of ["pointerup", "pointercancel", "lostpointercapture"]) handle.addEventListener(name, finish);
  resetSidebarResize = () => { if (drag) finish({ pointerId: drag.id, type: "pointercancel" }); };
  handle.addEventListener("keydown", event => {
    if (!agentSidebarDocked) return;
    const step = event.shiftKey ? 50 : 10;
    const width = Number(handle.getAttribute("aria-valuenow"));
    const next = { ArrowLeft: width - step, ArrowRight: width + step, Home: 240, End: 480 }[event.key];
    if (next !== undefined) { event.preventDefault(); save(next); scheduleSidebarCosts(); }
  });
  window.addEventListener("resize", () => { resetSidebarResize(); apply(); });
  apply();
}


function closeAgentThreadDrawerIfOverlaid() {
  if (!agentSidebarDocked) setAgentThreadDrawer(false);
}

function installAgentDrawerSwipe() {
  const surface = $(".chat-shell");
  const drawer = $("#agentThreadDrawer");
  const backdrop = $("#agentThreadDrawerBackdrop");
  let gesture = null;
  let suppressClickUntil = 0;
  const enabled = () => document.body.dataset.view === "agentView" && !agentSidebarDocked &&
    (window.visualViewport?.scale ?? 1) <= 1.05;
  const selectedText = () => window.getSelection()?.type === "Range";
  resetAgentDrawerDrag = () => {
    const previous = gesture;
    gesture = null;
    if (previous?.source === "pointer" && surface.hasPointerCapture(previous.id)) surface.releasePointerCapture(previous.id);
    surface.classList.remove("drawer-dragging");
    drawer.style.removeProperty("transform");
    backdrop.style.removeProperty("opacity");
  };
  const move = (touch, time) => {
    const dx = touch.clientX - gesture.x;
    gesture.position = Math.max(0, Math.min(gesture.width, (gesture.open ? gesture.width : 0) + dx));
    if (gesture.samples.at(-1).x !== touch.clientX) {
      gesture.samples.push({ x: touch.clientX, time });
      while (gesture.samples.length > 2 && gesture.samples[1].time < time - 100) gesture.samples.shift();
    }
    drawer.style.transform = `translate3d(${gesture.position - gesture.width}px, 0, 0)`;
    backdrop.style.opacity = String(gesture.position / gesture.width);
  };
  const start = (target, point, time, source) => {
    if (!enabled() || source === "touch" && selectedText() ||
        document.querySelector("dialog[open], [popover]:popover-open")) return;
    if (!target || target.closest("input, textarea, select, [role=slider], [contenteditable]:not([contenteditable=false]), video, audio, canvas")) return;
    // Links, images and tool summaries can be dragged; taps and long presses still
    // belong to those controls. Editable content and horizontal scrollers keep their gestures.
    for (let node = target; node && node !== surface; node = node.parentElement) {
      if (node.scrollWidth > node.clientWidth + 2 && /^(auto|scroll)$/.test(getComputedStyle(node).overflowX)) return;
    }
    gesture = {
      id: point.identifier, source, x: point.clientX, y: point.clientY, startedAt: time,
      open: agentThreadDrawerOpen, width: drawer.getBoundingClientRect().width,
      horizontal: false, samples: [{ x: point.clientX, time }],
    };
  };
  const update = (point, event) => {
    if (!enabled() || gesture.source === "touch" && (selectedText() || !event.cancelable)) { resetAgentDrawerDrag(); return; }
    const dx = point.clientX - gesture.x, dy = Math.abs(point.clientY - gesture.y);
    if (!gesture.horizontal) {
      // Lock the intended axis early, before native scrolling claims the gesture.
      // Once dragging, slow movement and pauses do not cancel the user's progress.
      if (event.timeStamp - gesture.startedAt > 450 || dy > 8 && dy >= Math.abs(dx) ||
          (gesture.open ? dx > 8 : dx < -8)) { resetAgentDrawerDrag(); return; }
      if (Math.abs(dx) < 8 || Math.abs(dx) < dy * 1.15) return;
      gesture.horizontal = true;
      // Dismissing the phone keyboard can leave the composer focused. Release
      // it once the drawer owns the gesture, before it can reopen the keyboard.
      if (!gesture.open) $("#conversationInput").blur();
      surface.classList.add("drawer-dragging");
      if (gesture.source === "pointer") surface.setPointerCapture(gesture.id);
    }
    if (event.cancelable) event.preventDefault();
    move(point, event.timeStamp);
  };
  const finish = (point, event) => {
    if (!gesture?.horizontal) { resetAgentDrawerDrag(); return; }
    if (!enabled() || gesture.source === "touch" && selectedText()) { resetAgentDrawerDrag(); return; }
    if (event.cancelable) event.preventDefault();
    move(point, event.timeStamp);
    const first = gesture.samples[0];
    const last = gesture.samples.at(-1);
    const elapsed = last.time - first.time;
    const velocity = elapsed > 0 && event.timeStamp - last.time < 100 ? (last.x - first.x) / elapsed : 0;
    const distance = point.clientX - gesture.x;
    const open = Math.abs(distance) >= 32 && Math.abs(velocity) >= 0.45
      ? velocity > 0 : gesture.position >= gesture.width * (gesture.open ? 0.6 : 0.4);
    suppressClickUntil = performance.now() + 400;
    // Flush the last dragged position before letting CSS settle to its endpoint.
    drawer.getBoundingClientRect();
    setAgentThreadDrawer(open, { focus: false });
  };
  // The expanded drawer and its backdrop reserve horizontal gestures with
  // touch-action. Pointer capture keeps a closing drag attached as rows move
  // underneath the finger, while vertical list scrolling stays browser-native.
  const pointerPoint = event => ({ identifier: event.pointerId, clientX: event.clientX, clientY: event.clientY });
  surface.addEventListener("pointerdown", event => {
    if (!agentThreadDrawerOpen || event.pointerType !== "touch") return;
    resetAgentDrawerDrag();
    suppressClickUntil = 0;
    if (event.isPrimary) start(event.target, pointerPoint(event), event.timeStamp, "pointer");
  });
  surface.addEventListener("pointermove", event => {
    if (gesture?.source === "pointer" && gesture.id === event.pointerId) update(pointerPoint(event), event);
  });
  surface.addEventListener("pointerup", event => {
    if (gesture?.source === "pointer" && gesture.id === event.pointerId) finish(pointerPoint(event), event);
  });
  for (const type of ["pointercancel", "lostpointercapture"]) surface.addEventListener(type, event => {
    // Taking capture from a row releases its implicit capture first.
    if (type === "lostpointercapture" && event.target !== surface) return;
    if (gesture?.source === "pointer" && gesture.id === event.pointerId) resetAgentDrawerDrag();
  });
  surface.addEventListener("touchstart", event => {
    if (agentThreadDrawerOpen || gesture?.source === "pointer") return;
    resetAgentDrawerDrag();
    suppressClickUntil = 0;
    if (event.touches.length !== 1) return;
    const target = event.target instanceof Element ? event.target : event.target.parentElement;
    start(target, event.touches[0], event.timeStamp, "touch");
  }, { passive: true });
  surface.addEventListener("touchmove", event => {
    if (gesture?.source === "pointer") {
      if (gesture.horizontal && event.cancelable) event.preventDefault();
      return;
    }
    if (gesture?.source !== "touch") return;
    const point = [...event.touches].find(touch => touch.identifier === gesture.id);
    if (!point || event.touches.length !== 1) { resetAgentDrawerDrag(); return; }
    update(point, event);
  }, { passive: false });
  surface.addEventListener("touchend", event => {
    if (gesture?.source !== "touch") return;
    const point = [...event.changedTouches].find(touch => touch.identifier === gesture.id);
    if (!point || event.touches.length) { resetAgentDrawerDrag(); return; }
    finish(point, event);
  }, { passive: false });
  surface.addEventListener("touchcancel", () => {
    if (gesture?.source === "touch") resetAgentDrawerDrag();
  }, { passive: true });
  surface.addEventListener("click", event => {
    if (event.detail && performance.now() < suppressClickUntil) {
      event.preventDefault();
      event.stopImmediatePropagation();
    }
  }, { capture: true });
  window.addEventListener("resize", resetAgentDrawerDrag);
  document.addEventListener("visibilitychange", () => { if (document.hidden) resetAgentDrawerDrag(); });
}

function toast(message) {
  $("#toast").textContent = message;
  $("#toast").classList.remove("hidden");
  setTimeout(() => $("#toast").classList.add("hidden"), 2800);
}

function when(value) {
  return value ? new Intl.DateTimeFormat("zh-CN", { dateStyle: "short", timeStyle: "medium" }).format(new Date(value)) : "—";
}

function formatBytes(value) {
  const amount = Number(value);
  if (!Number.isFinite(amount) || amount < 0) return "—";
  if (amount < 1024) return `${amount} B`;
  const units = ["KiB", "MiB", "GiB", "TiB"];
  let scaled = amount / 1024;
  let unit = units[0];
  for (let index = 1; index < units.length && scaled >= 1024; index += 1) {
    scaled /= 1024;
    unit = units[index];
  }
  return `${scaled >= 10 ? scaled.toFixed(0) : scaled.toFixed(1)} ${unit}`;
}

function formatUptime(seconds) {
  const value = Math.max(0, Number(seconds) || 0);
  const days = Math.floor(value / 86400);
  const hours = Math.floor((value % 86400) / 3600);
  const minutes = Math.floor((value % 3600) / 60);
  if (days) return `${days} 天 ${hours} 小时`;
  if (hours) return `${hours} 小时 ${minutes} 分`;
  return `${minutes} 分钟`;
}

function capabilityEnabled(node, name) {
  return node?.capabilities?.[name] === true;
}

function nodeUserName(node) {
  return node?.displayName?.trim() || node?.hostname || "未命名设备";
}

function nodeIdentitySuffix(node) {
  const aliases = Array.isArray(node?.aliases) && node.aliases.length ? ` · ${node.aliases.join(", ")}` : "";
  return `${node?.nodeKey ?? "—"}${aliases}`;
}

function actionButton(label, action, id, className) {
  const button = element("button", className, label);
  button.type = "button";
  button.dataset.action = action;
  button.dataset.id = id;
  return button;
}

function renderEnrollments(items) {
  const list = clear($("#enrollmentList"));
  if (!items.length) {
    list.append(element("div", "empty", "目前没有待审批的设备"));
    return;
  }
  for (const item of items) {
    const article = element("article", "enrollment");
    const identity = element("div");
    identity.append(element("div", "title", item.hostname), element("div", "sub", item.nodeKey));
    const code = element("div");
    code.append(element("div", "sub", "验证码"), element("div", "code", item.verificationCode));
    const platform = element("div");
    platform.append(element("div", "sub", "平台"), element("div", "", `${item.platform ?? "—"} · ${item.architecture ?? "—"}`));
    const source = element("div");
    source.append(element("div", "sub", "来源 / 到期"), element("div", "", item.requestedFrom ?? "未知"), element("div", "sub", when(item.expiresAt)));
    const actions = element("div", "actions");
    actions.append(actionButton("批准", "approve", item.enrollmentId, "approve"), actionButton("拒绝", "reject", item.enrollmentId, "danger"));
    article.append(identity, code, platform, source, actions);
    list.append(article);
  }
}


function renderNodes(nodes) {
  const grid = clear($("#nodeGrid"));
  if (!nodes.length) {
    grid.append(element("div", "empty", "还没有已知设备。启动 mira node-worker 来提交第一台设备。"));
    return;
  }
  for (const node of nodes) {
    const card = element("article", "node-card");
    const top = element("div", "node-top");
    const identity = element("div");
    identity.append(element("div", "title", nodeUserName(node)), element("div", "sub", `${nodeIdentitySuffix(node)} · ${node.nodeId}`));
    top.append(identity, element("span", `badge ${node.status ?? "offline"}`, node.status ?? "offline"));

    const metadata = element("div", "node-meta");
    for (const [label, value] of [["系统", `${node.platform ?? "—"} / ${node.architecture ?? "—"}`], ["Node", node.nodeVersion ?? "—"], ["最后在线", when(node.lastSeenAt)]]) {
      const cell = element("div");
      cell.append(element("small", "", label), element("span", "", value));
      metadata.append(cell);
    }
    const capabilities = element("div", "capabilities");
    const enabled = Object.entries(node.capabilities ?? {}).filter(([, value]) => value === true).map(([name]) => name);
    for (const name of enabled.length ? enabled : ["未上报能力"]) capabilities.append(element("span", "", name));

    const userMetadata = element("div", "node-user-metadata");
    for (const alias of node.aliases ?? []) userMetadata.append(element("span", "node-alias", alias));
    for (const [key, value] of Object.entries(node.labels ?? {}).sort(([left], [right]) => left.localeCompare(right))) {
      userMetadata.append(element("span", "node-label", `${key}=${value}`));
    }

    const actions = element("div", "node-actions");
    actions.append(actionButton("编辑名称与标签", "metadata", node.nodeId, "secondary"));
    if (node.approvalStatus === "approved") {
      actions.append(actionButton("打开工作台", "workspace", node.nodeId, "approve"));
      if (node.capabilities?.appServer === true) {
        const refreshModels = actionButton("刷新模型", "refresh-models", node.nodeId, "secondary");
        refreshModels.disabled = node.status !== "online";
        refreshModels.title = node.status === "online" ? "刷新此节点的 Codex 模型目录" : "节点离线，无法刷新模型";
        const accountCount = [...(node.codexAccounts ?? []), ...(node.claudeAccounts ?? []), ...(node.antigravityAccounts ?? [])].filter(a => !a.deletedAt).length;
        actions.append(refreshModels, actionButton(`账号 (${node.codexAccounts ? accountCount : 1})`, "accounts", node.nodeId, "secondary"));
      }
      actions.append(actionButton("撤销设备", "revoke", node.nodeId, "danger"));
    }
    card.append(top, metadata, capabilities, userMetadata, actions);
    grid.append(card);
  }
}

function renderAudit(events) {
  const rows = clear($("#auditRows"));
  for (const event of events) {
    const row = document.createElement("tr");
    const values = [when(event.createdAt), event.action, event.clientType ?? event.actorType ?? "system", event.targetNodeId ?? event.metadata?.nodeKey ?? "—"];
    for (const value of values) row.append(element("td", "", value));
    row.append(element("td", event.success ? "result-ok" : "result-fail", event.success ? "成功" : event.errorCode ?? "失败"));
    rows.append(row);
  }
}

const schedulesPanel = new SchedulesPanel(document.querySelector("#schedulesPanel"), api, toast);
const sitesPanel = new SitesPanel(document.querySelector("#sitesPanel"), api, toast);

async function loadDashboard() {
  const includeRevoked = $("#showRevoked").checked;
  const [enrollments, nodes, audit] = await Promise.all([
    api("/v1/admin/enrollments?status=pending"),
    api(`/v1/nodes?includeRevoked=${includeRevoked}`),
    api("/v1/admin/audit-events?limit=30"),
  ]);
  const pending = enrollments.data ?? [];
  const allNodes = nodes.data ?? [];
  dashboardNodes = new Map(allNodes.map((node) => [node.nodeId, node]));
  $("#pendingCount").textContent = pending.length;
  $("#onlineCount").textContent = allNodes.filter((node) => node.status === "online").length;
  $("#approvedCount").textContent = allNodes.filter((node) => node.approvalStatus === "approved").length;
  renderEnrollments(pending);
  renderNodes(allNodes);
  codexAccounts.setNodes(allNodes);
  renderAudit(audit.data ?? []);
  await Promise.all([sitesPanel.refresh(allNodes), schedulesPanel.refresh(allNodes)]);
}

async function refreshNodeModels(nodeId) {
  let node = await api(`/v1/nodes/${nodeId}`);
  const bindingId = nodeId === $("#agentRuntimeNode").value ? $("#agentRuntimeAccount").value : "";
  if (node.status !== "online" || node.capabilities?.appServer !== true) throw new Error("此节点当前无法读取 Codex 模型");
  dashboardNodes.set(node.nodeId, node);
  node = accountNode(node, bindingId);
  if (!node) throw new Error("所选账号已不可用");
  if (node.reportedAppServer?.status !== "running") {
    await api(`/v1/codex/runtimes/${nodeId}/start`, { method: "POST", body: JSON.stringify({ storeId: "personal", nodeAccountId: bindingId }) });
    const deadline = Date.now() + (node.capabilities?.codexRuntimeDownload ? 21 * 60_000 : 30_000);
    let lastError = "", errorSince = 0;
    while (Date.now() < deadline) {
      await new Promise(resolve => setTimeout(resolve, node.reportedAppServer?.runtimePreparing ? 2_000 : 500));
      node = await api(`/v1/nodes/${nodeId}`);
      dashboardNodes.set(node.nodeId, node);
  node = accountNode(node, bindingId);
  if (!node) throw new Error("所选账号已不可用");
      if (node.reportedAppServer?.status === "running") break;
      const currentError = node.reportedAppServer?.runtimePreparing ? "" : node.reportedAppServer?.lastError ?? "";
      if (currentError !== lastError) { lastError = currentError; errorSince = currentError ? Date.now() : 0; }
      else if (currentError && Date.now() - errorSince > 5_000) throw new Error(currentError);
    }
    if (node.reportedAppServer?.status !== "running") throw new Error("App Server 启动超时");
  }
  const selectedHere = $("#agentRuntimeNode").value === nodeId;
  const cwd = selectedHere ? $("#conversationCwd").value.trim() : node.desiredAppServer?.defaultCwd ?? "";
  const key = JSON.stringify([nodeId, cwd, node.nodeAccountId ?? "", node.accountRevision ?? 0, node.reportedAppServer?.runtimeId ?? "", "codex"]);
  invalidateModelCatalog(nodeId);
  const composerJob = selectedHere && conversationModelKey() === key ? { key } : null;
  if (composerJob) {
    agent.modelCatalog = null;
    agent.modelCatalogError = "";
    agent.modelCatalogKey = key;
    agent.modelCatalogJob = composerJob;
    renderConversationModel();
  }
  try {
    const request = readModelCatalog(nodeId, cwd, { refresh: true, nodeAccountId: node.nodeAccountId, accountRevision: node.accountRevision, runtimeId: node.reportedAppServer?.runtimeId });
    if (composerJob) composerJob.promise = request;
    const catalog = await request;
    if (composerJob && conversationModelKey() === key && agent.modelCatalogJob === composerJob) {
      agent.modelCatalog = catalog;
      agent.modelCatalogLoadedAt = Date.now();
      agent.modelCatalogError = "";
      rememberModelCatalog(key, catalog, agent.modelCatalogLoadedAt);
    }
    toast(`${nodeUserName(node)} 的模型目录已刷新 · ${catalog.models.length} 个模型`);
  } catch (error) {
    if (composerJob && conversationModelKey() === key && agent.modelCatalogJob === composerJob) agent.modelCatalogError = error.message;
    throw error;
  } finally {
    if (agent.modelCatalogJob === composerJob) agent.modelCatalogJob = null;
    renderConversationModel();
  }
}

async function decide(id, action) {
  await api(`/v1/admin/enrollments/${id}/${action}`, { method: "POST", body: "{}" });
  toast(action === "approve" ? "设备已批准" : "申请已拒绝");
  await loadDashboard();
}

async function revoke(id) {
  if (!confirm("撤销后该设备的 HTTP 与 WebSocket 凭证会立即失效。继续吗？")) return;
  await api(`/v1/admin/nodes/${id}/revoke`, { method: "POST", body: JSON.stringify({ reason: "revoked from admin console" }) });
  toast("设备已撤销；历史和审计记录已保留");
  await loadDashboard();
}

function showNodeMetadataDialog(id) {
  const node = dashboardNodes.get(id);
  if (!node) throw new Error("找不到要编辑的设备");
  nodeMetadataTarget = { nodeId: id, expectedRevision: Number(node.metadataRevision ?? 0) };
  $("#nodeMetadataIdentity").textContent = `${node.hostname ?? "—"} · ${node.nodeKey ?? "—"}`;
  $("#nodeDisplayName").value = node.displayName ?? "";
  $("#nodeAliases").value = (node.aliases ?? []).join("\n");
  $("#nodeLabels").value = Object.entries(node.labels ?? {}).sort(([left], [right]) => left.localeCompare(right))
    .map(([key, value]) => `${key}=${value}`).join("\n");
  $("#nodeMetadataError").textContent = "";
  $("#nodeMetadataDialog").showModal();
  $("#nodeDisplayName").focus();
}

function nodeMetadataFormValue() {
  const aliases = $("#nodeAliases").value.split(/\r?\n/).map(value => value.trim()).filter(Boolean);
  const labels = {};
  for (const line of $("#nodeLabels").value.split(/\r?\n/).map(value => value.trim()).filter(Boolean)) {
    const separator = line.indexOf("=");
    if (separator <= 0 || separator === line.length - 1) throw new Error(`Label 必须使用 key=value：${line}`);
    const key = line.slice(0, separator).trim();
    if (Object.hasOwn(labels, key)) throw new Error(`Label key 重复：${key}`);
    labels[key] = line.slice(separator + 1).trim();
  }
  return {
    displayName: $("#nodeDisplayName").value.trim() || null,
    aliases,
    labels,
    expectedRevision: nodeMetadataTarget?.expectedRevision,
  };
}

async function invokeNode(nodeId, capability, params, timeoutMs = 30000, signal = undefined) {
  if (!nodeId) throw new Error("尚未选择节点");
  const response = await api(`/v1/nodes/${nodeId}/invoke`, {
    method: "POST",
    signal,
    body: JSON.stringify({ capability, params, timeoutMs }),
  });
  return response.result;
}

async function invoke(capability, params, timeoutMs = 30000) {
  if (!workspace.node) throw new Error("尚未选择节点");
  return invokeNode(workspace.node.nodeId, capability, params, timeoutMs);
}

async function callDynamicTool(tool, arguments_, timeoutMs = 30000) {
  const response = await api("/v1/dynamic-tools/call", {
    method: "POST",
    body: JSON.stringify({ tool, arguments: arguments_, timeoutMs }),
  });
  return response.result;
}

function setWorkspaceNotice(message = "", kind = "") {
  const notice = $("#workspaceNotice");
  notice.textContent = message;
  notice.className = `workspace-notice${message ? "" : " hidden"}${kind ? ` ${kind}` : ""}`;
  delete notice.dataset.source;
}

function renderProcessIdentityNotice(status) {
  const notice = $("#workspaceNotice");
  const identity = status?.processIdentity;
  if (workspace.node?.status !== "online") return;
  if (identity?.directoryGroupsDiffer === true) {
    setWorkspaceNotice("检测到 Node 当前有效组与系统目录中的用户组不一致；新建 SSH 会话和进程仍使用 Node/Supervisor 启动时的组。请在方便中断连接时重启：\nsystemd 系统服务：sudo systemctl restart mira.service\nOpenWrt：/etc/init.d/mira restart\nsystemd 用户服务：先完整注销并重新登录，再运行 systemctl --user restart mira.service\n手动运行：停止旧 Supervisor，在新登录会话中重新执行原启动命令。", "warning");
    notice.dataset.source = "identity-groups";
  } else if (notice.dataset.source === "identity-groups") {
    setWorkspaceNotice();
  }
}

function renderWorkspaceHeader() {
  const node = workspace.node;
  $("#workspaceTitle").textContent = node ? nodeUserName(node) : "设备工作台";
  $("#workspaceSubtitle").textContent = node ? `${node.nodeKey ?? "—"} · ${node.platform ?? "—"}/${node.architecture ?? "—"} · ${node.nodeId}` : "";
  $("#workspaceStatus").textContent = node?.status ?? "offline";
  $("#workspaceStatus").className = `badge ${node?.status ?? "offline"}`;
  if (node?.status !== "online") setWorkspaceNotice("此节点当前离线。文件、进程和 Shell 工具将在节点重新连接后可用。", "warning");
  else setWorkspaceNotice();
}

function renderCapabilities() {
  const target = clear($("#workspaceCapabilities"));
  const entries = Object.entries(workspace.node?.capabilities ?? {}).filter(([, value]) => value === true);
  if (!entries.length) target.append(element("span", "", "未上报能力"));
  for (const [name] of entries) target.append(element("span", "", name));
}

function dynamicToolAvailable(name) {
  if (name === "status") return true;
  if (name === "file") return capabilityEnabled(workspace.node, "files");
  if (name === "process") return capabilityEnabled(workspace.node, "processes");
  if (name === "pty") return capabilityEnabled(workspace.node, "pty");
  if (name === "screen") return capabilityEnabled(workspace.node, "screen") || capabilityEnabled(workspace.node, "input");
  return false;
}

function dynamicToolActions(tool) {
  const values = tool?.inputSchema?.properties?.action?.enum;
  return Array.isArray(values) ? values : [];
}

const debugFieldSets = {
  file: {
    roots: ["executionContext", "userSessionId"], stat: ["path", "executionContext", "userSessionId"],
    list: ["path", "executionContext", "userSessionId"], read: ["path", "offset", "length", "executionContext", "userSessionId"],
    write: ["path", "content", "encoding", "overwrite", "executionContext", "userSessionId"],
    mkdir: ["path", "executionContext", "userSessionId"],
    move: ["path", "destination", "overwrite", "executionContext", "userSessionId"],
    remove: ["path", "recursive", "executionContext", "userSessionId"],
  },
  process: {
    count: [], list: ["cursor", "system"], start: ["command", "args", "cwd", "env", "executionContext", "userSessionId"],
    poll: ["processId", "cursor"], signal: ["processId", "signal"],
  },
  pty: {
    list: ["cursor"], open: ["command", "args", "cwd", "rows", "cols"],
    write: ["sessionId", "input"], poll: ["sessionId", "cursor"],
    resize: ["sessionId", "rows", "cols"], close: ["sessionId"],
  },
  screen: {
    display: [], screenshot: [], hierarchy: [], tap: ["x", "y"],
    swipe: ["startX", "startY", "endX", "endY", "durationMs"], key: ["keyCode"], text: ["text"],
  },
  status: { list: [], get: [] },
};

const debugActionLabels = {
  status: { list: "列出全部节点", get: "读取当前节点" },
  file: { roots: "查看文件入口", stat: "查看文件信息", list: "列出目录", read: "读取文件", write: "写入文件", mkdir: "新建目录", move: "移动/改名", remove: "删除" },
  process: { count: "统计进程", list: "列出进程", start: "启动进程", poll: "读取输出", signal: "发送信号" },
  pty: { list: "列出会话", open: "打开终端", write: "发送输入", poll: "读取输出", resize: "调整窗口", close: "关闭终端" },
  screen: { display: "显示参数", screenshot: "截取屏幕", hierarchy: "界面层级", tap: "点击", swipe: "滑动", key: "按键", text: "输入文字" },
};

const debugFieldDefinitions = {
  path: { label: "路径", type: "text", placeholder: "绝对路径" },
  destination: { label: "目标路径", type: "text", placeholder: "移动后的绝对路径" },
  content: { label: "文件内容", type: "textarea", placeholder: "要写入的 UTF-8 文本或 Base64" },
  encoding: { label: "内容编码", type: "select", options: ["utf8", "base64"] },
  offset: { label: "读取偏移", type: "number", minimum: 0 },
  length: { label: "读取长度", type: "number", minimum: 1, maximum: 4194304 },
  recursive: { label: "递归删除", type: "checkbox" },
  overwrite: { label: "允许覆盖", type: "checkbox" },
  processId: { label: "Process ID", type: "text", placeholder: "先由 process.start/list 获得" },
  command: { label: "命令", type: "text", placeholder: "留空时 PTY 使用节点默认 Shell" },
  args: { label: "命令参数", type: "lines", placeholder: "每行一个参数" },
  cwd: { label: "工作目录", type: "text", placeholder: "绝对路径" },
  env: { label: "环境变量", type: "json", placeholder: "{\n  \"NAME\": \"value\"\n}" },
  executionContext: { label: "Windows 执行身份", type: "select", options: ["user", "system"] },
  userSessionId: { label: "Windows 用户会话 ID", type: "number", minimum: 0, maximum: 4294967295 },
  cursor: { label: "输出游标", type: "number", minimum: 0 },
  signal: { label: "信号", type: "select", options: ["SIGINT", "SIGTERM", "SIGKILL"] },
  system: { label: "列出系统进程", type: "checkbox" },
  sessionId: { label: "Session ID", type: "text", placeholder: "先由 pty.open/list 获得" },
  input: { label: "终端输入", type: "textarea", placeholder: "发送到 PTY 的原始输入" },
  rows: { label: "终端行数", type: "number", minimum: 1, maximum: 500 },
  cols: { label: "终端列数", type: "number", minimum: 1, maximum: 1000 },
  x: { label: "X 坐标", type: "number", minimum: 0 }, y: { label: "Y 坐标", type: "number", minimum: 0 },
  startX: { label: "起点 X", type: "number", minimum: 0 }, startY: { label: "起点 Y", type: "number", minimum: 0 },
  endX: { label: "终点 X", type: "number", minimum: 0 }, endY: { label: "终点 Y", type: "number", minimum: 0 },
  durationMs: { label: "滑动时间（ms）", type: "number", minimum: 1, maximum: 60000 },
  keyCode: { label: "Android KeyCode", type: "text", placeholder: "KEYCODE_HOME 或整数" },
  text: { label: "输入文字", type: "textarea", placeholder: "发送到当前 Android 输入焦点" },
};

function debugPath() {
  return workspace.currentPath ?? workspace.status?.allowedRoots?.[0] ?? workspace.node?.machineStatus?.allowedRoots?.[0]
    ?? (workspace.node?.platform === "windows" ? "C:\\" : "/");
}

function debugArgumentsPreset(toolName, action) {
  const nodeId = workspace.node?.nodeId;
  if (toolName === "status") return action === "list" ? { action: "list" } : { action: "get", nodeId };
  const value = { nodeId, action };
  const path = debugPath();
  if (toolName === "file" && action !== "roots") value.path = path;
  if (toolName === "file" && action === "read") Object.assign(value, { offset: 0, length: 65536 });
  if (toolName === "file" && action === "write") Object.assign(value, { path: joinPath(path, "mira-debug.txt"), content: "Mira capability debugger\n", encoding: "utf8", overwrite: false });
  if (toolName === "file" && action === "mkdir") value.path = joinPath(path, "mira-debug-directory");
  if (toolName === "file" && action === "move") value.destination = `${path}${path.endsWith("/") || path.endsWith("\\") ? "" : "/"}mira-debug-destination`;
  if (toolName === "file" && action === "remove") value.recursive = false;
  if (toolName === "process" && ["list", "poll"].includes(action)) value.cursor = 0;
  if (toolName === "process" && action === "start") Object.assign(value, workspace.node?.platform === "windows"
    ? { command: "cmd.exe", args: ["/c", "echo Mira capability debugger"], cwd: path }
    : { command: "/bin/sh", args: ["-c", "printf 'Mira capability debugger\\n'"], cwd: path });
  if (toolName === "process" && ["poll", "signal"].includes(action)) value.processId = "<processId>";
  if (toolName === "process" && action === "signal") value.signal = "SIGTERM";
  if (toolName === "pty" && ["list", "poll"].includes(action)) value.cursor = 0;
  if (toolName === "pty" && action === "open") Object.assign(value, { cwd: path, rows: 30, cols: 120 });
  if (toolName === "pty" && ["write", "poll", "resize", "close"].includes(action)) value.sessionId = "<sessionId>";
  if (toolName === "pty" && action === "write") value.input = "";
  if (toolName === "pty" && action === "resize") Object.assign(value, { rows: 30, cols: 120 });
  if (toolName === "screen" && action === "tap") Object.assign(value, { x: 0, y: 0 });
  if (toolName === "screen" && action === "swipe") Object.assign(value, { startX: 0, startY: 0, endX: 0, endY: 0, durationMs: 300 });
  if (toolName === "screen" && action === "key") value.keyCode = "KEYCODE_HOME";
  if (toolName === "screen" && action === "text") value.text = "";
  return value;
}

function debugFieldInput(name, definition, value) {
  let input;
  if (definition.type === "textarea" || definition.type === "lines" || definition.type === "json") {
    input = document.createElement("textarea");
    input.rows = definition.type === "textarea" ? 4 : 3;
    if (definition.type === "lines") input.value = Array.isArray(value) ? value.join("\n") : "";
    else if (definition.type === "json") input.value = value && typeof value === "object" ? JSON.stringify(value, null, 2) : "";
    else input.value = value ?? "";
  } else if (definition.type === "select") {
    input = document.createElement("select");
    for (const optionValue of definition.options) {
      const option = element("option", "", optionValue);
      option.value = optionValue;
      input.append(option);
    }
    input.value = value ?? definition.options[0];
  } else {
    input = document.createElement("input");
    input.type = definition.type;
    if (definition.type === "checkbox") input.checked = Boolean(value);
    else input.value = value ?? "";
  }
  input.dataset.debugParam = name;
  input.dataset.debugType = definition.type;
  if (definition.placeholder) input.placeholder = definition.placeholder;
  if (definition.minimum !== undefined) input.min = String(definition.minimum);
  if (definition.maximum !== undefined) input.max = String(definition.maximum);
  return input;
}

function renderDebugPresetFields(tool, action, preset) {
  const target = clear($("#debugPresetFields"));
  const fields = debugFieldSets[tool.name]?.[action] ?? [];
  if (!fields.length) {
    const explanation = tool.name === "status" && action === "list"
      ? "无需参数：列出 Agent 当前可发现的全部节点。"
      : `无需额外参数：将直接对 ${workspace.node ? nodeUserName(workspace.node) : "当前节点"} 执行 ${tool.name}.${action}。`;
    target.append(element("p", "debug-no-params", explanation));
    return;
  }
  for (const name of fields) {
    if ((name === "executionContext" || name === "userSessionId") && workspace.node?.platform !== "windows") continue;
    const definition = debugFieldDefinitions[name];
    if (!definition) continue;
    const label = element("label", `debug-preset-field${definition.type === "textarea" || definition.type === "lines" || definition.type === "json" ? " wide" : ""}`);
    if (definition.type === "checkbox") {
      label.classList.add("checkbox");
      label.append(debugFieldInput(name, definition, preset[name]), element("span", "", definition.label));
    } else {
      label.append(element("span", "", definition.label), debugFieldInput(name, definition, preset[name]));
    }
    target.append(label);
  }
}

function debugArgumentsFromPresetFields() {
  const tool = workspace.selectedDynamicTool;
  if (!tool) throw new Error("尚未选择工具");
  const action = document.querySelector("[data-debug-action].active")?.dataset.debugAction ?? dynamicToolActions(tool)[0];
  const result = tool.name === "status" && action === "list"
    ? { action }
    : { nodeId: workspace.node?.nodeId, action };
  for (const input of document.querySelectorAll("[data-debug-param]")) {
    const name = input.dataset.debugParam;
    const type = input.dataset.debugType;
    if (type === "checkbox") result[name] = input.checked;
    else if (type === "number") {
      if (input.value !== "") result[name] = Number(input.value);
    } else if (type === "lines") {
      result[name] = input.value.split(/\r?\n/).filter((line) => line.length > 0);
    } else if (type === "json") {
      if (input.value.trim()) {
        try { result[name] = JSON.parse(input.value); }
        catch { throw new Error(`${debugFieldDefinitions[name].label} 必须是有效 JSON`); }
      }
    } else if (name === "keyCode" && /^\d+$/.test(input.value.trim())) result[name] = Number(input.value);
    else result[name] = input.value;
  }
  return result;
}

function syncDebugJsonFromPresetFields() {
  try {
    $("#debugArguments").value = JSON.stringify(debugArgumentsFromPresetFields(), null, 2);
    $("#debugPresetFields").classList.remove("invalid");
  } catch {
    $("#debugPresetFields").classList.add("invalid");
  }
}

function renderDebugResult(result, toolName, arguments_, elapsedMs) {
  const meta = $("#debugResultMeta");
  const output = $("#debugResult");
  const image = $("#debugResultImage");
  image.classList.add("hidden");
  image.removeAttribute("src");
  let display = result;
  if (toolName === "screen" && arguments_.action === "screenshot" && result?.mimeType === "image/png" && result?.encoding === "base64" && typeof result.content === "string") {
    image.src = `data:image/png;base64,${result.content}`;
    image.classList.remove("hidden");
    display = { ...result, content: `<base64 image omitted · ${result.content.length} characters>` };
  }
  meta.textContent = `成功 · ${Math.round(elapsedMs)} ms · ${new Date().toLocaleTimeString("zh-CN")}`;
  meta.className = "debug-result-meta result-ok";
  output.textContent = JSON.stringify(display, null, 2);
}

function selectedDebugAction(tool) {
  try {
    const parsed = JSON.parse($("#debugArguments").value);
    if (typeof parsed.action === "string" && dynamicToolActions(tool).includes(parsed.action)) return parsed.action;
  } catch { /* The editor may temporarily contain invalid JSON. */ }
  return dynamicToolActions(tool)[0];
}

function selectDynamicTool(name, action = null) {
  const tool = workspace.dynamicTools.find((item) => item.name === name);
  if (!tool) return;
  workspace.selectedDynamicTool = tool;
  const available = dynamicToolAvailable(tool.name);
  for (const button of document.querySelectorAll("[data-debug-tool]")) button.classList.toggle("active", button.dataset.debugTool === name);
  $("#debugToolTitle").textContent = `${workspace.dynamicNamespace?.name ?? "home_nodes"}.${tool.name}`;
  $("#debugToolDescription").textContent = tool.description ?? "没有工具说明";
  $("#debugToolSchema").textContent = JSON.stringify(tool.inputSchema ?? {}, null, 2);
  $("#debugToolAvailability").textContent = available ? "当前节点可调用" : "当前节点未提供";
  $("#debugToolAvailability").className = `debug-availability ${available ? "available" : "unavailable"}`;
  const actions = dynamicToolActions(tool);
  const selectedAction = action ?? actions[0];
  const actionsTarget = clear($("#debugActions"));
  for (const actionName of actions) {
    const button = element("button", `debug-action${actionName === selectedAction ? " active" : ""}`, debugActionLabels[tool.name]?.[actionName] ?? actionName);
    button.type = "button";
    button.dataset.debugAction = actionName;
    button.title = actionName;
    actionsTarget.append(button);
  }
  const preset = debugArgumentsPreset(tool.name, selectedAction);
  renderDebugPresetFields(tool, selectedAction, preset);
  $("#debugArguments").value = JSON.stringify(preset, null, 2);
  $("#debugAdvanced").open = false;
  $("#debugCallHint").textContent = available
    ? "目标已锁定为当前节点；需要非常规参数时可展开高级 JSON 模式。"
    : "工具定义仍会注入 Agent，但当前节点没有声明此能力；实际调用将返回 capability_unavailable。";
}

function renderDynamicTools() {
  const namespace = workspace.dynamicNamespace;
  $("#debugNamespace").textContent = namespace?.name ?? "—";
  $("#debugToolCount").textContent = `${workspace.dynamicTools.length} 个 Agent 工具 · schema 来自 Server`;
  const target = clear($("#debugToolList"));
  for (const tool of workspace.dynamicTools) {
    const available = dynamicToolAvailable(tool.name);
    const button = element("button", `debug-tool${workspace.selectedDynamicTool?.name === tool.name ? " active" : ""}`);
    button.type = "button";
    button.dataset.debugTool = tool.name;
    const title = element("span", "debug-tool-title");
    title.append(element("i", available ? "available" : "unavailable"), element("strong", "", tool.name));
    button.append(title, element("small", "", dynamicToolActions(tool).join(" · ") || "无 action"));
    target.append(button);
  }
  if (!workspace.dynamicTools.length) {
    target.append(element("div", "empty", "Server 没有返回 dynamicTools"));
    return;
  }
  selectDynamicTool(workspace.selectedDynamicTool?.name ?? workspace.dynamicTools[0].name);
}

async function loadDynamicTools(force = false) {
  if (!workspace.dynamicNamespace || force) {
    const result = await api("/v1/dynamic-tools");
    workspace.dynamicNamespace = (result.dynamicTools ?? []).find((item) => item.type === "namespace" && Array.isArray(item.tools)) ?? null;
    workspace.dynamicTools = workspace.dynamicNamespace?.tools ?? [];
    workspace.selectedDynamicTool = null;
  }
  renderDynamicTools();
}

function addFact(target, label, value) {
  target.append(element("dt", "", label), element("dd", "", value ?? "—"));
}

function percent(used, total) {
  const numerator = Number(used);
  const denominator = Number(total);
  if (!Number.isFinite(numerator) || !Number.isFinite(denominator) || denominator <= 0) return null;
  return Math.max(0, Math.min(100, numerator / denominator * 100));
}

function resourceMeter(label, used, total, detail) {
  const wrapper = element("div", "resource-meter");
  const head = element("div", "resource-meter-head");
  head.append(element("span", "resource-label", label), element("span", "resource-value", detail));
  const track = element("div", "meter-track");
  const fill = element("span", "meter-fill");
  const usage = percent(used, total);
  fill.style.width = `${usage ?? 0}%`;
  if (usage !== null && usage >= 90) fill.classList.add("critical");
  else if (usage !== null && usage >= 75) fill.classList.add("warning");
  track.append(fill);
  wrapper.append(head, track);
  return wrapper;
}

function renderResources(status) {
  const memoryTarget = clear($("#memoryResource"));
  const memory = status.memory ?? {};
  const memoryTotal = Number(memory.totalBytes);
  const memoryAvailable = Number(memory.availableBytes ?? memory.freeBytes);
  if (memoryTotal > 0 && Number.isFinite(memoryAvailable)) {
    const memoryUsed = Number.isFinite(Number(memory.usedBytes)) ? Number(memory.usedBytes) : Math.max(0, memoryTotal - memoryAvailable);
    const usage = Number.isFinite(Number(memory.usagePercent)) ? Number(memory.usagePercent) : percent(memoryUsed, memoryTotal);
    memoryTarget.append(resourceMeter("内存", memoryUsed, memoryTotal, `已用 ${formatBytes(memoryUsed)} / 总量 ${formatBytes(memoryTotal)} · ${usage?.toFixed(0) ?? "—"}%`));
  } else {
    memoryTarget.append(element("p", "muted compact", "节点未报告内存数据"));
  }

  const disksTarget = clear($("#diskResources"));
  const disks = Array.isArray(status.disk) ? status.disk : [];
  if (!disks.length) disksTarget.append(element("p", "muted compact", "节点未报告磁盘数据"));
  for (const disk of disks) {
    if (disk.error) {
      disksTarget.append(element("p", "muted compact", `${disk.path ?? "磁盘"} · ${disk.error}`));
      continue;
    }
    const total = Number(disk.totalBytes);
    const available = Number(disk.availableBytes ?? disk.freeBytes);
    const used = Number.isFinite(Number(disk.usedBytes)) ? Number(disk.usedBytes) : total > 0 && Number.isFinite(available) ? Math.max(0, total - available) : null;
    const usage = Number.isFinite(Number(disk.usagePercent)) ? Number(disk.usagePercent) : percent(used, total);
    const detail = used === null
      ? "容量不可用"
      : `已用 ${formatBytes(used)} / 容量 ${formatBytes(total)} · ${usage?.toFixed(0) ?? "—"}% · 可用 ${formatBytes(available)}`;
    disksTarget.append(resourceMeter(`文件系统 ${disk.path ?? "—"}`, used, total, detail));
  }
}

function renderNetworks(status) {
  const target = clear($("#networkInterfaces"));
  const networks = status.networks;
  if (typeof networks === "string") {
    const lines = networks.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
    if (!lines.length) target.append(element("p", "muted compact", "节点未报告网络接口"));
    for (const line of lines) target.append(element("code", "network-line", line));
    return;
  }
  if (!networks || typeof networks !== "object" || Array.isArray(networks)) {
    target.append(element("p", "muted compact", "节点未报告网络接口"));
    return;
  }
  const entries = Object.entries(networks);
  if (!entries.length) target.append(element("p", "muted compact", "节点未报告网络接口"));
  for (const [name, network] of entries) {
    const item = element("details", "network-interface");
    const addresses = Array.isArray(network?.addresses) ? network.addresses : [];
    const summary = element("summary");
    summary.append(element("strong", "", name), element("span", "", addresses[0] ?? network?.flags ?? "无地址"));
    item.append(summary);
    const values = element("div", "network-addresses");
    for (const address of addresses) values.append(element("code", "", address));
    if (network?.hardwareAddress) values.append(element("small", "", `MAC ${network.hardwareAddress}`));
    if (network?.flags) values.append(element("small", "", network.flags));
    item.append(values);
    target.append(item);
  }
}

function renderStatus(status) {
  workspace.status = status;
  $("#nodeCpuCount").textContent = status.cpu?.logicalCount ?? status.cpuCount ?? "—";
  $("#nodeMemoryAvailable").textContent = formatBytes(status.memory?.availableBytes ?? status.memory?.freeBytes);
  $("#nodeMemoryHint").textContent = status.memory?.totalBytes ? `总计 ${formatBytes(status.memory.totalBytes)}` : "节点未报告内存";
  $("#nodeUptime").textContent = formatUptime(status.uptimeSeconds);
  $("#nodeRuntimeHint").textContent = `${status.managedProcesses ?? 0} 个 Mira 进程 · ${status.ptySessions ?? 0} 个 PTY`;
  const cpuUsage = status.cpu?.usagePercent ?? status.cpuUtilizationPercent ?? status.cpuUsagePercent ?? status.cpu?.utilizationPercent;
  const loadAverage = status.cpu?.loadAverage ?? status.loadAverage;
  const load = Array.isArray(loadAverage)
    ? loadAverage.join(" / ")
    : loadAverage && typeof loadAverage === "object"
      ? [loadAverage.one, loadAverage.five, loadAverage.fifteen].filter((value) => value !== undefined).join(" / ")
      : loadAverage;
  $("#nodeLoadHint").textContent = [cpuUsage === undefined ? null : `CPU ${Number(cpuUsage).toFixed(1)}%`, load === undefined ? null : `load ${load}`, `采样 ${when(status.sampledAt)}`].filter(Boolean).join(" · ");
  const facts = clear($("#nodeFacts"));
  addFact(facts, "主机名", status.hostname ?? workspace.node.hostname);
  addFact(facts, "Node Key", workspace.node.nodeKey);
  addFact(facts, "Node ID", workspace.node.nodeId);
  addFact(facts, "操作系统", `${status.platform ?? workspace.node.platform ?? "—"} ${status.release ?? ""}`.trim());
  addFact(facts, "架构", status.architecture ?? workspace.node.architecture);
  addFact(facts, "运行模式", workspace.node.nodeMode ?? workspace.node.capabilities?.nodeMode);
  addFact(facts, "Node 版本", workspace.node.nodeVersion);
  addFact(facts, "构建提交", workspace.node.nodeBuild?.commit ?? "unknown");
  addFact(facts, "节点协议", workspace.node.nodeBuild?.protocolVersion ?? workspace.node.channelStatus?.protocolVersion ?? "—");
  const logicalCount = status.cpu?.logicalCount ?? status.cpuCount;
  addFact(facts, "CPU", [status.cpu?.model, logicalCount ? `${logicalCount} 核` : null].filter(Boolean).join(" · ") || "—");
  addFact(facts, "PTY 后端", status.ptyBackend ?? (capabilityEnabled(workspace.node, "pty") ? "已启用" : "不可用"));
  addFact(facts, "Root 能力", String(status.rootEnabled ?? workspace.node.capabilities?.rootAvailable ?? false));
  if (status.processIdentity) {
    addFact(facts, "进程身份", `UID ${status.processIdentity.uid ?? "—"} · GID ${status.processIdentity.gid ?? "—"}`);
    addFact(facts, "当前有效组", Array.isArray(status.processIdentity.effectiveGids) ? status.processIdentity.effectiveGids.join(" · ") : "—");
    if (status.processIdentity.directoryGroupCheck === "ok") addFact(facts, "系统目录组", status.processIdentity.directoryGids.join(" · "));
  }
  addFact(facts, "允许根目录", Array.isArray(status.allowedRoots) ? status.allowedRoots.join(" · ") : "—");
  renderResources(status);
  renderNetworks(status);
  renderProcessIdentityNotice(status);
}

function renderProcessCount(result, fallback = {}) {
  const count = result?.systemVisible ?? result?.processCount ?? fallback.processCount;
  $("#systemProcessCount").textContent = Number.isFinite(Number(count)) ? Number(count) : "—";
  const managedRunning = result?.managedRunning;
  $("#processCountHint").textContent = managedRunning === undefined
    ? `节点最近于 ${when(result?.sampledAt ?? fallback.sampledAt)} 采样`
    : `${managedRunning} 个由 Mira 启动的进程正在运行`;
}

let claudeCacheRequest = 0;
async function loadClaudeCacheSettings(save = false) {
  const node = workspace.node, request = ++claudeCacheRequest;
  const card = $("#claudeCacheCard"), input = $("#claudeCacheLimit"), status = $("#claudeCacheStatus");
  card.classList.toggle("hidden", !node?.capabilities?.claudeRuntimeV1);
  const supported = node?.status === "online" && node?.capabilities?.claudeSessionCacheV1;
  for (const control of $("#claudeCacheForm").elements) control.disabled = true;
  if (!supported) {
    status.textContent = node?.status !== "online" ? "节点离线，连接后可配置。" : "升级此节点后可配置缓存。";
    return;
  }
  status.textContent = save ? "正在保存…" : "正在读取…";
  try {
    const maxBytes = Math.round(Number(input.value) * 1024 ** 3);
    if (save && (!input.value.trim() || !Number.isSafeInteger(maxBytes) || maxBytes < 0)) throw new Error("请输入有效的非负容量");
    const result = await claudeRuntime.call(`runtimes/${node.nodeId}/${save ? "cache-configure" : "cache-status"}`, save ? { maxBytes } : {});
    if (workspace.node?.nodeId !== node.nodeId || request !== claudeCacheRequest) return;
    input.value = String(result.maxBytes / 1024 ** 3);
    status.textContent = `${result.maxBytes === 0 ? "已关闭" : `已用 ${formatBytes(result.usedBytes)} / ${formatBytes(result.maxBytes)}`} · ${result.entries} 份历史缓存${result.cleanupPending ? " · 当前写入结束后，将在下次使用或刷新时清理" : ""}`;
    if (save) toast("已保存此节点的 Claude 缓存容量");
  } catch (error) {
    if (workspace.node?.nodeId === node.nodeId && request === claudeCacheRequest) status.textContent = error.message;
  } finally {
    if (workspace.node?.nodeId === node.nodeId && request === claudeCacheRequest)
      for (const control of $("#claudeCacheForm").elements) control.disabled = false;
  }
}

let antigravityCacheRequest = 0;
async function loadAntigravityCacheSettings(save = false) {
  const node = workspace.node, request = ++antigravityCacheRequest;
  const card = $("#antigravityCacheCard"), input = $("#antigravityCacheLimit"), status = $("#antigravityCacheStatus");
  if (!card) return;
  card.classList.toggle("hidden", !node?.capabilities?.antigravityRuntimeV1);
  const supported = node?.status === "online" && node?.capabilities?.antigravitySessionCacheV1;
  for (const control of $("#antigravityCacheForm").elements) control.disabled = true;
  if (!supported) {
    status.textContent = node?.status !== "online" ? "节点离线，连接后可配置。" : "升级此节点后可配置缓存。";
    return;
  }
  status.textContent = save ? "正在保存…" : "正在读取…";
  try {
    const maxBytes = Math.round(Number(input.value) * 1024 ** 3);
    if (save && (!input.value.trim() || !Number.isSafeInteger(maxBytes) || maxBytes < 0)) throw new Error("请输入有效的非负容量");
    const result = await antigravityRuntime.call(`runtimes/${node.nodeId}/${save ? "cache-configure" : "cache-status"}`, save ? { maxBytes } : {});
    if (workspace.node?.nodeId !== node.nodeId || request !== antigravityCacheRequest) return;
    input.value = String(result.maxBytes / 1024 ** 3);
    status.textContent = `${result.maxBytes === 0 ? "已关闭" : `已用 ${formatBytes(result.usedBytes)} / ${formatBytes(result.maxBytes)}`} · ${result.entries} 份会话缓存${result.cleanupPending ? " · 当前运行结束后自动清理超出部分" : ""}`;
    if (save) toast("已保存此节点的 Antigravity 缓存容量");
  } catch (error) {
    if (workspace.node?.nodeId === node.nodeId && request === antigravityCacheRequest) status.textContent = error.message;
  } finally {
    if (workspace.node?.nodeId === node.nodeId && request === antigravityCacheRequest)
      for (const control of $("#antigravityCacheForm").elements) control.disabled = false;
  }
}

async function loadOverview() {
  const nodeId = workspace.node?.nodeId;
  const fallbackStatus = {
    ...(workspace.node?.machineStatus ?? {}),
    hostname: workspace.node?.machineStatus?.hostname ?? workspace.node?.hostname,
    platform: workspace.node?.machineStatus?.platform ?? workspace.node?.platform,
    architecture: workspace.node?.machineStatus?.architecture ?? workspace.node?.architecture,
  };
  renderStatus(fallbackStatus);
  $("#systemProcessCount").textContent = "…";
  $("#processCountHint").textContent = "正在读取系统进程数";
  renderCapabilities();
  void loadClaudeCacheSettings();
  void loadAntigravityCacheSettings();
  if (!nodeId || workspace.node.status !== "online") {
    renderProcessCount(null, fallbackStatus);
    $("#processCountHint").textContent = workspace.node?.machineStatus?.processCount === undefined ? "节点离线" : "节点离线 · 显示最后一次心跳采样";
    return;
  }
  const statusTask = invoke("status", {});
  const processTask = capabilityEnabled(workspace.node, "processes")
    ? invoke("process", { action: "count" })
    : Promise.reject(new Error("节点未提供进程能力"));
  const [statusResult, processResult] = await Promise.allSettled([statusTask, processTask]);
  if (workspace.node?.nodeId !== nodeId) return;
  if (statusResult.status === "fulfilled") renderStatus(statusResult.value);
  else {
    renderStatus(fallbackStatus);
    setWorkspaceNotice(`无法读取实时节点状态，正在显示最后一次心跳：${statusResult.reason.message}`, "error");
  }
  if (processResult.status === "fulfilled") renderProcessCount(processResult.value, statusResult.value ?? {});
  else {
    renderProcessCount(null, statusResult.value ?? fallbackStatus);
    $("#processCountHint").textContent = processResult.reason.message;
  }
}

function pathSeparator(path) {
  return /^[A-Za-z]:\\/.test(path) || (path.includes("\\") && !path.includes("/")) ? "\\" : "/";
}

function baseName(path) {
  const parts = String(path).split(/[\\/]/).filter(Boolean);
  return parts.at(-1) ?? path;
}

function joinPath(parent, name) {
  const separator = pathSeparator(parent);
  return parent.endsWith(separator) ? parent + name : parent + separator + name;
}

function pathSegments(root, current) {
  const separator = pathSeparator(root);
  const insensitive = separator === "\\";
  const rootValue = insensitive ? root.toLowerCase() : root;
  const currentValue = insensitive ? current.toLowerCase() : current;
  if (currentValue === rootValue) return [];
  const prefix = rootValue.endsWith(separator) ? rootValue : rootValue + separator;
  if (!currentValue.startsWith(prefix)) return [];
  return current.slice(prefix.length).split(separator).filter(Boolean);
}

function renderBreadcrumbs() {
  const nav = clear($("#fileBreadcrumbs"));
  if (!workspace.currentRoot || !workspace.currentPath) return;
  const rootPath = workspace.currentRoot.configured;
  const root = element("button", "breadcrumb", baseName(rootPath) || rootPath);
  root.type = "button";
  root.dataset.path = rootPath;
  nav.append(root);
  let path = rootPath;
  for (const part of pathSegments(rootPath, workspace.currentPath)) {
    nav.append(element("span", "breadcrumb-separator", "›"));
    path = joinPath(path, part);
    const button = element("button", "breadcrumb", part);
    button.type = "button";
    button.dataset.path = path;
    nav.append(button);
  }
}

function clearPreview() {
  clearTimeout(workspace.folderClick);
  workspace.previewVersion++;
  workspace.previewReader?.dispose();
  workspace.previewReader = null;
  clear($("#fileMediaReader")).hidden = true;
  $("#filePreview").hidden = $("#previewMeta").hidden = false;
  $("#previewName").textContent = "文件预览";
  $("#previewMeta").textContent = capabilityEnabled(workspace.node, "filePreviewV1")
    ? "单击文件预览，双击文件夹查看缩略图。文本预览最多读取前 256 KiB。"
    : "选择一个文本文件。最多读取前 256 KiB，不提供写入或删除操作。";
  $("#filePreview").textContent = "尚未选择文件";
  $("#previewClose").classList.add("hidden");
}

function previewMedia(path) {
  clearPreview();
  const host = $("#fileMediaReader");
  host.hidden = false;
  $("#filePreview").hidden = $("#previewMeta").hidden = true;
  $("#previewClose").classList.remove("hidden");
  $("#previewName").textContent = baseName(path);
  workspace.previewReader = new FileReader(host, {
    onStat: (_, current) => { $("#previewName").textContent = baseName(current.path); },
  });
  void workspace.previewReader.open({ nodeId: workspace.node.nodeId, path });
  if (matchMedia("(max-width: 820px)").matches) host.scrollIntoView({ block: "center" });
}

function fileRow(entry) {
  const name = baseName(entry.path);
  const button = element("button", "file-row");
  button.type = "button";
  button.dataset.path = joinPath(workspace.currentPath, name);
  button.dataset.type = entry.type;
  if (entry.type === "directory" && capabilityEnabled(workspace.node, "filePreviewV1")) button.title = "单击进入目录，双击查看缩略图";
  const icon = entry.type === "directory" ? "▰" : entry.type === "symlink" ? "↗" : "·";
  const nameCell = element("span", "file-name");
  nameCell.append(element("span", `file-icon ${entry.type}`, icon), element("span", "", name));
  button.append(nameCell, element("span", "file-size", entry.type === "directory" ? "—" : formatBytes(entry.size)), element("span", "file-time", when(entry.modifiedAt)));
  return button;
}

async function loadDirectory(path) {
  const target = $("#fileList");
  clear(target).append(element("div", "file-loading", "正在读取目录…"));
  clearPreview();
  try {
    const result = await invoke("file", { action: "list", path }, 60000);
    workspace.currentPath = path;
    renderBreadcrumbs();
    clear(target);
    const entries = [...(result.entries ?? [])].sort((left, right) => {
      if (left.type === "directory" && right.type !== "directory") return -1;
      if (right.type === "directory" && left.type !== "directory") return 1;
      return baseName(left.path).localeCompare(baseName(right.path), "zh-CN", { numeric: true });
    });
    if (!entries.length) target.append(element("div", "empty", "这个目录是空的"));
    for (const entry of entries) target.append(fileRow(entry));
  } catch (error) {
    clear(target).append(element("div", "empty error-text", `无法读取目录：${error.message}`));
  }
}

async function loadFileRoots(force = false) {
  $("#fileGallery").hidden = !capabilityEnabled(workspace.node, "filePreviewV1");
  if (!capabilityEnabled(workspace.node, "files")) {
    clear($("#fileList")).append(element("div", "empty", "此节点没有提供文件能力"));
    return;
  }
  if (workspace.roots.length && !force) return;
  const result = await invoke("file", { action: "roots" });
  workspace.roots = result.roots ?? [];
  const select = clear($("#fileRootSelect"));
  for (const [index, root] of workspace.roots.entries()) {
    const option = element("option", "", root.configured);
    option.value = String(index);
    select.append(option);
  }
  if (!workspace.roots.length) {
    clear($("#fileList")).append(element("div", "empty", "节点没有配置可浏览的根目录"));
    return;
  }
  workspace.currentRoot = workspace.roots[0];
  workspace.currentPath = workspace.currentRoot.configured;
  await loadDirectory(workspace.currentPath);
}

async function inspectFile(path, expectedType) {
  if (expectedType === "file" && mediaKind(path) && capabilityEnabled(workspace.node, "filePreviewV1")) {
    previewMedia(path);
    return;
  }
  clearPreview();
  const version = workspace.previewVersion;
  $("#previewName").textContent = baseName(path);
  $("#previewMeta").textContent = "正在读取文件信息…";
  $("#filePreview").textContent = "读取中…";
  $("#previewClose").classList.remove("hidden");
  try {
    const stat = await invoke("file", { action: "stat", path });
    if (version !== workspace.previewVersion) return;
    if (stat.type === "directory" || expectedType === "directory") {
      await loadDirectory(path);
      return;
    }
    if (stat.type !== "file") {
      $("#previewMeta").textContent = `${stat.type ?? "未知类型"} · ${stat.mode ?? "—"}`;
      $("#filePreview").textContent = "仅支持预览普通文件。";
      return;
    }
    const result = await invoke("file", { action: "read", path, offset: 0, length: 256 * 1024, encoding: "base64" }, 60000);
    if (version !== workspace.previewVersion) return;
    let decoded = null;
    if (result.encoding === "base64") {
      const encoded = String(result.content ?? "");
      const bytes = encoded ? base64Bytes(encoded) : new Uint8Array(0);
      decoded = detectTextChunk(bytes, Boolean(result.eof));
    } else {
      const content = String(result.content ?? "");
      if (isReadableText(content) && (content.match(/\uFFFD/g)?.length ?? 0) <= 8) decoded = { encoding: "utf-8", text: content };
    }
    const encodingNote = decoded && decoded.encoding !== "utf-8" ? ` · ${encodingLabel(decoded.encoding)}` : "";
    $("#previewMeta").textContent = `${formatBytes(stat.size)} · ${stat.mode ?? "—"} · ${when(stat.modifiedAt)}${encodingNote}${result.eof ? "" : " · 仅显示前 256 KiB"}`;
    $("#filePreview").textContent = decoded ? decoded.text : "检测到二进制内容，已停止文本预览。";
  } catch (error) {
    if (version !== workspace.previewVersion) return;
    $("#previewMeta").textContent = "读取失败";
    $("#filePreview").textContent = error.message;
  }
}

function resetPTYInput() {
  if (workspace.inputFlushTimer) clearTimeout(workspace.inputFlushTimer);
  workspace.inputFlushTimer = null;
  workspace.inputBuffer = "";
  workspace.inputWriteQueue = Promise.resolve();
}

function flushPTYInput() {
  if (workspace.inputFlushTimer) clearTimeout(workspace.inputFlushTimer);
  workspace.inputFlushTimer = null;
  const input = workspace.inputBuffer;
  const sessionId = workspace.sessionId;
  const nodeId = workspace.node?.nodeId;
  workspace.inputBuffer = "";
  if (!input || !sessionId || !nodeId) return workspace.inputWriteQueue;

  const chunks = [];
  for (let offset = 0; offset < input.length; offset += 32 * 1024) chunks.push(input.slice(offset, offset + 32 * 1024));
  const write = async () => {
    for (const chunk of chunks) {
      if (workspace.sessionId !== sessionId || workspace.node?.nodeId !== nodeId) return;
      try {
        await invoke("pty", { action: "write", sessionId, input: chunk });
      } catch (error) {
        if (workspace.sessionId === sessionId) {
          $("#shellState").textContent = `输入失败：${error.message}`;
          toast(`终端输入失败：${error.message}`);
        }
        return;
      }
    }
  };
  workspace.inputWriteQueue = workspace.inputWriteQueue.then(write, write);
  return workspace.inputWriteQueue;
}

function enqueuePTYInput(data, { immediate = false } = {}) {
  if (!workspace.sessionId || !data) return Promise.resolve();
  workspace.inputBuffer += data;
  if (immediate || workspace.inputBuffer.length >= 8 * 1024) return flushPTYInput();
  if (!workspace.inputFlushTimer) workspace.inputFlushTimer = setTimeout(() => void flushPTYInput(), 12);
  return workspace.inputWriteQueue;
}

function fitTerminal() {
  const container = $("#terminalOutput");
  if (!workspace.fitAddon || !container || container.clientWidth === 0 || container.clientHeight === 0) return false;
  try {
    workspace.fitAddon.fit();
    return true;
  } catch {
    return false;
  }
}

function scheduleTerminalFit() {
  if (workspace.terminalResizeFrame) cancelAnimationFrame(workspace.terminalResizeFrame);
  workspace.terminalResizeFrame = requestAnimationFrame(() => {
    workspace.terminalResizeFrame = null;
    fitTerminal();
  });
}

function schedulePTYResize(cols, rows) {
  if (workspace.terminalResizeTimer) clearTimeout(workspace.terminalResizeTimer);
  const sessionId = workspace.sessionId;
  const nodeId = workspace.node?.nodeId;
  if (!sessionId || !nodeId || !workspace.ptyResizeSupported) return;
  workspace.terminalResizeTimer = setTimeout(async () => {
    workspace.terminalResizeTimer = null;
    if (workspace.sessionId !== sessionId || workspace.node?.nodeId !== nodeId) return;
    try {
      await invoke("pty", { action: "resize", sessionId, rows, cols });
    } catch (error) {
      if (workspace.sessionId === sessionId) $("#shellState").textContent = `调整终端尺寸失败：${error.message}`;
    }
  }, 120);
}

function ensureTerminal() {
  if (workspace.terminal) return workspace.terminal;
  const terminal = new Terminal({
    allowTransparency: true,
    convertEol: false,
    cursorBlink: true,
    disableStdin: true,
    drawBoldTextInBrightColors: true,
    fontFamily: '"Cascadia Mono", "SFMono-Regular", Consolas, "Liberation Mono", monospace',
    fontSize: 13,
    lineHeight: 1.22,
    scrollback: 5000,
    scrollOnUserInput: true,
    theme: terminalTheme(),
  });
  const fitAddon = new FitAddon();
  terminal.loadAddon(fitAddon);
  terminal.open($("#terminalOutput"));
  workspace.terminal = terminal;
  workspace.fitAddon = fitAddon;
  workspace.terminalDataDisposable = terminal.onData((data) => enqueuePTYInput(data));
  workspace.terminalResizeDisposable = terminal.onResize(({ cols, rows }) => schedulePTYResize(cols, rows));
  workspace.terminalResizeObserver = new ResizeObserver(scheduleTerminalFit);
  workspace.terminalResizeObserver.observe($("#terminalOutput"));
  terminal.write("连接后可在此执行交互式命令。命令会直接在所选节点上运行。\r\n");
  scheduleTerminalFit();
  return terminal;
}

function disposeTerminal() {
  if (workspace.terminalResizeFrame) cancelAnimationFrame(workspace.terminalResizeFrame);
  workspace.terminalResizeFrame = null;
  workspace.terminalResizeObserver?.disconnect();
  workspace.terminalResizeObserver = null;
  workspace.terminalDataDisposable?.dispose();
  workspace.terminalDataDisposable = null;
  workspace.terminalResizeDisposable?.dispose();
  workspace.terminalResizeDisposable = null;
  if (workspace.terminalResizeTimer) clearTimeout(workspace.terminalResizeTimer);
  workspace.terminalResizeTimer = null;
  workspace.terminal?.dispose();
  workspace.terminal = null;
  workspace.fitAddon = null;
  $("#terminalOutput").replaceChildren();
}

function appendPTYOutput(output) {
  if (!output) return;
  const terminal = ensureTerminal();
  if (output.lostOutput) terminal.write("\r\n\x1b[33m[Mira：较早的终端输出已被节点丢弃]\x1b[0m\r\n");
  for (const chunk of output.chunks ?? []) terminal.write(String(chunk.text ?? ""));
  const cursor = Number(output.cursor);
  if (Number.isSafeInteger(cursor) && cursor >= 0) workspace.cursor = cursor;
}

function setShellConnected(connected, label = connected ? "已连接" : "尚未连接") {
  $("#shellState").textContent = label;
  $("#shellConnect").classList.toggle("hidden", connected);
  $("#shellDisconnect").classList.toggle("hidden", !connected);
  $("#shellInterrupt").classList.toggle("hidden", !connected);
  if (workspace.terminal) workspace.terminal.options.disableStdin = !connected;
  if (connected) workspace.terminal?.focus();
}

function stopShellPolling() {
  if (workspace.pollTimer) clearTimeout(workspace.pollTimer);
  workspace.pollTimer = null;
  workspace.pollBusy = false;
}

async function pollShell() {
  if (!workspace.sessionId || workspace.pollBusy) return;
  workspace.pollBusy = true;
  const sessionId = workspace.sessionId;
  try {
    const result = await invoke("pty", { action: "poll", sessionId, cursor: workspace.cursor }, 15000);
    if (workspace.sessionId !== sessionId) return;
    appendPTYOutput(result.output);
    if (result.running === false) {
      workspace.sessionId = null;
      setShellConnected(false, `会话已结束 · exit ${result.exitCode ?? "—"}`);
      stopShellPolling();
      return;
    }
  } catch (error) {
    if (workspace.sessionId === sessionId) $("#shellState").textContent = `轮询失败：${error.message}`;
  } finally {
    workspace.pollBusy = false;
    if (workspace.sessionId === sessionId) workspace.pollTimer = setTimeout(pollShell, 700);
  }
}

async function connectShell() {
  if (!capabilityEnabled(workspace.node, "pty")) throw new Error("此节点没有提供 PTY 能力");
  if (workspace.node.status !== "online") throw new Error("节点当前离线");
  $("#shellConnect").disabled = true;
  $("#shellState").textContent = "正在创建远程 PTY…";
  try {
    const terminal = ensureTerminal();
    fitTerminal();
    if (!workspace.roots.length && capabilityEnabled(workspace.node, "files")) {
      const roots = await invoke("file", { action: "roots" });
      workspace.roots = roots.roots ?? [];
    }
    const cwd = workspace.currentPath ?? workspace.roots[0]?.configured;
    const params = {
      action: "open",
      rows: Math.max(1, Math.min(500, terminal.rows)),
      cols: Math.max(1, Math.min(1000, terminal.cols)),
    };
    if (cwd) params.cwd = cwd;
    const result = await invoke("pty", params, 60000);
    workspace.sessionId = result.sessionId;
    workspace.ptyResizeSupported = result.resizeSupported === true;
    workspace.cursor = 0;
    resetPTYInput();
    terminal.reset();
    terminal.clear();
    appendPTYOutput(result.output);
    setShellConnected(true, `已连接 · PID ${result.pid ?? "—"} · ${result.backend ?? "PTY"}`);
    void pollShell();
  } finally {
    $("#shellConnect").disabled = false;
  }
}

async function disconnectShell({ quiet = false } = {}) {
  const sessionId = workspace.sessionId;
  stopShellPolling();
  workspace.sessionId = null;
  workspace.ptyResizeSupported = false;
  resetPTYInput();
  if (workspace.terminalResizeTimer) clearTimeout(workspace.terminalResizeTimer);
  workspace.terminalResizeTimer = null;
  setShellConnected(false, "已断开");
  if (!sessionId) return;
  try {
    await invoke("pty", { action: "close", sessionId });
    if (!quiet) toast("远程 Shell 已断开");
  } catch (error) {
    if (!quiet) toast(`会话已在本地关闭：${error.message}`);
  }
}

function activateWorkspaceTab(name) {
  if (name !== "files") {
    clearTimeout(workspace.folderClick);
    workspace.previewReader?.pause();
  }
  for (const button of document.querySelectorAll("[data-workspace-tab]")) {
    const active = button.dataset.workspaceTab === name;
    button.classList.toggle("active", active);
    button.setAttribute("aria-selected", String(active));
  }
  for (const panel of document.querySelectorAll("[data-workspace-panel]")) panel.classList.toggle("hidden", panel.dataset.workspacePanel !== name);
  if (name === "files" && !workspace.roots.length && workspace.node?.status === "online") {
    loadFileRoots().catch((error) => setWorkspaceNotice(`无法加载文件浏览器：${error.message}`, "error"));
  }
  if (name === "shell") {
    ensureTerminal();
    scheduleTerminalFit();
  }
  if (name === "debug") {
    loadDynamicTools().catch((error) => {
      $("#debugToolCount").textContent = `读取失败：${error.message}`;
      setWorkspaceNotice(`无法读取 Agent 工具定义：${error.message}`, "error");
    });
  }
}

async function openWorkspace(nodeId) {
  disposeTerminal();
  workspace.node = dashboardNodes.get(nodeId);
  workspace.status = null;
  workspace.roots = [];
  workspace.currentRoot = null;
  workspace.currentPath = null;
  workspace.dynamicNamespace = null;
  workspace.dynamicTools = [];
  workspace.selectedDynamicTool = null;
  clearPreview();
  $("#debugToolList").replaceChildren();
  $("#debugResultMeta").textContent = "尚未执行";
  $("#debugResultMeta").className = "debug-result-meta";
  $("#debugResult").textContent = "等待调用…";
  $("#debugResultImage").classList.add("hidden");
  $("#debugResultImage").removeAttribute("src");
  clear($("#fileList")).append(element("div", "empty", "打开“文件浏览器”后读取节点目录"));
  setShellConnected(false);
  renderWorkspaceHeader();
  activateWorkspaceTab("overview");
  show("workspaceView");
  await loadOverview();
}

async function refreshWorkspace() {
  if (!workspace.node) return;
  const response = await api("/v1/nodes?includeRevoked=true");
  const refreshed = (response.data ?? []).find((node) => node.nodeId === workspace.node.nodeId);
  if (!refreshed) throw new Error("节点已不存在或不可访问");
  workspace.node = refreshed;
  dashboardNodes.set(refreshed.nodeId, refreshed);
  renderWorkspaceHeader();
  workspace.roots = [];
  await loadOverview();
  if (workspace.dynamicNamespace) renderDynamicTools();
}

async function leaveWorkspace() {
  if (workspace.sessionId) {
    if (!confirm("返回设备列表会断开当前远程 Shell。继续吗？")) return;
    await disconnectShell({ quiet: true });
  }
  disposeTerminal();
  workspace.node = null;
  show("dashboardView");
  await loadDashboard();
}

function setConversationNotice(message = "", kind = "") {
  const notice = $("#conversationNotice");
  notice.textContent = message;
  notice.className = `workspace-notice${message ? "" : " hidden"}${kind ? ` ${kind}` : ""}`;
}

function setConversationTitle(title) {
  $("#conversationTitle").textContent = title;
  if (!bots?.active && document.body.dataset.view === "agentView") document.title = `${title} · Mira`;
}

function setConversationMeta(cwd, model) {
  const directory = element("span", "conversation-directory", cwd || "默认目录");
  const runtimeModel = element("span", "conversation-model", model || "模型未记录");
  directory.title = directory.textContent;
  runtimeModel.title = runtimeModel.textContent;
  $("#conversationMeta").replaceChildren(directory, element("span", "conversation-meta-separator", "·"), runtimeModel);
}

// Codex residency is the App Server's memory; Claude and Antigravity have no
// resident process between turns, so "loaded" means the Node's disk cache holds
// the session state.
function threadResidencyTarget(thread) {
  if (thread?.engine === "antigravity") {
    const node = dashboardNodes.get(thread.runtimeNodeId || thread.sourceNodeId);
    return { node, key: JSON.stringify(["antigravity", thread.threadId, node?.nodeId]),
      url: `/v1/antigravity/sessions/${encodeURIComponent(thread.sessionId || thread.threadId)}/cache` };
  }
  if (thread?.engine === "claude") {
    const node = dashboardNodes.get(thread.runtimeNodeId || thread.sourceNodeId);
    const subpath = thread.subpath || "";
    return { node, key: JSON.stringify(["claude", thread.threadId, node?.nodeId, subpath]),
      url: `/v1/claude/sessions/${encodeURIComponent(thread.sessionId || thread.threadId)}/cache?${new URLSearchParams({ subpath })}` };
  }
  const node = accountNode(dashboardNodes.get(thread?.runtimeNodeId || thread?.sourceNodeId), thread?.nodeAccountId || "");
  return { node, key: JSON.stringify([thread?.threadId, node?.nodeId, node?.nodeAccountId, node?.reportedAppServer?.runtimeId]),
    url: node?.nodeAccountId && `/v1/nodes/${encodeURIComponent(node.nodeId)}/codex-accounts/${encodeURIComponent(node.nodeAccountId)}/residency?threadId=${encodeURIComponent(thread.threadId)}` };
}

// The circle keeps the last known answer and only dims it as it ages: residency
// changes rarely, and a confident "unknown" is less useful than an old fact.
const residencyStaleMs = 3 * 60_000;

function renderThreadResidency(indicator, thread) {
  const { node, key } = threadResidencyTarget(thread);
  const entry = agent.residency.entries.get(key);
  const observation = entry?.observation;
  const checkedAt = Date.parse(observation?.checkedAt ?? "") || 0;
  const stale = Boolean(observation) && (!checkedAt || Date.now() - checkedAt > residencyStaleMs || Boolean(entry.failed));
  const state = navigator.onLine === false || node?.status === "offline" ? "offline" : observation?.state ?? "unknown";
  const labels = thread?.engine === "claude"
    ? { loaded: "已缓存 · 转录保存在节点磁盘上", unloaded: "未缓存 · 继续执行时从服务器加载", offline: "节点离线 · 无法确认缓存状态",
      unknown: "暂时无法确认缓存状态" }
    : thread?.engine === "antigravity"
      ? { loaded: "已缓存 · 会话与 brain 保存在节点磁盘上", unloaded: "未缓存 · 继续执行时从服务器恢复", offline: "节点离线 · 无法确认缓存状态",
        unknown: "暂时无法确认缓存状态" }
      : { loaded: "已加载 · 驻留在内存中", unloaded: "已卸载 · 继续执行时恢复", offline: "节点离线 · 无法确认驻留状态",
        stopped: "运行实例已停止", unknown: "暂时无法确认驻留状态" };
  const details = [labels[state] ?? labels.unknown, node ? `节点：${node.displayName || node.hostname || node.nodeId}` : "尚未确定运行节点",
    node?.accountName && `账号：${node.accountName}`, entry?.failed ? "最近一次检查失败，显示上次结果" : stale ? "上次检查已较久，等待刷新" : observation?.message,
    checkedAt && `检查时间：${new Date(checkedAt).toLocaleTimeString()}`].filter(Boolean).join("\n");
  indicator.dataset.state = state;
  indicator.toggleAttribute("data-stale", stale && state !== "offline");
  indicator.title = details;
  indicator.setAttribute("aria-label", details);
}

function saveResidencySnapshot() {
  const entries = [...agent.residency.entries].filter(([, entry]) => entry.observation?.checkedAt && !entry.failed).slice(-256)
    .map(([key, entry]) => [key, entry.observation]);
  clientCache.writeSnapshot("residency", entries);
}

function restoreResidencySnapshot(entries) {
  for (const [key, observation] of Array.isArray(entries) ? entries : []) {
    if (!agent.residency.entries.has(key)) agent.residency.entries.set(key, { observation, nextAt: 0 });
  }
}

// Observe only visible rows with bounded concurrency. This is independent of
// the browser's socket subscriptions: checking residency must never resume.
// Visible rows are rechecked every minute; the open conversation more often.
function refreshConversationResidency({ force = false } = {}) {
  if (document.hidden || document.body.dataset.view !== "agentView") return;
  const state = agent.residency;
  const threads = new Map(agent.threads.map(thread => [thread.threadId, thread]));
  const bounds = $("#agentThreadList").getBoundingClientRect();
  for (const indicator of $("#agentThreadList").querySelectorAll("[data-thread-residency]")) {
    const thread = threads.get(indicator.dataset.threadResidency);
    if (!thread) continue;
    renderThreadResidency(indicator, thread);
    const rect = indicator.getBoundingClientRect();
    if (!agentThreadDrawerOpen || !rect.height || rect.bottom < bounds.top || rect.top > bounds.bottom) continue;
    const { node, key, url } = threadResidencyTarget(thread);
    if (!url || !node || navigator.onLine === false) continue;
    let entry = state.entries.get(key);
    const current = thread.threadId === agent.threadId;
    if (entry?.pending || state.running >= 3 || (!(force && current) && entry?.nextAt > Date.now())) continue;
    if (!entry) {
      // Only completed observations can be discarded while their requests run.
      if (state.entries.size >= 256) for (const [oldKey, old] of state.entries) {
        if (!old.pending) { state.entries.delete(oldKey); break; }
      }
      entry = {}; state.entries.set(key, entry);
    }
    entry.pending = true; entry.nextAt = Date.now() + (current ? 15_000 : 60_000); state.running++;
    void api(url, { signal: AbortSignal.timeout(10_000) })
      .then(observation => { entry.observation = observation; entry.failed = false; saveResidencySnapshot(); })
      .catch(() => { if (entry.observation) entry.failed = true; else entry.observation = { state: "unknown", message: "状态检查暂不可用" }; })
      .finally(() => { entry.pending = false; state.running--; refreshConversationResidency(); });
  }
}

function setAgentRuntimeState(message, status = "offline") {
  $("#agentRuntimeState").textContent = message;
  $("#agentRuntimeBadge").textContent = status;
  $("#agentRuntimeBadge").className = `badge ${status}`;
  const indicator = $("#conversationConnection");
  indicator.textContent = status === "online" ? "" : message;
  indicator.classList.toggle("hidden", status === "online" || !agent.connectionWanted ||
    (agent.threadId && agent.resumeRequestedThreadId !== agent.threadId));
}

function agentRecoveryAllowed() {
  return agent.connectionWanted && !document.hidden && navigator.onLine !== false &&
    (!agent.threadId || agent.resumeRequestedThreadId === agent.threadId || document.body.dataset.view === "runtimeView") &&
    ["agentView", "runtimeView"].includes(document.body.dataset.view);
}

function scheduleAgentRecovery(delay = null) {
  clearTimeout(agent.reconnectTimer);
  if (!agentRecoveryAllowed()) return;
  const backoff = Math.min(30_000, 500 * 2 ** Math.min(agent.reconnectAttempt++, 6));
  agent.reconnectTimer = setTimeout(() => {
    agent.reconnectTimer = null;
    void recoverAgentSession();
  }, delay ?? backoff + Math.random() * 250);
}

function stopAgentRecovery({ resetTurnState = false } = {}) {
  agent.connectionWanted = false;
  agent.selectionEpoch++;
  closeClaudeLive();
  agent.runtimePromise = null;
  clearTimeout(agent.reconnectTimer);
  clearTimeout(agent.heartbeatTimer);
  closeAgentSocket({ resetTurnState });
}

function scheduleAgentHeartbeat() {
  clearTimeout(agent.heartbeatTimer);
  if (!agentRecoveryAllowed()) return;
  agent.heartbeatTimer = setTimeout(() => {
    void recoverAgentSession({ probe: true, refresh: false });
  }, 25_000);
}

async function recoverAgentSession({ probe = false, refresh = true } = {}) {
  if (isNativeEngine(conversationEngine())) {
    if (agent.threadId && !document.hidden && document.body.dataset.view === "agentView") await loadClaudeTranscript(agent.threadId, { poll: true }).catch(() => {});
    return;
  }
  if (!agentRecoveryAllowed()) return;
  if (agent.recoveryPromise) return agent.recoveryPromise;
  const epoch = agent.selectionEpoch;
  const operation = (async () => {
    try {
      // A suspended mobile socket can remain OPEN after its network is gone.
      // Check the end-to-end path before trusting that browser state.
      if (probe && !agent.resumePromises.size && agent.socketInitialized && agent.socket?.readyState === WebSocket.OPEN) {
        try { await rpc("thread/loaded/list", { limit: 1 }, 8_000); }
        catch { closeAgentSocket(); }
      }
      if (!agentRecoveryAllowed() || epoch !== agent.selectionEpoch) return;
      const threadId = agent.threadId;
      const history = refresh && threadId
        ? loadAgentTranscript(threadId, null, { preserveLoaded: true, anchorBottom: traceNearBottom() })
        : Promise.resolve();
      const connection = (async () => {
        // A previous edit/send is not permanent permission to reload an idle
        // conversation after every disconnect. Confirm current durable activity
        // before reattaching; explicit preparation and sending still take priority.
        if (threadId && agent.resumeRequestedThreadId === threadId && (!agent.socketInitialized || !agent.loadedThreadIds.has(threadId)) &&
          !agent.sendPromise && !agent.resumePromises.has(threadId) && !agent.runtimePromise) {
          const current = await readConversation(threadId, { signal: AbortSignal.timeout(12_000) });
          if (epoch !== agent.selectionEpoch || threadId !== agent.threadId) return;
          acceptThreadActivity(current);
          syncActiveTurnUi();
          if (!agent.sendPromise && !agent.resumePromises.has(threadId) && !agent.runtimePromise &&
            ["idle", "interrupted", "failed"].includes(threadActivity(threadId).state)) {
            agent.resumeRequestedThreadId = null;
            agent.connectionWanted = false;
            clearTimeout(agent.reconnectTimer);
            clearTimeout(agent.heartbeatTimer);
            $("#conversationConnection").classList.add("hidden");
            return;
          }
        }
        await startAgentRuntime({ allowStart: false });
        if (epoch !== agent.selectionEpoch || !agentRecoveryAllowed()) return;
        if (threadId && agent.resumeRequestedThreadId === threadId && !agent.loadedThreadIds.has(threadId)) await resumeAgentThreadOnSocket(threadId);
      })();
      const results = await Promise.allSettled([history, connection]);
      const failure = results.find((result) => result.status === "rejected");
      if (failure) throw failure.reason;
      agent.reconnectAttempt = 0;
      if (agent.recoveryNotice === $("#conversationNotice").textContent) setConversationNotice();
      agent.recoveryNotice = null;
      scheduleAgentHeartbeat();
    } catch (error) {
      if (epoch !== agent.selectionEpoch || !agent.connectionWanted) return;
      if (isAdminSessionExpired(error)) {
        stopAgentRecovery();
        setConversationNotice("登录已过期，请重新登录。输入内容仍保留。", "warning");
        return;
      }
      if (error.status === 403) {
        stopAgentRecovery();
        setConversationNotice(`请求未通过权限校验，请刷新页面后重试。输入内容仍保留。${error.message}`, "warning");
        return;
      }
      if (error.status === 404 || error.status === 410 || error.code === -32004) {
        stopAgentRecovery();
        setConversationNotice(`会话已删除或不可访问：${error.message}`, "error");
        return;
      }
      const connected = agent.socketInitialized && agent.socket?.readyState === WebSocket.OPEN;
      if (connected) {
        const node = dashboardNodes.get(agent.socketNodeId);
        setAgentRuntimeState(`已连接 ${node ? nodeUserName(node) : agent.socketNodeId}`, "online");
        agent.recoveryNotice = `恢复会话失败：${error.message}`;
        setConversationNotice(agent.recoveryNotice, "error");
      } else {
        setAgentRuntimeState(`连接暂时中断，正在自动重连… ${error.message}`, "offline");
      }
      scheduleAgentRecovery();
    }
  })();
  agent.recoveryPromise = operation;
  try { await operation; }
  finally { if (agent.recoveryPromise === operation) agent.recoveryPromise = null; }
}

function notificationThreadId(params = {}) {
  const turnId = params.turnId ?? params.turn?.id ?? null;
  return params.threadId ?? (turnId ? agent.turnThreads.get(turnId) : null) ?? null;
}

function notificationIsForOpenThread(params = {}) {
  const threadId = notificationThreadId(params);
  return !threadId || threadId === agent.threadId;
}

function syncActiveTurnUi() {
  agent.turnId = agent.threadId ? (agent.activeTurns.get(agent.threadId) ?? null) : null;
  $("#conversationMenuToggle").classList.toggle("hidden", !agent.threadId);
  $("#conversationDetailsToggle").classList.remove("hidden");
  $("#conversationNavToggle").classList.toggle("hidden", !agent.threadId);
  $("#conversationTimelineToggle").classList.toggle("hidden", !agent.threadId);
  // An expanded timeline follows a running conversation and settles once more.
  const running = !!agent.threadId && agent.activeTurns.has(agent.threadId), wasRunning = conversationTimeline.running;
  conversationTimeline.setRunning(running);
  // A finished conversation settles with one whole read.
  if (wasRunning && !running) void conversationTimeline.refresh({ full: true });
  syncConversationSendUi();
  renderReplyProgress();
  renderThreadStates();
}

function syncConversationSendUi() {
  if (agent.threadId && !collaboration.threadId && !collaboration.pending) collaboration.select(agent.threadId);
  syncAccountSidebar();
  void refreshConversationResidency();
  const selectedNode = $("#agentRuntimeNode")?.value;
  const busy = Boolean(agent.sendPromise || agent.forkPromise || agent.threadActionPromise);
  $("#threadFork").disabled = busy;
  $("#threadArchive").disabled = busy;
  $("#threadDelete").disabled = busy;
  syncTitleMenu();
  const running = agent.activeTurns.has(agent.threadId);
  const comparing = conversationBatches.comparing;
  const native = isNativeEngine(conversationEngine()), child = !comparing && !!currentAgentThread()?.subpath;
  const stopping = agent.interruptRequests.has(JSON.stringify([agent.threadId, agent.turnId]));
  $("#collaborationOpen").disabled = busy || comparing || child;
  $("#conversationSend").classList.toggle("hidden", !comparing && running);
  $("#conversationSend").disabled = busy || !composerDraftKey || composerDraftLoading || !selectedNode ||
    comparing || (native && (running || child));
  $("#conversationInput").disabled = !composerDraftKey || composerDraftLoading || child || comparing;
  syncComposerPlaceholder();
  $("#conversationInput").setAttribute("aria-label", `给 ${engineLabel(conversationEngine())} 发消息`);
  const stop = $("#agentInterrupt");
  stop.classList.toggle("hidden", comparing || !running);
  stop.disabled = stopping || !agent.turnId;
  stop.title = stopping ? "正在停止…" : !agent.turnId ? "正在确认运行状态…" : "停止 Agent";
  stop.setAttribute("aria-label", stop.title);
  $("#agentRuntimeNode").disabled = busy;
  $("#conversationAccount").disabled = busy || native && (running || child);
  $("#agentRuntimeAccount").disabled = busy;
  $("#conversationDetailsAccount").disabled = busy || native && (running || child);
  $("#agentNewThread").disabled = busy;
  $("#agentNewConversation").disabled = busy;
  $("#agentNewProject").disabled = busy;
  $("#conversationAttach").disabled = busy || !composerDraftKey || composerDraftLoading;
  $("#conversationCwd").disabled = busy || child;
  $("#claudePersistence").hidden = !native || !claudeHistoryAcknowledgementRequired(currentAgentThread());
  $("#claudeContinueLabel").hidden = running || child;
  $("#claudeContinue").disabled = running || child;
  $(".conversation-recovery-settings").classList.toggle("hidden", native);
  renderConversationModel();
  for (const button of $("#conversationTrace").querySelectorAll(".trace-fork")) button.disabled = busy;
  for (const button of $("#conversationAttachments").querySelectorAll("button")) button.disabled = !("uploadCancel" in button.dataset) && (busy || composerDraftLoading);
  for (const button of $("#agentThreadList").querySelectorAll("button[data-thread-id]")) button.disabled = busy;
  for (const button of $("#agentThreadList").querySelectorAll("button[data-project-new]")) button.disabled = busy || !button.dataset.projectNode;
  syncNewConversationSuggestions();
  syncCommandUi();
}

function conversationModelKey() {
  const node = selectedAccountNode();
  return JSON.stringify([$("#agentRuntimeNode").value, $("#conversationCwd").value.trim(), node?.nodeAccountId ?? "", node?.accountRevision ?? 0, node?.reportedAppServer?.runtimeId ?? "", node?.engine ?? "codex"]);
}

// A new conversation starts from the settings of the selected account's most recently active one.
function lastUsedConversationSettings() {
  const node = selectedAccountNode(), catalog = modelCatalogForConversation();
  if (agent.threadId || !node || !catalog) return null;
  if (agent.lastAccountSettings && agent.lastAccountSettings.key === node.nodeAccountId) {
    const settings = agent.lastAccountSettings.value;
    return { ...settings, model: catalog.models.some(item => item.model === settings.model) ? settings.model : null };
  }
  const latest = lastUsedAccountThread(node);
  if (!latest) return null;
  const resolved = resolveCatalogModel(catalog, latest.model, latest.reasoningEffort || null, node.engine || "codex");
  if (!resolved.model || !catalog.models.some(item => item.model === resolved.model)) return null;
  return { model: resolved.model, effort: resolved.effort || null, serviceTier: latest.serviceTier };
}

// The account's most recently active root conversation among the listed ones.
function lastUsedAccountThread(node) {
  const engine = node.engine || "codex", binding = node.nodeAccountId || "";
  let latest = null;
  for (const thread of agent.threads) {
    if ((thread.engine || "codex") !== engine || thread.parentThreadId || thread.subpath || !thread.model) continue;
    if ((thread.nodeAccountId || "") !== binding || (thread.runtimeNodeId || thread.sourceNodeId) !== node.nodeId) continue;
    if (!latest || (Date.parse(thread.updatedAt) || 0) > (Date.parse(latest.updatedAt) || 0)) latest = thread;
  }
  return latest;
}

async function loadLastAccountSettings() {
  const node = selectedAccountNode(), key = node?.nodeAccountId;
  if (agent.threadId || isNativeEngine(node?.engine) || !key || agent.lastAccountSettings?.key === key) return;
  if (agent.lastAccountSettingsJob?.key === key) return agent.lastAccountSettingsJob.promise;
  const job = { key };
  agent.lastAccountSettingsJob = job;
  job.promise = (async () => {
    try {
      const value = await api(`/v1/nodes/${node.nodeId}/codex-accounts/${key}/last-settings`);
      if (selectedAccountNode()?.nodeAccountId === key && !agent.threadId && agent.lastAccountSettingsJob === job) {
        agent.lastAccountSettings = { key, value };
        renderConversationModel();
      }
    } catch { /* Older Servers and offline reads retain the visible canonical fallback. */ }
    finally { if (agent.lastAccountSettingsJob === job) agent.lastAccountSettingsJob = null; }
  })();
  return job.promise;
}

function conversationSupportsFast() {
  const node = selectedAccountNode();
  if (!node) return false;
  // A Claude account allows Fast Mode; each conversation turns it on or off.
  if (node.engine === "claude") {
    return node.capabilities?.claudeFastModeV1 === true && node.reportedAppServer?.provider?.fastMode === true &&
      !currentAgentThread()?.subpath;
  }
  if (isNativeEngine(node.engine)) return false;
  const provider = node.reportedAppServer?.provider;
  if (provider?.id && provider.id !== "openai") return false;
  const type = node.accountSnapshot?.account?.type;
  return type ? type === "chatgpt" : provider?.credentialSource === "chatgpt";
}

function selectedConversationTier() {
  const node = selectedAccountNode();
  if (node?.engine === "claude") {
    // The account setting is the default until a conversation makes its own
    // choice. None of this waits for the model catalog, which may still be
    // loading when a message is sent.
    const lastUsed = agent.threadId ? null : lastUsedAccountThread(node)?.serviceTier;
    return agent.fastChoice ?? currentAgentThread()?.serviceTier ?? lastUsed ??
      (node.reportedAppServer?.provider?.fastMode === true ? "fast" : "default");
  }
  return agent.fastChoice ?? currentAgentThread()?.serviceTier ?? lastUsedConversationSettings()?.serviceTier ??
    modelCatalogForConversation()?.configuredServiceTier ?? "default";
}
function conversationIsFast() { return ["fast", "priority"].includes(selectedConversationTier()); }

function resolveCatalogModel(catalog, model, effort = null, engine = conversationEngine()) {
  if (!model) return { model: null, effort };
  if (engine !== "antigravity" || !catalog || catalog.models.some(item => item.model === model)) return { model, effort };
  const match = /^(.+)-(minimal|low|medium|high|xhigh|max)$/i.exec(model);
  if (!match) return { model, effort };
  const base = match[1], inferred = match[2].toLowerCase();
  const definition = catalog.models.find(item => item.model === base);
  if (!definition) return { model, effort };
  const supported = definition.supportedReasoningEfforts ?? [];
  if (!supported.some(item => item.reasoningEffort === inferred)) return { model, effort };
  return { model: base, effort: effort || inferred };
}

function selectedConversationModel() {
  const catalog = modelCatalogForConversation();
  const raw = agent.modelChoice || currentAgentThread()?.model || lastUsedConversationSettings()?.model || catalog?.defaultModel || null;
  return resolveCatalogModel(catalog, raw).model;
}

const reasoningEffortLabels = {
  max: "最高", minimal: "最低", low: "低", medium: "中", high: "高", xhigh: "很高", ultra: "极高",
};

function modelCatalogForConversation() {
  return agent.modelCatalogKey === conversationModelKey() ? agent.modelCatalog : null;
}

function conversationModelDefinition(model = selectedConversationModel()) {
  return modelCatalogForConversation()?.models.find(item => item.model === model) ?? null;
}

function conversationEffortOptions() {
  const catalog = modelCatalogForConversation(), definition = conversationModelDefinition();
  if (definition?.supportsEffort === false) return [];
  const model = selectedConversationModel();
  const thread = currentAgentThread();
  const resolvedThread = resolveCatalogModel(catalog, thread?.model, agent.threadReasoningEffort);
  const threadEffort = !thread?.model || resolvedThread.model === model ? resolvedThread.effort : null;
  const options = [...(definition?.supportedReasoningEfforts ?? [])];
  const known = new Set(options.map(option => option.reasoningEffort));
  for (const value of [agent.effortChoice, threadEffort,
    model === catalog?.defaultModel ? catalog?.configuredReasoningEffort : null,
    definition?.defaultReasoningEffort]) {
    if (typeof value === "string" && value && !known.has(value)) {
      options.push({ reasoningEffort: value, description: "节点或当前会话使用的强度" });
      known.add(value);
    }
  }
  return options;
}

function selectedConversationEffort() {
  const catalog = modelCatalogForConversation(), definition = conversationModelDefinition();
  if (definition?.supportsEffort === false) return null;
  const supported = new Set(conversationEffortOptions().map(option => option.reasoningEffort));
  const model = selectedConversationModel(), lastUsed = lastUsedConversationSettings();
  const thread = currentAgentThread();
  const resolvedThread = resolveCatalogModel(catalog, thread?.model, agent.threadReasoningEffort);
  const threadEffort = !thread?.model || resolvedThread.model === model ? resolvedThread.effort : null;
  for (const value of [agent.effortChoice, threadEffort,
    lastUsed?.model === model ? lastUsed.effort : null,
    model === catalog?.defaultModel ? catalog?.configuredReasoningEffort : null,
    definition?.defaultReasoningEffort]) {
    if (typeof value === "string" && value && supported.has(value)) return value;
  }
  return null;
}

function effortLabel(value) {
  return reasoningEffortLabels[value] ?? value;
}

function renderModelChoices(menu, models, selected, defaultModel) {
  menu.replaceChildren();
  for (const model of models) {
    const option = element("button", "composer-choice-option");
    option.type = "button";
    option.role = "option";
    option.dataset.modelChoice = model.model;
    option.setAttribute("aria-selected", String(model.model === selected));
    const detail = [model.model !== model.displayName ? model.model : "", model.description,
      model.model === defaultModel ? "默认" : ""].filter(Boolean).join(" · ");
    option.append(element("strong", "", model.displayName || model.model));
    if (detail) option.append(element("small", "", detail));
    option.addEventListener("click", () => {
      chooseConversationModel(model.model);
      menu.hidePopover();
      renderConversationModel();
    });
    menu.append(option);
  }
}

function renderEffortChoices(menu, efforts, selected) {
  menu.replaceChildren();
  for (const effort of efforts) {
    const option = element("button", "composer-choice-option");
    option.type = "button";
    option.role = "option";
    option.dataset.effortChoice = effort.reasoningEffort;
    option.setAttribute("aria-selected", String(effort.reasoningEffort === selected));
    option.append(element("strong", "", effortLabel(effort.reasoningEffort)));
    if (effort.description) option.append(element("small", "", effort.description));
    option.addEventListener("click", () => {
      agent.effortChoice = effort.reasoningEffort;
      menu.hidePopover();
      renderConversationModel();
    });
    menu.append(option);
  }
}

function chooseConversationModel(model) {
  const previousEffort = selectedConversationEffort();
  agent.modelChoice = model;
  const next = conversationModelDefinition(model)?.supportedReasoningEfforts ?? [];
  agent.effortChoice = next.some(item => item.reasoningEffort === previousEffort) ? previousEffort : null;
}

function renderConversationModel() {
  const select = $("#conversationModelSelect"), modelMenu = $("#conversationModelMenu");
  const effortSelect = $("#conversationEffortSelect"), effortMenu = $("#conversationEffortMenu");
  const catalog = modelCatalogForConversation();
  const model = selectedConversationModel();
  const models = [...(catalog?.models ?? [])];
  if (model && !models.some(item => item.model === model)) models.unshift({ model, displayName: model, description: "当前会话使用的模型", supportedReasoningEfforts: [] });
  const waiting = Boolean(agent.modelCatalogJob?.key === conversationModelKey());
  const placeholder = waiting ? "正在读取模型…" : agent.threadId ? "模型未记录" : "节点默认模型";
  const efforts = conversationEffortOptions(), effort = selectedConversationEffort();
  const signature = JSON.stringify([models, model, catalog?.defaultModel, placeholder, efforts, effort]);
  if (select.dataset.signature !== signature) {
    renderModelChoices(modelMenu, models, model, catalog?.defaultModel);
    renderEffortChoices(effortMenu, efforts, effort);
    select.value = model || "";
    effortSelect.value = effort || "";
    select.dataset.signature = signature;
  }
  const busy = Boolean(agent.sendPromise || agent.forkPromise || agent.threadActionPromise || agent.activeTurns.has(agent.threadId));
  const fast = $("#conversationFast");
  fast.classList.toggle("hidden", !conversationSupportsFast());
  fast.disabled = busy;
  fast.setAttribute("aria-pressed", String(conversationIsFast()));
  fast.textContent = `Fast · ${conversationIsFast() ? "开" : "关"}`;
  fast.title = conversationEngine() !== "claude" ? "Fast 会消耗更多额度；新对话沿用此账号上一次对话的设置"
    : conversationModelDefinition()?.supportsFastMode === false ? "当前模型不支持 Fast Mode，开启后仍按标准速度运行"
    : "Fast Mode 按快速模式价格计费；每个对话单独开关，新对话沿用此账号上一次对话的设置";
  select.disabled = busy || !catalog?.models.length;
  const error = agent.modelCatalogError;
  $("#conversationModelLabel").textContent = conversationModelDefinition()?.displayName || model || placeholder;
  select.title = error || (agent.threadId ? "选择下一轮使用的模型" : "来自运行节点与项目目录的 Codex 配置");
  effortSelect.disabled = busy || !efforts.length;
  $("#conversationEffortLabel").textContent = effort ? `思考 · ${effortLabel(effort)}` : "思考强度";
  effortSelect.title = effort ? `思考强度：${effortLabel(effort)}` : "当前模型未提供思考强度";
  if (select.disabled && modelMenu.matches(":popover-open")) modelMenu.hidePopover();
  if (effortSelect.disabled && effortMenu.matches(":popover-open")) effortMenu.hidePopover();
  $("#conversationModelStatus").textContent = error || (waiting ? "正在读取模型" : model
    ? `本轮模型：${model}${effort ? `；思考强度：${effortLabel(effort)}` : ""}` : placeholder);
  const details = $("#conversationDetails");
  const current = (details.dataset.threadId || null) === (agent.threadId || null);
  $("#conversationDetailsSettings").classList.toggle("hidden", !current);
  $("#claudeReconcile").hidden = !current || !isNativeEngine(conversationEngine()) || !!currentAgentThread()?.subpath || !agent.activeTurns.has(agent.threadId);
  const detailsModel = $("#conversationDetailsModel"), detailsEffort = $("#conversationDetailsEffort");
  if (detailsModel.dataset.signature !== signature) {
    detailsModel.replaceChildren(...(models.length ? models.map(item => new Option(item.displayName || item.model, item.model)) : [new Option(placeholder, "")]));
    detailsEffort.replaceChildren(...(efforts.length ? efforts.map(item => new Option(effortLabel(item.reasoningEffort), item.reasoningEffort)) : [new Option("当前模型未提供思考强度", "")]));
    detailsModel.value = model || "";
    detailsEffort.value = effort || "";
    detailsModel.dataset.signature = signature;
  }
  detailsModel.disabled = !current || select.disabled;
  detailsEffort.disabled = !current || effortSelect.disabled;
  $("#conversationDetailsModelStatus").textContent = error || (waiting ? "正在读取模型…" : busy ? "当前操作完成后可修改" : "用于下一条消息");
}

function positionComposerChoiceMenu(menu, toggle) {
  const viewport = window.visualViewport;
  const viewportLeft = viewport?.offsetLeft ?? 0, viewportTop = viewport?.offsetTop ?? 0;
  const viewportWidth = viewport?.width ?? innerWidth, viewportHeight = viewport?.height ?? innerHeight;
  menu.style.visibility = "hidden";
  menu.showPopover();
  const trigger = toggle.getBoundingClientRect(), bounds = menu.getBoundingClientRect();
  const left = Math.max(viewportLeft + 8, Math.min(trigger.left, viewportLeft + viewportWidth - bounds.width - 8));
  const above = trigger.top - bounds.height - 6;
  const below = trigger.bottom + 6;
  const top = above >= viewportTop + 8 ? above : Math.min(below, viewportTop + viewportHeight - bounds.height - 8);
  menu.style.left = `${left}px`;
  menu.style.top = `${Math.max(viewportTop + 8, top)}px`;
  menu.style.visibility = "";
}

function installComposerChoiceMenu(toggle, menu) {
  toggle.addEventListener("click", () => {
    if (menu.matches(":popover-open")) menu.hidePopover();
    else positionComposerChoiceMenu(menu, toggle);
  });
  toggle.addEventListener("keydown", event => {
    if (!["ArrowDown", "ArrowUp"].includes(event.key)) return;
    event.preventDefault();
    if (!menu.matches(":popover-open")) positionComposerChoiceMenu(menu, toggle);
    const options = [...menu.querySelectorAll(".composer-choice-option:not(:disabled)")];
    (event.key === "ArrowUp" ? options.at(-1) : options.find(option => option.getAttribute("aria-selected") === "true") ?? options[0])?.focus();
  });
  menu.addEventListener("toggle", event => toggle.setAttribute("aria-expanded", String(event.newState === "open")));
  menu.addEventListener("keydown", event => {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      menu.hidePopover();
      toggle.focus();
      return;
    }
    if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
    const options = [...menu.querySelectorAll(".composer-choice-option:not(:disabled)")];
    const index = options.indexOf(document.activeElement);
    const next = event.key === "Home" ? 0 : event.key === "End" ? options.length - 1
      : (index + (event.key === "ArrowUp" ? -1 : 1) + options.length) % options.length;
    options[next]?.focus();
    event.preventDefault();
  });
}

// Model lists change only with node configuration; show the last list at once
// and revalidate it in the background after five minutes.
const modelCatalogSnapshots = new Map();

function rememberModelCatalog(key, catalog, at) {
  modelCatalogSnapshots.delete(key);
  modelCatalogSnapshots.set(key, { catalog, at });
  while (modelCatalogSnapshots.size > 24) modelCatalogSnapshots.delete(modelCatalogSnapshots.keys().next().value);
  clientCache.writeSnapshot("models", [...modelCatalogSnapshots]);
}

async function loadConversationModels({ refresh = false } = {}) {
  void loadLastAccountSettings();
  const node = selectedAccountNode(), key = conversationModelKey();
  if (agent.modelCatalogJob?.key === key) return agent.modelCatalogJob.promise;
  if (agent.modelCatalogKey !== key) {
    const saved = modelCatalogSnapshots.get(key);
    agent.modelCatalog = saved?.catalog ?? null; agent.modelCatalogLoadedAt = saved?.at ?? 0; agent.modelCatalogError = "";
  }
  const staleNativeCatalog = isNativeEngine(node?.engine) && (agent.modelCatalog?.catalogFormat || 0) < 2;
  if (!refresh && agent.modelCatalog && !staleNativeCatalog && Date.now() - agent.modelCatalogLoadedAt < 300_000) { agent.modelCatalogKey = key; renderConversationModel(); return; }
  agent.modelCatalogKey = key;
  if (node?.status !== "online" || !isNativeEngine(node.engine) && node.reportedAppServer?.status !== "running") { renderConversationModel(); return; }
  const job = { key };
  agent.modelCatalogJob = job;
  renderConversationModel();
  job.promise = (async () => {
    try {
      const catalog = isNativeEngine(node.engine) ? await nativeRuntime(node.engine).models(node) : await readModelCatalog(node.nodeId, $("#conversationCwd").value.trim(), { refresh, nodeAccountId: node.nodeAccountId, accountRevision: node.accountRevision, runtimeId: node.reportedAppServer?.runtimeId });
      if (conversationModelKey() !== key || agent.modelCatalogJob !== job) return;
      agent.modelCatalog = catalog;
      agent.modelCatalogLoadedAt = Date.now();
      agent.modelCatalogError = "";
      rememberModelCatalog(key, catalog, agent.modelCatalogLoadedAt);
    } catch (error) {
      if (conversationModelKey() === key && agent.modelCatalogJob === job) agent.modelCatalogError = error.message;
    } finally {
      if (agent.modelCatalogJob === job) agent.modelCatalogJob = null;
      renderConversationModel();
      syncCommandUi();
    }
  })();
  return job.promise;
}

function closeAgentSocket({ preserveSubmission = false, resetTurnState = false } = {}) {
  replyProgress.clear(preserveSubmission ? agent.replySubmission : null);
  // The turn may still be running, but its last streaming phase is no longer
  // known after disconnect. Do not present stale thinking as live activity.
  agent.turnActivity.clear();
  agent.runtimeStartEpoch++;
  const socket = agent.socket;
  agent.socket = null;
  agent.socketNodeId = null;
  agent.socketAccountId = null;
  agent.socketInitialized = false;
  agent.loadedThreadIds.clear();
  agent.resumePromises.clear();
  $("#resumeProgress").classList.add("hidden");
  clearTimeout(agent.heartbeatTimer);
  for (const pending of agent.pending.values()) pending.reject(new Error("App Server connection closed"));
  agent.pending.clear();
  agent.turnStateRequests.clear();
  // A transport disconnect does not end the Codex turn. Keep the stop control
  // visible (disabled offline) until a completion event or a fresh turn read.
  if (resetTurnState) {
    agent.persistedActivity.clear();
    agent.tokenUsages.clear();
    agent.costEstimates.clear();
    agent.costRetryAfter.clear();
    agent.readStates.clear();
    clearTimeout(agent.readTimer);
    agent.readTimer = null;
    agent.liveActivity.clear();
    agent.activityCheckedAt = 0;
    agent.activeTurns.clear();
    agent.turnThreads.clear();
    agent.turnTimings.clear();
  }
  syncActiveTurnUi();
  if (socket && socket.readyState < WebSocket.CLOSING) socket.close(1000, "client closed");
  syncConversationSendUi();
}

function rpc(method, params = {}, timeoutMs = 60_000) {
  if (!agent.socket || agent.socket.readyState !== WebSocket.OPEN) return Promise.reject(new Error("App Server 尚未连接"));
  const id = ++agent.requestId;
  return new Promise((resolve, reject) => {
    const timer = timeoutMs == null ? null : setTimeout(() => {
      agent.pending.delete(id);
      reject(new Error(`${method} 请求超时`));
    }, timeoutMs);
    agent.pending.set(id, {
      resolve: (value) => { clearTimeout(timer); resolve(value); },
      reject: (error) => { clearTimeout(timer); reject(error); },
    });
    try { agent.socket.send(JSON.stringify({ id, method, params })); }
    catch (error) { agent.pending.delete(id); clearTimeout(timer); reject(error); }
  });
}

function traceText(value) {
  if (typeof value === "string") return value;
  if (!value) return "";
  if (Array.isArray(value)) return value.map(traceText).filter(Boolean).join("\n");
  if (typeof value === "object") {
    if (typeof value.text === "string") return value.text;
    if (typeof value.inputText === "string") return value.inputText;
    if (value.content) return traceText(value.content);
  }
  return "";
}

function traceUsesMarkdown(kind) {
  return ["user", "assistant", "reasoning"].includes(kind);
}

function currentAgentThread() {
  return agent.threads.find((thread) => thread.threadId === agent.threadId) ?? null;
}

function conversationNodeCandidates() {
  const thread = currentAgentThread();
  return [...new Set([
    agent.threadRuntimeNodeId,
    agent.previousRuntimeNodeId,
    thread?.runtimeNodeId,
    thread?.sourceNodeId,
    agent.socketNodeId,
    $("#agentRuntimeNode")?.value,
  ].filter(Boolean))];
}

// File references in Agent output: the owning Node confirms which written
// paths exist before they become links (see file-links.js).
const fileNodeName = (nodeId) => dashboardNodes.has(nodeId) ? nodeDisplayName(nodeId) : "所属 Node";
const fileLinks = new FileLinks({
  post: (path, body) => api(path, { method: "POST", body: JSON.stringify(body) }),
  node: (nodeId) => dashboardNodes.get(nodeId),
  nodeName: fileNodeName,
  preview: (reference, context) => { void openNodeFile(reference.path, reference.line ?? null, context, { type: reference.type }); },
  notify: (message) => toast(message),
});

function decorateTraceFileReferences(root, fileReferences = new Map(), context = {}) {
  fileLinks.decorate(root, fileReferences, context);
}

function createTraceCopyButton(card) {
  // Cloned for every card: a long conversation has thousands of them.
  let template = createTraceCopyButton.template;
  if (!template) {
    template = createTraceCopyButton.template = element("button", "trace-copy");
    template.type = "button";
    template.title = "复制消息原文（保留 Markdown）";
    template.setAttribute("aria-label", "复制这条消息的原文");
    template.innerHTML = '<svg viewBox="0 0 16 16" aria-hidden="true"><rect x="5.25" y="5.25" width="8" height="8" rx="1.25"></rect><path d="M10.75 5.25V3.5c0-.69-.56-1.25-1.25-1.25h-6c-.69 0-1.25.56-1.25 1.25v6c0 .69.56 1.25 1.25 1.25h1.75"></path></svg>';
  }
  const button = template.cloneNode(true);
  button.addEventListener("click", async (event) => {
    event?.preventDefault();
    event?.stopPropagation();
    // Read at click time: the same card may still be receiving streamed deltas.
    const source = card.querySelector(".trace-body")._miraSource ?? "";
    if (!source || button.disabled) return;
    button.disabled = true;
    try {
      await navigator.clipboard.writeText(source);
      toast("消息原文已复制");
    } catch {
      toast("浏览器未允许复制，请选中消息手动复制");
    } finally {
      button.disabled = false;
    }
  });
  return button;
}

function createTraceForkButton(card) {
  let template = createTraceForkButton.template;
  if (!template) {
    template = createTraceForkButton.template = element("button", "trace-fork");
    template.type = "button";
    template.hidden = true;
    template.title = "从此轮结束位置分支新对话（仅分支对话上下文，不会回滚本地文件）";
    template.setAttribute("aria-label", "从此轮结束位置分支新对话");
    template.innerHTML = '<svg viewBox="0 0 16 16" aria-hidden="true"><circle cx="4.5" cy="3.75" r="1.5"></circle><circle cx="11.5" cy="3.75" r="1.5"></circle><circle cx="4.5" cy="12.25" r="1.5"></circle><path d="M4.5 5.25v5.5M11.5 5.25c0 2.5-1.5 3.25-4.5 3.25H4.5"></path></svg>';
  }
  const button = template.cloneNode(true);
  button.addEventListener("click", (event) => {
    event?.preventDefault();
    event?.stopPropagation();
    const turnId = card.dataset.turnId;
    if (!turnId || !agent.threadId || button.disabled) return;
    void forkConversation(agent.threadId, { lastTurnId: turnId });
  });
  return button;
}

function setTraceMetadata(card, options = {}) {
  const footer = card.querySelector(".trace-footer");
  if (!footer) return;
  if (Object.hasOwn(options, "completedAt")) card._miraCompletedAt = options.completedAt;
  if (Object.hasOwn(options, "elapsedMs")) card._miraElapsedMs = options.elapsedMs;
  if (Object.hasOwn(options, "timingScope")) card._miraTimingScope = options.timingScope;
  if (Object.hasOwn(options, "elapsedApproximate")) card._miraElapsedApproximate = options.elapsedApproximate;
  if (Object.hasOwn(options, "turnForkable")) card._miraTurnForkable = options.turnForkable;
  for (const field of ["turnCompletedAt", "turnElapsedMs", "turnElapsedApproximate", "turnCostEstimate", "turnOutputRate"]) {
    if (options[field] != null) card[`_mira${field[0].toUpperCase()}${field.slice(1)}`] = options[field];
  }
  const clock = card._miraTimingScope === "turn" ? "" : traceClock(card._miraCompletedAt);
  setFooterText(footer.querySelector(".trace-completed"), clock,
    card._miraTimingScope === "recorded" ? "消息记录时间" : "消息时间");
}

// Footers of unchanged turns are revisited often; identical writes would still
// invalidate layout of the whole conversation.
function setFooterText(node, text, title) {
  if (node.textContent !== text) node.textContent = text;
  if (node.hidden === Boolean(text)) node.hidden = !text;
  if (title !== undefined && node.title !== title) node.title = title;
}

// One turn ID, a set of them, or null for every turn.
function refreshTurnFooters(turnIds = null) {
  const selected = turnIds == null ? null : turnIds instanceof Set ? turnIds : new Set([turnIds]);
  const turns = new Map();
  const thread = currentAgentThread();
  const activeTurnId = agent.activeTurns.get(agent.threadId);
  const forkBusy = Boolean(agent.sendPromise || agent.forkPromise || agent.threadActionPromise);
  for (const card of $("#conversationTrace").querySelectorAll(".trace-card.assistant")) {
    const id = card.dataset.turnId;
    if (selected && !selected.has(id)) continue;
    setTraceMetadata(card);
    if (!id || !card.querySelector(".trace-body")._miraSource) {
      for (const part of ["elapsed", "rate", "cost"]) setFooterText(card.querySelector(`.trace-${part}`), "");
      const fork = card.querySelector(".trace-fork");
      if (fork) fork.hidden = true;
      continue;
    }
    if (!turns.has(id)) turns.set(id, []);
    turns.get(id).push(card);
  }
  for (const [id, cards] of turns) {
    const last = cards.at(-1);
    for (const card of cards) if (card !== last) {
      for (const part of ["elapsed", "rate", "cost"]) setFooterText(card.querySelector(`.trace-${part}`), "");
      const fork = card.querySelector(".trace-fork");
      if (fork) fork.hidden = true;
    }
    const stored = cards.findLast((card) => Number.isFinite(card._miraTurnElapsedMs));
    const legacy = cards.findLast((card) => card._miraTimingScope === "turn" && Number.isFinite(card._miraElapsedMs));
    const live = agent.turnTimings.get(id);
    const elapsedMs = stored?._miraTurnElapsedMs ?? (live?.completedAt ? live.elapsedMs : null) ?? legacy?._miraElapsedMs;
    const completedAt = stored?._miraTurnCompletedAt ?? cards.findLast((card) => card._miraTurnCompletedAt)?._miraTurnCompletedAt ?? live?.completedAt ?? legacy?._miraCompletedAt;
    const approximate = stored?._miraTurnElapsedApproximate ?? live?.elapsedApproximate ?? legacy?._miraElapsedApproximate;
    const costEstimate = cards.findLast((card) => card._miraTurnCostEstimate)?._miraTurnCostEstimate;
    // Claude derives the rate from loaded events; Codex receives it with the cost.
    const outputRate = cards.findLast((card) => card._miraTurnOutputRate)?._miraTurnOutputRate ?? costEstimate?.outputRate;
    const forkable = cards.findLast((card) => card._miraTurnForkable !== undefined)?._miraTurnForkable;
    // Retain the aggregate through a disconnect or a refresh before storage catches up.
    setTraceMetadata(last, { turnCompletedAt: completedAt, turnElapsedMs: elapsedMs,
      turnElapsedApproximate: approximate, ...(costEstimate ? { turnCostEstimate: costEstimate } : {}) });
    const duration = formatActivityDuration(elapsedMs);
    setFooterText(last.querySelector(".trace-elapsed"), duration ? `本轮总耗时${approximate ? "约" : ""} ${duration}` : "");
    const finished = Boolean(completedAt || duration);
    const rate = finished ? formatOutputRate(outputRate) : "";
    setFooterText(last.querySelector(".trace-rate"), rate ? `输出 ${rate}` : "", rate
      ? `端到端输出速率：${outputRate.outputTokens.toLocaleString("zh-CN")} 个输出 token ÷ 模型请求耗时 ${formatActivityDuration(outputRate.activeMs)}（含排队、重试与思考，不含工具执行）`
      : "");
    let title = costEstimate?.status === "partial"
      ? `部分请求已计价：${formatEstimatedCost(costEstimate.amount)} · Standard 公开价，非套餐实际扣费`
      : costEstimate?.status === "complete"
        ? `API 估算：${formatEstimatedCost(costEstimate.amount)} · Standard 公开价，非套餐实际扣费`
        : "暂无法估算本轮费用：缺少请求用量、模型或对应价格";
    if (costEstimate?.basis === "claude_sdk") title = `Claude SDK 估算：${formatEstimatedCost(costEstimate.amount)}，网关实际扣费可能不同${costEstimate.status === "partial" ? "；部分记录缺失" : ""}`;
    if (costEstimate?.running) title = costEstimate.note;
    setFooterText(last.querySelector(".trace-cost"), finished ? `费用 ${compactCost(costEstimate)}` : "", title ?? "");
    const clock = last.querySelector(".trace-completed");
    if (clock.hidden && traceClock(completedAt)) {
      setFooterText(clock, traceClock(completedAt), "本轮结束时间（历史未记录单条消息时间）");
    }
    const fork = last.querySelector(".trace-fork");
    if (fork) {
      const canFork = Boolean(agent.threadId && id && (finished || forkable === true) && forkable !== false && !thread?.subpath && activeTurnId !== id);
      fork.hidden = !canFork;
      fork.disabled = forkBusy;
    }
  }
}

function updateTraceBodyState(card, value, kind) {
  const node = card.querySelector(".trace-body");
  node._miraSource = value;
  node.hidden = value.length === 0;
  card.classList.toggle("trace-card-empty", value.length === 0);
  const copy = card.querySelector(".trace-copy");
  if (copy) copy.hidden = value.length === 0;
  if (kind === "reasoning" && card._miraExpandable) {
    card.querySelector(".trace-kind").textContent = reasoningHeading(value);
    const group = card._miraToolGroup ?? card.closest(".tool-group");
    if (!group?._miraToolCount) updateToolGroup(group);
  }
}

function cancelTraceStreamRender(card) {
  const pending = traceStreamRenders.get(card);
  if (!pending) return;
  cancelAnimationFrame(pending.frame);
  traceStreamRenders.delete(card);
}

// Reserve roughly the height a body will take. A wide (CJK) character takes two columns.
function estimatedTraceHeight(value, width) {
  const columns = Math.max(20, Math.min(808, width - 48) / 8);
  let lines = 1, column = 0;
  for (let index = 0; index < value.length; index++) {
    const code = value.charCodeAt(index);
    if (code === 10) { lines++; column = 0; continue; }
    const size = code >= 0x2e80 ? 2 : 1;
    if (column + size > columns) { lines++; column = 0; }
    column += size;
  }
  return Math.max(24, lines * 25);
}

function setTraceBody(card, body, kind = card.dataset.traceKind) {
  const value = body ?? "";
  const node = card.querySelector(".trace-body");
  if (node._miraSource !== value) node._miraMeasuredHeight = undefined;
  cancelTraceStreamRender(card);
  node._miraStreamText = null;
  updateTraceBodyState(card, value, kind);
  const markdown = traceUsesMarkdown(kind);
  node.classList.toggle("markdown-body", markdown);
  const collapsible = ["tool", "reasoning", "compaction", "recovery"].includes(card.dataset.traceKind);
  if (card.dataset.traceKind !== "question" &&
      (!card._miraViewportVisible || collapsible && !card.querySelector(".trace-detail").open)) {
    card._miraDeferredBody = true;
    // Only prose occupies space while its contents are absent. Tool details are
    // already hidden by <details>; their group has independent lightweight rows.
    if (!collapsible) {
      const height = node._miraMeasuredHeight ?? estimatedTraceHeight(value, traceViewport().width);
      if (value && node.style.minHeight !== `${height}px`) node.style.minHeight = `${height}px`;
    }
    if (node.firstChild) node.replaceChildren();
    return;
  }
  card._miraDeferredBody = false;
  if (node.style.minHeight) node.style.minHeight = "";
  if (markdown) {
    const fileReferences = new Map();
    const sourceContext = card._miraFileContext ?? {};
    const html = marked.parse(value, { walkTokens(token) {
      if (token.type !== "link" && token.type !== "image") return;
      const reference = fileLinks.linkReference(token.href);
      if (!reference) return;
      // Keep local paths out of browser URLs: DOMPurify correctly rejects C:
      // and file: schemes. Restore them only as Node file actions after sanitizing.
      token.href = `#mira-node-file-${crypto.randomUUID()}`;
      fileReferences.set(token.href, reference);
    } });
    node.innerHTML = DOMPurify.sanitize(html);
    decorateTraceFileReferences(node, fileReferences, sourceContext);
    decorateMarkdown(node, () => {
      const scroller = traceScroller();
      const follow = traceNearBottom(scroller);
      const top = scroller.scrollTop;
      return () => {
        if (follow) scrollTraceToBottom(scroller);
        else scroller.scrollTop = top;
      };
    });
  }
  else node.textContent = value;
}

function queueTraceStreamRender(card, value, kind, follow, delta = null) {
  const node = card.querySelector(".trace-body");
  if (!card._miraViewportVisible || card._miraExpandable && !card.querySelector(".trace-detail").open) {
    setTraceBody(card, value, kind);
    return;
  }
  const queued = traceStreamRenders.get(card);
  // Capture the scroll intent before the first mutation in a frame. Subsequent
  // deltas append text without forcing a layout or waiting for another frame.
  const shouldFollow = queued ? queued.follow : follow && traceNearBottom();
  const scrollTop = queued ? queued.scrollTop : traceScroller().scrollTop;
  const previous = node._miraSource ?? "";
  node._miraSource = value;
  if (node._miraStreamText?.parentNode === node && delta !== null &&
      node._miraStreamText.length === previous.length) {
    node._miraStreamText.appendData(delta);
  } else if (node._miraStreamText?.parentNode === node && value.startsWith(node._miraStreamText.data)) {
    node._miraStreamText.appendData(value.slice(node._miraStreamText.length));
  } else {
    node._miraStreamText = document.createTextNode(value);
    node.replaceChildren(node._miraStreamText);
  }
  if (node.hidden || node.classList.contains("markdown-body")) {
    updateTraceBodyState(card, value, kind);
    node.classList.remove("markdown-body");
  }
  if (queued) {
    return;
  }
  const pending = { follow: shouldFollow, scrollTop, frame: null };
  pending.frame = requestAnimationFrame(() => {
    traceStreamRenders.delete(card);
    if (!card.isConnected) return;
    const trace = $("#conversationTrace");
    const source = node._miraSource ?? "";
    updateTraceBodyState(card, source, kind);
    // Parsing and sanitizing the entire accumulated Markdown for every token is
    // quadratic. Keep live output cheap and lossless, then fully typeset the
    // authoritative item once item/completed arrives.
    if (pending.follow && traceScroller().scrollTop === pending.scrollTop) scrollTraceToBottom(trace);
  });
  traceStreamRenders.set(card, pending);
}

function traceScroller() { return $("#conversationScroll"); }

function traceViewport() {
  return traceViewport.renderer ??= new ViewportRenderer(traceScroller(), $("#conversationTrace"));
}

function watchTraceBody(card) {
  if (["image", "question"].includes(card.dataset.traceKind)) return;
  traceViewport().watch(card, () => {
    card._miraViewportVisible = true;
    if (card._miraDeferredBody) setTraceBody(card, card.querySelector(".trace-body")._miraSource, card.dataset.traceKind);
  }, height => {
    card._miraViewportVisible = false;
    const body = card.querySelector(".trace-body");
    if (height) {
      body._miraMeasuredHeight = height;
      body.style.minHeight = `${height}px`;
    }
    cancelTraceStreamRender(card);
    body.replaceChildren();
    card._miraDeferredBody = true;
  }, {
    shown: card._miraViewportVisible === true,
    measure: () => ["tool", "reasoning", "compaction", "recovery"].includes(card.dataset.traceKind) ? 0
      : card.querySelector(".trace-body").getBoundingClientRect().height,
  });
}

function traceNearBottom(_trace, threshold = 96) {
  const scroller = traceScroller();
  // A final chunk can grow by more than the threshold before its queued
  // frame runs. Completion and history rendering can cancel that frame.
  const pending = traceStreamRenders.get($("#conversationTrace").lastElementChild);
  const following = pending?.follow && scroller.scrollTop === pending.scrollTop;
  return conversationScroll(scroller).nearBottom(following ? Infinity : threshold);
}

function scrollTraceToBottom() {
  conversationScroll(traceScroller()).toBottom();
}

function updateToolGroup(group) {
  if (!group) return;
  const entries = [...(group._miraEntries?.values() ?? [])];
  const tools = entries.filter(entry => (entry.card?.dataset.traceKind ?? entry.item?.kind) === "tool");
  group._miraToolCount = tools.length;
  if (!tools.length) {
    // Thinking between two replies, without any tool call.
    const thoughts = entries.filter(entry => (entry.card?.dataset.traceKind ?? entry.item?.kind) === "reasoning");
    group.querySelector(".tool-group-total").textContent = thoughts.length > 1 ? `思考 · ${thoughts.length} 段` : "思考";
    const latest = thoughts.at(-1);
    group.querySelector(".tool-group-latest").textContent = reasoningHeading(latest?.card?.querySelector(".trace-body")._miraSource ?? latest?.item?.body);
    group.querySelector(".tool-group-counts").textContent = "";
    group.classList.remove("has-running-tool");
    return;
  }
  const activities = tools.map(({ card, item }) => card?._miraActivity ?? item?.activity ?? {
    status: activityStatus(card?.dataset.traceStatus ?? item?.status),
    actions: [{ kind: "tool", label: card?.dataset.traceTitle || item?.title || "工具" }],
  });
  const running = activities.filter((activity) => activity.status === "running").length;
  group.querySelector(".tool-group-total").textContent = `工具调用 · ${tools.length} 次${running ? ` · ${running} 运行中` : ""}`;
  group.querySelector(".tool-group-counts").textContent = summarizeActivities(activities);
  const latest = activities.findLast((activity) => activity.status === "running") ?? activities.at(-1);
  const duration = formatActivityDuration(latest?.durationMs);
  group.querySelector(".tool-group-latest").textContent = `${activitySummary(latest)}${duration ? ` · ${duration}` : ""}`;
  group.classList.toggle("has-running-tool", running > 0);
}

// Tool calls and the thinking between them collapse into one row; a proposed
// plan and all replies stay in the conversation itself.
function groupedTrace(kind, title, options = {}) {
  return options.collapseTools !== false && (kind === "tool" || (kind === "reasoning" && title !== "计划"));
}

function createToolGroup(turnId = "") {
  const group = element("details", "tool-group");
  group.dataset.turnId = turnId;
  group._miraEntries = new Map();
  const summary = element("summary", "tool-group-summary");
  summary.append(element("span", "tool-group-total"), element("span", "tool-group-latest"), element("span", "tool-group-counts"));
  group.append(summary, element("div", "tool-group-items"));
  group.addEventListener("toggle", () => {
    if (group.open) { mountToolGroup(group); traceViewport().settle(); }
    else {
      for (const entry of group._miraEntries.values()) {
        if (entry.row) traceViewport().forget(entry.row);
        if (entry.card) traceViewport().forget(entry.card);
        if (androidReader && entry.item && entry.card?._miraItem === entry.item) {
          traceCardIndex.delete(entry.card.dataset.traceKey);
          if (entry.card._miraLiveKey) traceCardIndex.delete(entry.card._miraLiveKey);
          entry.card = null;
        }
        entry.row = null;
      }
      group.querySelector(".tool-group-items").replaceChildren();
    }
  });
  return group;
}

function ensureToolGroup(trace, turnId = "", before = null) {
  const previous = before ? before.previousElementSibling : trace.lastElementChild;
  if (previous?.classList.contains("tool-group") && previous.dataset.turnId === turnId) return previous;
  const group = createToolGroup(turnId);
  trace.insertBefore(group, before);
  return group;
}

function materializeToolEntry(group, key, entry) {
  if (entry.card) return entry.card;
  const item = entry.item;
  return upsertTrace(key, item.kind, item.title, item.body, item.status, {
    ...transcriptTraceOptions(item), skipLookup: true, deferToolGroup: true, group,
  });
}

function mountToolGroup(group) {
  const host = group.querySelector(".tool-group-items");
  let cursor = host.firstChild;
  for (const [key, entry] of group._miraEntries) {
    if (entry.row) {
      // Rows follow entry order even when an entry arrived before them.
      if (entry.row === cursor) cursor = cursor.nextSibling;
      else host.insertBefore(entry.row, cursor);
      continue;
    }
    const row = entry.row = element("div", "tool-row-placeholder");
    row.style.minHeight = `${entry.height ?? 32}px`;
    host.insertBefore(row, cursor);
    // Reconciliation must preserve an already visible expanded body before
    // restoring scrollTop; an asynchronous observer cannot do that after paint.
    if (entry.card?._miraViewportVisible) {
      row.append(entry.card);
      row.style.minHeight = "";
      watchTraceBody(entry.card);
    }
    traceViewport().watch(row, () => {
      const owner = entry.card?._miraToolGroup ?? group;
      if (!owner.open) return;
      const card = materializeToolEntry(owner, key, entry);
      row.replaceChildren(card);
      row.style.minHeight = "";
      watchTraceBody(card);
    }, height => {
      entry.height = Math.max(32, height);
      row.style.minHeight = `${entry.height}px`;
      if (entry.card) traceViewport().forget(entry.card);
      row.replaceChildren();
    }, { shown: row.firstChild !== null, measure: () => row.getBoundingClientRect().height });
  }
}

function attachToolCard(group, key, card, before = null) {
  const entry = group._miraEntries.get(key) ?? {};
  entry.card = card;
  group._miraEntries.set(key, entry);
  if (before && before.dataset.traceKey !== key && group._miraEntries.has(before.dataset.traceKey)) {
    const ordered = new Map();
    for (const [entryKey, value] of group._miraEntries) {
      if (entryKey === key) continue;
      if (entryKey === before.dataset.traceKey) ordered.set(key, entry);
      ordered.set(entryKey, value);
    }
    group._miraEntries = ordered;
  }
  card._miraToolGroup = group;
  if (group.open) {
    mountToolGroup(group);
    // An observed row may already be visible when streaming adds a card.
    if (entry.row?.isConnected && traceViewport().rows.get(entry.row)?.shown) {
      entry.row.append(card);
      watchTraceBody(card);
    }
  }
}

function setCompactionSummary(card, notice, summary) {
  const details = card.querySelector(".compaction-detail");
  if (notice !== undefined) {
    card.querySelector(".compaction-notice").textContent = notice;
    details.querySelector(".compaction-label").textContent = notice;
  }
  if (summary !== undefined && card.querySelector(".trace-body")._miraSource !== summary) {
    setTraceBody(card, summary, "assistant");
  }
  const hasSummary = Boolean(card.querySelector(".trace-body")._miraSource?.trim());
  card.querySelector(".compaction-notice").hidden = hasSummary;
  details.hidden = !hasSummary;
}

function upsertTrace(key, kind, title, body = undefined, status = "", options = {}) {
  if (kind === "error" && options.recoveryEligible !== false && encryptedContextError(body)) {
    options = { ...options, compactionSummary: body };
    kind = "recovery";
    title = body = recoveryNoticeLabel();
    status = "";
  }
  const trace = $("#conversationTrace");
  const follow = options.autoScroll !== false && (options.forceScroll === true || traceNearBottom(trace));
  // An empty notice is always the last child.
  if (!options.detached && trace.lastElementChild?.classList.contains("conversation-empty")) trace.lastElementChild.remove();
  let card = (key && !options.skipLookup ? traceCard(key) : null) ?? options.reuseCard;
  let replacementPosition;
  if (card && card.dataset.traceKind !== kind && [card.dataset.traceKind, kind].includes("recovery")) {
    replacementPosition = { parent: card.parentNode, next: card.nextSibling };
    traceViewport().forget(card);
    card.remove();
    card = null;
  }
  if (!card) {
    card = element("article", `trace-card ${kind}`);
    if (key) { card.dataset.traceKey = key; traceCardIndex.set(key, card); }
    card.dataset.traceKind = kind;
    card._miraFileContext = options.sourceContext ?? (options.transcriptKey ? { cwd: "" } : {
      nodeId: agent.threadRuntimeNodeId || agent.socketNodeId || currentAgentThread()?.runtimeNodeId,
      cwd: currentAgentThread()?.cwd || $("#conversationCwd")?.value.trim() || "",
      sourceThreadId: agent.threadId, sourceTurnId: options.turnId,
    });
    card._miraExpandable = ["tool", "reasoning"].includes(kind);
    const copy = ["user", "compaction", "recovery", "image"].includes(kind) ? null : createTraceCopyButton(card);
    if (card._miraExpandable) {
      const head = element("summary", "trace-head");
      const actions = element("div", "trace-actions");
      actions.append(element("span", "trace-status", status), copy);
      head.append(element("span", "trace-kind", title), actions);
      const details = element("details", "trace-detail");
      details.append(head, element("div", "trace-body"));
      details.addEventListener("toggle", () => setTraceBody(card, card.querySelector(".trace-body")._miraSource, card.dataset.traceKind));
      card.append(details);
    } else if (kind === "assistant") {
      const footer = element("footer", "trace-footer");
      footer.append(element("span", "trace-completed"), element("span", "trace-elapsed"), element("span", "trace-rate"), element("span", "trace-cost"), copy, createTraceForkButton(card));
      for (const value of [...footer.children].slice(0, 4)) value.hidden = true;
      card.append(element("div", "trace-body"), footer);
    } else if (["compaction", "recovery"].includes(kind)) {
      const details = element("details", "trace-detail compaction-detail");
      const head = element("summary", "compaction-head");
      head.append(element("span", "compaction-label"), element("span", "compaction-expand", "展开"), element("span", "compaction-collapse", "收起"));
      details.append(head, element("div", "trace-body"));
      details.addEventListener("toggle", () => setTraceBody(card, card.querySelector(".trace-body")._miraSource, "assistant"));
      card.append(element("div", "compaction-notice"), details);
    } else if (["user", "image"].includes(kind)) {
      card.append(element("div", "trace-body"));
    } else {
      const head = element("div", "trace-head");
      const actions = element("div", "trace-actions");
      actions.append(element("span", "trace-status", status), copy);
      head.append(element("span", "trace-kind", title), actions);
      card.append(head, element("div", "trace-body"));
    }
    if (!["image", "compaction", "recovery"].includes(kind)) setTraceBody(card, body, kind);
    setTraceMetadata(card, options);
    if (options.detached) {
      // renderTranscript places the card together with its neighbours.
    } else if (groupedTrace(kind, title, options)) {
      attachToolCard(options.group ?? ensureToolGroup(trace, options.turnId ?? ""), key, card);
    } else {
      trace.append(card);
    }
  } else {
    // Keep state classes such as a running jump highlight on unchanged kinds.
    if (card.dataset.traceKind !== kind) card.className = `trace-card ${kind}`;
    card.dataset.traceKind = kind;
    if (options.sourceContext) card._miraFileContext = options.sourceContext;
    const heading = card.querySelector(".trace-kind"), state = card.querySelector(".trace-status");
    if (heading && heading.textContent !== title) heading.textContent = title;
    if (state && state.textContent !== status) state.textContent = status;
    // Streamed text is plain until its item completes; typeset it then even
    // though the text itself did not change.
    const shown = card.querySelector(".trace-body"), streamed = shown._miraStreamText && status !== "运行中";
    if (!["image", "compaction", "recovery"].includes(kind) && body !== undefined && (shown._miraSource !== body || streamed)) setTraceBody(card, body, kind);
    setTraceMetadata(card, options);
  }
  // What this card last showed; a live update makes it differ from storage.
  card._miraItem = options.item ?? null;
  if (!options.detached && !trace.contains(card)) {
    if (groupedTrace(kind, title, options)) attachToolCard(options.group ??
      (trace.contains(card._miraToolGroup) ? card._miraToolGroup : ensureToolGroup(trace, options.turnId ?? "")), key, card);
    else trace.append(card);
  }
  if (replacementPosition?.parent && trace.contains(replacementPosition.parent)) {
    replacementPosition.parent.insertBefore(card, replacementPosition.next);
  }
  card.dataset.traceTitle = title;
  card.dataset.traceStatus = status;
  if (["compaction", "recovery"].includes(kind)) setCompactionSummary(card, body, options.compactionSummary);
  if (options.turnId) card.dataset.turnId = options.turnId;
  if (kind === "user" && options.turnId) collaboration.markSources();
  if (kind === "recovery") recoveryNotices.decorate(card);
  if (options.transcriptKey) card._miraTranscriptKey = options.transcriptKey;
  if (options.toolDetail) {
    card._miraToolDetail = options.toolDetail;
    const details = card.querySelector(".trace-detail");
    if (details && !details._miraLazyDetailInstalled) {
      details._miraLazyDetailInstalled = true;
      details.addEventListener("toggle", () => {
        if (details.open && card._miraToolDetail?.pages?.some((page) => !page.loaded)) void loadToolDetails(card);
        if (androidReader && !details.open && card._miraItem?.toolDetail) {
          card._miraToolDetail = card._miraItem.toolDetail;
          setTraceBody(card, card._miraItem.body, "tool");
        }
      });
    }
  }
  if (options.activity !== undefined) card._miraActivity = options.activity;
  if (options.summaryParts?.some((part) => part.trim())) card._miraSummaryParts = [...options.summaryParts];
  if (card._miraActivity) {
    card.querySelector(".trace-kind").textContent = activitySummary(card._miraActivity);
    card.querySelector(".trace-status").textContent = formatActivityDuration(card._miraActivity.durationMs);
    card.classList.toggle("activity-failed", ["failed", "declined", "interrupted"].includes(card._miraActivity.status));
  } else if (kind === "reasoning") {
    card.querySelector(".trace-kind").textContent = reasoningHeading(card.querySelector(".trace-body")._miraSource);
    card.querySelector(".trace-status").textContent = "";
  }
  if (!options.deferToolGroup) updateToolGroup(card._miraToolGroup ?? card.closest(".tool-group"));
  if (card.isConnected) watchTraceBody(card);
  if (kind === "image" && options.image) traceImages.mount(card.querySelector(".trace-body"), options.image);
  if (options.toolDetail && card.querySelector(".trace-detail")?.open) {
    queueMicrotask(() => { if (card.isConnected) void loadToolDetails(card); });
  }
  if (kind === "assistant" && !options.deferTurnFooter) refreshTurnFooters(options.turnId);
  if (options.autoScroll !== false && follow) scrollTraceToBottom(trace);
  return card;
}

function nodeFileMimeType(path) {
  const extension = String(path).split(/[?#]/, 1)[0].split(".").at(-1)?.toLowerCase() ?? "";
  const types = {
    png: "image/png", jpg: "image/jpeg", jpeg: "image/jpeg", gif: "image/gif", webp: "image/webp",
    svg: "image/svg+xml", bmp: "image/bmp", ico: "image/x-icon", avif: "image/avif",
    pdf: "application/pdf", txt: "text/plain", md: "text/markdown", markdown: "text/markdown",
    json: "application/json", jsonl: "application/x-ndjson", csv: "text/csv", log: "text/plain",
    js: "text/javascript", mjs: "text/javascript", cjs: "text/javascript", ts: "text/plain", tsx: "text/plain",
    jsx: "text/plain", css: "text/css", html: "text/html", htm: "text/html", xml: "application/xml",
    yaml: "text/yaml", yml: "text/yaml", toml: "text/plain", ini: "text/plain", conf: "text/plain",
    sh: "text/x-shellscript", zsh: "text/x-shellscript", bash: "text/x-shellscript", py: "text/x-python",
    go: "text/plain", rs: "text/plain", java: "text/plain", kt: "text/plain", nix: "text/plain",
    mp4: "video/mp4", webm: "video/webm", mov: "video/quicktime", mp3: "audio/mpeg",
    wav: "audio/wav", ogg: "audio/ogg", m4a: "audio/mp4",
  };
  return types[extension] ?? "application/octet-stream";
}

function bytesBase64(bytes) {
  let binary = "";
  for (let offset = 0; offset < bytes.length; offset += 32 * 1024) {
    binary += String.fromCharCode(...bytes.subarray(offset, Math.min(offset + 32 * 1024, bytes.length)));
  }
  return btoa(binary);
}

function base64Bytes(encoded) {
  const binary = atob(encoded);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

function openTraceImagePreview(blob, path) {
  resetNodeFileDialog();
  const label = path ? baseName(path) : "图片预览";
  $("#nodeFileTitle").textContent = label;
  $("#nodeFileMeta").textContent = formatBytes(blob.size);
  $("#nodeFilePath").textContent = path || "";
  $("#nodeFileLoading").classList.add("hidden");
  agent.fileObjectUrl = URL.createObjectURL(blob);
  $("#nodeFileImage").src = agent.fileObjectUrl;
  $("#nodeFileImage").classList.remove("hidden");
  const download = $("#nodeFileDownload");
  download.href = agent.fileObjectUrl;
  download.download = path ? baseName(path) : "image";
  download.classList.remove("hidden");
  if (!$("#nodeFileDialog").open) $("#nodeFileDialog").showModal();
}

function resetNodeFileDialog() {
 nodeFileReader?.dispose(); nodeFileReader=null; nodeFileWorkspace?.dispose(); nodeFileWorkspace=null;
 $("#nodeFileReader").classList.remove("file-reader", "file-workspace");
 $("#nodeFileReader").replaceChildren();
 $("#nodeFileReader").hidden=true;
 $("#nodeFileActions").hidden=true; $("#nodeFileActions").replaceChildren();
 document.body.classList.remove("file-reader-open");
 $("#nodeFileDialog").classList.remove("file-dock");
  $("#nodeFileTextMore").classList.add("hidden");
  if (agent.fileObjectUrl) URL.revokeObjectURL(agent.fileObjectUrl);
  agent.fileObjectUrl = null;
  for (const selector of ["#nodeFileImage", "#nodeFileVideo", "#nodeFileAudio", "#nodeFileFrame"]) {
    const media = $(selector);
    media.classList.add("hidden");
    media.removeAttribute("src");
  }
  $("#nodeFileText").classList.add("hidden");
  $("#nodeFileText").textContent = "";
  $("#nodeFileUnsupported").classList.add("hidden");
  $("#nodeFileDownload").classList.add("hidden");
  $("#nodeFileDownload").removeAttribute("href");
  $("#nodeFileLoading").classList.remove("hidden");
  $("#nodeFileLoading").textContent = "正在从 Node 读取文件…";
}

let nodeFileReader = null;
let nodeFileWorkspace = null;
let nodeFileReturnFocus = null;
const nodeFileReaderStates = new Map();
// The reader beside the conversation. Opening a website or the file workspace
// is a link in its action bar (or the reference itself), never a script popup.
function openNodeFile(path, line = null, context = {}, { type = "" } = {}) {
  const ref = { nodeId: context.nodeId, path, ...(line ? { line } : {}),
    ...(context.executionContext ? { executionContext: context.executionContext } : {}),
    ...(context.userSessionId != null ? { userSessionId: context.userSessionId } : {}) };
  const dialog = $("#nodeFileDialog");
  if (!dialog.open) nodeFileReturnFocus = document.activeElement;
  // Changing from a historical image modal to the live file dock must also
  // remove the modal's top-layer state, while retaining the same DOM surface.
  if (dialog.matches(":modal")) { dialog.close(); }
  resetNodeFileDialog();
  const host = $("#nodeFileReader"); host.hidden = false; host.replaceChildren();
  dialog.classList.add("file-dock");
  $("#nodeFileLoading").classList.add("hidden");
  // The header follows the reader: a link inside a document opens another file.
  const describe = (current, kind) => {
    const name = fileNodeName(current.nodeId);
    const location = current.archive ? `${current.path} → ${current.archiveEntry || "/"}` : current.path;
    $("#nodeFileTitle").textContent = baseName(current.archive && current.archiveEntry ? current.archiveEntry : current.path);
    $("#nodeFileMeta").textContent = current.nodeId ? `${name} · ${location}` : location;
    $("#nodeFileMeta").title = location;
    $("#nodeFilePath").textContent = location;
    if (!current.nodeId) return;
    const actions = fileActions(current, { type: kind, node: dashboardNodes.get(current.nodeId), nodeName: name,
      sourceThreadId: context.sourceThreadId || agent.threadId || "", surface: "dock" });
    const primary = defaultFileAction(current.path, kind, current.line);
    for (const action of actions) action.primary = action.id === primary;
    renderFileActions($("#nodeFileActions"), actions, (id) => runFileAction(id, current, {
      post: (route, body) => api(route, { method: "POST", body: JSON.stringify(body) }), notify: toast, nodeName: name,
    }), { short: true });
    $("#nodeFileActions").hidden = false;
  };
  describe(ref, type);
  if (ref.nodeId) {
    const reader = new FileReader(host, { states: nodeFileReaderStates, website: false, download: false,
      openDirectory: (current, stat) => {
        reader.dispose();
        nodeFileReader = null;
        host.classList.remove("file-reader");
        nodeFileWorkspace = new FileWorkspace(host, { states: nodeFileReaderStates });
        void nodeFileWorkspace.open(current, stat).catch(e => { if (e.name !== "AbortError") toast(e.message); });
      },
      onStat: (stat, current) => { if (nodeFileReader === reader) describe(current, stat.type); } });
    nodeFileReader = reader;
    void reader.open(ref);
  } else {
    const candidates = context.candidateNodeIds?.length ? context.candidateNodeIds : conversationNodeCandidates();
    host.append(element("p", "file-status", "这条历史输出没有明确的文件所属 Node，请选择后打开。"));
    for (const nodeId of candidates) { const button = element("button", "ghost", nodeDisplayName(nodeId)); button.type = "button"; button.onclick = () => openNodeFile(path,line,{...context,nodeId}); host.append(button); }
    if (!candidates.length) host.append(element("p", "file-status", "请先连接所属 Node，再重试。"));
  }
  if (!dialog.open) dialog.show(); document.body.classList.add("file-reader-open");
  return Promise.resolve();
}

function appendTraceText(params, fallbackId, kind, title, delta) {
  if (!delta) return;
  if (kind === "assistant" && agent.transcriptFinalAnswers.has(params.turnId)) return;
  const key = liveTraceKey(params, params.itemId ?? fallbackId);
  const card = traceCard(key);
  if (!card) {
    // A resumed stream may start mid-item, before turn/started or a poll.
    upsertTrace(key, kind, title, delta, "运行中", { turnId: params.turnId ?? agent.turnId });
    // Mount a new tail before more chunks arrive within the same frame.
    if (kind === "assistant" && traceNearBottom()) traceViewport().settle();
    return;
  }
  if (kind === "assistant" && (card._miraItem || card._miraCompletedAt)) return;
  const body = card.querySelector(".trace-body");
  queueTraceStreamRender(card, `${body._miraSource ?? body.textContent ?? ""}${delta}`, kind, true, delta);
}

function reconcilePendingUserTrace(key, body) {
  const candidates = [...$("#conversationTrace").querySelectorAll('[data-pending-user="true"]')].reverse();
  const card = candidates.find((candidate) => {
    const pendingBody = candidate.querySelector(".trace-body")?._miraSource ?? "";
    return !body || pendingBody === body;
  });
  if (!card) return;
  card.dataset.traceKey = key;
  delete card.dataset.pendingUser;
}

function itemView(item) {
  const type = item?.type ?? "item";
  if (type === "userMessage") return { kind: "user", title: "你", body: traceText(item.content) };
  if (type === "agentMessage") return { kind: "assistant", title: "Codex", body: item.text ?? traceText(item.content) };
  if (type === "reasoning") return { kind: "reasoning", title: "推理摘要", body: reasoningText(item), summaryParts: reasoningParts(item) };
  const tool = toolItemView(item);
  if (tool) return tool;
  // The review prompt and answer arrive as ordinary user/agent items.
  if (type === "enteredReviewMode" || type === "exitedReviewMode") return null;
  if (type === "plan") return { kind: "reasoning", title: "计划", body: traceText(item.text ?? item.plan) || JSON.stringify(item, null, 2) };
  if (type === "contextCompaction") return { kind: "compaction", title: "上下文压缩",
    body: item.status === "inProgress" ? "正在压缩较早的上下文…" : "较早的上下文已压缩。" };
  return { kind: "tool", title: type, body: JSON.stringify(item, null, 2) };
}

function liveTraceKey(params, itemId) {
  return `item-${JSON.stringify([params.threadId ?? notificationThreadId(params) ?? agent.threadId,
    Object.hasOwn(params, "turnId") ? params.turnId : agent.turnId, itemId])}`;
}

function appendReasoningSummary(params, content = false) {
  if (!params.delta) return;
  const index = (content ? params.contentIndex : params.summaryIndex) ?? 0;
  if (!Number.isSafeInteger(index) || index < 0 || index > 1000) return;
  const key = liveTraceKey(params, params.itemId ?? "reasoning");
  const existing = traceCard(key);
  const field = content ? "_miraReasoningContentParts" : "_miraSummaryParts";
  const parts = existing?.[field] ?? [];
  parts[index] = `${parts[index] ?? ""}${params.delta}`;
  const summaries = content ? existing?._miraSummaryParts ?? [] : parts;
  const body = (summaries.some(part => part?.trim()) ? summaries : parts).filter(Boolean).join("\n\n");
  if (!body.trim()) return;
  const trace = $("#conversationTrace");
  const follow = traceNearBottom(trace);
  const card = upsertTrace(key, "reasoning", "思考", undefined, "", { autoScroll: false, turnId: params.turnId });
  card[field] = parts;
  queueTraceStreamRender(card, body, "reasoning", follow);
}

function renderThread(thread) {
  const trace = clear($("#conversationTrace"));
  const turns = Array.isArray(thread?.turns) ? thread.turns : [];
  for (const turn of turns) {
    for (const item of turn.items ?? []) {
      const view = itemView(item);
      if (!view) continue;
      if (["assistant", "reasoning"].includes(view.kind) && !view.body) continue;
      upsertTrace(liveTraceKey({ turnId: turn.id }, item.id ?? crypto.randomUUID?.() ?? Math.random()), view.kind, view.title, view.body, item.status ?? "", {
        autoScroll: false, deferTurnFooter: true, activity: view.activity, summaryParts: view.summaryParts, images: view.images, turnId: turn.id,
        completedAt: item.completedAt ?? item.updatedAt ?? item.createdAt,
        ...(["completed", "failed", "interrupted"].includes(turn.status) ? {
          turnCompletedAt: turn.completedAt, turnElapsedMs: turn.durationMs ?? turn.elapsedMs,
        } : {}),
      });
    }
  }
  if (!turns.length) trace.append(element("div", "conversation-empty", "此会话还没有可显示的消息。"));
  refreshTurnFooters();
  const last = trace.lastElementChild;
  requestAnimationFrame(() => { if (trace.lastElementChild === last) scrollTraceToBottom(trace); });
}

function resetAgentTranscript(threadId = null) {
  conversationScroll(traceScroller()).reset();
  recoveryNotices.reset();
  clearTimeout(agent.readTimer);
  agent.readTimer = null;
  if ($("#conversationDetails").open) {
    if (threadId) void openConversationDetails(threadId);
    else $("#conversationDetails").close();
  }
  agent.transcriptThreadId = threadId;
  androidTail = null;
  agent.transcriptGeneration = null;
  agent.transcriptItems = [];
  agent.transcriptFinalAnswers.clear();
  traceViewport.renderer?.clear();
  traceCardIndex.clear();
  agent.transcriptCursor = null;
  agent.transcriptTotal = 0;
  agent.transcriptLoadingOlder = false;
  agent.transcriptOlderError = null;
  agent.transcriptTailVersion = null;
  agent.transcriptActivityCount = null;
  agent.transcriptGap = null;
  agent.transcriptOutline = false;
  agent.transcriptFilling = false;
  messageRail.clear();
  renderConversationSteps(threadId, null, null);
  conversationTimeline.select(threadId && agent.threads.some(item => item.threadId === threadId) ? threadId : null);
}

function retainTurnError(threadId, turnId, message) {
  if (!threadId || !message) return;
  const key = JSON.stringify([threadId, turnId ?? "unscoped"]);
  let diagnostic = agent.diagnostics.get(key);
  if (!diagnostic) {
    diagnostic = { threadId, turnId, messages: new Set(), dismissed: false };
    agent.diagnostics.set(key, diagnostic);
  }
  addDiagnosticMessage(diagnostic, message);
  if (threadId === agent.threadId) renderTurnDiagnostics();
}

function addDiagnosticMessage(diagnostic, message) {
  if (message === "Codex Turn 执行失败" && [...diagnostic.messages].some(encryptedContextError)) return;
  if (encryptedContextError(message)) diagnostic.messages.delete("Codex Turn 执行失败");
  if (message) diagnostic.messages.add(message);
}

function renderTurnDiagnostic(key, diagnostic, reuseCard) {
  if (diagnostic.dismissed) return null;
  const card = upsertTrace(`diagnostic-${key}`, "error", "执行失败",
    [...diagnostic.messages].join("\n\n"), "", { autoScroll: false, turnId: diagnostic.turnId, reuseCard,
      recoveryEligible: [...diagnostic.messages].every(encryptedContextError) });
  card.dataset.traceKey = `diagnostic-${key}`;
  card.dataset.diagnosticKey = key;
  if (card.dataset.traceKind !== "recovery" && !card.querySelector("[data-dismiss-diagnostic]")) {
    const dismiss = element("button", "trace-dismiss", "关闭此错误");
    dismiss.type = "button";
    dismiss.dataset.dismissDiagnostic = key;
    dismiss.title = "仅关闭提示，不会重新执行或删除数据库历史";
    card.append(dismiss);
  }
  return card;
}

function renderTurnDiagnostics() {
  const trace = $("#conversationTrace");
  for (const [key, diagnostic] of agent.diagnostics) {
    if (diagnostic.threadId !== agent.threadId || diagnostic.dismissed) continue;
    const existing = traceCard(`diagnostic-${key}`);
    const turnCards = diagnostic.turnId ? [...trace.querySelectorAll(".trace-card[data-turn-id]")]
      .filter(card => card.dataset.turnId === diagnostic.turnId && card !== existing) : [];
    const storedErrors = turnCards.filter(card => ["error", "recovery"].includes(card.dataset.traceKind));
    for (const card of storedErrors) addDiagnosticMessage(diagnostic, card.querySelector(".trace-body")._miraSource);
    const card = renderTurnDiagnostic(key, diagnostic, storedErrors[0]);
    // A delayed live notification must replace its canonical error in place.
    // Otherwise attach it to its own turn, never after a later successful reply.
    if (storedErrors.length) {
      storedErrors[0].replaceWith(card);
      for (const duplicate of storedErrors.slice(1)) duplicate.remove();
    } else if (!existing && turnCards.length) {
      const last = turnCards.at(-1);
      (last.closest(".tool-group") ?? last).after(card);
    }
  }
  void recoveryNotices.refresh();
}

const toolRangeEnd = page => /^t2:\d+:(\d+):\d+$/.exec(page.cursor ?? "")?.[1] ?? page.cursor;

// Re-read records keep their item object, so rendering can skip them.
function sameTranscriptItem(left, right) {
  if (left === right) return true;
  const keys = Object.keys(right);
  return keys.length === Object.keys(left).length && keys.every(key => left[key] === right[key] ||
    typeof left[key] === "object" && typeof right[key] === "object" && JSON.stringify(left[key]) === JSON.stringify(right[key]));
}

function mergeTranscriptItems(current, updates) {
  const merged = new Map();
  for (const item of [...current, ...updates]) {
    const previous = merged.get(item.key);
    if (previous?.toolFragment && item.toolFragment) {
      // A page cursor names the snapshot it came from. An outline range is the
      // same page in every snapshot until its tool gains another record;
      // treating each read as a new page made one expansion load hundreds.
      const pageMap = new Map();
      for (const page of [...(previous.toolDetail?.pages ?? []), ...(item.toolDetail?.pages ?? [])]) {
        // A loaded page answers the cursor it was requested with.
        const outline = pageMap.get("outline");
        const outlined = Number.isSafeInteger(page.from) || outline?.cursor === page.cursor;
        const id = outlined ? "outline" : page.cursor, existing = pageMap.get(id);
        const same = existing && (!outlined || toolRangeEnd(existing) === toolRangeEnd(page));
        pageMap.set(id, same ? { ...existing, ...page, cursor: existing.cursor, loaded: Boolean(existing.loaded || page.loaded) } : page);
      }
      const previousHasInput = previous.toolFragment.hasInput ?? previous.toolFragment.input != null;
      const itemHasInput = item.toolFragment.hasInput ?? item.toolFragment.input != null;
      const previousHasOutput = previous.toolFragment.hasOutput ?? previous.toolFragment.output != null;
      const itemHasOutput = item.toolFragment.hasOutput ?? item.toolFragment.output != null;
      const materialized = item.toolFragment.materialized && item.body ? item
        : previous.toolFragment.materialized && previous.body ? previous
          : item.toolFragment.materialized ? item : previous.toolFragment.materialized ? previous : null;
      const fragments = {
        input: item.toolFragment.input ?? previous.toolFragment.input,
        output: item.toolFragment.output ?? previous.toolFragment.output,
        hasInput: itemHasInput || previousHasInput,
        hasOutput: itemHasOutput || previousHasOutput,
        materialized: Boolean(item.toolFragment.materialized || previous.toolFragment.materialized),
      };
      // Android polls overlapping tail pages. One page containing all
      // fragments supersedes earlier snapshots of this same tool.
      if (androidReader && item.toolDetail?.pages?.length === 1 && !item.toolDetail.pages[0].loaded &&
          (!fragments.hasInput || itemHasInput) && (!fragments.hasOutput || itemHasOutput)) {
        const page = item.toolDetail.pages[0];
        pageMap.clear();
        pageMap.set(page.cursor, page);
      }
      const next = {
        ...previous, ...item, ...(materialized ?? {}),
        sourceItemSeq: Math.min(previous.sourceItemSeq, item.sourceItemSeq),
        toolDetail: pageMap.size ? { pages: [...pageMap.values()] } : undefined,
        ...(!materialized ? {
          title: fragments.hasInput ? (itemHasInput ? item.title : previous.title) : item.title,
          activity: item.activity ?? previous.activity,
          status: fragments.hasOutput ? "完成" : item.status,
          toolFragment: fragments,
          body: [fragments.input ? `输入\n${fragments.input}` : "", fragments.output ? `输出\n${fragments.output}` : ""].filter(Boolean).join("\n\n"),
        } : {}),
      };
      merged.set(item.key, sameTranscriptItem(previous, next) ? previous : next);
    } else {
      const cost = previous && previous.turnId === item.turnId ? item.turnCostEstimate ?? previous.turnCostEstimate : undefined;
      const next = cost === undefined ? item : { ...item, turnCostEstimate: cost };
      merged.set(item.key, previous && sameTranscriptItem(previous, next) ? previous : next);
    }
  }
  const narratives = new Map();
  return [...merged.values()].sort((left, right) =>
    (left.sourceItemSeq ?? Number.MAX_SAFE_INTEGER) - (right.sourceItemSeq ?? Number.MAX_SAFE_INTEGER) ||
    (left.kind === "image") - (right.kind === "image") || (left.imageIndex ?? 0) - (right.imageIndex ?? 0))
    .filter((item) => {
      if (!["user", "assistant", "reasoning"].includes(item.kind)) return true;
      const signature = `${item.turnId ?? ""}\n${item.kind}\n${item.phase ?? ""}\n${item.body ?? ""}`;
      const previous = narratives.get(signature);
      if (previous && (item.turnId || item.sourceItemSeq - previous.sourceItemSeq <= 3)) return false;
      narratives.set(signature, item);
      return true;
    });
}

async function loadToolDetails(card) {
  const threadId = agent.threadId;
  const epoch = agent.selectionEpoch;
  const generation = agent.transcriptGeneration;
  const pages = (card._miraToolDetail?.pages ?? []).filter((page) => !page.loaded);
  if (!threadId || !pages.length || card._miraDetailLoading) return;
  const requestedItem = card._miraItem;
  card._miraDetailLoading = true;
  const details = card.querySelector(".trace-detail");
  let status = details.querySelector(".trace-detail-status");
  if (!status) { status = element("div", "trace-detail-status trace-image-status"); status.setAttribute("role", "status"); details.append(status); }
  status.textContent = "正在加载工具详情…";
  details.setAttribute("aria-busy", "true");
  const key = JSON.stringify([threadId, generation, pages.map((page) => page.cursor)]);
  let job = agent.toolDetailRequests.get(key);
  if (!job) {
    job = Promise.all(pages.map((page) => {
      const query = new URLSearchParams({ storeId: "personal", tail: "1", toolDetails: "1", limit: String(page.limit ?? transcriptPageSize), cursor: page.cursor });
      // Outline tool skeletons name their own record range.
      if (Number.isSafeInteger(page.from)) query.set("from", String(page.from));
      return api(`/v1/codex/threads/${encodeURIComponent(threadId)}/transcript?${query}`);
    }));
    agent.toolDetailRequests.set(key, job);
    void job.finally(() => agent.toolDetailRequests.delete(key)).catch(() => {});
  }
  try {
    const results = await job;
    if (agent.threadId !== threadId || agent.selectionEpoch !== epoch || agent.transcriptGeneration !== generation) return;
    if (results.some((result) => result.generation !== generation)) throw new Error("会话历史已更新，请重新展开详情");
    const updates = results.flatMap((result) => result.trace ?? []);
    if (androidReader) {
      // A detail page may contain dozens of other outputs, plus prose and
      // images. Keep just this expanded card; never hydrate the saved page.
      if (!details.open || !card._miraItem) { status.remove(); return; }
      if (requestedItem !== card._miraItem) {
        status.remove();
        queueMicrotask(() => { if (details.open) void loadToolDetails(card); });
        return;
      }
      const item = card._miraItem;
      const matching = updates.filter(update => update.kind === "tool" && update.key === item.key);
      if (!matching.length) throw new Error("未找到工具详情");
      const [hydrated] = mergeTranscriptItems([item], matching);
      status.remove();
      card._miraToolDetail = hydrated.toolDetail;
      setTraceBody(card, hydrated.body, "tool");
      return;
    }
    const updatedKeys = new Set(updates.map(item => item.key));
    agent.transcriptItems = mergeTranscriptItems(agent.transcriptItems, updates);
    // Only hydrate existing tool cards. Rebuilding the entire conversation here
    // used to collapse long expanded bodies and save the resulting scrollTop=0.
    const viewport = captureTraceViewport();
    const trace = $("#conversationTrace");
    for (const item of agent.transcriptItems) {
      if (item.kind !== "tool" || !updatedKeys.has(item.key)) continue;
      const key = item.itemId ? liveTraceKey({ turnId: item.turnId }, item.itemId) : item.key;
      const current = traceCard(key);
      if (!current) continue;
      upsertTrace(key, "tool", item.title, item.body, item.status, {
        autoScroll: false, turnId: item.turnId, activity: item.activity, toolDetail: item.toolDetail,
      });
    }
    status.remove();
    restoreTraceViewport(viewport);
  } catch (error) {
    if (agent.threadId !== threadId || agent.selectionEpoch !== epoch) return;
    const current = card.isConnected ? card : $("#conversationTrace").querySelector(`[data-trace-key="${CSS.escape(card.dataset.traceKey)}"]`);
    if (current) status.textContent = `工具详情加载失败，收起后可重试：${error.message}`;
  } finally {
    card._miraDetailLoading = false;
    details.removeAttribute("aria-busy");
  }
}

function scheduleTranscriptCosts(threadId, transcript) {
  const engine = engineOf(threadId);
  // A running native turn is priced by its summary; fetch its footer once it settles.
  const running = isNativeEngine(engine) ? agent.activeTurns.get(threadId) : null;
  const turnIds = [...new Set((transcript.trace ?? [])
    .filter((item) => item.kind === "assistant" && item.turnId && item.turnId !== running &&
      (item.turnCostEstimate == null || item.turnCostEstimate.running))
    .map((item) => item.turnId))].reverse();
  if (!turnIds.length) return;
  const key = JSON.stringify([threadId, transcript.generation, transcript.itemCount, turnIds]);
  if (agent.transcriptCostRequests.has(key)) return;
  // A whole outline can name hundreds of turns: read the newest first, in
  // bounded batches, and stop once the reader has moved on.
  const batches = [];
  for (let index = 0; index < turnIds.length; index += 50) batches.push(turnIds.slice(index, index + 50));
  const basePath = engine === "antigravity" ? "/v1/antigravity/sessions" : engine === "claude" ? "/v1/claude/sessions" : "/v1/codex/threads";
  const job = (async () => {
    for (const batch of batches) {
      if (agent.threadId !== threadId) return;
      const query = new URLSearchParams({ storeId: "personal" });
      for (const turnId of batch) query.append("turnId", turnId);
      const result = await api(`${basePath}/${encodeURIComponent(threadId)}/costs?${query}`);
      if (agent.threadId !== threadId || agent.transcriptGeneration !== result.generation) return;
      const turns = new Set(batch);
      for (const item of agent.transcriptItems) {
        if (item.kind !== "assistant" || !turns.has(item.turnId)) continue;
        if (Object.hasOwn(result.turnCostEstimates ?? {}, item.turnId)) {
          item.turnCostEstimate = result.turnCostEstimates[item.turnId];
          if (engine === "antigravity") item.turnOutputRate = item.turnCostEstimate?.outputRate ?? null;
          else if (item.turnCostEstimate?.outputRate) item.turnOutputRate = item.turnCostEstimate.outputRate;
        }
        const timing = result.turnTimings?.[item.turnId];
        if (timing && Number.isFinite(timing.elapsedMs)) {
          item.turnElapsedMs = timing.elapsedMs;
          if (timing.completedAt) item.turnCompletedAt = timing.completedAt;
        }
      }
      for (const card of $("#conversationTrace").querySelectorAll(".trace-card.assistant[data-turn-id]")) {
        const tid = card.dataset.turnId;
        if (Object.hasOwn(result.turnCostEstimates ?? {}, tid)) {
          card._miraTurnCostEstimate = result.turnCostEstimates[tid];
          if (engine === "antigravity") card._miraTurnOutputRate = card._miraTurnCostEstimate?.outputRate ?? null;
          else if (card._miraTurnCostEstimate?.outputRate) card._miraTurnOutputRate = card._miraTurnCostEstimate.outputRate;
        }
        const timing = result.turnTimings?.[tid];
        if (timing && Number.isFinite(timing.elapsedMs)) {
          card._miraTurnElapsedMs = timing.elapsedMs;
          if (timing.completedAt) card._miraTurnCompletedAt = timing.completedAt;
        }
      }
      const projected = agent.threads.find((thread) => thread.threadId === threadId);
      if (projected) {
        const merged = { ...projected, ...result };
        if (Object.hasOwn(result, "tokenUsage")) acceptThreadTokenUsage(merged);
        if (Object.hasOwn(result, "costEstimate") || engine === "codex" || Object.hasOwn(projected, "costEstimate")) rememberThreadCost(merged);
      }
      refreshTurnFooters(turns);
      renderThreadStates();
    }
  })();
  agent.transcriptCostRequests.set(key, job);
  void job.catch(() => { /* Cost is supplementary and must never block transcript rendering. */ })
    .finally(() => agent.transcriptCostRequests.delete(key));
}

function renderHistoryLoader(trace) {
  if (agent.transcriptCursor === null) return null;
  const existing = trace.querySelector(":scope > .history-loader");
  if (existing) return existing;
  const loader = element("div", "history-loader");
  loader.dataset.scrollAnchor = "none"; // Older messages arrive below it.
  const status = element("span", "history-load-status");
  status.setAttribute("role", "status");
  const button = element("button", "history-load-button", "加载失败，点击重试");
  button.type = "button";
  button.dataset.loadOlder = "true";
  loader.append(status, button);
  trace.prepend(loader);
  updateHistoryLoader();
  return loader;
}

function updateHistoryLoader() {
  const loader = $("#conversationTrace .history-loader");
  if (!loader) return;
  const failed = Boolean(agent.transcriptOlderError);
  // A page of folded tools may be shorter than the screen. Do not silently
  // walk the entire history looking for a scrollable row.
  const manual = androidReader && !agent.transcriptLoadingOlder;
  const status = loader.querySelector(".history-load-status");
  status.hidden = failed || manual;
  status.textContent = agent.transcriptLoadingOlder ? "正在加载更早消息…" : "向上滚动加载更早消息";
  const button = loader.querySelector("[data-load-older]");
  button.hidden = !failed && !manual;
  button.textContent = failed ? "加载失败，点击重试" : "加载更早消息";
  button.disabled = agent.transcriptLoadingOlder;
  button.title = agent.transcriptOlderError ?? "";
}

let olderTranscriptFrame = null;
function scheduleOlderTranscriptLoad() {
  if (olderTranscriptFrame !== null) return;
  olderTranscriptFrame = requestAnimationFrame(() => {
    olderTranscriptFrame = null;
    if (androidReader && (document.hidden || (agent.transcriptItems.length &&
        traceScroller().scrollHeight - traceScroller().clientHeight <= 64))) return;
    if ($("#agentView").classList.contains("hidden") || !traceScroller().clientHeight ||
        traceScroller().scrollTop > 64 || agent.transcriptOlderError ||
        agent.transcriptThreadId !== agent.threadId) return;
    void loadOlderAgentTranscript();
  });
}

// Capture at mutation time, so scrolling while an HTTP request is in flight
// remains the user's choice. Prefer a visible card over a raw pixel offset.
function captureTraceViewport() {
  const scroll = traceScroller();
  const anchor = traceViewport().anchor();
  // Rows survive reconciliation; the key only matters when a card is replaced.
  const card = anchor?.element.matches(".trace-card[data-trace-key]") ? anchor.element : anchor?.element.querySelector(".trace-card[data-trace-key]");
  return { mode: "stable", top: scroll.scrollTop, height: scroll.scrollHeight, anchor,
    anchorKey: card?.dataset.traceKey, anchorTop: card?.getBoundingClientRect().top };
}

function restoreTraceViewport(viewport) {
  const scroll = traceScroller();
  if (viewport.anchor?.element.isConnected && viewport.anchor.element.getClientRects().length) {
    const moved = viewport.anchor.element.getBoundingClientRect().top - viewport.anchor.top;
    if (moved) scroll.scrollTop += moved;
    return;
  }
  const anchor = viewport.anchorKey && $("#conversationTrace").querySelector(`[data-trace-key="${CSS.escape(viewport.anchorKey)}"]`);
  scroll.scrollTop = anchor ? scroll.scrollTop + anchor.getBoundingClientRect().top - viewport.anchorTop
    : viewport.mode === "prepend" ? viewport.top + scroll.scrollHeight - viewport.height : viewport.top;
}

function compactionSummaryKeys(items) {
  const hidden = new Set();
  let previous;
  for (const item of items) {
    if (item.kind === "compaction") {
      const summary = item.compactionSummary?.trim();
      const body = previous?.kind === "assistant" && previous.body?.trim();
      // Plaintext compaction records contain the generated reply, optionally
      // preceded by Codex's handoff instructions. Match only that adjacent
      // reply in the same turn, after loaded history pages have been merged.
      if (summary && body && previous.turnId === item.turnId &&
          (summary === body || summary.endsWith(`\n${body}`))) hidden.add(previous.key);
    }
    if (item.kind !== "reasoning") previous = item;
  }
  return hidden;
}

function transcriptTraceOptions(item) {
  return {
    item, autoScroll: false, deferTurnFooter: true, activity: item.activity, summaryParts: item.summaryParts, image: item.image, turnId: item.turnId,
    transcriptKey: item.key, sourceContext: { cwd: "", ...item.sourceContext, sourceThreadId: agent.threadId, sourceTurnId: item.turnId }, toolDetail: item.toolDetail, compactionSummary: item.compactionSummary ?? "",
    completedAt: item.completedAt, elapsedMs: item.elapsedMs, timingScope: item.timingScope,
    elapsedApproximate: item.elapsedApproximate,
    ...(item.turnForkable !== undefined ? { turnForkable: item.turnForkable } : {}),
    ...(Number.isFinite(item.turnElapsedMs) || item.turnCompletedAt || item.turnCostEstimate || item.turnOutputRate ? {
      turnCompletedAt: item.turnCompletedAt, turnElapsedMs: item.turnElapsedMs,
      turnElapsedApproximate: item.turnElapsedApproximate, turnCostEstimate: item.turnCostEstimate,
      turnOutputRate: item.turnOutputRate,
    } : {}),
  };
}

// The conversation's rows in order, including those bundled in sections.
function traceRows(trace) {
  return [...trace.children].flatMap(row => row.classList.contains("trace-section") ? [...row.children] : row);
}

// Folded groups own detached cards. Keep them at the group's position among
// replies so each reconciliation uses conversation order, not DOM visibility.
function traceCardsInOrder(trace) {
  return traceRows(trace).flatMap(row => row.classList.contains("tool-group")
    ? [...row._miraEntries.values()].map(entry => entry.card).filter(Boolean)
    : row.classList.contains("trace-card") ? [row] : [...row.querySelectorAll(".trace-card")]);
}

// Make `container` hold exactly `nodes`, touching only what differs.
function placeRows(container, nodes, removed) {
  const keep = new Set(nodes);
  let cursor = container.firstChild;
  const skipRemoved = () => {
    while (cursor && !keep.has(cursor)) {
      const next = cursor.nextSibling;
      removed(cursor);
      cursor.remove();
      cursor = next;
    }
  };
  for (const node of nodes) {
    skipRemoved();
    if (node === cursor) cursor = cursor.nextSibling;
    else container.insertBefore(node, cursor);
  }
  skipRemoved();
}

// Laying out thousands of sibling rows takes tens of milliseconds whenever one
// of them changes. Rows well above the tail are bundled into sections that lay
// out independently; the tail, where output arrives, stays flat. Sections are
// stable: a row never leaves the section it was put in.
const sectionRows = 50, flatTailRows = 120, flatTailLimit = 220;

function sectionTraceRows(trace, loader, nodes, removed) {
  const runs = []; // { section | null, nodes }
  const used = new Set();
  for (const node of nodes) {
    const parent = node.parentNode;
    const section = parent?.parentNode === trace && parent.classList.contains("trace-section") ? parent : null;
    const run = runs.at(-1);
    // A new row joins its neighbours; a placed one keeps its place.
    if (run && (run.section === section || !parent || used.has(section))) run.nodes.push(node);
    else { runs.push({ section, nodes: [node] }); if (section) used.add(section); }
  }
  const isUser = node => node.classList.contains("user");
  const result = [];
  for (const [index, run] of runs.entries()) {
    if (run.section) { result.push(run); continue; }
    const last = index === runs.length - 1;
    if (run.nodes.length <= (last ? flatTailLimit : sectionRows)) { result.push(run); continue; }
    const end = last ? run.nodes.length - flatTailRows : run.nodes.length;
    let start = 0;
    while (start < end) {
      let stop = Math.min(end, start + sectionRows);
      // Margins around user messages depend on their sibling: break before one.
      while (stop < end && stop < start + 2 * sectionRows && !(isUser(run.nodes[stop]) && !isUser(run.nodes[stop - 1]))) stop++;
      while (stop < run.nodes.length && isUser(run.nodes[stop - 1])) stop++;
      const bundle = run.nodes.slice(start, stop);
      // Moving a row that is being read would lose its selection and focus.
      if (bundle.some(node => node.isConnected && (traceViewport().shown.has(node) || node.contains(document.activeElement)))) break;
      result.push({ section: element("div", "trace-section"), nodes: bundle });
      start = stop;
    }
    if (start < run.nodes.length) result.push({ section: null, nodes: run.nodes.slice(start) });
  }
  for (const run of result) if (run.section) placeRows(run.section, run.nodes, removed);
  placeRows(trace, [...(loader ? [loader] : []), ...result.flatMap(run => run.section ?? run.nodes)], removed);
}

function forgetTraceRow(row) {
  if (row.classList.contains("trace-section")) { for (const child of row.children) forgetTraceRow(child); return; }

  for (const entry of row._miraEntries?.values() ?? []) {
    if (entry.row) traceViewport().forget(entry.row);
    if (entry.card) traceViewport().forget(entry.card);
    entry.row?.remove();
    entry.row = null;
  }
  traceViewport().forget(row);
}

const narrativeBody = card => card.querySelector(".trace-body")._miraSource ?? "";
const narrativeKey = (turnId, kind, body) => `${turnId ?? ""}\n${kind}\n${body ?? ""}`;

// Reconcile the open transcript with agent.transcriptItems. A running
// conversation is re-read every few seconds, so unchanged items must cost
// nothing: cards and groups are kept by key, an item object that a card already
// shows is skipped, and only rows that actually differ are written.
function renderTranscript(fallbackThread, options = {}) {
  scheduleMessageRailUpdate();
  const trace = $("#conversationTrace");
  const visibleItems = agent.transcriptItems;
  const summaryKeys = compactionSummaryKeys(visibleItems);
  const previousCards = traceCardsInOrder(trace);
  const previousEntries = new Map(), previousGroups = new Map();
  for (const group of trace.querySelectorAll(".tool-group")) {
    for (const [key, entry] of group._miraEntries) { previousEntries.set(key, entry); previousGroups.set(key, group); }
  }
  const reusableCards = new Map(previousCards.map(card => [card.dataset.traceKey, card]));
  const isLive = card => card.dataset.pendingUser === "true" ||
    card.dataset.traceKey?.startsWith("item-") && card.dataset.traceKind !== "compaction";
  let liveCards = [];
  if (options.preserveLive || options.preserveViewport?.mode === "prepend") {
    liveCards = previousCards.filter(card => isLive(card) && (!options.trimHistory || !card._miraItem));
    if (liveCards.length && summaryKeys.size) {
      const hidden = new Set(visibleItems.filter(item => summaryKeys.has(item.key))
        .map(item => narrativeKey(item.turnId, "assistant", item.body?.trim())));
      liveCards = liveCards.filter(card => card.dataset.traceKind !== "assistant" ||
        !hidden.has(narrativeKey(card.dataset.turnId, "assistant", narrativeBody(card).trim())));
    }
  }
  const liveCompactions = previousCards.filter(card => card.dataset.traceKind === "compaction" &&
    card.dataset.traceKey?.startsWith("item-") && (!options.trimHistory || !card._miraItem));

  // Clocks and turn timings measured live survive a card that storage replaces.
  let turnKnowledge = null;
  const knownTurn = turnId => {
    if (!turnKnowledge) {
      turnKnowledge = new Map();
      for (const card of previousCards) {
        if (card.dataset.traceKind !== "assistant" || !card.dataset.turnId) continue;
        const known = turnKnowledge.get(card.dataset.turnId) ?? { clocks: new Map(), timing: undefined };
        turnKnowledge.set(card.dataset.turnId, known);
        if (card._miraCompletedAt && !card._miraTimingScope) known.clocks.set(narrativeBody(card), card._miraCompletedAt);
        if (Number.isFinite(card._miraTurnElapsedMs)) known.timing = { turnCompletedAt: card._miraTurnCompletedAt,
          turnElapsedMs: card._miraTurnElapsedMs, turnElapsedApproximate: card._miraTurnElapsedApproximate,
          turnCostEstimate: card._miraTurnCostEstimate, turnOutputRate: card._miraTurnOutputRate };
      }
    }
    return turnKnowledge.get(turnId);
  };
  // Rollout agent_message records often have no live item ID. A viewer
  // joining mid-stream can have only a fragment, so exact text alone cannot
  // reconcile the final reply. Only a finished answer may claim that tail.
  const liveTail = new Map();
  for (const card of liveCards) {
    if (card.dataset.traceKind === "assistant" && card.dataset.turnId && !card._miraItem) {
      liveTail.set(card.dataset.turnId, card);
    }
  }
  let liveByBody = null;
  const adoptLiveCard = (key, item) => {
    if (!["user", "assistant", "reasoning"].includes(item.kind) || !item.body) return undefined;
    liveByBody ??= new Map(previousCards.filter(card => isLive(card) && !visibleKeys.has(card.dataset.traceKey))
      .map(card => [narrativeKey(card.dataset.turnId, card.dataset.traceKind, narrativeBody(card)), card]));
    const body = narrativeKey(item.turnId, item.kind, item.body);
    let card = liveByBody.get(body);
    if (!card && agent.transcriptFinalAnswers.get(item.turnId) === item) {
      const tail = liveTail.get(item.turnId);
      if (tail && !visibleKeys.has(tail.dataset.traceKey) &&
          (!tail._miraCompletedAt || item.body.includes(narrativeBody(tail)))) card = tail;
    }
    if (!card) return undefined;
    liveByBody.delete(narrativeKey(item.turnId, item.kind, narrativeBody(card)));
    if (liveTail.get(item.turnId) === card) liveTail.delete(item.turnId);
    card._miraLiveKey = card.dataset.traceKey; // Late live notifications still find it.
    card.dataset.traceKey = key;
    delete card.dataset.pendingUser;
    traceCardIndex.set(key, card);
    return card;
  };

  // The desired rows, in order: { card } or { turnId, entries, dirty }.
  const rows = [], rowByKey = new Map(), dirtyTurns = new Set();
  const groupAfter = (index, turnId) => {
    const previous = rows[index - 1];
    if (previous?.entries && previous.turnId === turnId) return previous;
    const group = { turnId, entries: new Map(), dirty: false };
    rows.splice(index, 0, group);
    return group;
  };
  const keyOf = item => item.itemId ? liveTraceKey({ turnId: item.turnId }, item.itemId) : item.key;
  const visibleKeys = new Set();
  agent.transcriptFinalAnswers.clear();
  for (const item of visibleItems) {
    if (summaryKeys.has(item.key)) continue;
    visibleKeys.add(keyOf(item));
    // Older rollouts omit phase. Their turn timing applies to every reply,
    // so only the last answer is the terminal one.
    if (item.kind === "assistant" && item.turnId && (item.phase === "final_answer" ||
        !item.phase && (item.turnCompletedAt || Number.isFinite(item.turnElapsedMs)))) {
      agent.transcriptFinalAnswers.set(item.turnId, item);
    }
  }
  for (const item of visibleItems) {
    if (summaryKeys.has(item.key)) continue;
    const diagnosticKey = item.kind === "error" ? JSON.stringify([agent.threadId, item.turnId ?? "unscoped"]) : null;
    const diagnostic = diagnosticKey && agent.diagnostics.get(diagnosticKey);
    if (diagnostic) {
      addDiagnosticMessage(diagnostic, item.body);
      const card = renderTurnDiagnostic(diagnosticKey, diagnostic, reusableCards.get(`diagnostic-${diagnosticKey}`));
      if (card && !rows.some(row => row.card === card)) rows.push({ card });
      continue;
    }
    const key = keyOf(item), seen = rowByKey.get(key);
    if (groupedTrace(item.kind, item.title)) {
      const group = seen?.entries ? seen : groupAfter(rows.length, item.turnId ?? "");
      const entry = group.entries.get(key) ?? previousEntries.get(key) ?? {};
      if (!entry.card && !entry.item) entry.card = reusableCards.get(key) ?? adoptLiveCard(key, item);
      group.entries.set(key, entry);
      rowByKey.set(key, group);
      if (entry.card && entry.card._miraItem !== item) upsertTrace(key, item.kind, item.title, item.body, item.status, {
        ...transcriptTraceOptions(item), reuseCard: entry.card, skipLookup: true, detached: true, deferToolGroup: true,
      });
      if (entry.item !== item) group.dirty = true;
      entry.item = item;
      continue;
    }
    let card = seen?.card ?? reusableCards.get(key) ?? adoptLiveCard(key, item);
    if (!card || card._miraItem !== item) {
      const known = item.kind === "assistant" ? knownTurn(item.turnId) : undefined;
      const knownClock = (!item.completedAt || item.timingScope) && known?.clocks.get(item.body ?? "");
      card = upsertTrace(key, item.kind ?? "tool", item.title ?? "事件", item.body ?? "", item.status ?? "", {
        ...transcriptTraceOptions(item), reuseCard: card, skipLookup: true, detached: true, deferToolGroup: true,
        ...(Number.isFinite(item.turnElapsedMs) ? {
          turnCostEstimate: item.turnCostEstimate ?? known?.timing?.turnCostEstimate,
        } : known?.timing),
        ...(knownClock ? { completedAt: knownClock, timingScope: undefined, elapsedApproximate: undefined } : {}),
      });
      if (item.kind === "assistant") dirtyTurns.add(item.turnId);
    }
    if (seen) continue;
    const row = { card };
    rows.push(row);
    rowByKey.set(key, row);
  }

  // Live output without a stored counterpart keeps its place before the next
  // known item. Older pages must not replace output still arriving at the tail.
  if (liveCards.length) {
    const preserved = new Set(liveCards);
    const liveTurns = new Set(liveCards.map(card => card.dataset.turnId ?? ""));
    const renderedByBody = new Map();
    for (const row of rows) for (const card of row.card ? [row.card] : [...row.entries.values()].map(entry => entry.card)) {
      if (card && liveTurns.has(card.dataset.turnId ?? "")) renderedByBody.set(narrativeKey(card.dataset.turnId, card.dataset.traceKind, narrativeBody(card)), { row, card });
    }
    let anchor = null; // { row, key } of the next item after the insertion point.
    for (const card of previousCards.reverse()) {
      const key = card.dataset.traceKey;
      const row = rowByKey.get(key);
      const match = row ? { row, card: row.card ?? card } : renderedByBody.get(narrativeKey(card.dataset.turnId, card.dataset.traceKind, narrativeBody(card)));
      if (match) {
        if (match.row.card && match.card !== card && preserved.has(card) && options.preserveViewport?.mode === "prepend") match.row.card = card;
        anchor = { row: match.row, key: match.card.dataset.traceKey };
      } else if (preserved.has(card)) {
        const at = anchor ? rows.indexOf(anchor.row) : rows.length;
        if (groupedTrace(card.dataset.traceKind, card.dataset.traceTitle)) {
          const turnId = card.dataset.turnId ?? "";
          const inside = anchor?.row.entries && anchor.row.turnId === turnId;
          const group = inside ? anchor.row : groupAfter(at, turnId);
          const entry = previousEntries.get(key) ?? { card };
          if (inside && group.entries.has(anchor.key)) {
            const ordered = new Map();
            for (const [entryKey, value] of group.entries) {
              if (entryKey === anchor.key) ordered.set(key, entry);
              ordered.set(entryKey, value);
            }
            group.entries = ordered;
          } else group.entries.set(key, entry);
          group.dirty = true;
          anchor = { row: group, key };
        } else {
          const live = { card };
          rows.splice(at, 0, live);
          anchor = { row: live, key };
        }
      }
    }
  }
  const storedCompactions = new Map();
  if (liveCompactions.length) for (const item of visibleItems) {
    if (item.kind !== "compaction") continue;
    storedCompactions.set(item.turnId ?? "", (storedCompactions.get(item.turnId ?? "") ?? 0) + 1);
  }
  const placed = new Set(rows.map(row => row.card));
  for (const card of liveCompactions) {
    if (placed.has(card)) continue;
    const turn = card.dataset.turnId ?? "";
    const remaining = storedCompactions.get(turn) ?? 0;
    if (remaining) storedCompactions.set(turn, remaining - 1);
    else rows.push({ card }); // Keep the notice while its durable write catches up.
  }

  // Commit. A group element keeps its identity, open state and mounted rows.
  const usedGroups = new Set(), groups = [];
  for (const row of rows) {
    if (row.card) continue;
    const keys = [...row.entries.keys()];
    let group = null;
    for (const key of keys) {
      const candidate = previousGroups.get(key);
      if (candidate && !usedGroups.has(candidate) && candidate.dataset.turnId === row.turnId) { group = candidate; break; }
    }
    if (group) {
      const before = group._miraEntries;
      if (before.size !== row.entries.size || ![...before.keys()].every((key, index) => key === keys[index])) row.dirty = true;
    } else {
      group = createToolGroup(row.turnId);
      row.dirty = true;
      group.open = keys.some(key => previousGroups.get(key)?.open);
    }
    usedGroups.add(group);
    row.group = group;
    groups.push(row);
  }
  for (const { group, entries, dirty } of groups) {
    if (!dirty) continue;
    for (const [key, entry] of group._miraEntries) {
      if (entries.has(key)) continue;
      // Moved to another group, or gone: this group's row goes either way.
      if (entry.row) { traceViewport().forget(entry.row); entry.row.remove(); entry.row = null; }
    }
    group._miraEntries = entries;
  }
  for (const { group, entries, dirty } of groups) {
    if (!dirty) continue;
    for (const entry of entries.values()) {
      if (entry.card) entry.card._miraToolGroup = group;
      if (entry.row && (!group.open || entry.row.parentNode !== group.querySelector(".tool-group-items"))) {
        traceViewport().forget(entry.row); entry.row.remove(); entry.row = null;
      }
    }
  }
  const removed = row => {
    // The turn's footer belongs to its last remaining reply.
    for (const card of row.matches(".trace-card.assistant") ? [row] : row.querySelectorAll(".trace-card.assistant")) {
      if (card.dataset.turnId) dirtyTurns.add(card.dataset.turnId);
    }
    forgetTraceRow(row);
  };
  sectionTraceRows(trace, renderHistoryLoader(trace), rows.map(row => row.card ?? row.group), removed);
  for (const { group, entries, dirty } of groups) {
    if (group.open && (dirty || !entries.values().next().value?.row)) mountToolGroup(group);
    if (dirty) updateToolGroup(group);
  }
  for (const row of rows) if (row.card) watchTraceBody(row.card);
  // The lookup index otherwise retains detached cards and their subtrees.
  if (androidReader) for (const key of traceCardIndex.keys()) indexedTraceCard(key);
  renderTurnDiagnostics();
  if (!agent.transcriptItems.length && !liveCompactions.length && !liveCards.length && !trace.querySelector("[data-diagnostic-key]")) {
    if (agent.transcriptCursor !== null) {
      trace.append(element("div", "conversation-empty", "此页没有可显示的消息，可继续加载更早历史。"));
      scheduleOlderTranscriptLoad();
      return;
    }
    for (const row of traceRows(trace)) forgetTraceRow(row);
    renderThread(fallbackThread);
    if (!fallbackThread?.turns?.some((turn) => (turn.items ?? []).length > 0)) {
      clear(trace).append(element("div", "conversation-empty", "数据库中没有可投影的消息或工具记录。"));
    }
    return;
  }
  // Clocks read differently on another day; otherwise only changed turns do.
  const today = new Date().toDateString();
  refreshTurnFooters(trace.dataset.clockDay === today ? dirtyTurns : null);
  trace.dataset.clockDay = today;
  const last = trace.lastElementChild;
  const scroll = traceScroller();
  const place = () => {
    if (options.preserveViewport) restoreTraceViewport(options.preserveViewport);
    else if (options.anchorBottom !== false) scrollTraceToBottom(trace);
  };
  place();
  // Show what is in view before this frame paints.
  traceViewport().settle();
  place();
  const scrollTop = scroll.scrollTop;
  requestAnimationFrame(() => {
    if (trace.lastElementChild !== last || scroll.scrollTop !== scrollTop) return;
    if (!options.preserveViewport && options.anchorBottom !== false) {
      scrollTraceToBottom(trace);
      requestAnimationFrame(() => {
        if (trace.lastElementChild === last && traceNearBottom(trace)) scrollTraceToBottom(trace);
      });
    }
    scheduleOlderTranscriptLoad();
  });
}

async function loadAgentTranscript(threadId, fallbackThread = null, options = {}) {
  if (isNativeEngine(engineOf(threadId))) return loadClaudeTranscript(threadId, options);
  // Reconnect and completion reads can miss several pages just like polling.
  if (androidReader && options.preserveLoaded && !options.syncing) {
    return syncPersistedTranscript(threadId, options.signal);
  }
  const epoch = agent.selectionEpoch;
  const request = ++agent.transcriptRequest;
  const transcript = await readCodexTranscript(threadId, options);
  if (agent.threadId !== threadId || agent.selectionEpoch !== epoch || request !== agent.transcriptRequest) return null;

  const incoming = Array.isArray(transcript.trace) ? transcript.trace : [];
  scheduleTranscriptCosts(threadId, transcript);
  const sameThread = agent.transcriptThreadId === threadId &&
    agent.transcriptGeneration === transcript.generation;
  if (!sameThread && Number.isSafeInteger(transcript.generation)) {
    void historyImages.forget(threadId, transcript.generation);
  }
  const firstRead = agent.transcriptThreadId === threadId && agent.transcriptGeneration === null;
  const tailVersion = transcript.storeVersion == null ? null
    : JSON.stringify([transcript.generation, transcript.storeVersion, transcript.itemCount]);
  if (sameThread && options.preserveLoaded && !options.prepend && options.cursor == null && tailVersion !== null &&
      agent.transcriptTailVersion === tailVersion) {
    renderTurnDiagnostics();
    return transcript; // No changed canonical items: avoid rebuilding Markdown/DOM.
  }
  const trace = $("#conversationTrace");
  const scroll = traceScroller();
  // A request can outlive a user's scroll. Decide at mutation time, and restore
  // before paint so the temporarily emptied transcript never becomes visible.
  const anchorBottom = options.preserveLoaded && sameThread ? traceNearBottom() : options.anchorBottom !== false;
  const preserveViewport = options.prepend
    ? { mode: "prepend", top: scroll.scrollTop, height: scroll.scrollHeight }
    : options.preserveLoaded && sameThread && !anchorBottom
      ? captureTraceViewport()
      : null;
  if (options.prepend) Object.assign(preserveViewport, captureTraceViewport(), { mode: "prepend" });
  const completeOutline = transcript.outline === true && transcript.after == null;
  if (androidReader && options.cursor == null && !options.prepend) {
    androidTail = { engine: "codex", threadId, generation: transcript.generation,
      items: mergeTranscriptItems([], incoming), cursor: transcript.nextCursor ?? null,
      total: transcript.totalTraceItems ?? incoming.length, tailVersion, activityCount: transcript.itemCount };
  }
  // While following, a long absence or an extended stream can otherwise
  // rebuild the whole history. Keep a continuous page and its exact cursor.
  // An older reader instead keeps the anchor and fills any missing interval.
  const replaceTail = androidReader && sameThread && options.preserveLoaded && options.cursor == null &&
    anchorBottom && canTrimAndroidHistory() && (agent.transcriptItems.length >= transcriptPageSize * 3 ||
      tailBoundary(transcript.nextCursor) > agent.transcriptActivityCount + 1);
  if (replaceTail) {
    useAndroidTail();
  } else if (options.prepend && sameThread) {
    agent.transcriptItems = mergeTranscriptItems(incoming, agent.transcriptItems);
    agent.transcriptCursor = transcript.nextCursor ?? null;
  } else if (options.preserveLoaded && sameThread) {
    const wasEmpty = agent.transcriptItems.length === 0;
    agent.transcriptItems = mergeTranscriptItems(agent.transcriptItems, incoming);
    if (wasEmpty) agent.transcriptCursor = transcript.nextCursor ?? null;
    // A whole outline supersedes any paged prefix: nothing older remains.
    if (completeOutline) { agent.transcriptCursor = null; agent.transcriptGap = null; agent.transcriptOutline = true; }
  } else {
    agent.transcriptThreadId = threadId;
    agent.transcriptGeneration = transcript.generation ?? null;
    agent.transcriptItems = androidTail?.threadId === threadId && androidTail.generation === transcript.generation
      ? androidTail.items : mergeTranscriptItems([], incoming);
    agent.transcriptGap = null;
    agent.transcriptCursor = transcript.nextCursor ?? null;
    agent.transcriptOutline = completeOutline;
  }
  agent.transcriptTotal = transcript.totalTraceItems ?? agent.transcriptItems.length;
  // Reconcile against the live cards at response time. Dropping the entire
  // read on a concurrent notification can lose the only completion snapshot.
  renderTranscript(fallbackThread, {
    preserveViewport,
    preserveLive: firstRead || (sameThread && options.preserveLoaded),
    trimHistory: replaceTail,
    anchorBottom,
  });
  if (!options.prepend && options.cursor == null) {
    agent.transcriptTailVersion = tailVersion;
    agent.transcriptActivityCount = transcript.itemCount ?? null;
  }
  saveOpenTranscript();
  requestAnimationFrame(scheduleThreadRead);
  return transcript;
}

// Canonical history is immutable within a generation, so the browser keeps the
// pages it has read and only asks for the tail when the conversation reopens.
const transcriptCacheKey = threadId => `${androidReader ? "tail" : "transcript"}:${threadId}`;

function saveOpenTranscript() {
  const threadId = agent.threadId, epoch = agent.selectionEpoch;
  if (!threadId || agent.transcriptThreadId !== threadId) return;
  const current = () => agent.threadId === threadId && agent.selectionEpoch === epoch && agent.transcriptThreadId === threadId;
  if (isNativeEngine(engineOf(threadId))) {
    clientCache.write(transcriptCacheKey(threadId), () => current() && nativeRuntime(engineOf(threadId)).id === threadId && !nativeRuntime(engineOf(threadId)).restored
      ? { engine: engineOf(threadId), ...nativeRuntime(engineOf(threadId)).snapshot(androidReader ? nativeHistoryPageSize : Infinity) } : undefined);
    return;
  }
  if (androidReader) {
    // Independent of any gap between this page and the reader's older pages.
    if (androidTail?.threadId === threadId && androidTail.tailVersion !== null) {
      clientCache.write(transcriptCacheKey(threadId), androidTail);
    }
    return;
  }
  // Evaluated when flushed: a tail read that just discovered a gap must not
  // persist the hole as if it were complete history.
  clientCache.write(transcriptCacheKey(threadId), () => current() && !agent.transcriptGap && agent.transcriptTailVersion !== null ? {
    engine: "codex", generation: agent.transcriptGeneration, items: agent.transcriptItems, cursor: agent.transcriptCursor,
    total: agent.transcriptTotal, tailVersion: agent.transcriptTailVersion, activityCount: agent.transcriptActivityCount,
    outline: agent.transcriptOutline,
  } : undefined);
}

// Paint a cached transcript before any network read. Returns whether the
// caller may revalidate incrementally instead of reloading the latest page.
function restoreCachedTranscript(threadId, thread, cached) {
  if (!cached || !thread || agent.threadId !== threadId) return false;
  if (isNativeEngine(thread.engine) && cached.engine === thread.engine && Array.isArray(cached.rows)) {
    nativeRuntime(thread?.engine).restore(threadId, cached);
    const activeTurn = thread.subpath ? null : agent.activeTurns.get(threadId) ?? null;
    const result = { ...nativeRuntime(thread?.engine).trace(thread, activeTurn), session: { activeTurn } };
    Object.assign(agent, { transcriptThreadId: threadId, transcriptGeneration: 1, transcriptItems: result.trace,
      transcriptCursor: cached.earliest, transcriptTotal: result.trace.length, transcriptActivityCount: thread.itemCount });
    renderTranscript(null, { anchorBottom: true });
    decorateClaudeCards(new Map([...$("#conversationTrace").querySelectorAll(".trace-card[data-trace-key]")].map(card => [card.dataset.traceKey, card])),
      result, new Map(), thread);
    renderConversationSteps(threadId, result.steps ?? null, activeTurn);
    scrollTraceToBottom();
    return true;
  }
  if (cached.engine !== "codex" || isNativeEngine(thread.engine) || !Array.isArray(cached.items)) return false;
  // A new generation rewrote history; a long absence is cheaper to reload.
  if (Number.isSafeInteger(thread.generation) && thread.generation !== cached.generation) return false;
  // A complete outline catches up with one ?after= read however far behind it is.
  if (!cached.outline && Number.isSafeInteger(thread.itemCount) && Number.isSafeInteger(cached.activityCount) && thread.itemCount - cached.activityCount > 600) return false;
  if (androidReader) androidTail = cached;
  Object.assign(agent, { transcriptThreadId: threadId, transcriptGeneration: cached.generation, transcriptItems: cached.items,
    transcriptCursor: cached.cursor, transcriptTotal: cached.total, transcriptTailVersion: cached.tailVersion,
    transcriptActivityCount: cached.activityCount, transcriptOutline: cached.outline === true });
  renderTranscript(null, { anchorBottom: true });
  return true;
}

const tailBoundary = cursor => Number(/^t2:\d+:(\d+):\d+$/.exec(cursor ?? "")?.[1]);

async function syncPersistedTranscript(threadId, signal) {
  const epoch = agent.selectionEpoch;
  const current = () => agent.threadId === threadId && agent.selectionEpoch === epoch;
  const read = cursor => loadAgentTranscript(threadId, null, { preserveLoaded: true, syncing: true, anchorBottom: traceNearBottom(), signal, cursor });
  if (!agent.transcriptGap) {
    const previousCount = agent.transcriptActivityCount;
    const generation = agent.transcriptGeneration;
    const tail = await read();
    if (!current() || !tail) return;
    if (Number.isSafeInteger(previousCount) && previousCount > 0 && generation === tail.generation &&
        agent.transcriptItems !== androidTail?.items && tailBoundary(tail.nextCursor) > previousCount + 1) {
      agent.transcriptGap = { cursor: tail.nextCursor, after: previousCount, generation };
    }
  }
  // A suspended window can miss more than one tail page. Fill that interval in
  // bounded pages, retaining its cursor if the connection drops midway.
  while (current() && agent.transcriptGap) {
    const gap = agent.transcriptGap;
    const page = await read(gap.cursor);
    if (!current() || !page) return;
    agent.transcriptGap = page.generation === gap.generation && page.nextCursor !== gap.cursor &&
      tailBoundary(page.nextCursor) > gap.after + 1 ? { ...gap, cursor: page.nextCursor } : null;
  }
}

// Whole-conversation outline first; paged history while the Server is still
// indexing this conversation (or after any outline failure).
async function readCodexTranscript(threadId, options = {}) {
  const paged = (options.cursor !== undefined && options.cursor !== null) || options.prepend;
  if (!androidReader && !paged && !agent.outlineUnsupported) {
    const query = new URLSearchParams({ storeId: "personal", outline: "1" });
    if (agent.transcriptThreadId === threadId && agent.transcriptOutline && options.preserveLoaded &&
        Number.isSafeInteger(agent.transcriptActivityCount) && Number.isSafeInteger(agent.transcriptGeneration)) {
      query.set("after", String(agent.transcriptActivityCount));
      query.set("generation", String(agent.transcriptGeneration));
    }
    try {
      return await api(`/v1/codex/threads/${encodeURIComponent(threadId)}/transcript?${query}`, { signal: options.signal });
    } catch (error) {
      if (error.name === "AbortError" || error.status === 404) throw error;
    }
  }
  const query = new URLSearchParams({ storeId: "personal", tail: "1", toolDetails: "0", limit: String(options.limit ?? transcriptPageSize) });
  if (options.cursor !== undefined && options.cursor !== null) query.set("cursor", String(options.cursor));
  return api(`/v1/codex/threads/${encodeURIComponent(threadId)}/transcript?${query}`, { signal: options.signal });
}

// The header, notices and an open timeline float over the reading surface;
// a jumped-to message must land below them.
function readingOffset() {
  const scroller = traceScroller().getBoundingClientRect();
  const timeline = $("#conversationTimeline");
  const bottom = Math.max($(".conversation-card .conversation-notices").getBoundingClientRect().bottom,
    timeline.hidden ? 0 : timeline.getBoundingClientRect().bottom);
  return Math.max(12, bottom - scroller.top + 8);
}

function transcriptCardKey(item) {
  return item.itemId ? liveTraceKey({ turnId: item.turnId }, item.itemId) : item.key;
}

function transcriptCardForKey(key, materialize = true) {
  const card = indexedTraceCard(key);
  if (card?.isConnected) return card;
  return $("#conversationTrace").querySelector(`[data-trace-key="${CSS.escape(key)}"]`) ?? (materialize ? traceCard(key) : null);
}

// The rail lists the user messages the transcript shows, in page order. Cards
// come from full renders, Claude poll patches, live notifications and the
// optimistic card of a message just sent, so read them from the page rather
// than only from the persisted transcript items.
function updateMessageRail() {
  if (!agent.threadId) { messageRail.clear(); return; }
  const persisted = new Map(agent.transcriptThreadId === agent.threadId ? agent.transcriptItems
    .filter(item => item.kind === "user").map(item => [transcriptCardKey(item), item]) : []);
  const entries = [];
  for (const card of $("#conversationTrace").querySelectorAll(".trace-card.user[data-trace-key]")) {
    const item = persisted.get(card.dataset.traceKey);
    const body = item?.body ?? card.querySelector(".trace-body")?._miraSource ?? "";
    if (!String(body).trim()) continue;
    entries.push({ key: card.dataset.traceKey, body, at: item?.completedAt ?? card._miraCompletedAt });
  }
  messageRail.update(entries);
  if (androidReader && conversationNavigation.isOpen) conversationNavigation.render();
}

let messageRailFrame = null;
function scheduleMessageRailUpdate() {
  if (messageRailFrame !== null) return;
  messageRailFrame = requestAnimationFrame(() => { messageRailFrame = null; updateMessageRail(); });
}
// Top-level children only: user cards are never inside tool groups.
new MutationObserver(scheduleMessageRailUpdate).observe($("#conversationTrace"), { childList: true });

// Search hits and timeline markers name canonical sequences: Codex rollout
// item_seq, or a Claude event seq. Paired records (a user_message event and
// its model-facing message) may differ by a few positions.
function transcriptItemForSeq(seq, role) {
  const kind = role === "assistant" ? "assistant" : "user";
  const sequence = item => isNativeEngine(engineOf(agent.threadId)) ? item.rowSeq : item.sourceItemSeq;
  // A nearby alternative in the loaded suffix must not mask an exact hit
  // just beyond the previous-page boundary.
  if (androidReader && agent.transcriptCursor !== null &&
      seq < (isNativeEngine(engineOf(agent.threadId)) ? agent.transcriptCursor : tailBoundary(agent.transcriptCursor))) return null;
  const candidates = agent.transcriptItems.filter(item => item.kind === kind && Number.isFinite(sequence(item)));
  return candidates.find(item => sequence(item) === seq) ?? candidates
    .filter(item => Math.abs(sequence(item) - seq) <= 5)
    .sort((left, right) => Math.abs(sequence(left) - seq) - Math.abs(sequence(right) - seq))[0] ?? null;
}

async function openConversationAt(threadId, seq, role) {
  if (!threadId) return;
  const jump = seq == null ? null : { threadId, seq, role };
  agent.pendingJump = jump;
  if (agent.threadId !== threadId) {
    try { await resumeAgentThread(threadId); }
    catch (error) { setConversationNotice(error.message, "error"); return; }
  }
  if (!jump || agent.pendingJump !== jump || agent.threadId !== threadId) return;
  let item = transcriptItemForSeq(seq, role);
  // Paged history only: read older pages until the message is present.
  for (let pages = 0; !item && pages < 200 && agent.transcriptCursor !== null && agent.pendingJump === jump; pages++) {
    if (agent.transcriptLoadingOlder) await new Promise(resolve => setTimeout(resolve, 100));
    else await loadOlderAgentTranscript();
    if (agent.transcriptOlderError) break;
    item = transcriptItemForSeq(seq, role);
  }
  if (agent.pendingJump !== jump || agent.threadId !== threadId) return;
  agent.pendingJump = null;
  const card = item && transcriptCardForKey(transcriptCardKey(item), true);
  if (!card) { toast("没有找到这条消息，它可能已被压缩或删除"); return; }
  revealCard(card, traceScroller(), { offset: readingOffset() });
  messageRail.schedule();
}

// After a conversation opens, read every older page in the background so the
// message rail, search jumps and the timeline see the whole conversation.
// Prose renders only near the viewport, so a long history stays cheap. A
// Codex outline is already complete; Claude pages are fetched without
// painting and rendered once; paged Codex history (index still building)
// reuses the ordinary older-page reads.
async function fillTranscriptHistory(threadId) {
  if (androidReader) return;
  const epoch = agent.selectionEpoch;
  const current = () => agent.threadId === threadId && agent.selectionEpoch === epoch;
  if (!current() || agent.transcriptCursor === null || agent.transcriptFilling) return;
  agent.transcriptFilling = true;
  try {
    if (isNativeEngine(engineOf(threadId))) {
      const thread = agent.threads.find(item => item.threadId === threadId);
      const runtime = nativeRuntime(thread?.engine);
      if (!thread || runtime.id !== threadId) return;
      agent.transcriptLoadingOlder = true;
      updateHistoryLoader();
      try {
        await runtime.loadAllOlder(thread, { cancelled: () => !current() });
      } finally {
        if (current()) agent.transcriptLoadingOlder = false;
      }
      if (!current()) return;
      const activeTurn = thread.subpath ? null : agent.activeTurns.get(threadId) ?? null;
      const result = { ...runtime.trace(thread, activeTurn), session: runtime.session ?? { activeTurn },
        nextCursor: runtime.earliest };
      paintClaudeTranscript(threadId, thread, result, { prepend: true });
      updateHistoryLoader();
      saveOpenTranscript();
      return;
    }
    for (let pages = 0; current() && agent.transcriptCursor !== null && pages < 500; pages++) {
      if (agent.transcriptLoadingOlder) { await new Promise(resolve => setTimeout(resolve, 100)); continue; }
      await loadOlderAgentTranscript();
      if (agent.transcriptOlderError) break;
    }
  } catch (error) {
    if (current()) { agent.transcriptOlderError = error.message; updateHistoryLoader(); }
  } finally {
    if (current()) agent.transcriptFilling = false;
  }
}

async function loadOlderAgentTranscript() {
  if (!agent.threadId || agent.transcriptLoadingOlder) return;
  if (agent.transcriptCursor === null) return;
  const threadId = agent.threadId;
  const epoch = agent.selectionEpoch;
  agent.transcriptLoadingOlder = true;
  agent.transcriptOlderError = null;
  updateHistoryLoader();
  try {
    await loadAgentTranscript(threadId, null, {
      cursor: agent.transcriptCursor,
      prepend: true,
      anchorBottom: false,
    });
  } catch (error) {
    if (threadId === agent.threadId && epoch === agent.selectionEpoch) agent.transcriptOlderError = error.message;
  } finally {
    if (threadId === agent.threadId && epoch === agent.selectionEpoch) {
      agent.transcriptLoadingOlder = false;
      updateHistoryLoader();
      // Continue past empty pages or fill a short viewport, after its anchor is restored.
      scheduleOlderTranscriptLoad();
    }
  }
}

async function refreshCompletedTranscript(threadId) {
  const epoch = agent.selectionEpoch;
  const key = JSON.stringify([threadId, epoch]);
  if (agent.transcriptReconciliations.has(key)) return agent.transcriptReconciliations.get(key);
  // One coalesced read per completion burst, not a fixed three-read polling loop.
  // Unpersisted live items/diagnostics remain visible; reconnect also reconciles.
  const operation = (async () => {
    await new Promise((resolve) => setTimeout(resolve, 250));
    if (agent.threadId !== threadId || agent.selectionEpoch !== epoch) return;
    try {
      await loadAgentTranscript(threadId, null, {
        preserveLoaded: true,
        anchorBottom: traceNearBottom(),
      });
    } catch (error) {
      if (agent.threadId === threadId && agent.selectionEpoch === epoch) {
        setConversationNotice(`历史对账暂未完成，实时内容仍保留：${error.message}`, "warning");
      }
    }
  })();
  agent.transcriptReconciliations.set(key, operation);
  try { await operation; }
  finally { agent.transcriptReconciliations.delete(key); }
}

function handleAgentNotification(message) {
  const method = message.method ?? "";
  const params = message.params ?? {};
  // Transport retries are temporary feedback. Terminal events and resumed output
  // retire them, scoped to the originating turn and currently open conversation.
  if (notificationIsForOpenThread(params) && (method === "turn/completed" || method === "error" && params.willRetry !== true ||
      method === "item/completed" || /Delta$|\/delta$/.test(method) && (params.delta || params.message))) {
    const turnId = params.turn?.id ?? params.turnId ?? agent.activeTurns.get(agent.threadId);
    for (const card of $("#conversationTrace").querySelectorAll('[data-transient-retry="true"]')) {
      if (!card.dataset.turnId || card.dataset.turnId === turnId) {
        clearRetryCountdown(card);
        card.remove();
      }
    }
  }
  if (method === "mira/account/contextIncompatible") {
    if (params.threadId === agent.threadId && params.nodeAccountId === $("#conversationAccount").value &&
        (accountRecovery.context?.threadId !== params.threadId || accountRecovery.context?.bindingId !== params.nodeAccountId)) accountRecovery.select(params.threadId, params.nodeAccountId);
    else accountRecovery.observe(params);
    return;
  }
  if (notificationIsForOpenThread(params) && (/^(item|turn)\//.test(method) || method === "thread/status/changed")) agent.liveRevision++;
  // Started/completed items and turns change the timeline; deltas do not.
  if (/^(item\/(started|completed)|turn\/(started|completed))$/.test(method) && conversationTimeline.follows(notificationThreadId(params))) conversationTimeline.notify();
  if (method === "thread/closed") agent.loadedThreadIds.delete(params.threadId);
  if (message.id !== undefined) {
    if (notificationIsForOpenThread(params)) {
      upsertTrace(`request-${message.id}`, "system", method,
        "当前网页客户端未启用交互审批；本界面发起的 Turn 使用 never。", "等待处理");
    }
    agent.socket?.send(JSON.stringify({ id: message.id, error: { code: -32601, message: "interactive request is not supported by Mira Web" } }));
    return;
  }
  if (method === "thread/name/updated") {
    // Native clients can name a thread while a turn is still running. Read the
    // canonical name so a late notification cannot overwrite a newer rename.
    void loadAgentThreads().catch(error => console.warn("Unable to refresh thread name", error));
    return;
  }
  // Live output can arrive after reconnect without replaying turn/started.
  // It proves that this turn is active; finishing an item never finishes a turn.
  const liveTurnId = params.turnId;
  const liveThreadId = notificationThreadId(params);
  const liveActivity = agent.liveActivity.get(liveThreadId);
  if (method.startsWith("item/") && liveActivity && liveActivity.turnId === liveTurnId && liveActivity.state === "running") liveActivity.observedAt = Date.now();
  if (method.startsWith("item/") && liveThreadId && liveTurnId &&
      !agent.activeTurns.get(liveThreadId) && !agent.turnTimings.get(liveTurnId)?.completedAt) {
    agent.activeTurns.set(liveThreadId, liveTurnId);
    recordLiveActivity(liveThreadId, liveTurnId, "running");
    agent.turnThreads.set(liveTurnId, liveThreadId);
    syncActiveTurnUi();
  }
  if (method === "thread/status/changed") {
    const threadId = params.threadId;
    if (threadId && params.status?.type === "active" && !agent.activeTurns.has(threadId)) agent.activeTurns.set(threadId, null);
    syncActiveTurnUi();
    if (threadId === agent.threadId && agent.activeTurns.has(threadId) && agent.loadedThreadIds.has(threadId)) {
      void refreshActiveTurn(threadId, agent.socket);
    }
    return;
  }
  replyProgress.observe(method, { ...params, threadId: notificationThreadId(params) });
  observeTurnActivity(method, params);
  renderReplyProgress();
  if (method === "turn/started") {
    const turnId = params.turn?.id ?? null;
    const threadId = params.threadId ?? agent.threadId;
    if (threadId && turnId) {
      agent.activeTurns.set(threadId, turnId);
      recordLiveActivity(threadId, turnId, "running");
      agent.turnThreads.set(turnId, threadId);
      const timing = agent.turnTimings.get(turnId) ?? {};
      timing.startedAt ??= replyProgress.current(threadId)?.startedAt ?? Date.now();
      agent.turnTimings.set(turnId, timing);
    }
    syncActiveTurnUi();
    return;
  }
  if (method === "turn/completed") {
    const turn = params.turn ?? {};
    const completedTurnId = turn.id ?? params.turnId ?? null;
    const threadId = notificationThreadId(params) ?? agent.threadId;
    accountRecovery.observeTurn(threadId);
    const completedAt = Date.now();
    const timing = completedTurnId ? (agent.turnTimings.get(completedTurnId) ?? {}) : {};
    timing.completedAt = completedAt;
    timing.elapsedMs = turn.durationMs ?? turn.elapsedMs ?? (Number.isFinite(timing.startedAt) ? Math.max(0, completedAt - timing.startedAt) : null);
    if (completedTurnId) agent.turnTimings.set(completedTurnId, timing);
    if (!agent.activeTurns.get(threadId) || agent.activeTurns.get(threadId) === completedTurnId) {
      recordLiveActivity(threadId, completedTurnId, ["failed", "interrupted"].includes(turn.status) ? turn.status : "idle");
    }
    if (threadId && (!completedTurnId || agent.activeTurns.get(threadId) === completedTurnId)) {
      agent.activeTurns.delete(threadId);
    }
    if (completedTurnId) agent.turnThreads.delete(completedTurnId);
    if (completedTurnId && threadId === agent.threadId) {
      refreshTurnFooters(completedTurnId);
    }
    syncActiveTurnUi();
    void loadAgentThreads().catch((error) => console.warn("Unable to refresh thread list after turn completion", error));
    const status = String(turn.status ?? "").toLowerCase();
    const turnError = readableErrorMessage(turn.error);
    if (turnError || ["failed", "error"].includes(status)) {
      retainTurnError(threadId, completedTurnId, turnError || "Codex Turn 执行失败");
    }
    if (threadId && threadId !== agent.threadId) return;
    if (["interrupted", "cancelled", "canceled", "aborted"].includes(status)) {
      upsertTrace(`turn-${completedTurnId ?? Date.now()}`, "system", "Turn 已中断",
        "本次执行没有继续完成。", turn.status);
    }
    if (threadId) void refreshCompletedTranscript(threadId);
    return;
  }
  if (method === "error") {
    const threadId = notificationThreadId(params) ?? agent.threadId;
    if (params.willRetry === true) {
      if (threadId === agent.threadId) {
        const turnId = params.turnId ?? agent.activeTurns.get(threadId);
        if (agent.turnTimings.get(turnId)?.completedAt) return;
        const error = params.error ?? {};
        const reason = readableErrorMessage(error) || readableErrorMessage(params.message) || "连接暂时中断，Codex 正在重试。";
        const retry = `${error.message ?? ""}\n${error.additionalDetails ?? ""}`.match(/(?:in|after)\s+(\d+(?:\.\d+)?)\s*s/i);
        const retryAt = retry ? Date.now() + Math.ceil(Number(retry[1])) * 1000 : 0;
        const card = upsertTrace(`retry-${turnId ?? "current"}`, "system", "正在重试", reason, "", { turnId });
        card.dataset.transientRetry = "true";
        if (retryAt) renderRetryCountdown(card, reason, retryAt);
        else {
          clearRetryCountdown(card);
          setTraceBody(card, `${reason}\n等待服务端指示…`, "system");
        }
      }
      return; // A recoverable transport warning is not a failed turn.
    }
    retainTurnError(threadId, params.turnId ?? agent.activeTurns.get(threadId),
      readableErrorMessage(params.error ?? params.message ?? params) || JSON.stringify(params));
    return;
  }
  if (!notificationIsForOpenThread(params)) return;
  if (method === "item/started" || method === "item/completed") {
    const item = params.item ?? {};
    const view = itemView({ ...item, status: item.status ?? (method.endsWith("started") ? "inProgress" : "completed") });
    if (!view) return;
    const itemKey = liveTraceKey(params, item.id ?? (view.kind === "user" ? "current-user" : method));
    if (view.kind === "user") reconcilePendingUserTrace(itemKey, view.body);
    const existing = traceCard(itemKey);
    // Late events can address an alias already adopted by canonical history.
    if (view.kind === "assistant" && (agent.transcriptFinalAnswers.has(params.turnId) || existing?._miraItem ||
        method === "item/started" && existing?._miraCompletedAt)) return;
    const emptyNarrative = ["assistant", "reasoning"].includes(view.kind) && !view.body;
    if (emptyNarrative && !existing) return;
    const completedAt = method.endsWith("completed") ? item.completedAt ?? new Date().toISOString() : undefined;
    const completedStreamBody = method.endsWith("completed") && emptyNarrative
      ? existing?.querySelector(".trace-body")?._miraSource
      : undefined;
    upsertTrace(itemKey, view.kind, view.title, emptyNarrative ? completedStreamBody : view.body,
      method.endsWith("started") ? "运行中" : (item.status ?? "完成"), {
        activity: view.activity, summaryParts: view.summaryParts, images: view.images, turnId: params.turnId,
        ...(completedAt ? { completedAt } : {}),
      });
    return;
  }
  if (method === "item/agentMessage/delta") {
    appendTraceText(params, "assistant", "assistant", "Codex", params.delta ?? "");
    return;
  }
  if (method === "item/reasoning/summaryTextDelta") {
    appendReasoningSummary(params);
    return;
  }
  if (method === "item/reasoning/textDelta") {
    appendReasoningSummary(params, true);
    return;
  }
  if (method === "item/plan/delta") {
    appendTraceText(params, "plan", "reasoning", "计划", params.delta ?? "");
    return;
  }
  if (["item/commandExecution/outputDelta", "item/fileChange/outputDelta", "item/mcpToolCall/progress"].includes(method)) {
    appendTraceText(params, "tool", "tool", "工具输出", params.delta ?? params.message ?? "");
    return;
  }
  if (method === "error" || method === "warning") {
    upsertTrace(null, method === "error" ? "error" : "system", method === "error" ? "错误" : "警告",
      readableErrorMessage(params.error ?? params.message ?? params) || JSON.stringify(params), "");
  }
}

function onAgentSocketMessage(event) {
  agent.lastSocketMessageAt = Date.now();
  let message;
  try { message = JSON.parse(event.data); } catch { return; }
  if (message.id !== undefined && (Object.hasOwn(message, "result") || Object.hasOwn(message, "error"))) {
    const pending = agent.pending.get(message.id);
    if (!pending) return;
    agent.pending.delete(message.id);
    if (message.error) pending.reject(Object.assign(
      new Error(readableErrorMessage(message.error) || JSON.stringify(message.error)),
      { code: message.error.code },
    ));
    else pending.resolve(message.result);
    return;
  }
  handleAgentNotification(message);
}

async function connectAgentSocket(nodeId, bindingId = $("#conversationAccount").value) {
  if (agent.socketInitialized && agent.socket?.readyState === WebSocket.OPEN && agent.socketNodeId === nodeId && agent.socketAccountId === bindingId) return;
  closeAgentSocket({ preserveSubmission: true });
  clearTimeout(agent.reconnectTimer);
  setAgentRuntimeState("正在建立 App Server 通道…", "offline");
  const scheme = window.location.protocol === "https:" ? "wss:" : "ws:";
  const socket = new MiraSocket(`${scheme}//${window.location.host}/v1/nodes/${nodeId}/app-server?storeId=personal${accountQuery(bindingId)}`, ["mira-client-v1"]);
  agent.socket = socket;
  agent.socketNodeId = nodeId;
  agent.socketAccountId = bindingId;
  socket.addEventListener("message", (event) => { if (agent.socket === socket) onAgentSocketMessage(event); });
  socket.addEventListener("close", () => {
    if (agent.socket !== socket) return;
    closeAgentSocket();
    setAgentRuntimeState("连接暂时中断，正在自动重连…", "offline");
    scheduleAgentRecovery();
  });
  try {
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("App Server WebSocket 连接超时")), 15_000);
      socket.addEventListener("open", () => { clearTimeout(timer); resolve(); }, { once: true });
      for (const type of ["error", "close"]) socket.addEventListener(type, () => {
        clearTimeout(timer); reject(new Error("App Server WebSocket 连接失败"));
      }, { once: true });
    });
    if (agent.socket !== socket) throw new Error("App Server 连接已取消");
    await rpc("initialize", {
      clientInfo: { name: "mira_web", title: "Mira Web", version: "1" },
      capabilities: { experimentalApi: true },
    }, 15_000);
    if (agent.socket !== socket) throw new Error("App Server 连接已取消");
    socket.send(JSON.stringify({ method: "initialized" }));
    agent.socketInitialized = true;
  } catch (error) {
    if (agent.socket === socket) closeAgentSocket();
    throw error;
  }
  syncConversationSendUi();
  const node = dashboardNodes.get(nodeId);
  setAgentRuntimeState(`已连接 ${node ? nodeUserName(node) : nodeId}`, "online");
  scheduleAgentHeartbeat();
}

// One node list read serves every panel; navigation reuses a recent answer.
let agentNodesRequest = null;
let agentNodesFetchedAt = 0;

async function refreshAgentNodes({ maxAgeMs = 0 } = {}) {
  if (!agentNodesRequest && Date.now() - agentNodesFetchedAt < maxAgeMs) return [...dashboardNodes.values()];
  agentNodesRequest ??= api("/v1/nodes").then(response => {
    agentNodesFetchedAt = Date.now();
    const nodes = response.data ?? [];
    clientCache.writeSnapshot("nodes", nodes);
    applyAgentNodes(nodes);
    return nodes;
  }).finally(() => { agentNodesRequest = null; });
  return agentNodesRequest;
}

function applyAgentNodes(nodes) {
  dashboardNodes = new Map(nodes.map((node) => [node.nodeId, node]));
  const runtimeSelect = $("#agentRuntimeNode");
  const sourceSelect = $("#sessionSourceNode");
  const previousRuntime = runtimeSelect.value;
  const previousSource = sourceSelect.value;
  clear(runtimeSelect);
  clear(sourceSelect);
  for (const node of nodes.filter((value) => (value.capabilities?.appServer === true || value.capabilities?.claudeRuntimeV1 === true || value.capabilities?.antigravityRuntimeV1 === true))) {
    const option = element("option", "", `${nodeUserName(node)} · ${node.platform} · ${node.status}`);
    option.value = node.nodeId;
    runtimeSelect.append(option);
  }
  for (const node of nodes.filter((value) => value.capabilities?.codexSessions === true)) {
    const option = element("option", "", `${nodeUserName(node)} · ${node.nodeMode} · ${node.status}`);
    option.value = node.nodeId;
    sourceSelect.append(option);
  }
  if ([...runtimeSelect.options].some((option) => option.value === previousRuntime)) runtimeSelect.value = previousRuntime;
  if ([...sourceSelect.options].some((option) => option.value === previousSource)) sourceSelect.value = previousSource;
  refreshAccountChoices();
  const selected = selectedAccountNode(runtimeSelect.value);
  const defaultCwd = selected?.desiredAppServer?.defaultCwd ?? "";
  $("#agentRuntimeDefaultCwd").value = defaultCwd;
  $("#agentRuntimeDeveloperInstructionsFile").value = selected?.desiredAppServer?.developerInstructionsFile ?? "";
  if (!agent.threadId && !$("#conversationCwd").value.trim()) $("#conversationCwd").value = defaultCwd;
  if (selected && agent.socketNodeId !== selected.nodeId) {
    setAgentRuntimeState(`${selected.reportedAppServer?.status ?? "stopped"} · ${selected.hostname}`, selected.status === "online" ? "online" : "offline");
  }
  syncConversationSendUi();
  renderAgentThreads();
}

async function saveAgentRuntimeDefaultCwd() {
  const nodeId = $("#agentRuntimeNode").value;
  const node = dashboardNodes.get(nodeId);
  if (!node) throw new Error("没有可配置的 Codex 运行节点");
  const defaultCwd = $("#agentRuntimeDefaultCwd").value.trim();
  const result = await api(`/v1/nodes/${nodeId}/desired-app-server`, {
    method: "PUT",
    body: JSON.stringify({
      running: node.desiredAppServer?.running === true,
      defaultCwd: defaultCwd || null,
    }),
  });
  node.desiredAppServer = result.desiredAppServer;
  dashboardNodes.set(nodeId, node);
  $("#agentRuntimeDefaultCwd").value = result.desiredAppServer.defaultCwd ?? "";
  if (!agent.threadId) $("#conversationCwd").value = result.desiredAppServer.defaultCwd ?? "";
  toast(defaultCwd ? "已保存该节点的默认工作目录" : "已清除该节点的默认工作目录");
}

async function saveAgentRuntimeDeveloperInstructionsFile() {
  const nodeId = $("#agentRuntimeNode").value;
  const node = dashboardNodes.get(nodeId);
  if (!node) throw new Error("没有可配置的 Codex 运行节点");
  const developerInstructionsFile = $("#agentRuntimeDeveloperInstructionsFile").value.trim();
  const result = await api(`/v1/nodes/${nodeId}/desired-app-server`, {
    method: "PUT",
    body: JSON.stringify({
      running: node.desiredAppServer?.running === true,
      developerInstructionsFile: developerInstructionsFile || null,
    }),
  });
  node.desiredAppServer = result.desiredAppServer;
  dashboardNodes.set(nodeId, node);
  $("#agentRuntimeDeveloperInstructionsFile").value = result.desiredAppServer.developerInstructionsFile ?? "";
  toast(developerInstructionsFile ? "已保存该节点的 Developer Message 文件" : "已清除该节点的 Developer Message 文件");
}

function projectForThread(thread) {
  const nodeId = thread?.runtimeNodeId || thread?.sourceNodeId || "";
  const cwd = thread?.cwd || "";
  const node = dashboardNodes.get(nodeId);
  const windows = node?.platform === "windows" || /^[a-z]:[\\/]|^\\\\/i.test(cwd);
  let path = windows ? cwd.replaceAll("\\", "/").toLowerCase() : cwd;
  path = path.replace(/\/+$/, "") || "/";
  return { key: JSON.stringify([nodeId, cwd ? path : ""]), nodeId, cwd };
}

function threadTitleStatus(thread) {
  if (agent.titleJobs.has(thread?.threadId) || thread?.autoTitleStatus === "pending") return "正在生成标题…";
  return thread?.autoTitleStatus === "failed" ? "标题生成失败，可在菜单重试" : "";
}

function renderAgentThreadRow(thread) {
  const row = element("div", "agent-thread-row");
  row.dataset.threadRow = thread.threadId;
  const button = element("button", `agent-thread${thread.threadId === agent.threadId ? " active" : ""}`);
  button.type = "button";
  button.disabled = Boolean(agent.sendPromise || agent.forkPromise || agent.threadActionPromise);
  button.dataset.threadId = thread.threadId;
  button.setAttribute("aria-keyshortcuts", "Shift+F10");
  if (thread.threadId === agent.threadId) button.setAttribute("aria-current", "page");
  button.title = thread.title || "未命名会话";
  const status = element("span", "thread-state-label");
  status.dataset.threadActivity = thread.threadId;
  status.dataset.recency = threadTitleStatus(thread) || `${thread.parentThreadId ? "子对话 · " : ""}${threadTimestamp(thread.updatedAt)}`;
  status.dataset.updatedAt = thread.updatedAt || "";
  status.dataset.subagent = thread.parentThreadId ? "true" : "false";
  const meta = element("span", "thread-meta");
  const usage = element("span", "thread-token-usage");
  usage.dataset.threadTokenUsage = thread.threadId;
  usage.hidden = true;
  const cost = element("span", "thread-cost");
  cost.dataset.threadCost = thread.threadId;
  cost.hidden = true;
  const residency = element("span", "thread-residency");
  residency.dataset.threadResidency = thread.threadId;
  residency.setAttribute("role", "img");
  renderThreadResidency(residency, thread);
  meta.append(residency, status, usage, cost);
  button.append(element("strong", "", button.title), meta);
  meta.prepend(element("span", "thread-engine", engineLabel(thread.engine)));
  row.append(button);
  return row;
}

const subagentPreviewCount = 5;

function renderAgentThreadBranch(entry, selectedAncestors) {
  const branch = document.createDocumentFragment();
  branch.append(renderAgentThreadRow(entry.thread));
  const paged = agent.threadPager?.enabled;
  if (!(entry.thread.childCount ?? entry.children.length)) return branch;
  const children = element("details", "thread-subagents");
  children.dataset.subagentParent = entry.threadId;
  children.open = agent.subagentOpen.get(entry.threadId) ?? selectedAncestors.has(entry.threadId);
  const summary = element("summary", "thread-subagents-summary");
  summary.title = `${entry.thread.title || "未命名会话"} 的${entry.thread.engine === "claude" ? "原生子 Agent 记录" : "子 Agent（含下级）"}`;
  summary.append(element("span", "thread-subagents-label", `${entry.thread.collaborationParent ? "协作与子对话" : "子 Agent"} · ${entry.descendantCount}`),
    element("span", "thread-subagents-activity"));
  const list = element("div", "thread-subagent-threads");
  list.setAttribute("role", "group");
  list.setAttribute("aria-label", summary.title);
  const populate = () => {
    clear(list);
    if (paged && !children.open) return;
    // The 5 most recently active children, plus a selected one, until the user
    // asks for the rest (children are already sorted by recency).
    const all = agent.subagentShowAll.has(entry.threadId);
    const shown = all ? entry.children : entry.children.filter((child, index) => index < subagentPreviewCount ||
      child.threadId === agent.threadId || selectedAncestors.has(child.threadId));
    for (const child of shown) list.append(renderAgentThreadBranch(child, selectedAncestors));
    const total = Math.max(entry.children.length, entry.thread.childCount ?? 0);
    if (!all && total > shown.length) {
      const more = element("button", "ghost thread-page-more thread-subagents-more", `显示全部 ${total} 个子 Agent`);
      more.type = "button";
      more.dataset.subagentShowAll = entry.threadId;
      more.addEventListener("click", () => {
        agent.subagentShowAll.add(entry.threadId);
        populate();
        list.querySelectorAll("button[data-thread-id]")[subagentPreviewCount]?.focus({ preventScroll: true });
      });
      list.append(more);
    }
    if (paged && all) {
      const more = threadPageFallback("children", entry.threadId);
      if (more) list.append(more);
    }
    // An already-open disclosure (selected ancestry or restored state) reads its
    // whole child list once, exactly like a user opening it.
    if (paged && children.open) expandThreadPages("children", entry.threadId);
  };
  populate();
  children.addEventListener("toggle", () => {
    if (!children.isConnected) return;
    agent.subagentOpen.set(entry.threadId, children.open);
    if (paged) {
      populate();
      if (children.open) expandThreadPages("children", entry.threadId);
    }
    renderThreadStates();
  });
  children.append(summary, list);
  branch.append(children);
  return branch;
}

function renderAgentThreads(revealSelection = false) {
  accountSidebar.setThreads(agent.threads);
  const list = $("#agentThreadList"), scrollTop = list.scrollTop;
  const active = list.contains(document.activeElement) ? document.activeElement : null;
  const focusKey = active?.dataset.threadId ? ["threadId", active.dataset.threadId]
    : active?.dataset.pageView ? ["pageView", active.dataset.pageView, active.dataset.pageKey]
    : active?.tagName === "SUMMARY" ? ["summary", active.parentElement.dataset.subagentParent || active.parentElement.dataset.projectKey || active.parentElement.dataset.historyKey] : null;
  clear(list);
  const paged = agent.threadPager?.enabled;
  const threads = agent.threads.filter(thread => Boolean(thread.archived) === agent.showArchived);
  const { groups, parentById } = sidebarTree(threads, collaboration.parents,
    paged ? agent.threadPager.projects : [], agent.threadPager?.collaborationEdges, projectForThread);
  const selectedAncestors = new Set();
  let selectedRoot = agent.threadId;
  while (parentById.has(selectedRoot)) {
    selectedRoot = parentById.get(selectedRoot);
    selectedAncestors.add(selectedRoot);
    if (revealSelection) agent.subagentOpen.set(selectedRoot, true);
  }
  const renderedAt = Date.now();
  if (revealSelection) {
    const root = threads.find(thread => thread.threadId === selectedRoot);
    if (root) agent.projectOpen.set(projectForThread(root).key, true);
  }
  if (agent.draftProject && !groups.has(agent.draftProject.key)) groups.set(agent.draftProject.key, { ...agent.draftProject, threads: [] });
  if (!groups.size) list.append(element("div", "agent-list-empty", agent.showArchived ? "没有已归档的对话" : "添加项目目录，开始新的对话"));
  const projectName = group => group.cwd.replace(/[\\/]+$/, "").split(/[\\/]/).at(-1) || group.cwd || "未分配目录";
  const nameCounts = new Map();
  for (const group of groups.values()) nameCounts.set(projectName(group), (nameCounts.get(projectName(group)) ?? 0) + 1);
  for (const group of groups.values()) {
    const project = element("details", "thread-project");
    project.dataset.projectKey = group.key;
    project.open = agent.projectOpen.get(group.key) ?? true;
    project.addEventListener("toggle", () => { agent.projectOpen.set(group.key, project.open); scheduleSidebarCosts(); });
    const summary = element("summary", "thread-project-summary");
    const copy = element("span", "thread-project-identity");
    const name = projectName(group);
    const node = dashboardNodes.get(group.nodeId);
    const machine = node ? nodeUserName(node) : (group.nodeId ? "未连接的机器" : "未关联运行机器");
    const isWsl = node?.nodeMode === "wsl";
    const location = `${machine}${isWsl ? " · WSL" : ""} · ${group.cwd || "目录未知"}`;
    copy.append(element("strong", "", name));
    copy.title = location;
    summary.title = location;
    const machineLabel = element("span", "thread-project-machine", nameCounts.get(name) > 1 ? machine : "");
    machineLabel.title = machine;
    const platform = element("span", isWsl ? "thread-project-platform" : "", isWsl ? "WSL" : "");
    const total = Math.max(group.count ?? 0, group.threads.length);
    const count = element("span", "thread-project-count visually-hidden", `${total} 对话`);
    count.setAttribute("aria-label", `${total} 个${agent.showArchived ? "已归档" : ""}对话`);
    const add = element("button", "chat-icon-button project-new-thread", "+");
    add.type = "button";
    add.dataset.projectNew = group.key;
    add.dataset.projectNode = (node?.capabilities?.appServer === true || node?.capabilities?.claudeRuntimeV1 === true || node?.capabilities?.antigravityRuntimeV1 === true) ? group.nodeId : "";
    add.dataset.projectPath = group.cwd;
    add.disabled = Boolean(agent.sendPromise || agent.forkPromise || agent.threadActionPromise) || !add.dataset.projectNode;
    add.title = add.dataset.projectNode ? `在 ${group.cwd || "默认目录"} 新建对话` : "该项目未关联可运行 Codex 的机器";
    add.setAttribute("aria-label", add.title);
    const more = element("button", "chat-icon-button project-details-toggle", "⋯");
    more.type = "button";
    more.title = `项目详情：${name}`;
    more.setAttribute("aria-label", more.title);
    more.setAttribute("aria-haspopup", "dialog");
    more.addEventListener("click", event => { event.preventDefault(); openProjectDetails(group, name, more); });
    const actions = element("span", "project-heading-actions");
    actions.append(add, more);
    summary.append(copy, machineLabel, platform, actions, count);
    project.append(summary);
    const conversations = element("div", "thread-project-threads");
    conversations.setAttribute("role", "group");
    conversations.setAttribute("aria-label", `${name} · ${location} 的对话`);
    if (!total) conversations.append(element("p", "thread-project-empty", "发送第一条消息，开始项目对话"));
    const appendBranches = (container, entries) => {
      for (const entry of entries) container.append(renderAgentThreadBranch(entry, selectedAncestors));
    };
    const { visible, hidden } = splitProjectThreads(group.threads, renderedAt);
    appendBranches(conversations, visible);
    const visibleCount = visible.length;
    const hiddenCount = Math.max(0, total - visibleCount);
    if (hiddenCount) {
      const historyKey = JSON.stringify([agent.showArchived, group.key]);
      const history = element("details", "thread-project-history");
      history.dataset.historyKey = historyKey;
      const containsSelection = hidden.some(entry => entry.threadId === selectedRoot);
      if (revealSelection && containsSelection) agent.projectHistoryOpen.set(historyKey, true);
      history.open = agent.projectHistoryOpen.get(historyKey) ?? containsSelection;
      const historySummary = element("summary", "thread-project-history-summary");
      const historyLabel = element("span", "thread-project-history-label");
      const updateHistoryLabel = () => {
        historyLabel.textContent = history.open ? `收起 ${hiddenCount} 个较早对话` : `展开 ${hiddenCount} 个隐藏对话`;
        historySummary.title = historyLabel.textContent;
        historySummary.setAttribute("aria-label", historyLabel.textContent);
      };
      updateHistoryLabel();
      historySummary.append(historyLabel);
      const historyThreads = element("div", "thread-project-history-threads");
      appendBranches(historyThreads, hidden);
      if (paged) {
        const more = threadPageFallback("roots", group.key);
        if (more) historyThreads.append(more);
        if (history.open) expandThreadPages("roots", group.key);
      }
      history.addEventListener("toggle", () => {
        if (!history.isConnected) return;
        agent.projectHistoryOpen.set(historyKey, history.open);
        updateHistoryLabel();
        if (paged && history.open) expandThreadPages("roots", group.key);
        scheduleSidebarCosts();
      });
      history.append(historySummary, historyThreads);
      conversations.append(history);
    }
    project.append(conversations);
    list.append(project);
  }
  if (focusKey) {
    const match = [...list.querySelectorAll("button, summary")].find(node => focusKey[0] === "summary"
      ? node.tagName === "SUMMARY" && (node.parentElement.dataset.subagentParent || node.parentElement.dataset.projectKey || node.parentElement.dataset.historyKey) === focusKey[1]
      : node.dataset[focusKey[0]] === focusKey[1] && (focusKey[0] !== "pageView" || node.dataset.pageKey === focusKey[2]));
    match?.focus({ preventScroll: true });
  }
  list.scrollTop = scrollTop;
  renderThreadStates();
}

function openThreadWindow(event, link) {
  if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey || event.button !== 0) return;
  event.preventDefault();
  window.open(link.href, "_blank", `width=${Math.min(1100, screen.availWidth)},height=${Math.min(900, screen.availHeight)},noopener`);
}

function closeSidebarPopovers() {
  for (const panel of document.querySelectorAll(".sidebar-popover:popover-open")) panel.hidePopover();
}

function openSidebarPopover(panel, anchor, above = false) {
  if (panel.matches(":popover-open")) { panel.hidePopover(); return; }
  panel.showPopover();
  const bounds = anchor.getBoundingClientRect();
  panel.style.left = `${Math.max(8, Math.min(bounds.left, innerWidth - panel.offsetWidth - 8))}px`;
  panel.style.top = `${Math.max(8, Math.min(above ? bounds.top - panel.offsetHeight - 8 : bounds.bottom + 4, innerHeight - panel.offsetHeight - 8))}px`;
  panel.querySelector("button:not([disabled])")?.focus();
}

function navigationFacts(target, rows) {
  clear(target);
  for (const [label, value, copy] of rows) {
    const row = element("div");
    const term = element("dt", "", label);
    const description = element("dd");
    const text = element("bdi", "", value || "未提供");
    text.dir = "ltr";
    description.append(text);
    if (copy && value) {
      const button = element("button", "ghost navigation-copy", "复制");
      button.type = "button";
      button.setAttribute("aria-label", `复制${label}`);
      button.addEventListener("click", () => navigator.clipboard.writeText(value).then(() => toast("已复制")).catch(error => toast(error.message)));
      term.append(button);
    }
    row.append(term, description);
    target.append(row);
  }
}

function nodeDisplayName(nodeId) {
  const node = dashboardNodes.get(nodeId);
  return node ? `${nodeUserName(node)}${node.nodeMode === "wsl" ? " · WSL" : node.platform === "windows" ? " · Windows" : ""}` : "未关联运行机器";
}

function openProjectDetails(group, name, anchor) {
  $("#projectDetailsTitle").textContent = name;
  navigationFacts($("#projectDetailsFacts"), [
    ["运行机器", nodeDisplayName(group.nodeId)], ["项目目录", group.cwd, true], ["对话数量", String(Math.max(group.count ?? 0, group.threads.length))],
  ]);
  openSidebarPopover($("#projectDetails"), anchor);
}

function renderConversationDetails(thread) {
  renderConversationTokenUsage(thread?.threadId);
  const draft = !$("#conversationDetails").dataset.threadId;
  $("#conversationDetailsName").textContent = draft ? "新会话" : thread?.title || "未命名会话";
  $("#conversationDetails .conversation-token-usage").classList.toggle("hidden", draft);
  navigationFacts($("#conversationDetailsFacts"), [
    ["运行机器", nodeDisplayName(draft ? $("#agentRuntimeNode").value : thread?.runtimeNodeId || thread?.sourceNodeId)],
    ["工作目录", draft ? $("#conversationCwd").value : thread?.cwd, true], ["最近使用的模型", draft ? "尚未发送消息" : thread?.model || "历史未记录"],
    ["最近更新", thread?.updatedAt ? new Date(thread.updatedAt).toLocaleString() : null],
    ...(thread?.engine === "claude" && thread.persistence === "incomplete" ? [["历史保存", claudeHistoryAcknowledgementRequired(thread)
      ? "部分历史可能未保存，继续前需确认" : "早期历史完整性未确认；已选择使用已保存的记录继续"]] : []),
  ]);
  renderConversationModel();
}

function conversationCostKey(threadId) {
  const entry = agent.tokenUsages.get(threadId);
  return JSON.stringify([threadId, entry?.generation, entry?.itemCount, entry?.usage]);
}

function renderConversationCost(estimate, placeholder = "正在计算…") {
  $("#conversationCostAmount").textContent = estimate ? `${estimate.status === "partial" && estimate.amount !== null ? "已估算部分 " : ""}${estimate.amount === null ? "暂无法估算" : formatEstimatedCost(estimate.amount)}` : placeholder;
  const components = $("#conversationCostComponents");
  components.hidden = !estimate?.includesSubagents || estimate?.basis === "claude_sdk";
  components.textContent = estimate?.includesSubagents
    ? `自身 ${formatEstimatedCost(estimate.selfAmount)} · 子 Agent ${formatEstimatedCost(estimate.subagentAmount)}（含下级，共 ${estimate.subagentCount} 个）` : "";
  const parts = estimate?.breakdown;
  $("#conversationCostBreakdown").textContent = estimate?.amount != null && parts
    ? [`普通输入 ${formatEstimatedCost(parts.input)}`, `缓存输入 ${formatEstimatedCost(parts.cached)}`,
      ...(parts.write ? [`缓存写入 ${formatEstimatedCost(parts.write)}`] : []), `输出 ${formatEstimatedCost(parts.output)}`].join(" · ") : "";
  const scope = `${estimate?.includesSubagents ? "合计包含此 Agent 及全部子 Agent。" : ""}${estimate?.scope === "fork" ? "只计算创建分支后的请求。" : ""}`;
  $("#conversationCostNote").textContent = !estimate ? "" : estimate.status === "unavailable"
    ? "缺少请求用量、模型或对应价格。" : estimate.status === "partial"
      ? `${scope}部分请求的模型、用量或价格不完整，未计入。仅估算模型 Token 费用。`
      : `${scope}按历史请求模型估算 Token 费用；服务端临时重路由可能不同，非套餐实际扣费。`;
  $("#conversationCostPricing").href = estimate?.basis === "claude_sdk" ? "https://code.claude.com/docs/en/agent-sdk/cost-tracking"
    : estimate?.pricingSource || "https://developers.openai.com/api/docs/pricing";
  const priceBasis = estimate?.basis === "standard-peak" ? "DeepSeek 标准高峰价估算"
    : estimate?.basis === "mixed-standard" ? "各模型标准价估算（DeepSeek 按高峰价）" : "Standard 公开价";
  $("#conversationCostPricing").textContent = estimate?.basis === "claude_sdk" ? "Claude SDK 价格估算" : `${priceBasis}${estimate?.pricingDate ? ` · ${estimate.pricingDate}` : ""}`;
  if (estimate?.basis === "claude_sdk") $("#conversationCostNote").textContent = `${estimate.note} ${estimate.status === "partial" ? "部分记录缺失或累计用量重置，仅显示可确认的费用。" : ""}`;
}

async function refreshConversationCost() {
  const panel = $("#conversationDetails"), threadId = panel.dataset.threadId;
  if (!panel.open || !threadId || panel._miraCostRequest) return;
  const key = conversationCostKey(threadId);
  // One open panel is cheap; keep it fresh because descendants may still be running.
  if (panel._miraCostKey === key && Date.now() - panel._miraCostAt < 10_000) return;
  const job = { key, revision: panel._miraRevision };
  panel._miraCostRequest = job;
  try {
    const thread = await readConversation(threadId, { includeCost: true });
    if (!panel.open || panel._miraRevision !== job.revision || conversationCostKey(threadId) !== key) return;
    if (thread.engine === "antigravity") acceptThreadTokenUsage(thread);
    panel._miraCostKey = conversationCostKey(threadId);
    panel._miraCostAt = Date.now();
    rememberThreadCost(thread);
    renderConversationDetails(thread);
    renderConversationCost(thread.costEstimate ?? { status: "unavailable", amount: null });
    renderThreadStates();
  } catch {
    if (panel.open && panel._miraRevision === job.revision) $("#conversationCostNote").textContent = "费用更新失败，将自动重试。";
  } finally {
    if (panel._miraCostRequest === job) panel._miraCostRequest = null;
  }
}

function showConversationDetailsPanel() {
  const panel = $("#conversationDetails");
  clearTimeout(conversationDetailsCloseTimer);
  conversationDetailsCloseTimer = null;
  resetConversationDetailsDrag();
  if (!panel.open) {
    if (conversationDetailsWide.matches) panel.show();
    else panel.showModal();
  }
  $(".chat-shell").classList.add("details-open");
  // Commit the off-screen position before entering, including when reopening
  // while a previous close is still settling.
  panel.getBoundingClientRect();
  panel.classList.add("revealed");
  $("#conversationDetailsToggle").setAttribute("aria-expanded", "true");
  $("#conversationDetailsToggle").setAttribute("aria-label", "关闭会话详情");
}

function closeConversationDetailsPanel() {
  const panel = $("#conversationDetails");
  if (!panel.open || conversationDetailsCloseTimer) return;
  resetConversationDetailsDrag();
  panel.classList.remove("revealed");
  if (conversationDetailsWide.matches || window.matchMedia("(prefers-reduced-motion: reduce)").matches) panel.close();
  else conversationDetailsCloseTimer = setTimeout(() => panel.close(), 210);
}

function installConversationDetailsGestures() {
  const panel = $("#conversationDetails");
  const surface = $(".chat-shell");
  let opening = null;
  let gesture = null, outsideDown = false, suppressClickUntil = 0;
  const cancelOpening = () => {
    const started = opening?.horizontal;
    opening = null;
    if (started) closeConversationDetailsPanel();
  };
  // The reading surface retains native vertical scrolling and text selection.
  // Claim only a deliberate leftward, single-finger gesture, as the left drawer
  // does for rightward gestures; a horizontal code scroller keeps its own input.
  surface.addEventListener("touchstart", event => {
    if (opening) cancelOpening();
    if (event.touches.length !== 1 || (!agentSidebarDocked && agentThreadDrawerOpen) || conversationDetailsWide.matches ||
        document.body.dataset.view !== "agentView" || document.querySelector("dialog[open], [popover]:popover-open") ||
        (window.visualViewport?.scale ?? 1) > 1.05 || window.getSelection()?.type === "Range") return;
    const target = event.target instanceof Element ? event.target : event.target.parentElement;
    if (!target?.closest(".conversation-card") || target.closest("input, textarea, select, [role=slider], [contenteditable]:not([contenteditable=false]), video, audio, canvas")) return;
    for (let node = target; node && node !== surface; node = node.parentElement) {
      if (node.scrollWidth > node.clientWidth + 2 && /^(auto|scroll)$/.test(getComputedStyle(node).overflowX)) return;
    }
    const touch = event.touches[0];
    opening = { id: touch.identifier, x: touch.clientX, y: touch.clientY, time: event.timeStamp,
      horizontal: false, position: 0, samples: [{ x: touch.clientX, time: event.timeStamp }] };
  }, { passive: true });
  const moveOpening = (touch, event) => {
    const dx = opening.x - touch.clientX, dy = Math.abs(touch.clientY - opening.y);
    if (!opening.horizontal) {
      if (event.timeStamp - opening.time > 450 || dx < -8 || dy > 8 && dy >= Math.abs(dx)) { cancelOpening(); return; }
      if (dx < 8 || dx < dy * 1.15) return;
      opening.horizontal = true;
      void openConversationDetails(agent.threadId);
      opening.width = panel.getBoundingClientRect().width;
      panel.classList.add("details-dragging");
    }
    event.preventDefault();
    opening.position = Math.max(0, Math.min(opening.width, dx));
    if (opening.samples.at(-1).x !== touch.clientX) {
      opening.samples.push({ x: touch.clientX, time: event.timeStamp });
      while (opening.samples.length > 2 && opening.samples[1].time < event.timeStamp - 100) opening.samples.shift();
    }
    panel.style.transform = `translate3d(${opening.width - opening.position}px, 0, 0)`;
    panel.style.setProperty("--details-shade", String(opening.position / opening.width));
  };
  surface.addEventListener("touchmove", event => {
    if (!opening) return;
    const touch = [...event.touches].find(item => item.identifier === opening.id);
    if (!touch || event.touches.length !== 1 || !event.cancelable || window.getSelection()?.type === "Range") { cancelOpening(); return; }
    moveOpening(touch, event);
  }, { passive: false });
  surface.addEventListener("touchend", event => {
    if (!opening) return;
    const touch = [...event.changedTouches].find(item => item.identifier === opening.id);
    if (!touch || event.touches.length || !opening.horizontal) { cancelOpening(); return; }
    moveOpening(touch, event);
    const first = opening.samples[0], last = opening.samples.at(-1);
    const velocity = last.time > first.time && event.timeStamp - last.time < 100 ? (first.x - last.x) / (last.time - first.time) : 0;
    const keep = Math.abs(opening.x - touch.clientX) >= 32 && Math.abs(velocity) >= 0.45
      ? velocity > 0 : opening.position >= opening.width * 0.4;
    opening = null;
    suppressClickUntil = performance.now() + 400;
    panel.getBoundingClientRect();
    resetConversationDetailsDrag();
    if (!keep) closeConversationDetailsPanel();
  }, { passive: false });
  surface.addEventListener("touchcancel", cancelOpening, { passive: true });
  surface.addEventListener("pointerdown", () => { suppressClickUntil = 0; }, { capture: true });
  surface.addEventListener("click", event => {
    if (event.detail && performance.now() < suppressClickUntil) { event.preventDefault(); event.stopImmediatePropagation(); }
  }, { capture: true });
  window.addEventListener("resize", cancelOpening);
  document.addEventListener("visibilitychange", () => { if (document.hidden) cancelOpening(); });
  const outside = event => {
    const rect = panel.getBoundingClientRect();
    return event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom;
  };
  resetConversationDetailsDrag = () => {
    const previous = gesture;
    gesture = null;
    if (previous && panel.hasPointerCapture(previous.id)) panel.releasePointerCapture(previous.id);
    panel.classList.remove("details-dragging");
    panel.style.removeProperty("transform");
    panel.style.removeProperty("--details-shade");
  };
  panel.addEventListener("pointerdown", event => {
    outsideDown = outside(event);
    resetConversationDetailsDrag();
    if (conversationDetailsWide.matches || conversationDetailsCloseTimer || event.pointerType !== "touch" || !event.isPrimary ||
        (window.visualViewport?.scale ?? 1) > 1.05 || window.getSelection()?.type === "Range" ||
        event.target.closest("input, textarea, select, [contenteditable=true]")) return;
    for (let node = event.target; node && node !== panel; node = node.parentElement) {
      if (node.scrollWidth > node.clientWidth + 2 && /^(auto|scroll)$/.test(getComputedStyle(node).overflowX)) return;
    }
    gesture = { id: event.pointerId, x: event.clientX, y: event.clientY, time: event.timeStamp,
      width: panel.getBoundingClientRect().width, horizontal: false, position: 0,
      samples: [{ x: event.clientX, time: event.timeStamp }] };
  });
  const move = event => {
    const dx = event.clientX - gesture.x, dy = Math.abs(event.clientY - gesture.y);
    if (!gesture.horizontal) {
      if (event.timeStamp - gesture.time > 450 || dx < -8 || dy > 8 && dy >= Math.abs(dx)) { resetConversationDetailsDrag(); return; }
      if (dx < 8 || dx < dy * 1.15) return;
      gesture.horizontal = true;
      panel.classList.add("details-dragging");
      panel.setPointerCapture(gesture.id);
    }
    event.preventDefault();
    gesture.position = Math.max(0, Math.min(gesture.width, dx));
    const samples = gesture.samples;
    if (samples.at(-1).x !== event.clientX) {
      samples.push({ x: event.clientX, time: event.timeStamp });
      while (samples.length > 2 && samples[1].time < event.timeStamp - 100) samples.shift();
    }
    panel.style.transform = `translate3d(${gesture.position}px, 0, 0)`;
    panel.style.setProperty("--details-shade", String(1 - gesture.position / gesture.width));
  };
  panel.addEventListener("pointermove", event => {
    if (gesture?.id === event.pointerId) move(event);
  });
  panel.addEventListener("touchmove", event => {
    if (gesture?.horizontal && event.cancelable) event.preventDefault();
  }, { passive: false });
  panel.addEventListener("pointerup", event => {
    if (gesture?.id !== event.pointerId) return;
    if (!gesture.horizontal) { resetConversationDetailsDrag(); return; }
    move(event);
    const first = gesture.samples[0], last = gesture.samples.at(-1);
    const velocity = last.time > first.time && event.timeStamp - last.time < 100 ? (last.x - first.x) / (last.time - first.time) : 0;
    const close = Math.abs(event.clientX - gesture.x) >= 32 && Math.abs(velocity) >= 0.45
      ? velocity > 0 : gesture.position >= gesture.width * 0.4;
    suppressClickUntil = performance.now() + 400;
    panel.getBoundingClientRect();
    resetConversationDetailsDrag();
    if (close) closeConversationDetailsPanel();
  });
  for (const type of ["pointercancel", "lostpointercapture"]) panel.addEventListener(type, event => {
    if (type === "lostpointercapture" && event.target !== panel) return;
    if (gesture?.id === event.pointerId) resetConversationDetailsDrag();
  });
  panel.addEventListener("click", event => {
    if (performance.now() < suppressClickUntil) { event.preventDefault(); event.stopImmediatePropagation(); return; }
    if (!conversationDetailsWide.matches && outsideDown && outside(event)) closeConversationDetailsPanel();
  }, { capture: true });
  window.addEventListener("resize", resetConversationDetailsDrag);
  document.addEventListener("visibilitychange", () => { if (document.hidden) resetConversationDetailsDrag(); });
}

async function openConversationDetails(threadId) {
  void automaticRecovery.select(isNativeEngine(engineOf(threadId)) ? null : threadId);
  const panel = $("#conversationDetails");
  const revision = (panel._miraRevision ?? 0) + 1;
  panel._miraRevision = revision;
  const costJob = { key: conversationCostKey(threadId), revision };
  panel._miraCostRequest = costJob;
  panel._miraCostKey = null;
  if (panel.dataset.threadId !== threadId) renderConversationCost(null);
  panel.dataset.threadId = threadId || "";
  renderConversationDetails(agent.threads.find(thread => thread.threadId === threadId));
  const checkedAt = Date.now();
  $("#conversationDetailsStatus").textContent = "正在更新…";
  showConversationDetailsPanel();
  if (!threadId || threadId === agent.threadId) void loadConversationModels();
  if (!threadId) {
    panel._miraCostRequest = null;
    $("#conversationDetailsStatus").textContent = "";
    return;
  }
  try {
    const thread = await readConversation(threadId, { includeCost: true });
    if (!panel.open || panel._miraRevision !== revision) return;
    acceptThreadTokenUsage(thread, checkedAt);
    rememberThreadCost(thread);
    renderConversationDetails(thread);
    panel._miraCostKey = conversationCostKey(threadId);
    panel._miraCostAt = Date.now();
    renderConversationCost(thread.costEstimate ?? { status: "unavailable", amount: null });
    renderThreadStates();
    $("#conversationDetailsStatus").textContent = "";
  } catch (error) {
    if (panel.open && panel._miraRevision === revision) $("#conversationDetailsStatus").textContent = error.message;
  } finally {
    if (panel._miraCostRequest === costJob) panel._miraCostRequest = null;
  }
}

function installThreadListMenu() {
  const list = $("#agentThreadList");
  let press = null, clickThreadId = null, pendingMenu = null;
  const rowAt = target => {
    const row = target.closest?.("[data-thread-row]");
    return row && list.contains(row) ? row : null;
  };
  const cancelPress = () => { clearTimeout(press?.timer); press = null; };
  // Track the actual contact instead of relying on browser-specific touch
  // context menus. Movement and native scrolling keep their existing gestures.
  document.addEventListener("pointerdown", event => {
    pendingMenu = null;
    cancelPress();
    if (event.isPrimary) clickThreadId = null;
    if (!event.isPrimary || event.button !== 0 || !["touch", "pen"].includes(event.pointerType) ||
        document.querySelector("dialog[open], [popover]:popover-open")) return;
    const row = rowAt(event.target);
    if (!row) return;
    const contact = press = { id: event.pointerId, row, x: event.clientX, y: event.clientY };
    contact.timer = setTimeout(() => {
      if (press !== contact || !row.isConnected || row.closest("[inert]") || document.body.dataset.view !== "agentView") {
        cancelPress(); return;
      }
      clickThreadId = row.dataset.threadRow;
      cancelPress();
      resetAgentDrawerDrag();
      openThreadMenu(row.dataset.threadRow, row, { x: contact.x, y: contact.y });
    }, 500);
  }, { passive: true });
  document.addEventListener("pointermove", event => {
    if (press?.id === event.pointerId && Math.hypot(event.clientX - press.x, event.clientY - press.y) >= 8) cancelPress();
  }, { passive: true });
  for (const type of ["pointerup", "pointercancel", "lostpointercapture"]) {
    document.addEventListener(type, event => { if (press?.id === event.pointerId) cancelPress(); }, { passive: true });
  }
  list.addEventListener("scroll", cancelPress, { capture: true, passive: true });
  window.addEventListener("resize", cancelPress);
  window.addEventListener("blur", () => { pendingMenu = null; cancelPress(); });
  document.addEventListener("visibilitychange", cancelPress);
  list.addEventListener("click", event => {
    // A long press must not also navigate when the finger is eventually lifted.
    // The next primary pointerdown clears this, so a new tap works immediately.
    if (clickThreadId && event.detail && rowAt(event.target)?.dataset.threadRow === clickThreadId) {
      event.preventDefault(); event.stopImmediatePropagation(); clickThreadId = null;
    }
  }, { capture: true });
  // Firefox on Linux can fire contextmenu on button down. Opening an auto
  // popover then lets the same pointer release immediately dismiss it.
  document.addEventListener("mouseup", event => {
    if (event.button !== 2 || !pendingMenu) return;
    const { row, point } = pendingMenu;
    pendingMenu = null;
    if (rowAt(event.target) === row) openThreadMenu(row.dataset.threadRow, row, point);
  });
  list.addEventListener("contextmenu", event => {
    const row = rowAt(event.target);
    if (!row) return;
    event.preventDefault();
    if (press?.row === row) clickThreadId = row.dataset.threadRow;
    cancelPress();
    // Some browsers also emit contextmenu after our long-press timer fires.
    if (row.dataset.threadRow === clickThreadId && $("#threadOptionsMenu").matches(":popover-open") && agent.menuThreadId === row.dataset.threadRow) return;
    resetAgentDrawerDrag();
    const point = { x: event.clientX, y: event.clientY };
    if (event.pointerType === "mouse" && (event.buttons & 2)) pendingMenu = { row, point };
    else openThreadMenu(row.dataset.threadRow, row, point);
  });
  list.addEventListener("keydown", event => {
    if (event.key !== "ContextMenu" && !(event.shiftKey && event.key === "F10")) return;
    const row = rowAt(event.target);
    if (row) { event.preventDefault(); cancelPress(); openThreadMenu(row.dataset.threadRow, row); }
  });
}

function openThreadMenu(threadId, anchor, point = null) {
  if (!threadId) return;
  agent.menuThreadId = threadId;
  const thread = agent.threads.find(t => t.threadId === threadId);
  const native = isNativeEngine(engineOf(threadId));
  $("#threadDelete").classList.toggle("hidden", native);
  $("#threadWakes").classList.toggle("hidden", !!thread?.subpath || !!thread?.archived);
  for (const id of ["threadFork", "threadArchive", "threadRename", "threadRegenerateTitle"]) $("#"+id).classList.toggle("hidden", !!thread?.subpath);
  syncTitleMenu();
  const menu = $("#threadOptionsMenu");
  $("#threadOpenWindow").href = `/?thread=${encodeURIComponent(threadId)}`;
  $("#threadArchive").textContent = agent.threads.find(thread => thread.threadId === threadId)?.archived ? "恢复对话" : "归档对话";
  anchor.querySelector("button[data-thread-id]")?.focus({ preventScroll: true });
  menu.showPopover();
  const bounds = anchor.getBoundingClientRect();
  menu.style.left = `${Math.max(8, Math.min(point?.x ?? bounds.right - menu.offsetWidth, innerWidth - menu.offsetWidth - 8))}px`;
  menu.style.top = `${Math.max(8, Math.min(point?.y ?? bounds.bottom + 4, innerHeight - menu.offsetHeight - 8))}px`;
  menu.querySelector('[role="menuitem"]:not(.hidden):not(:disabled)')?.focus();
}

// Conversation export reads its own complete copy of the history, so the open
// transcript, its pagination and caches stay untouched.
function openThreadExport() {
  const threadId = agent.menuThreadId;
  $("#threadOptionsMenu").hidePopover();
  const thread = agent.threads.find(t => t.threadId === threadId);
  if (!thread) return;
  agent.exportJob?.controller?.abort();
  agent.exportJob = { threadId, controller: null };
  $("#threadExportName").textContent = thread.title || threadId;
  setThreadExportStatus("");
  $("#threadExportConfirm").disabled = false;
  $("#threadExportTools").checked = false;
  $("#threadExportTools").disabled = false;
  $("#threadExportDialog").showModal();
}

function setThreadExportStatus(text, error = false) {
  $("#threadExportStatus").textContent = text;
  $("#threadExportStatus").classList.toggle("error", error);
}

async function exportThread(threadId, includeTools, signal) {
  const summary = agent.threads.find(t => t.threadId === threadId);
  if (!summary) throw new Error("找不到这个对话");
  const thread = await readConversation(threadId, { signal }).catch(() => summary);
  const engine = summary.engine || thread.engine || "codex";
  let items;
  if (isNativeEngine(engine)) {
    const runtime = new ClaudeRuntime(api, engine);
    setThreadExportStatus("正在读取对话…");
    await runtime.history(summary, { trace: false });
    await runtime.loadAllOlder(summary, { cancelled: () => signal.aborted, onPage: pages => setThreadExportStatus(`正在读取对话…（${pages + 1} 页）`) });
    signal.throwIfAborted();
    items = runtime.trace(summary, summary.subpath ? null : runtime.session?.activeTurn ?? null).trace;
  } else {
    items = await collectCodexTranscript(api, threadId, { includeTools, merge: mergeTranscriptItems, signal,
      onProgress: pages => setThreadExportStatus(`正在读取对话…（${pages} 页）`) });
  }
  // A brief export omits tool output images; only fetch what will be shown.
  const images = await collectImages(api, exportedImages(items, includeTools), { signal,
    onProgress: (done, total) => setThreadExportStatus(`正在读取图片…（${done}/${total}）`) });
  setThreadExportStatus("正在生成 HTML…");
  const title = thread.title || summary.title || "";
  const markdown = exportMarkdownRenderer(marked, DOMPurify);
  const html = await embedDiagrams(renderConversationHtml({ title, engine, threadId, items, includeTools, images, markdown }),
    markdown, renderMermaidImage, { signal, onProgress: (done, total) => setThreadExportStatus(`正在渲染图表…（${done}/${total}）`) });
  signal.throwIfAborted();
  const url = URL.createObjectURL(new Blob([html], { type: "text/html;charset=utf-8" }));
  const link = element("a");
  link.href = url;
  link.download = exportFilename(title);
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 60_000);
}

async function editThreadTitle() {
  const threadId = agent.menuThreadId;
  if (!agent.titleJobs.get(threadId)?.saving) agent.titleJobs.get(threadId)?.controller.abort();
  $("#threadOptionsMenu").hidePopover();
  // Fetch the latest name for compare-and-swap, including edits from another window.
  const thread = await readConversation(threadId);
  agent.rename = { engine: thread.engine, threadId, expectedName: thread.name ?? null, generation: thread.generation };
  $("#threadRenameInput").value = thread.title || "";
  $("#threadRenameError").textContent = "";
  $("#threadRenameDialog").showModal();
  $("#threadRenameInput").select();
}

function syncTitleMenu() {
  const job = agent.titleJobs.get(agent.menuThreadId);
  const pending = agent.menuThreadId && agent.threads.find(t => t.threadId === agent.menuThreadId)?.autoTitleStatus === "pending";
  $("#threadRegenerateTitle").disabled = Boolean(pending || job || agent.sendPromise || agent.forkPromise || agent.threadActionPromise);
  $("#threadRegenerateTitle").textContent = job || pending ? (job?.saving ? "正在保存标题…" : "正在生成标题…") : "重新生成标题";
  $("#threadCancelTitle").classList.toggle("hidden", !pending && (!job || job.saving));
}

async function regenerateThreadTitle(threadId, { automatic = false, firstMessage = "" } = {}) {
  if (!threadId || agent.titleJobs.has(threadId)) return;
  const job = { controller: new AbortController(), saving: false };
  // Manual AGY requests allow two 90s attempts plus preparation and reads.
  const timeout = engineOf(threadId) === "antigravity" ? 210_000 : 35_000;
  const deadline = setTimeout(() => job.controller.abort(new Error("生成标题超时，原标题已保留，请重试。")), timeout);
  agent.titleJobs.set(threadId, job);
  renderAgentThreads();
  syncTitleMenu();
  if (!automatic) toast("正在生成标题，可从对话菜单取消。");
  try {
    const signal = job.controller.signal;
    let source;
    // A new thread's canonical projection can arrive just after turn/start's acknowledgement.
    for (let attempt = 0; ; attempt++) {
      try { source = await readConversation(threadId, { signal }); }
      catch (error) { if (!automatic || error.status !== 404 || attempt >= 9) throw error; }
      if (!automatic || attempt >= 9 || (Number.isSafeInteger(source?.generation) && (source.runtimeNodeId || source.sourceNodeId))) break;
      await new Promise(resolve => setTimeout(resolve, 300));
      signal.throwIfAborted();
    }
    if (isNativeEngine(source.engine)) {
      await regenerateNativeTitle(threadId, source, job, { automatic, firstMessage });
      return;
    }
    if (automatic && source.name) return;
    if (!Number.isSafeInteger(source.generation)) throw new Error("会话信息尚未就绪，请稍后重试。");
    const nodeId = source.runtimeNodeId || source.sourceNodeId;
    if (!nodeId) throw new Error("此对话未关联运行节点，请先选择节点继续对话后重试。");
    const rawNode = await api(`/v1/nodes/${nodeId}`, { signal });
    const node = accountNode(rawNode, source.nodeAccountId ?? "");
    if (!node) throw new Error("此对话的账号已不可用");
    let messages = automatic ? [{ kind: "user", body: firstMessage }] : [];
    if (!automatic) {
      let cursor;
      do {
        const query = new URLSearchParams({ storeId: "personal", tail: "1", limit: "60", ...(cursor ? { cursor } : {}) });
        const transcript = await api(`/v1/codex/threads/${encodeURIComponent(threadId)}/transcript?${query}`, { signal });
        if (transcript.generation !== source.generation) throw new Error("会话内容已变化，请重新生成标题。");
        messages = [...titleMessages(transcript.trace ?? []), ...messages].slice(-8);
        cursor = transcript.nextCursor;
      } while (cursor && messages.length < 8);
    }
    const prompt = titlePrompt(messages, { automatic });
    const title = await generateThreadTitle({ node, cwd: source.cwd, prompt, signal });
    signal.throwIfAborted();
    job.saving = true;
    syncTitleMenu();
    // Saving is an independent acknowledged store write; cancellation cannot discard it.
    const thread = await api(`/v1/codex/threads/${encodeURIComponent(threadId)}?storeId=personal`, {
      method: "PATCH", body: JSON.stringify({ name: title, expectedName: source.name ?? null,
        generation: source.generation, operationId: crypto.randomUUID() }),
    });
    agent.pendingThreadSummaries.delete(threadId);
    agent.threads = agent.threads.map(value => value.threadId === threadId ? { ...value, ...thread, listRoot: value.listRoot } : value);
    if (agent.threadId === threadId) setConversationTitle(thread.title);
    threadMetadataChannel?.postMessage({ threadId });
    if (!automatic) toast("标题已更新");
  } catch (error) {
    if (!automatic) toast(error.name === "AbortError" ? "已取消生成，原标题已保留。" : error.message);
  } finally {
    clearTimeout(deadline);
    agent.titleJobs.delete(threadId);
    renderAgentThreads();
    syncTitleMenu();
  }
}

// Native (Claude and Antigravity) titles use a one-shot, tool-free request on
// the conversation's Node and account. The saved title is compared, so a rename
// made meanwhile wins.
async function regenerateNativeTitle(threadId, source, job, { automatic, firstMessage }) {
  const signal = job.controller.signal;
  const engine = source.engine;
  let messages = automatic ? [{ kind: "user", body: firstMessage }] : [];
  if (!automatic) {
    let rows = [], before = 0;
    const project = engine === "antigravity" ? antigravityTrace : claudeTrace;
    for (let page = 0; page < 6 && messages.length < 8; page++) {
      const query = engine === "antigravity"
        ? new URLSearchParams({ before: String(before) })
        : new URLSearchParams({ view: "transcript", scope: "root", images: "lazy", before: String(before) });
      const result = await api(`/v1/${engine}/sessions/${encodeURIComponent(source.sessionId)}/events?${query}`, { signal });
      rows = [...result.data, ...rows];
      messages = titleMessages(project(rows).trace);
      if (result.more === false || !result.earliest) break;
      before = result.earliest;
    }
  }
  const prompt = titlePrompt(messages);
  const nodeId = source.runtimeNodeId || source.sourceNodeId;
  if (!automatic) {
    await nativeRuntime(engine).prepare(nodeId);
    signal.throwIfAborted();
  }
  const request = model => api(`/v1/${engine}/runtimes/${nodeId}/title`, { method: "POST", signal,
    body: JSON.stringify({ nodeAccountId: source.nodeAccountId || "", prompt, model, ...(engine === "antigravity" ? { normalize: true } : {}) }) });
  // A small/fast model first; accounts or gateways without it use the conversation's model.
  let result;
  if (engine === "antigravity") {
    try { result = await request(""); }
    catch (error) {
      signal.throwIfAborted();
      if (error.status === 409) throw error;
      result = await request(source.model || "");
    }
  } else {
    try { result = await request("haiku"); }
    catch (error) { signal.throwIfAborted(); result = await request(source.model || ""); }
  }
  const title = engine === "antigravity" && result.title ? result.title
    : parseGeneratedTitle(String(result.text || "").replace(/^\s*```(?:json)?\s*|\s*```\s*$/g, "").trim());
  signal.throwIfAborted();
  job.saving = true;
  syncTitleMenu();
  await api(`/v1/${engine}/sessions/${encodeURIComponent(source.sessionId)}`, { method: "PATCH",
    body: JSON.stringify({ title, expectedTitle: source.title ?? "" }) });
  const summary = await readConversation(threadId);
  acceptClaudeSummary(summary);
  if (agent.threadId === threadId) setConversationTitle(summary.title);
  threadMetadataChannel?.postMessage({ threadId });
  if (!automatic) toast("标题已更新");
}

function codexSupportsTurnFork(version) {
  const match = String(version || "").match(/(\d+)\.(\d+)\.(\d+)/);
  if (!match) return true;
  const [major, minor] = [Number(match[1]), Number(match[2])];
  return major > 0 || minor >= 170;
}

async function forkWithNode(node, params, onProgress = () => {}) {
  const bindingId = node.nodeAccountId || "";
  if (node.status !== "online") throw new Error("运行机器离线，连接后才能创建分支。");
  if (node.reportedAppServer?.status !== "running") {
    await api(`/v1/codex/runtimes/${node.nodeId}/start`, { method: "POST", body: JSON.stringify({ storeId: "personal", nodeAccountId: bindingId }) });
    const deadline = Date.now() + 120_000;
    while (node.reportedAppServer?.status !== "running") {
      if (Date.now() >= deadline) throw new Error("等待运行机器启动超时，请稍后重试。");
      await new Promise((resolve) => setTimeout(resolve, 500));
      node = accountNode(await api(`/v1/nodes/${node.nodeId}`), bindingId);
      if (!node) throw new Error("所选账号已不可用");
      if (node.status !== "online") throw new Error("运行机器已离线，请连接后重试。");
    }
  }
  if (params.lastTurnId && node.reportedAppServer?.codexVersion && !codexSupportsTurnFork(node.reportedAppServer.codexVersion)) {
    throw new Error(`该节点的 Codex 版本（${node.reportedAppServer.codexVersion}）暂不支持从指定轮次分支，请升级到 0.170.0 及以上版本，或使用对话菜单中的整段分支。`);
  }
  // A separate connection keeps the current conversation and its live stream intact.
  const scheme = location.protocol === "https:" ? "wss:" : "ws:";
  const socket = new MiraSocket(`${scheme}//${location.host}/v1/nodes/${node.nodeId}/app-server?storeId=personal${accountQuery(bindingId)}`, ["mira-client-v1"]);
  const pending = new Map();
  let next = 0;
  socket.addEventListener("message", (event) => {
    let message; try { message = JSON.parse(event.data); } catch { return; }
    if (message.method === "mira/thread/fork/progress") {
      const request = pending.get(message.params?.requestId);
      if (request?.method === "thread/fork") { request.touch(); onProgress(message.params); }
      return;
    }
    if (!Object.hasOwn(message, "result") && !Object.hasOwn(message, "error")) return;
    const request = pending.get(message.id);
    if (!request) return;
    message.error ? request.reject(new Error(readableErrorMessage(message.error) || "创建分支失败")) : request.resolve(message.result);
  });
  socket.addEventListener("close", () => { for (const request of pending.values()) request.reject(new Error("分支连接已断开，请重试。")); });
  const call = (method, values) => new Promise((resolve, reject) => {
    const id = ++next;
    let timer;
    const touch = () => { clearTimeout(timer); timer = setTimeout(() => finish(reject, new Error("分支连接长时间没有响应，请重试。")), 120_000); };
    touch();
    const finish = (callback, result) => { clearTimeout(timer); pending.delete(id); callback(result); };
    pending.set(id, { method, touch, resolve: (result) => finish(resolve, result), reject: (error) => finish(reject, error) });
    socket.send(JSON.stringify({ id, method, params: values }));
  });
  try {
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("连接运行机器超时。")), 15_000);
      socket.addEventListener("open", () => { clearTimeout(timer); resolve(); }, { once: true });
      for (const event of ["close", "error"]) socket.addEventListener(event, () => { clearTimeout(timer); reject(new Error("无法连接运行机器。")); }, { once: true });
    });
    await call("initialize", { clientInfo: { name: "mira_web_fork", version: "1" }, capabilities: { experimentalApi: true } });
    socket.send(JSON.stringify({ method: "initialized" }));
    return await call("thread/fork", params);
  } finally { socket.close(); }
}

function forkThreadFromMenu() {
  const sourceId = agent.menuThreadId;
  $("#threadOptionsMenu").hidePopover();
  return forkConversation(sourceId);
}

async function forkConversation(sourceId, { lastTurnId = null } = {}) {
  if (!sourceId || agent.sendPromise || agent.forkPromise || agent.threadActionPromise) return;
  const epoch = agent.selectionEpoch;
  setConversationNotice();
  const progressBox = $("#forkProgress"), progressText = $("#forkProgressText"), progressBar = $("#forkProgressBar"), cancelButton = $("#forkProgressCancel");
  progressBox.classList.remove("hidden"); progressBar.removeAttribute("value");
  progressText.textContent = lastTurnId ? "正在从此轮结束位置创建分支…" : "正在读取原会话、准备分支…";
  cancelButton.hidden = true;
  let latestProgress = null, cancelled = false, cancelling = false;
  const updateProgress = (progress) => {
    if (progress.phase === "heartbeat") return;
    latestProgress = progress;
    if (cancelling || cancelled) return;
    const total = Number(progress.totalBytes), completed = Number(progress.completedBytes);
    if (progress.phase === "uploading" && total > 0) {
      progressBar.max = total; progressBar.value = completed;
      progressText.textContent = `正在复制分支历史：${Math.floor(completed / total * 100)}% · ${(completed / 1048576).toFixed(1)} / ${(total / 1048576).toFixed(1)} MiB`;
    } else {
      progressBar.removeAttribute("value");
      progressText.textContent = progress.phase === "verifying" ? "历史已传输，正在校验…" : progress.phase === "committing" ? "历史已校验，正在保存并启动分支…" : "正在准备并启动分支…";
    }
    cancelButton.hidden = progress.phase !== "uploading" || !progress.uploadId;
  };
  cancelButton.onclick = async () => {
    if (!latestProgress?.uploadId || cancelling || cancelled) return;
    cancelling = true; cancelButton.disabled = true;
    progressText.textContent = "正在取消历史复制…";
    try {
      await api(`/v2/stores/personal/history-uploads/${encodeURIComponent(latestProgress.uploadId)}`, { method: "DELETE" });
      cancelled = true;
    } catch (error) { setConversationNotice(error.message, "error"); }
    finally { cancelling = false; cancelButton.disabled = false; }
  };
  const operation = (async () => {
    let engine = agent.threads.find(t => t.threadId === sourceId)?.engine;
    let source = null;
    if (!engine) {
      source = await readConversation(sourceId);
      engine = source.engine || "codex";
    }
    if (isNativeEngine(engine)) {
      const requestKey = JSON.stringify([engine, sourceId, lastTurnId || ""]);
      let request = agent.forkRequests.get(requestKey);
      if (!request) {
        request = { requestId: crypto.randomUUID(), ...(lastTurnId ? { lastTurnId } : {}) };
        agent.forkRequests.set(requestKey, request);
      }
      let result;
      try {
        result = await api(`/v1/${engine}/sessions/${encodeURIComponent(sourceId)}/fork`, {
          method: "POST", body: JSON.stringify(request),
        });
      } catch (error) {
        if (error.status >= 400 && error.status < 500) agent.forkRequests.delete(requestKey);
        throw error;
      }
      agent.forkRequests.delete(requestKey);
      progressText.textContent = "分支已创建，正在打开…";
      await loadAgentThreads();
      if (agent.selectionEpoch === epoch && document.body.dataset.view === "agentView") await resumeAgentThread(result.sessionId);
      else toast("分支已创建，可在项目下打开。");
      return;
    }
    source ??= await api(`/v1/codex/threads/${encodeURIComponent(sourceId)}?storeId=personal`);
    const nodeId = source.runtimeNodeId || source.sourceNodeId;
    if (!nodeId) throw new Error("请先为该对话选择运行机器，再创建分支。");
    const node = accountNode(await api(`/v1/nodes/${nodeId}`), source.nodeAccountId ?? "");
    if (!node || node.capabilities?.appServer !== true) throw new Error("该机器不能运行 Codex，请先选择兼容的运行机器。");
    if (lastTurnId && node.reportedAppServer?.status === "running" && node.reportedAppServer?.codexVersion && !codexSupportsTurnFork(node.reportedAppServer.codexVersion)) {
      throw new Error(`该节点的 Codex 版本（${node.reportedAppServer.codexVersion}）暂不支持从指定轮次分支，请升级到 0.170.0 及以上版本，或使用对话菜单中的整段分支。`);
    }
    const requestKey = lastTurnId ? JSON.stringify(["codex", sourceId, lastTurnId]) : sourceId;
    let request = agent.forkRequests.get(requestKey);
    if (!request) {
      request = { threadId: sourceId, excludeTurns: true, deferGoalContinuation: true, miraRequestId: crypto.randomUUID(),
        approvalPolicy: "never", sandbox: "danger-full-access", threadSource: "user", ...(source.cwd ? { cwd: source.cwd } : {}),
        ...(lastTurnId ? { lastTurnId } : {}) };
      agent.forkRequests.set(requestKey, request);
    }
    let result;
    try { result = await forkWithNode(node, request, updateProgress); }
    catch (error) {
      if (cancelled && latestProgress?.threadId) {
        const path = `/v1/codex/threads/${encodeURIComponent(latestProgress.threadId)}?storeId=personal`;
        const partial = await api(path);
        await api(path, { method: "DELETE", body: JSON.stringify({ generation: partial.generation, itemCount: partial.itemCount, operationId: crypto.randomUUID() }) });
        agent.forkRequests.delete(requestKey);
        throw new Error("分支复制已取消。");
      }
      throw error;
    }
    progressText.textContent = "分支历史已保存，正在打开…"; cancelButton.hidden = true;
    let titleRequest = agent.forkTitleRequests.get(request.miraRequestId);
    if (!titleRequest) {
      const fork = await api(`/v1/codex/threads/${encodeURIComponent(result.thread.id)}?storeId=personal`);
      titleRequest = JSON.stringify({ sourceThreadId: sourceId, expectedName: fork.name ?? null,
        generation: fork.generation, operationId: request.miraRequestId });
      agent.forkTitleRequests.set(request.miraRequestId, titleRequest);
    }
    await api(`/v1/codex/threads/${encodeURIComponent(result.thread.id)}/fork-title?storeId=personal`, {
      method: "POST", body: titleRequest,
    });
    agent.forkTitleRequests.delete(request.miraRequestId);
    agent.forkRequests.delete(requestKey);
    await loadAgentThreads();
    const created = agent.threads.find((thread) => thread.threadId === result.thread.id);
    if (created && !created.runtimeNodeId) created.runtimeNodeId = nodeId;
    if (agent.selectionEpoch === epoch && document.body.dataset.view === "agentView") await resumeAgentThread(result.thread.id);
    else toast("分支已创建，可在项目下打开。");
  })();
  agent.forkPromise = operation;
  syncConversationSendUi();
  try { await operation; }
  catch (error) { setConversationNotice(error.message, "error"); }
  finally { if (agent.forkPromise === operation) agent.forkPromise = null; progressBox.classList.add("hidden"); cancelButton.onclick = null; syncConversationSendUi(); }
}

async function showProjectDialog() {
  await refreshAgentNodes({ maxAgeMs: 5_000 });
  $("#projectNode").replaceChildren(...[...$("#agentRuntimeNode").options].map((option) => option.cloneNode(true)));
  $("#projectNode").value = $("#agentRuntimeNode").value;
  $("#projectPath").value = $("#conversationCwd").value || dashboardNodes.get($("#projectNode").value)?.desiredAppServer?.defaultCwd || "";
  $("#projectError").textContent = "";
  $("#projectDialog").showModal();
  $("#projectPath").focus();
}

function threadPager() {
  agent.threadPager ??= new ThreadPager(
    withCollaborationDirectory(conversationPageReader(api, engineOf), api, () => ({
      edges: agent.threadPager.collaborationEdges,
      threads: agent.threads,
      cached: agent.cachedThreadIds,
    })),
    page => {
      const previous = new Map(agent.threads.map(thread => [thread.threadId, thread.updatedAt]));
      const changed = mergeAgentThreadSummaries(page.data ?? [], page.removed);
      for (const thread of page.data ?? []) acceptThreadActivity(thread);
      renderThreadStates();
      return changed || (page.data ?? []).some(thread => previous.get(thread.threadId) !== thread.updatedAt);
    },
    () => { renderAgentThreads(); saveThreadListSnapshot(); },
  );
  return agent.threadPager;
}

// The sidebar's last first page, shown while the Server is asked again. Rows
// the next roots read does not confirm are dropped as possibly deleted.
function saveThreadListSnapshot() {
  const pager = agent.threadPager;
  if (agent.cachedThreadIds || agent.showArchived || !pager || pager.archived) return;
  const rows = agent.threads.filter(thread => !thread.archived)
    .sort((a, b) => (Date.parse(b.updatedAt) || 0) - (Date.parse(a.updatedAt) || 0)).slice(0, 400);
  clientCache.writeSnapshot("threads", { rows, projects: pager.projects, enabled: pager.enabled, collaborationEdges: pager.collaborationEdges });
}

function restoreThreadListSnapshot(snapshot) {
  if (!Array.isArray(snapshot?.rows) || agent.threads.length || agent.showArchived) return;
  const pager = threadPager();
  pager.enabled = snapshot.enabled === true;
  pager.projects = Array.isArray(snapshot.projects) ? snapshot.projects : [];
  pager.collaborationEdges = Array.isArray(snapshot.collaborationEdges) ? snapshot.collaborationEdges : null;
  agent.threads = snapshot.rows;
  agent.cachedThreadIds = new Set(snapshot.rows.map(thread => thread.threadId));
  for (const thread of snapshot.rows) acceptThreadTokenUsage(thread, 0);
}

function settleCachedThreads() {
  const unconfirmed = agent.cachedThreadIds;
  if (!unconfirmed) return;
  agent.cachedThreadIds = null;
  if (!unconfirmed.size) return;
  agent.threads = agent.threads.filter(thread => !unconfirmed.has(thread.threadId) || thread.threadId === agent.threadId);
  renderAgentThreads();
}

let clientSnapshotsRestored = false;

// Paint the last known sidebar, node choices, circles, costs and models before
// any list request. Every value is revalidated by the normal reads after it.
async function restoreClientSnapshots() {
  if (clientSnapshotsRestored) return;
  clientSnapshotsRestored = true;
  const [nodes, threads, residency, costs, models] = await Promise.all(
    ["nodes", "threads", "residency", "costs", "models"].map(name => clientCache.readSnapshot(name)));
  for (const [key, entry] of Array.isArray(models) ? models : []) if (!modelCatalogSnapshots.has(key)) modelCatalogSnapshots.set(key, entry);
  for (const [id, entry] of Array.isArray(costs) ? costs : []) if (!agent.costEstimates.has(id)) agent.costEstimates.set(id, entry);
  restoreResidencySnapshot(residency);
  restoreThreadListSnapshot(threads);
  if (Array.isArray(nodes) && !dashboardNodes.size) applyAgentNodes(nodes);
  else renderAgentThreads();
}

async function loadAgentThreads() {
  ++agent.threadListRequest;
  void collaboration.refreshActivity();
  const pager = threadPager();
  if (pager.archived !== agent.showArchived) {
    pager.reset(agent.showArchived);
    agent.cachedThreadIds = null;
    const selected = currentAgentThread();
    agent.threads = selected ? [selected] : [];
  }
  const response = await pager.load("roots", "", true);
  if (!response) return;
  settleCachedThreads();
  saveThreadListSnapshot();
  agent.activityCheckedAt = Date.now();
  if (currentAgentThread()) agent.draftProject = null;
  const title = currentAgentThread()?.title;
  if (title) setConversationTitle(title);
  renderReplyProgress();
  scheduleThreadActivity();

}

// Expanding a list is one action: read every remaining page, then render once.
// `expanded` marks the automatic attempt so later renders do not repeat it; a
// failed or capped drain keeps a manual control instead of looping.
function expandThreadPages(view, key = "") {
  const state = threadPager().state(view, key);
  if (state.done || state.expanded || state.allPromise || state.loading) return;
  void threadPager().loadAll(view, key).catch(() => {});
}

// Expansion owns the normal path, so no control is rendered while it runs or
// after the cursor is exhausted. It reappears only for a failure or when the
// bounded drain stopped early, where manual continuation is genuinely required.
function threadPageFallback(view, key) {
  const state = threadPager().state(view, key);
  if (state.done || !state.error && !state.expanded) return null;
  const draining = Boolean(state.allPromise);
  const button = element("button", "ghost thread-page-more", draining || state.loading ? "加载中…" : state.error ? "加载失败，重试" : "继续加载对话");
  button.type = "button";
  button.dataset.pageView = view;
  button.dataset.pageKey = key;
  button.disabled = draining || state.loading;
  if (state.error) button.title = state.error;
  button.addEventListener("click", () => { void threadPager().loadAll(view, key).catch(() => {}); });
  return button;
}

async function loadThreadPath(threadId, epoch) {
  if (isNativeEngine(engineOf(threadId))) {
    const child = agent.threads.find(t => t.threadId === threadId);
    if (child?.subpath) {
      const base = conversationPath(child.engine);
      const seen = new Set([threadId]);
      let nextParent = child.parentThreadId || child.sessionId;
      while (nextParent && !seen.has(nextParent)) {
        seen.add(nextParent);
        let ancestor = agent.threads.find(t => t.threadId === nextParent);
        if (!ancestor) {
          ancestor = await api(`${base}/${encodeURIComponent(nextParent)}`);
          if (epoch !== agent.selectionEpoch) return;
          acceptClaudeSummary(ancestor);
        }
        agent.subagentOpen.set(ancestor.threadId, true);
        nextParent = ancestor.parentThreadId || (ancestor.subpath ? ancestor.sessionId : null);
      }
    }
    return;
  }
  const pager = threadPager(), filterEpoch = pager.epoch, seen = new Set();
  while (threadId && !seen.has(threadId)) {
    seen.add(threadId);
    const query = new URLSearchParams({ storeId: "personal", view: "path", threadId, limit: "100", archived: agent.showArchived ? "1" : "0" });
    const page = await api(`/v1/codex/threads?${query}`, { signal: AbortSignal.timeout(15_000) });
    if (epoch !== agent.selectionEpoch || filterEpoch !== pager.epoch) return;
    mergeAgentThreadSummaries(page.data ?? []);
    for (const row of page.data ?? []) acceptThreadActivity(row);
    threadId = page.nextParentId;
  }
}

function mergeAgentThreadSummaries(threads, removed = []) {
  if (!agent.threadPager?.collaborationEdges) void collaboration.loadParents(threads);
  const previous = new Map(agent.threads.map(thread => [thread.threadId, thread]));
  const selected = currentAgentThread();
  agent.threads = agent.threadPager?.enabled ? mergeThreadPages(agent.threads, threads, removed) : [...threads];
  for (const thread of threads) agent.cachedThreadIds?.delete(thread.threadId);
  for (const [threadId, summary] of agent.pendingThreadSummaries) {
    if (agent.threads.some(thread => thread.threadId === threadId)) agent.pendingThreadSummaries.delete(threadId);
    else if (Boolean(summary.archived) === agent.showArchived) agent.threads.push(summary);
  }
  if (selected && !agent.threads.some(thread => thread.threadId === selected.threadId) && Boolean(selected.archived) !== agent.showArchived) agent.threads.push(selected);
  return previous.size !== agent.threads.length || agent.threads.some(thread => {
    const before = previous.get(thread.threadId);
    return !before || ["parentThreadId", "hasSubagents", "listRoot", "childCount", "subagentCount", "title", "autoTitleStatus", "archived", "cwd", "runtimeNodeId", "sourceNodeId"].some(key => before[key] !== thread[key]);
  });
}

function removeThreadFromWindow(threadId, deleted) {
  if (!agent.titleJobs.get(threadId)?.saving) agent.titleJobs.get(threadId)?.controller.abort();
  const selected = agent.threadId === threadId;
  const project = selected ? projectForThread(currentAgentThread()) : null;
  agent.threads = agent.threads.filter(thread => thread.threadId !== threadId);
  agent.pendingThreadSummaries.delete(threadId);
  if (deleted) {
    agent.activeTurns.delete(threadId);
    agent.loadedThreadIds.delete(threadId);
    for (const [key, diagnostic] of agent.diagnostics) if (diagnostic.threadId === threadId) agent.diagnostics.delete(key);
  }
  if (selected) newAgentThread({ project, force: deleted });
  if (deleted) {
    void composerDrafts.write(`personal:thread:${threadId}`, undefined).catch(() => toast("对话已删除，但本机草稿清理失败。"));
    clientCache.remove(transcriptCacheKey(threadId));
    void historyImages.forget(threadId);
  }
  renderAgentThreads();
}

async function archiveThreadFromMenu() {
  if (agent.threadActionPromise || agent.sendPromise || agent.forkPromise) return;
  const threadId = agent.menuThreadId;
  const action = agent.threads.find(thread => thread.threadId === threadId)?.archived ? "restore" : "archive";
  $("#threadOptionsMenu").hidePopover();
  const operation = (async () => {
    const thread = await readConversation(threadId);
    if (isNativeEngine(thread.engine)) await api(`/v1/${thread.engine}/sessions/${thread.sessionId}`, { method: "PATCH", body: JSON.stringify({ archived: action === "archive" }) });
    else await api(`/v1/codex/threads/${encodeURIComponent(threadId)}/${action}?storeId=personal`, {
      method: "POST", body: JSON.stringify({ generation: thread.generation, operationId: crypto.randomUUID() }),
    });
    removeThreadFromWindow(threadId, false);
    threadMetadataChannel?.postMessage({ threadId, action });
    await loadAgentThreads();
    toast(action === "archive" ? "已归档，可从侧栏的归档对话中恢复" : "已恢复到对话列表");
  })();
  agent.threadActionPromise = operation; syncConversationSendUi();
  try { await operation; } catch (error) { toast(error.message); }
  finally { agent.threadActionPromise = null; syncConversationSendUi(); }
}

async function showDeleteThreadDialog() {
  const threadId = agent.menuThreadId;
  $("#threadOptionsMenu").hidePopover();
  if (agent.activeTurns.has(threadId)) { toast("请先停止此对话的运行，再删除。"); return; }
  const thread = await readConversation(threadId);
  agent.deleteTarget = { ...thread, operationId: crypto.randomUUID() };
  $("#threadDeleteName").textContent = thread.title || "未命名会话";
  $("#threadDeleteError").textContent = "";
  $("#threadDeleteDialog").showModal();
  $("#threadDeleteCancel").focus();
}

function renderLocalSessions() {
  const list = clear($("#localSessionList"));
  const source = $("#sessionSourceFilter").value;
  const archive = $("#sessionArchiveFilter").value;
  const query = $("#sessionSearch").value.trim().toLowerCase();
  const filtered = [...agent.sessions.entries()].filter(([, session]) =>
    (source === "all" || (session.clientKind ?? "unknown") === source) &&
    (archive === "all" || Boolean(session.archived) === (archive === "archived")) &&
    [session.title, session.threadId, session.cwd].some((value) => String(value ?? "").toLowerCase().includes(query)));
  $("#sessionShowMore").classList.toggle("hidden", filtered.length <= agent.sessionVisibleLimit);
  if (!agent.sessions.length) {
    list.append(element("div", "agent-list-empty", "没有发现本地 Codex 会话"));
    return;
  }
  if (!filtered.length) list.append(element("div", "agent-list-empty", "没有匹配的会话"));
  for (const [index, session] of filtered.slice(0, agent.sessionVisibleLimit)) {
    const card = element("article", "local-session");
    const copy = element("div");
    const sourceNode = dashboardNodes.get(agent.sessionNodeId);
    const executionLabel = ({ wsl: "WSL", windows: "Windows", linux: "Linux", android: "Android" })[session.executionMode] ?? session.executionMode ?? "未知";
    copy.append(
      element("strong", "", session.title || "未命名会话"),
      element("span", "session-source", `${({ desktop: "Codex Desktop", cli: "CLI", ide: "IDE 扩展", subagent: "子 Agent" })[session.clientKind] ?? "其他 / 旧节点"}${session.archived ? " · 已归档" : ""} · ${session.codexVersion || "版本未知"}`),
      element("span", "", `${formatBytes(session.sizeBytes)} · ${when(session.modifiedAt)}`),
      element("small", "", `存储：${sourceNode ? nodeUserName(sourceNode) : "来源节点"} · 运行环境：${executionLabel}`),
      element("small", "", session.cwd || "工作目录未知"),
      element("small", "", session.threadId),
      element("small", "", session.path),
    );
    if (session.historyBase) copy.append(element("small", "", "引用式分支：导入时自动读取并补齐祖先历史。"));
    const imported = session.import?.unchanged && session.import.status === "imported" && session.import.storeId === "personal";
    const button = element("button", imported ? "ghost" : "approve", imported ? "打开会话" : "导入");
    button.type = "button";
    button.dataset.sessionIndex = String(index);
    if (imported) button.dataset.importedThreadId = session.import.threadId;
    if (session.suggestedRuntimeNodeId) button.dataset.runtimeNodeId = session.suggestedRuntimeNodeId;
    button.disabled = Boolean(agent.sessionImportController);
    card.append(copy, button);
    list.append(card);
  }
}

async function scanLocalSessions() {
  const nodeId = $("#sessionSourceNode").value;
  if (!nodeId) throw new Error("没有支持本地会话发现的节点");
  const epoch = ++agent.sessionScanEpoch;
  agent.sessions = [];
  agent.sessionNodeId = null;
  renderLocalSessions();
  $("#sessionScanState").textContent = "正在扫描桌面 App、CLI 和归档会话…";
  let response;
  try { response = await api(`/v1/nodes/${nodeId}/codex-sessions`); }
  catch (error) { if (epoch !== agent.sessionScanEpoch) return; throw error; }
  if (epoch !== agent.sessionScanEpoch || nodeId !== $("#sessionSourceNode").value) return;
  agent.sessions = response.sessions ?? [];
  agent.sessionNodeId = nodeId;
  agent.sessionVisibleLimit = 40;
  renderLocalSessions();
  $("#sessionScanState").textContent = `发现 ${agent.sessions.length} 个会话（桌面 ${agent.sessions.filter((s) => s.clientKind === "desktop").length}，归档 ${agent.sessions.filter((s) => s.archived).length}） · ${response.codexHomes?.length ?? 0} 个 CODEX_HOME${response.truncated ? " · 已达扫描上限，结果不完整" : ""}${response.warnings?.length ? ` · ${response.warnings.length} 个读取警告` : ""}${agent.sessions.some((s) => !s.clientKind) ? " · 更新源节点可识别桌面来源并扫描归档" : ""}`;
  $("#sessionScanState").title = (response.warnings ?? []).join("\n");
}

async function openImportedSession(threadId, runtimeNodeId = null) {
  if (agent.sendPromise) throw new Error("请等待当前消息提交完成");
  if (runtimeNodeId && [...$("#agentRuntimeNode").options].some((option) => option.value === runtimeNodeId)) {
    $("#agentRuntimeNode").value = runtimeNodeId;
    if (agent.socketNodeId !== runtimeNodeId) closeAgentSocket();
  }
  if (!$("#agentRuntimeNode").value) throw new Error("请先选择一个 Codex 运行节点。导入来源与运行位置可以不同。");
  show("agentView");
  closeAgentThreadDrawerIfOverlaid();
  await resumeAgentThread(threadId);
}

async function importLocalSession(index, button) {
  if (agent.sessionImportController) return;
  const session = agent.sessions[index];
  const nodeId = agent.sessionNodeId;
  if (!session || !nodeId) return;
  if (button.dataset.importedThreadId) return openImportedSession(button.dataset.importedThreadId, button.dataset.runtimeNodeId);
  button.disabled = true;
  button.textContent = "导入中…";
  const controller = new AbortController();
  agent.sessionImportController = controller;
  $("#sessionImportProgress").classList.remove("hidden");
  $("#sessionImportCancel").classList.remove("hidden");
  $("#sessionImportState").textContent = "正在准备导入…";
  $("#sessionImportMeter").removeAttribute("value");
  const startedAt = Date.now();
  for (const button of $("#localSessionList").querySelectorAll("button")) button.disabled = true;
  try {
    await refreshAdminCsrf();
    const response = await miraFetch(`/v1/nodes/${nodeId}/codex-session-imports`, {
      method: "POST", credentials: "same-origin", signal: controller.signal,
      headers: { "content-type": "application/json", accept: "application/x-ndjson", "x-mira-csrf": csrfToken },
      body: JSON.stringify({ path: session.path, storeId: "personal", runtimeNodeId: session.suggestedRuntimeNodeId ?? null }),
    });
    if (!response.ok) throw new Error((await response.json()).error ?? `HTTP ${response.status}`);
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let carry = "";
    let result = null;
    for (;;) {
      const { value, done } = await reader.read();
      carry += decoder.decode(value, { stream: !done });
      const lines = carry.split("\n");
      carry = lines.pop();
      for (const line of lines) {
        if (!line.trim()) continue;
        const event = JSON.parse(line);
        if (event.type === "error") throw new Error(event.error ?? "导入失败");
        if (event.type === "complete") result = event;
        if (event.type !== "progress") continue;
        const label = ({ scanning: "扫描源会话", resolving: "定位祖先历史", reading: event.ancestor ? "读取祖先历史" : "读取并暂存", validating: "校验已有历史", publishing: "写入统一会话" })[event.phase] ?? "导入中";
        const current = event.bytes ?? event.records;
        const total = event.totalBytes ?? event.totalRecords;
        const meter = $("#sessionImportMeter");
        if (total > 0) { meter.max = total; meter.value = current ?? 0; } else meter.removeAttribute("value");
        const amount = event.bytes !== undefined ? `${formatBytes(current)} / ${formatBytes(total)}` : `${current ?? 0} / ${total ?? "—"} 条记录`;
        $("#sessionImportState").textContent = `${label} · ${amount} · ${Math.floor((Date.now() - startedAt) / 1000)} 秒`;
      }
      if (done) break;
    }
    if (!result) throw new Error("导入连接已断开，未收到完成确认；请扫描确认状态后重试");
    toast(`已导入 ${result.itemCount} 条记录`);
    $("#sessionImportState").textContent = `导入完成 · ${result.itemCount} 条记录`;
    await Promise.all([nodeId === $("#sessionSourceNode").value ? scanLocalSessions() : Promise.resolve(), loadAgentThreads()]);
  } catch (error) {
    $("#sessionImportState").textContent = error.name === "AbortError" ? "已请求取消；未提交的数据将回滚。若恰好已完成提交，重新扫描可确认结果。" : `导入失败：${error.message}`;
    if (error.name === "AbortError") return;
    throw error;
  } finally {
    if (agent.sessionImportController === controller) agent.sessionImportController = null;
    $("#sessionImportCancel").classList.add("hidden");
    renderLocalSessions();
  }
}

async function startAgentRuntime({ allowStart = true } = {}) {
  const nodeId = $("#agentRuntimeNode").value;
  const bindingId = runtimeAccountSelection();
  if (!nodeId) throw new Error("没有可运行 Codex 的节点");
  if (allowStart) agent.connectionWanted = true;
  if (agent.socketInitialized && agent.socket?.readyState === WebSocket.OPEN && agent.socketNodeId === nodeId && agent.socketAccountId === runtimeAccountSelection()) return;
  if (agent.runtimePromise?.nodeId === nodeId && agent.runtimePromise?.bindingId === bindingId) return agent.runtimePromise.promise;
  const promise = connectAgentRuntime(nodeId, allowStart);
  agent.runtimePromise = { nodeId, bindingId, promise };
  try { await promise; }
  finally { if (agent.runtimePromise?.promise === promise) agent.runtimePromise = null; }
}

async function connectAgentRuntime(nodeId, allowStart) {
  closeAgentSocket({ preserveSubmission: true });
  const epoch = agent.runtimeStartEpoch;
  const bindingId = runtimeAccountSelection();
  const ready = node => node?.reportedAppServer?.status === "running" &&
    (!retiredAccountRuntimes.has(bindingId) || node.reportedAppServer.runtimeId !== retiredAccountRuntimes.get(bindingId));
  let node = await api(`/v1/nodes/${nodeId}`);
  if (epoch !== agent.runtimeStartEpoch || ($("#agentRuntimeNode").value !== nodeId || runtimeAccountSelection() !== bindingId)) throw new Error("连接已取消");
  dashboardNodes.set(node.nodeId, node);
  node = accountNode(node, bindingId);
  if (!node) throw new Error("所选账号已不可用");
  if (ready(node)) return connectAgentSocket(nodeId, bindingId);
  if (!allowStart) throw new Error("运行节点尚未就绪");
  setAgentRuntimeState("正在启动运行节点…", "offline");
  await api(`/v1/codex/runtimes/${nodeId}/start`, { method: "POST", body: JSON.stringify({ storeId: "personal", nodeAccountId: runtimeAccountSelection() }) });
  // A fresh Node may need its independent Codex package before it can start.
  // Keep the page responsive and show preparation instead of a 30-second timeout.
  const deadline = Date.now() + (dashboardNodes.get(nodeId)?.capabilities?.codexRuntimeDownload ? 21 * 60_000 : 30_000);
  let lastError = "";
  let errorSince = 0;
  while (Date.now() < deadline) {
    if (epoch !== agent.runtimeStartEpoch || ($("#agentRuntimeNode").value !== nodeId || runtimeAccountSelection() !== bindingId)) throw new Error("已取消等待 App Server 启动");
    node = await api(`/v1/nodes/${nodeId}`);
    dashboardNodes.set(node.nodeId, node);
    node = accountNode(node, bindingId);
    if (!node) throw new Error("所选账号已不可用");
    if (ready(node)) break;
    const preparing = node.reportedAppServer?.runtimePreparing === true;
    if (preparing) setAgentRuntimeState("首次准备 Codex 运行包，下载与校验可能需要几分钟；节点其他功能可继续使用…", "offline");
    const currentError = preparing ? "" : (node.reportedAppServer?.lastError ?? "");
    if (currentError !== lastError) {
      lastError = currentError;
      errorSince = currentError ? Date.now() : 0;
    } else if (currentError && Date.now() - errorSince > 5_000) {
      throw new Error(currentError);
    }
    await new Promise((resolve) => setTimeout(resolve, preparing ? 2_000 : 500));
  }
  if (!ready(node)) throw new Error("App Server 启动超时");
  if (epoch !== agent.runtimeStartEpoch || ($("#agentRuntimeNode").value !== nodeId || runtimeAccountSelection() !== bindingId)) throw new Error("已取消等待 App Server 启动");
  await connectAgentSocket(nodeId, bindingId);
}

async function stopAgentRuntime() {
  const nodeId = $("#agentRuntimeNode").value;
  if (!nodeId) return;
  stopAgentRecovery();
  await api(`/v1/codex/runtimes/${nodeId}/stop`, { method: "POST", body: JSON.stringify({ storeId: "personal", nodeAccountId: runtimeAccountSelection() }) });
  setAgentRuntimeState("已请求停止 App Server", "offline");
}

async function resumeAgentThreadOnSocket(threadId) {
  const pending = agent.resumePromises.get(threadId);
  if (pending?.socket === agent.socket) return pending.promise;
  const socket = agent.socket;
  const startedAt = Date.now();
  const render = () => {
    if (agent.socket !== socket || agent.threadId !== threadId) return;
    const seconds = Math.floor((Date.now() - startedAt) / 1000);
    $("#resumeProgress").classList.remove("hidden");
    $("#resumeProgressText").textContent = seconds < 15 ? "正在恢复会话…" : `仍在恢复会话，已等待 ${seconds} 秒。较大的历史可能需要更久。`;
  };
  const promise = restoreAgentThread(threadId, socket);
  agent.resumePromises.set(threadId, { socket, promise });
  let timer;
  const delay = setTimeout(() => {
    render();
    timer = setInterval(render, 1_000);
  }, 1_500);
  try { return await promise; }
  finally {
    clearTimeout(delay);
    clearInterval(timer);
    if (agent.resumePromises.get(threadId)?.promise === promise) agent.resumePromises.delete(threadId);
    if (!agent.resumePromises.has(agent.threadId)) $("#resumeProgress").classList.add("hidden");
    if (agent.threadId === threadId) void refreshConversationResidency({ force: true });
  }
}

async function restoreAgentThread(threadId, socket) {
  const projectedThread = agent.threads.find((thread) => thread.threadId === threadId);
  const projectedCwd = typeof projectedThread?.cwd === "string" ? projectedThread.cwd.trim() : "";
  const params = { threadId, excludeTurns: true };
  const revision = agent.liveRevision;
  if (projectedCwd) params.cwd = projectedCwd;
  // Codex treats an explicit effort as a model override on cold resume.
  if (projectedThread?.model) params.model = projectedThread.model;
  if (typeof projectedThread?.reasoningEffort === "string" && projectedThread.reasoningEffort) {
    params.config = { model_reasoning_effort: projectedThread.reasoningEffort };
  }
  if (conversationSupportsFast() && projectedThread?.serviceTier != null) {
    const tier = projectedThread.serviceTier;
    params.serviceTier = tier === "default" ? null : tier === "fast" ? "priority" : tier;
  }
  // An elapsed UI deadline does not cancel Codex's accepted resume. Keep the
  // original request and single-flight promise until its reply or disconnect.
  const result = await rpc("thread/resume", params, null);
  if (agent.socket !== socket) throw new Error("恢复会话时 App Server 通道已变更，请重新发送");
  agent.loadedThreadIds.add(result.thread.id);
  if (agent.threadId !== threadId) return result.thread;
  agent.previousRuntimeNodeId = projectedThread?.runtimeNodeId ?? projectedThread?.sourceNodeId ?? null;
  agent.threadRuntimeNodeId = agent.socketNodeId;
  if (projectedThread) projectedThread.nodeAccountId = agent.socketAccountId;
  const currentProjection = agent.threads.find((thread) => thread.threadId === threadId) ?? projectedThread;
  setConversationTitle(currentProjection?.name || result.thread.name || result.thread.preview || currentProjection?.title || "Codex 会话");
  const resumedCwd = result.cwd ?? projectedCwd;
  const resumedModel = currentProjection?.model || result.model;
  setConversationMeta(resumedCwd, resumedModel);
  if (currentProjection) currentProjection.model ||= resumedModel;
  else agent.modelChoice ||= resumedModel;
  if (currentProjection && currentProjection.serviceTier == null && "serviceTier" in result) currentProjection.serviceTier = result.serviceTier ?? "default";
  // The read projection carries the last applied setting even when a fresh
  // App Server resumes with its Node default.
  agent.threadReasoningEffort = currentProjection?.reasoningEffort ??
    (typeof result.reasoningEffort === "string" ? result.reasoningEffort : null);
  $("#conversationCwd").value = resumedCwd ?? "";
  if (result.thread.status?.type === "active" && agent.liveRevision === revision && !agent.activeTurns.has(threadId)) agent.activeTurns.set(threadId, null);
  syncActiveTurnUi();
  if (agent.activeTurns.has(threadId)) await refreshActiveTurn(threadId, socket);
  return result.thread;
}

async function refreshActiveTurn(threadId, socket) {
  if (!socket || agent.socket !== socket || agent.threadId !== threadId) return;
  const pending = agent.turnStateRequests.get(threadId);
  if (pending?.socket === socket) return pending.promise;
  const revision = agent.liveRevision;
  const epoch = agent.selectionEpoch;
  const checkedAt = Date.now();
  const operation = (async () => {
    try {
      // Legacy Codex turns/list reconstructs the full history even with
      // itemsView=notLoaded. The Server projection already carries turn state.
      const thread = await readConversation(threadId, { signal: AbortSignal.timeout(12_000) });
      if (agent.socket !== socket || agent.threadId !== threadId || agent.selectionEpoch !== epoch || agent.liveRevision !== revision) return;
      agent.activityCheckedAt = Date.now();
      const wasActive = agent.activeTurns.has(threadId);
      acceptThreadActivity(thread, checkedAt);
      if (wasActive && !agent.activeTurns.has(threadId)) void refreshCompletedTranscript(threadId);
      syncActiveTurnUi();
    } catch { /* Preserve the last known active state until it can be confirmed. */ }
  })();
  agent.turnStateRequests.set(threadId, { socket, promise: operation });
  try { await operation; }
  finally { if (agent.turnStateRequests.get(threadId)?.promise === operation) agent.turnStateRequests.delete(threadId); }
}

async function resumeAgentThread(threadId, { updateRoute = true } = {}) {
  if (agent.sendPromise) return;
  const batches = typeof conversationBatches !== "undefined" ? conversationBatches : null;
  if (batches?.comparing) {
    batches.exitCompare({ updateRoute: false });
  }
  saveOpenTranscript();
  void clientCache.flush(); // Settle the previous conversation's pending copy first.
  const cachedTranscript = clientCache.read(transcriptCacheKey(threadId));
  clearTimeout(claudePollTimer); claudeRuntime.reset(); antigravityRuntime.reset();
  if (updateRoute) writeBrowserRoute("agent", threadId);
  const epoch = ++agent.selectionEpoch;
  agent.modelChoice = null;
  agent.effortChoice = null;
  agent.fastChoice = null; agent.lastAccountSettings = null;
  agent.threadReasoningEffort = null;
  agent.resumeRequestedThreadId = null;
  agent.composerValue = $("#conversationInput").value;
  $("#claudeContinue").checked = false;
  clearTimeout(agent.reconnectTimer);
  clearTimeout(agent.heartbeatTimer);
  $("#conversationConnection").classList.add("hidden");
  agent.threadId = threadId;
  collaboration.select(threadId);
  void selectComposerDraft(`personal:thread:${threadId}`);
  resetAgentTranscript(threadId);
  agent.threadRuntimeNodeId = null;
  setConversationTitle("正在打开会话…");
  $("#conversationMeta").textContent = "";
  clear($("#conversationTrace")).append(element("div", "conversation-empty", "正在加载最近消息…"));
  renderTurnDiagnostics();
  let projected = currentAgentThread();
  // A cached sidebar row may predate account, Node or activity changes, so it
  // only stands in for the authoritative metadata when that read fails.
  if (!projected || agent.cachedThreadIds?.has(threadId)) {
    try {
      const fresh = await readConversation(threadId);
      if (epoch !== agent.selectionEpoch) return;
      // Update in place: list rows and running reads hold this object.
      if (projected) Object.assign(projected, fresh); else agent.threads.push(projected = fresh);
      agent.cachedThreadIds?.delete(threadId);
      acceptThreadActivity(projected);
    } catch (error) {
      if (epoch !== agent.selectionEpoch) return;
      if (!projected) {
        stopAgentRecovery();
        setConversationTitle("会话不可用");
        setConversationNotice(error.message, "error");
        return;
      }
      toast(`会话信息暂未刷新：${error.message}`);
    }
  }
  conversationTimeline.select(threadId);
  batches?.renderBatchBar();
  void (async () => {
    const pager = threadPager();
    if (!pager.state("roots").checkedAt) { await pager.load("roots", "", true); settleCachedThreads(); }
    if (!pager.enabled || epoch !== agent.selectionEpoch) return;
    await loadThreadPath(threadId, epoch);
    if (epoch === agent.selectionEpoch) renderAgentThreads(true);
  })().catch(error => { if (epoch === agent.selectionEpoch) toast(`父级列表暂未加载：${error.message}`); });
  if (isNativeEngine(projected?.engine)) {
    // This selection already invalidated prior work. Preserve its epoch so
    // child-path reads and native polling can complete for the new selection.
    agent.connectionWanted = false; agent.runtimePromise = null; closeAgentSocket();
  }
  agent.threadRuntimeNodeId = projected?.runtimeNodeId ?? null;
  agent.threadReasoningEffort = typeof projected?.reasoningEffort === "string" && projected.reasoningEffort ? projected.reasoningEffort : null;
  const preferredNode = projected?.runtimeNodeId ?? projected?.sourceNodeId;
  if (preferredNode && [...$("#agentRuntimeNode").options].some((option) => option.value === preferredNode)) {
    $("#agentRuntimeNode").value = preferredNode;
    refreshAccountChoices(projected?.nodeAccountId);
  }
  setConversationTitle(projected?.title || engineLabel(projected?.engine) + " 会话");
  setConversationMeta(projected?.cwd, projected?.model);
  $("#conversationCwd").value = projected?.cwd || "";
  void loadConversationModels();
  syncActiveTurnUi();
  renderAgentThreads(true);
  setConversationNotice();
  // Browsing only reads the authoritative transcript. If editing began while
  // its metadata was loading, prepare the runtime now that its Node is known.
  if (agent.resumeRequestedThreadId === threadId) void prepareEditedThread(threadId, epoch);
  accountRecovery.select(isNativeEngine(projected?.engine) ? null : threadId, $("#conversationAccount").value);
  const cached = await cachedTranscript;
  if (epoch !== agent.selectionEpoch) return;
  const restored = restoreCachedTranscript(threadId, projected, cached);
  if (restored && !isNativeEngine(projected?.engine)) await syncPersistedTranscript(threadId);
  else await loadAgentTranscript(threadId, null, { restored });
  void fillTranscriptHistory(threadId);
}

async function prepareEditedThread(threadId, epoch) {
  if (isNativeEngine(engineOf(threadId))) return;
  if (!currentAgentThread() || agent.threadId !== threadId || agent.selectionEpoch !== epoch) return;
  try {
    await startAgentRuntime();
    if (agent.threadId !== threadId || agent.selectionEpoch !== epoch) return;
    if (!agent.loadedThreadIds.has(threadId)) await resumeAgentThreadOnSocket(threadId);
    if (agent.selectionEpoch === epoch) scheduleAgentHeartbeat();
  } catch {
    if (agent.selectionEpoch === epoch && !agent.sendPromise) scheduleAgentRecovery();
  }
}

// `chosen` marks a directory the user picked themselves, which suggestions then
// leave alone. `keepDraft` moves an unsent new conversation to another
// directory without disturbing what is being typed.
function newAgentThread({ updateRoute = true, project = null, force = false, chosen = false, keepDraft = false } = {}) {
  if (agent.sendPromise && !force) return;
  project ??= agent.threadId ? projectForThread(currentAgentThread()) : agent.draftProject;
  const previousNodeId = $("#agentRuntimeNode").value;
  if (project?.nodeId) {
    if (![...$("#agentRuntimeNode").options].some((option) => option.value === project.nodeId)) {
      toast("此项目的运行机器不可用，请先添加或选择运行机器。");
      return;
    }
    $("#agentRuntimeNode").value = project.nodeId;
    refreshAccountChoices();
  }
  // A new conversation follows the account of the most recent message sent on
  // its machine, not that of the conversation which happened to be open.
  const sameNode = $("#agentRuntimeNode").value === previousNodeId;
  const kept = keepDraft && sameNode ? { account: $("#conversationAccount").value, model: agent.modelChoice, effort: agent.effortChoice, fast: agent.fastChoice } : null;
  const preferredAccount = kept ? undefined : recentSendAccount($("#agentRuntimeNode").value);
  if (!keepDraft) {
    agent.newConversationOrigin = project;
    agent.newConversationChosen = chosen;
    newConversationSuggestions.begin({ manual: chosen });
  }
  agent.draftProject = project;
  if (project) agent.projectOpen.set(project.key, true);
  if (updateRoute) writeBrowserRoute("agent");
  saveOpenTranscript();
  void clientCache.flush();
  agent.selectionEpoch++;
  closeClaudeLive();
  conversationBatches.exitCompare({ updateRoute: false });
  agent.threadId = null;
  collaboration.select(null, keepDraft);
  conversationBatches.renderBatchBar();
  clearTimeout(claudePollTimer); claudeRuntime.reset(); antigravityRuntime.reset(); refreshAccountChoices(preferredAccount);
  accountRecovery.select(null, "");
  agent.modelChoice = null;
  agent.effortChoice = null;
  agent.fastChoice = null; agent.lastAccountSettings = null;
  if (kept && kept.account === $("#conversationAccount").value) Object.assign(agent, { modelChoice: kept.model, effortChoice: kept.effort, fastChoice: kept.fast });
  agent.threadReasoningEffort = null;
  agent.resumeRequestedThreadId = null;
  agent.composerValue = $("#conversationInput").value;
  agent.newThreadRequestId = null;
  agent.newThreadRequestSignature = null;
  agent.threadRuntimeNodeId = null;
  agent.previousRuntimeNodeId = null;
  syncActiveTurnUi();
  resetAgentTranscript();
  setConversationTitle("新会话");
  const node = dashboardNodes.get($("#agentRuntimeNode").value);
  $("#conversationCwd").value = project?.cwd || node?.desiredAppServer?.defaultCwd || "";
  setConversationMeta($("#conversationCwd").value);
  const draftProject = project ?? projectForThread({ runtimeNodeId: $("#agentRuntimeNode").value, cwd: $("#conversationCwd").value });
  agent.draftProject = draftProject;
  agent.newConversationOrigin ??= draftProject;
  void composerDrafts.write("personal:new-project", draftProject).catch(() => {});
  const draftKey = `personal:new:${draftProject.key}:${$("#conversationAccount").value}`;
  if (keepDraft) moveComposerDraft(draftKey); else void selectComposerDraft(draftKey);
  void loadConversationModels();
  clear($("#conversationTrace")).append(element("div", "conversation-empty", "选择账号，输入消息开始新的会话。"));
  renderAgentThreads();
}

// ---- New conversation: directory suggestions, continuations and shortcuts ----
const lastSendAccountKey = "mira.lastSendAccount";

function rememberSendAccount(nodeId, account) {
  if (!nodeId) return;
  try {
    const saved = JSON.parse(localStorage.getItem(lastSendAccountKey) || "{}");
    saved[nodeId] = { account, at: Date.now() };
    localStorage.setItem(lastSendAccountKey, JSON.stringify(saved));
  } catch { /* Without storage the listed conversations decide instead. */ }
}

// The account of the most recent message sent on a machine: this browser's
// own record first, otherwise that of the most recently active conversation.
function recentSendAccount(nodeId) {
  if (!nodeId) return undefined;
  try {
    const saved = JSON.parse(localStorage.getItem(lastSendAccountKey) || "{}")[nodeId];
    if (typeof saved?.account === "string") return saved.account;
  } catch { /* Fall through to the conversation list. */ }
  let latest = null;
  for (const thread of agent.threads) {
    if (thread.parentThreadId || thread.subpath || typeof thread.nodeAccountId !== "string" || (thread.runtimeNodeId || thread.sourceNodeId) !== nodeId) continue;
    if (!latest || (Date.parse(thread.updatedAt) || 0) > (Date.parse(latest.updatedAt) || 0)) latest = thread;
  }
  return latest?.nodeAccountId;
}

function runnableProject(project) {
  const node = dashboardNodes.get(project?.nodeId);
  return Boolean(node && (node.capabilities?.appServer === true || node.capabilities?.claudeRuntimeV1 === true || node.capabilities?.antigravityRuntimeV1 === true)
    && [...$("#agentRuntimeNode").options].some(option => option.value === project.nodeId));
}

function describeProject(project) {
  const node = dashboardNodes.get(project.nodeId);
  const machine = node ? nodeUserName(node) : (project.nodeId ? "未连接的机器" : "未关联运行机器");
  return { name: directoryName(project.cwd) || "默认目录", location: `${machine}${node?.nodeMode === "wsl" ? " · WSL" : ""} · ${project.cwd || "目录未知"}` };
}

// Every known directory, most recently active first.
function knownProjects() {
  const projects = new Map();
  for (const project of agent.threadPager?.projects ?? []) projects.set(project.key, project);
  for (const thread of agent.threads) {
    if (thread.parentThreadId && !thread.listRoot) continue;
    const project = projectForThread(thread);
    const known = projects.get(project.key);
    if (!known) projects.set(project.key, { ...project, updatedAt: thread.updatedAt });
    else if ((Date.parse(thread.updatedAt) || 0) > (Date.parse(known.updatedAt) || 0)) projects.set(project.key, { ...known, updatedAt: thread.updatedAt });
  }
  return [...projects.values()].sort((a, b) => (Date.parse(b.updatedAt) || 0) - (Date.parse(a.updatedAt) || 0));
}

function newConversationContext() {
  const origin = agent.newConversationOrigin ?? agent.draftProject;
  const nodeId = origin?.nodeId || $("#agentRuntimeNode").value;
  const defaultCwd = dashboardNodes.get(nodeId)?.desiredAppServer?.defaultCwd;
  return {
    selected: agent.draftProject, origin, originReason: agent.newConversationChosen ? "你选的目录" : "刚才所在的目录",
    fallback: defaultCwd ? projectForThread({ runtimeNodeId: nodeId, cwd: defaultCwd }) : null,
    projects: knownProjects(), usable: runnableProject, describe: describeProject,
    projectOf: hit => projectForThread({ runtimeNodeId: hit.nodeId, cwd: hit.cwd }),
  };
}

function syncNewConversationSuggestions(typed = false) {
  const visible = !bots?.active && document.body.dataset.view === "agentView" && !agent.threadId && !agent.sendPromise && Boolean(agent.draftProject);
  // The editor is blank while its draft is read; wait for the real text.
  if (visible && composerDraftLoading) return;
  newConversationSuggestions.sync({ visible, text: visible ? $("#conversationInput").value : "", typed });
}

// Moves the unsent new conversation to another directory. A creation request
// that may already have reached the App Server keeps its original directory.
function retargetNewConversation(project) {
  if (agent.threadId || agent.sendPromise || agent.forkPromise || agent.threadActionPromise || agent.newThreadRequestId || composerDraftLoading) return false;
  if (project.key === agent.draftProject?.key) return true;
  if (!runnableProject(project)) { toast("此项目的运行机器不可用，请先添加或选择运行机器。"); return false; }
  newAgentThread({ project, keepDraft: true, updateRoute: false });
  return agent.draftProject?.key === project.key;
}

// Opens a suggested conversation and moves what was typed into its editor,
// after anything already drafted there. Nothing is sent.
async function continueFromSuggestion(hit) {
  if (!hit || agent.sendPromise || agent.forkPromise || agent.threadActionPromise || composerDraftLoading) return;
  const text = $("#conversationInput").value, files = [...agent.attachments];
  if (text || files.length) {
    const key = `personal:thread:${hit.threadId}`;
    try {
      const existing = await composerDrafts.read(key);
      await composerDrafts.write(key, { text: [existing?.text, text].filter(Boolean).join("\n\n"), files: [...(existing?.files ?? []), ...files] });
    } catch {
      toast("无法保存草稿，输入的内容仍留在新对话里。");
      return;
    }
    if (agent.threadId || $("#conversationInput").value !== text) return;
    $("#conversationInput").value = agent.composerValue = "";
    agent.attachments = [];
    renderComposerAttachments();
    saveComposerDraft();
  }
  closeAgentThreadDrawerIfOverlaid();
  await openConversationAt(hit.threadId);
  if (agent.threadId === hit.threadId) focusComposer();
}

function openNewConversation() {
  if (agent.sendPromise || agent.forkPromise || agent.threadActionPromise) return;
  closeSidebarPopovers();
  if (bots?.active || agent.threadId || !agent.draftProject) newAgentThread();
  closeAgentThreadDrawerIfOverlaid();
  focusComposer();
}

function focusConversationSearch() {
  closeSidebarPopovers();
  if (!agentThreadDrawerOpen) setAgentThreadDrawer(true, { focus: false });
  const input = $("#agentThreadSearch");
  input.focus({ preventScroll: true });
  input.select();
}

// Conversation shortcuts. A browser tab never delivers Ctrl+N to the page, so
// a new conversation is Alt+N; an installed app window does deliver the
// platform's own "new" chord, which is accepted as well. macOS text fields
// use Ctrl+K and Ctrl+N for editing, so the primary modifier there is ⌘.
const primaryModifier = /mac|iphone|ipad/i.test(navigator.platform) ? "metaKey" : "ctrlKey";
$("#agentThreadSearch").title = primaryModifier === "metaKey" ? "搜索对话（⌘K）" : "搜索对话（Ctrl+K）";
$("#agentThreadSearch").setAttribute("aria-keyshortcuts", primaryModifier === "metaKey" ? "Meta+K" : "Control+K");
function modalDialogOpen() {
  try { return Boolean(document.querySelector("dialog:modal")); }
  catch { return Boolean(document.querySelector("dialog[open]")); } // engines without :modal
}
document.addEventListener("keydown", event => {
  if (event.isComposing || event.keyCode === 229 || event.repeat) return;
  if (document.body.dataset.view !== "agentView" || modalDialogOpen()) return;
  const alt = event.altKey && !event.ctrlKey && !event.metaKey;
  if (event.shiftKey) return;
  const primary = event[primaryModifier] && !event.altKey && event.ctrlKey !== event.metaKey;
  if (primary && event.code === "KeyK") { event.preventDefault(); focusConversationSearch(); }
  else if ((alt || primary) && event.code === "KeyN") { event.preventDefault(); openNewConversation(); }
  else if (bots?.active) return;
  else if (alt && /^Digit[1-3]$/.test(event.code) && newConversationSuggestions.pickIndex(Number(event.code.slice(5)) - 1)) event.preventDefault();
  else if (alt && /^Digit[1-8]$/.test(event.code) && !newConversationSuggestions.visible && conversationBatches.pickSiblingIndex(Number(event.code.slice(5)) - 1)) event.preventDefault();
});

function setComposerDraftStatus(text = "", failed = false, pending = false) {
  const status = $("#conversationDraftStatus");
  status.textContent = text;
  status.setAttribute("aria-busy", String(pending));
  status.classList.toggle("draft-error", failed);
}

// Re-keys the draft being typed without blanking the editor: an unsent new
// conversation moving to another directory or account keeps its text.
function moveComposerDraft(key) {
  if (key === composerDraftKey) return;
  if (composerDraftLoading || composerDraftReadFailed || !$("#conversationInput").value && !agent.attachments.length) { void selectComposerDraft(key); return; }
  composerDraftEpoch++;
  composerDraftRemoveKey = composerDraftKey;
  composerDraftKey = key;
  saveComposerDraft();
}

// The editor is disabled while its draft is read; focus it once it is usable.
function focusComposer() {
  if (composerDraftLoading) { composerFocusWanted = true; return; }
  composerFocusWanted = false;
  $("#conversationInput").focus();
}

async function selectComposerDraft(key) {
  if (key === composerDraftKey) return;
  const epoch = ++composerDraftEpoch;
  composerSaveRevision++;
  composerDraftKey = key;
  composerDraftRemoveKey = null;
  composerDraftLoading = true;
  composerDraftReadFailed = false;
  $("#conversationInput").value = agent.composerValue = "";
  agent.attachments = [];
  renderComposerAttachments();
  resizeConversationInput();
  syncConversationSendUi();
  setComposerDraftStatus("", false, true);
  try {
    let draft = await composerDrafts.read(key);
    const legacyKey = key.startsWith("personal:thread:") ? `claude:${key.slice("personal:thread:".length)}`
      : conversationEngine() === "claude" ? "claude:new" : null;
    if (draft === undefined && legacyKey) {
      draft = await composerDrafts.read(legacyKey);
      if (draft !== undefined) await composerDrafts.write(key, draft, { removeKey: legacyKey });
    }
    if (epoch !== composerDraftEpoch) return;
    $("#conversationInput").value = agent.composerValue = draft?.text ?? "";
    agent.attachments = draft?.files ?? [];
    const unsaved = composerDrafts.pending.has(key);
    setComposerDraftStatus(unsaved ? "草稿尚未保存，关闭页面后可能丢失" : "", unsaved);
  } catch {
    if (epoch !== composerDraftEpoch) return;
    composerDraftReadFailed = true;
    setComposerDraftStatus("无法读取本机草稿；新输入暂存于当前页面", true);
  } finally {
    if (epoch === composerDraftEpoch) {
      composerDraftLoading = false;
      renderComposerAttachments();
      resizeConversationInput();
      syncConversationSendUi();
      if (composerFocusWanted) focusComposer();
    }
  }
}

function saveComposerDraft() {
  if (!composerDraftKey || composerDraftLoading) return;
  const revision = ++composerSaveRevision;
  const key = composerDraftKey;
  const text = $("#conversationInput").value;
  const files = [...agent.attachments];
  const value = text || files.length ? { text, files } : undefined;
  // A failed read must not let an empty editor overwrite an unseen saved draft.
  if (composerDraftReadFailed) {
    composerDrafts.pending.set(key, value);
    setComposerDraftStatus("草稿仅保留在当前页面，关闭后可能丢失", true);
    return;
  }
  const removeKey = composerDraftRemoveKey;
  setComposerDraftStatus("", false, true);
  void composerDrafts.write(key, value, { removeKey }).then(() => {
    if (revision !== composerSaveRevision) return;
    composerDraftRemoveKey = null;
    setComposerDraftStatus();
  }).catch(() => {
    if (revision === composerSaveRevision) setComposerDraftStatus("草稿保存失败，关闭页面后可能丢失", true);
  });
}

function nativeImageAttachment(file) {
  return /^(?:image\/(?:png|jpeg|webp|gif))$/i.test(file.type || nodeFileMimeType(file.name));
}

function safeAttachmentName(value, index) {
  const normalized = String(value || `attachment-${index + 1}`)
    .normalize("NFKC").replace(/[\\/:*?"<>|\u0000-\u001f]/g, "_").replace(/\s+/g, " ").trim();
  const limited = normalized.slice(0, 140).replace(/[. ]+$/g, "");
  return `${String(index + 1).padStart(2, "0")}-${limited || "attachment"}`;
}

function uploadDirectoryCandidates(node, cwd, batchId) {
  const suffix = ["mira-web-uploads", agent.threadId, batchId];
  const candidates = [];
  const add = (root) => {
    if (!root) return;
    let result = root;
    for (const part of suffix) result = joinPath(result, part);
    if (!candidates.includes(result)) candidates.push(result);
  };
  if (String(node?.platform).toLowerCase() === "windows") {
    const userHome = cwd.match(/^([A-Za-z]:\\Users\\[^\\]+)/i)?.[1];
    if (userHome) add(joinPath(joinPath(joinPath(userHome, "AppData"), "Local"), "Temp"));
    add(cwd);
  } else {
    add("/tmp");
    add(cwd);
  }
  return candidates;
}

async function prepareUploadDirectory(nodeId, cwd) {
  const node = dashboardNodes.get(nodeId);
  if (node?.capabilities?.files !== true) throw new Error("当前 Codex 运行节点没有提供文件能力，无法上传普通文件");
  const batchId = `${Date.now()}-${crypto.randomUUID?.() ?? Math.random().toString(36).slice(2)}`;
  let lastError = null;
  for (const candidate of uploadDirectoryCandidates(node, cwd, batchId)) {
    try {
      await invokeNode(nodeId, "file", { action: "mkdir", path: candidate, recursive: true }, 60_000);
      return candidate;
    } catch (error) { lastError = error; }
  }
  throw new Error(`无法在运行节点创建附件暂存目录：${lastError?.message ?? "没有可写目录"}`);
}

async function prepareTurnInput(text, attachments, progress, options = {}) {
  const nodeId = options.nodeId ?? (isNativeEngine(conversationEngine()) ? $("#agentRuntimeNode").value : agent.socketNodeId);
  return collaboration.stageInput(nodeId, text, attachments, () =>
    uploadTurnInput(text, attachments, progress, nodeId, options));
}

async function uploadTurnInput(text, attachments, progress, nodeId, options) {
  const controller = new AbortController();
  agent.uploadController = controller;
  const signal = controller.signal;
  const annotations = [];
  const inputs = [];
  let directory = null;
  let uploaded = 0;
  const total = attachments.reduce((sum, file) => sum + file.size, 0);
  const nativeAttachments = [];
  if (attachments.length) agent.uploadState = { attachments, index: 0, offset: 0 };
  try {
    if (attachments.length) {
      const cwd = options.cwd ?? $("#conversationCwd").value.trim();
      directory = await prepareUploadDirectory(nodeId, cwd);
      signal.throwIfAborted();
      const staged = [];
      for (const [index, file] of attachments.entries()) {
        const path = joinPath(directory, safeAttachmentName(file.name, index));
        let offset = 0;
        do {
          signal.throwIfAborted();
          const status = `上传 ${index + 1}/${attachments.length} · ${file.name} · ${formatBytes(uploaded)} / ${formatBytes(total)}${total ? ` · ${Math.floor(uploaded / total * 100)}%` : ""}`;
          $("#conversationHint").textContent = status;
          agent.uploadState = { attachments, index, offset };
          renderComposerAttachments();
          updateReplyProgress(progress, { phase: status });
          const bytes = new Uint8Array(await file.slice(offset, offset + nodeFileChunkBytes).arrayBuffer());
          signal.throwIfAborted();
          // Await the in-flight chunk even after cancellation, then remove only our
          // unique batch directory. This avoids racing cleanup against a late write.
          await invokeNode(nodeId, "file", {
            action: "write", path, encoding: "base64", content: bytesBase64(bytes), overwrite: false,
            append: offset > 0, offset,
          }, 60_000);
          offset += bytes.length;
          uploaded += bytes.length;
          signal.throwIfAborted();
        } while (offset < file.size);
        staged.push({ file, path });
        nativeAttachments.push({ path, name: file.name, mime: file.type });
        if (nativeImageAttachment(file)) inputs.push({ type: "localImage", path });
      }
      annotations.push([
        "已附加文件（暂存在当前运行节点）：",
        ...staged.map(({ file, path }) => `- \`${String(file.name).replaceAll("`", "'")}\`：\`${path}\``),
      ].join("\n"));
    }
    const message = [text, ...annotations].filter(Boolean).join("\n\n");
    if (message) inputs.unshift({ type: "text", text: message });
    return { inputs, message, nativeAttachments };
  } catch (error) {
    if (directory) {
      try { await invokeNode(nodeId, "file", { action: "remove", path: directory, recursive: true }, 60_000); }
      catch { toast(`附件暂存文件清理失败，可在运行节点删除：${directory}`); }
    }
    throw error;
  } finally {
    if (agent.uploadController === controller) agent.uploadController = null;
    if (agent.uploadState?.attachments === attachments) { agent.uploadState = null; renderComposerAttachments(); }
  }
}

function renderComposerAttachments() {
  const target = clear($("#conversationAttachments"));
  target.classList.toggle("hidden", agent.attachments.length === 0);
  const upload = agent.uploadState;
  for (const [index, file] of agent.attachments.entries()) {
    const item = element("div", "conversation-attachment");
    // Upload progress lives on the chip itself; its × cancels the whole upload.
    const order = upload ? upload.attachments.indexOf(file) : -1;
    const sent = order < 0 ? null : order < upload.index ? file.size : order === upload.index ? upload.offset : 0;
    const size = sent === null ? formatBytes(file.size)
      : order < upload.index ? "已上传" : order > upload.index ? "等待上传"
        : `${file.size ? Math.floor(sent / file.size * 100) : 100}% · ${formatBytes(sent)} / ${formatBytes(file.size)}`;
    if (sent !== null) {
      item.classList.add("uploading");
      item.style.setProperty("--progress", `${file.size ? sent / file.size * 100 : 100}%`);
    }
    item.append(
      element("span", "attachment-kind", nativeImageAttachment(file) ? "图片" : "文件"),
      element("span", "attachment-name", file.name),
      element("small", "", size),
    );
    const remove = element("button", "attachment-remove", "×");
    remove.type = "button";
    if (sent !== null) {
      remove.dataset.uploadCancel = "";
      remove.title = "取消上传";
      remove.setAttribute("aria-label", "取消上传");
    } else {
      remove.dataset.attachmentIndex = String(index);
      remove.setAttribute("aria-label", `移除 ${file.name}`);
      remove.disabled = Boolean(agent.sendPromise) || composerDraftLoading;
    }
    item.append(remove);
    target.append(item);
  }
}

function resizeConversationInput() {
  const input = $("#conversationInput");
  const follow = traceNearBottom();
  const maximum = 144;
  input.style.height = "36px";
  const height = Math.min(maximum, Math.max(36, input.scrollHeight));
  input.style.height = `${height}px`;
  input.style.overflowY = input.scrollHeight > maximum ? "auto" : "hidden";
  if (follow) scrollTraceToBottom();
}

function addComposerFiles(files) {
  if (!composerDraftKey || composerDraftLoading) return;
  if (agent.sendPromise) { toast("请等待当前提交完成，或取消上传后修改附件"); return; }
  for (const file of files) {
    agent.attachments.push(file);
  }
  renderComposerAttachments();
  saveComposerDraft();
}

async function sendAgentMessage(text, attachments = [], progress = null, { action, mode, skill } = {}) {
  const steering = agent.activeTurns.has(agent.threadId);
  const template = collaboration.pending ? await collaboration.prepare() : null;
  if (template && agent.activeTurns.has(agent.threadId)) throw new Error("请在当前回合结束后启用模板");
  if (isNativeEngine(conversationEngine())) return sendClaudeMessage(text, attachments, progress, template);
  let prepared;
  let refreshInstructions = false;
  if (template && agent.threadId) {
    prepared = await prepareTurnInput(text, attachments, progress, { nodeId: $("#agentRuntimeNode").value });
    await collaboration.bind(template, agent.threadId, text, prepared.nativeAttachments);
    agent.loadedThreadIds.delete(agent.threadId);
  }
  await loadLastAccountSettings();
  const tier = selectedConversationTier();
  const requestedTier = conversationSupportsFast() ? (tier === "default" ? null : tier === "fast" ? "priority" : tier) : undefined;
  const requestedModel = selectedConversationModel();
  const requestedEffort = selectedConversationEffort();
  updateReplyProgress(progress, { phase: agent.socket?.readyState === WebSocket.OPEN ? "正在发送…" : "正在连接运行节点…" });
  agent.connectionWanted = true;
  agent.resumeRequestedThreadId = agent.threadId;
  await startAgentRuntime();
  scheduleAgentHeartbeat();
  // A thread ID survives reconnects, but the new App Server may have no live
  // thread handle. Restore it before uploading attachments or starting a turn.
  if (agent.threadId && !agent.loadedThreadIds.has(agent.threadId)) {
    updateReplyProgress(progress, { phase: "正在恢复会话…" });
    await resumeAgentThreadOnSocket(agent.threadId);
  }
  if (!agent.threadId) {
    updateReplyProgress(progress, { phase: "正在创建会话…" });
    let params = {
      approvalPolicy: "never",
      sandbox: "danger-full-access",
      threadSource: "user",
      ...(template ? { developerInstructions: template.instructions } : {}),
      ...(requestedModel ? { model: requestedModel } : {}),
      ...(requestedTier !== undefined ? { serviceTier: requestedTier } : {}),
      ...(requestedEffort ? { config: { model_reasoning_effort: requestedEffort } } : {}),
    };
    const cwd = $("#conversationCwd").value.trim();
    if (cwd) params.cwd = cwd;
    if (!agent.newThreadRequestId) {
      agent.newThreadRequestId = crypto.randomUUID();
      agent.newThreadRequestSignature = JSON.stringify(params);
    } else {
      params = JSON.parse(agent.newThreadRequestSignature);
      refreshInstructions = params.developerInstructions !== template?.instructions;
    }
    // A lost creation reply must replay the same operation and body, even if
    // the user chooses another model for the pending first turn before retrying.
    params.miraRequestId = agent.newThreadRequestId;
    const started = await rpc("thread/start", params, 120_000);
    agent.threadId = started.thread.id;
    // The created conversation becomes the timeline's subject (a pinned panel opens).
    conversationTimeline.select(agent.threadId);
    // Queue an atomic move so upload failures retain the draft on the created thread.
    composerDraftRemoveKey = composerDraftKey;
    composerDraftKey = `personal:thread:${agent.threadId}`;
    saveComposerDraft();
    agent.untitledNewThreadIds.add(agent.threadId);
    agent.resumeRequestedThreadId = agent.threadId;
    writeBrowserRoute("agent", agent.threadId, { replace: true });
    agent.loadedThreadIds.add(agent.threadId);
    agent.newThreadRequestId = null;
    agent.newThreadRequestSignature = null;
    agent.threadRuntimeNodeId = agent.socketNodeId;
    agent.previousRuntimeNodeId = null;
    setConversationTitle("新会话");
    const startedCwd = started.cwd ?? cwd;
    setConversationMeta(startedCwd, started.model);
    agent.modelChoice = requestedModel || started.model || null;
    agent.threadReasoningEffort = typeof started.reasoningEffort === "string" ? started.reasoningEffort : null;
    agent.effortChoice = requestedEffort || agent.threadReasoningEffort;
    $("#conversationCwd").value = startedCwd ?? "";
    const summary = {
      threadId: agent.threadId,
      title: started.thread.name || started.thread.preview || text.trim().replace(/\s+/g, " ").slice(0, 160) || "新会话",
      cwd: startedCwd,
      runtimeNodeId: agent.threadRuntimeNodeId,
      model: started.model,
      reasoningEffort: requestedEffort || agent.threadReasoningEffort,
      serviceTier: requestedTier === undefined ? (started.serviceTier ?? null) : requestedTier ?? "default",
      nodeAccountId: agent.socketAccountId,
      updatedAt: new Date().toISOString(),
      archived: false,
    };
    agent.pendingThreadSummaries.set(summary.threadId, summary);
    agent.threads = [...agent.threads.filter(thread => thread.threadId !== summary.threadId), summary];
    agent.draftProject = null;
    agent.projectOpen.set(projectForThread(summary).key, true);
    agent.showArchived = false;
    $("#agentArchiveToggle").setAttribute("aria-pressed", "false");
    $("#agentArchiveToggle").setAttribute("aria-checked", "false");
    $("#agentArchiveLabel").textContent = "归档对话";
    setConversationTitle(summary.title);
    renderAgentThreads();
    void loadAgentThreads().catch(error => console.warn("Unable to refresh thread list after creation", error));
  }
  updateReplyProgress(progress, { threadId: agent.threadId, phase: attachments.length ? "正在上传附件…" : "正在发送…" });
  if ((action || skill || mode === "plan" && !steering) && agent.activeTurns.has(agent.threadId)) throw new Error("请等待本轮结束");
  if (!action && !prepared) {
    prepared = await prepareTurnInput(text, attachments, progress);
    if (template) await collaboration.bind(template, agent.threadId, text, prepared.nativeAttachments);
    // A retry of thread/start may have recovered a conversation created with
    // different instructions. Resume with the actual activation before turn/start.
    if (refreshInstructions) {
      agent.loadedThreadIds.delete(agent.threadId);
      await resumeAgentThreadOnSocket(agent.threadId);
    }
  }
  updateReplyProgress(progress, { phase: "正在提交消息…" });
  const turnThreadId = agent.threadId;
  let result, optimistic;
  if (action) {
    result = await rpc(action.method, { threadId: turnThreadId, ...action.params }, 120_000);
  } else {
    const collaborationMode = mode && !agent.activeTurns.has(turnThreadId) ? {
      mode, settings: { model: requestedModel || selectedConversationModel(), reasoning_effort: requestedEffort || null, developer_instructions: null },
    } : null;
    if (collaborationMode && !collaborationMode.settings.model) throw new Error("请先选择模型");
    if (skill) prepared.inputs.push(skill);
    const optimisticCompletedAt = new Date().toISOString();
    optimistic = upsertTrace(`user-${Date.now()}`, "user", "你", prepared.message, "已发送", {
      completedAt: optimisticCompletedAt,
      elapsedMs: Number.isFinite(progress?.startedAt) ? Math.max(0, Date.parse(optimisticCompletedAt) - progress.startedAt) : null,
    });
    optimistic.dataset.pendingUser = "true";
    try {
      result = await rpc("turn/start", {
        threadId: turnThreadId,
        input: prepared.inputs,
        approvalPolicy: "never",
        turnTrigger: "user",
        ...(requestedModel ? { model: requestedModel } : {}),
        ...(requestedTier !== undefined ? { serviceTier: requestedTier } : {}),
        ...(requestedEffort ? { effort: requestedEffort } : {}),
        ...(collaborationMode ? { collaborationMode } : {}),
      }, 120_000);
    } catch (error) {
      if (optimistic.dataset.pendingUser === "true") optimistic.remove();
      throw error;
    }
  }
  // If the live user-item notification was missed, the canonical user message
  // can still replace this optimistic card by turn + body during reconciliation.
  if (optimistic && result.turn?.id) optimistic.dataset.turnId = result.turn.id;
  if (!action && requestedModel) {
    agent.modelChoice = requestedModel;
    if (currentAgentThread()) currentAgentThread().model = requestedModel;
  }
  if (!action && requestedEffort) {
    agent.effortChoice = requestedEffort;
    agent.threadReasoningEffort = requestedEffort;
    if (currentAgentThread()) currentAgentThread().reasoningEffort = requestedEffort;
  }
  if (!action && requestedTier !== undefined) {
    agent.fastChoice = requestedTier ?? "default";
    if (currentAgentThread()) currentAgentThread().serviceTier = requestedTier ?? "default";
  }
  // turn/start can accept input into an already-running turn, without emitting
  // another turn/started. The RPC acknowledgement ends submission in both cases.
  replyProgress.finish(progress);
  renderReplyProgress();
  if (result.turn?.id && !agent.turnTimings.get(result.turn.id)?.completedAt &&
      !["completed", "failed", "interrupted"].includes(result.turn.status)) {
    updateReplyProgress(progress, { turnId: result.turn.id });
    agent.activeTurns.set(turnThreadId, result.turn.id);
    recordLiveActivity(turnThreadId, result.turn.id, "running");
    agent.turnThreads.set(result.turn.id, turnThreadId);
    const timing = agent.turnTimings.get(result.turn.id) ?? {};
    timing.startedAt ??= progress?.startedAt ?? Date.now();
    agent.turnTimings.set(result.turn.id, timing);
  }
  syncActiveTurnUi();
  if (!action && text.trim() && agent.untitledNewThreadIds.delete(turnThreadId)) {
    void regenerateThreadTitle(turnThreadId, { automatic: true, firstMessage: text });
  }
}

async function openAgentConsole() {
  writeBrowserRoute("agent", agent.threadId);
  show("agentView");
  await Promise.all([refreshAgentNodes({ maxAgeMs: 15_000 }), loadAgentThreads()]);
  if (!composerDraftKey) {
    let project = null;
    try { project = await composerDrafts.read("personal:new-project"); } catch { /* Reported by the composer. */ }
    newAgentThread({ project });
  }
  if (agent.threadId && !isNativeEngine(engineOf(agent.threadId)) && agent.resumeRequestedThreadId === agent.threadId) {
    agent.connectionWanted = true;
    void recoverAgentSession({ probe: true });
  }
}

async function openRuntimeConsole() {
  writeBrowserRoute("runtime");
  show("runtimeView");
  await Promise.all([refreshAgentNodes({ maxAgeMs: 15_000 }), loadAgentThreads()]);
}

async function leaveAgentConsole() {
  writeBrowserRoute("nodes");
  stopAgentRecovery();
  show("dashboardView");
  await loadDashboard();
}

async function navigateGlobal(target) {
  if (target === "agent") {
    if (!$("#workspaceView").classList.contains("hidden")) await leaveWorkspace();
    if ($("#agentView").classList.contains("hidden")) await openAgentConsole();
    return;
  }
  if (target === "runtime") {
    if (!$("#workspaceView").classList.contains("hidden")) await leaveWorkspace();
    await openRuntimeConsole();
    return;
  }
  if (!$("#workspaceView").classList.contains("hidden")) await leaveWorkspace();
  else if (!$("#agentView").classList.contains("hidden") || !$("#runtimeView").classList.contains("hidden")) await leaveAgentConsole();
  else if (!$("#dashboardView").classList.contains("hidden")) await loadDashboard();
}

$("#loginForm").addEventListener("submit", async (event) => {
  event.preventDefault();
  const button = event.currentTarget.querySelector("button");
  button.disabled = true;
  $("#loginError").classList.add("hidden");
  try {
    const result = await api("/v1/admin/login", { method: "POST", body: JSON.stringify({ username: $("#username").value, password: $("#password").value }) });
    await acceptAdminSession(result.csrfToken);
    $("#password").value = "";
    try { await restoreBrowserRoute(); }
    catch (error) { showStartupError(error); }
  } catch (error) {
    $("#loginError").textContent = error.message;
    $("#loginError").classList.remove("hidden");
  } finally {
    button.disabled = false;
  }
});

$("#logoutButton").addEventListener("click", async () => {
  if (workspace.sessionId && !confirm("退出会断开当前远程 Shell。继续吗？")) return;
  completionNotifications?.setAuthenticated(false);
  try {
    await disconnectShell({ quiet: true });
    await api("/v1/admin/logout", { method: "POST", body: "{}" });
  } finally {
    await completionNotifications?.logout().catch(() => {});
    await Promise.all([clientCache.clear(), clearHistoryImages()]);
    clientSnapshotsRestored = false;
    csrfToken = null;
    agent.diagnostics.clear();
    clearAppRoute();
    stopAgentRecovery({ resetTurnState: true });
    disposeTerminal();
    workspace.node = null;
    show("loginView");
  }
});

$("#themeToggle").addEventListener("click", toggleTheme);
$("#agentThemeToggle").addEventListener("click", toggleTheme);
$("#globalNodes").addEventListener("click", () => navigateGlobal("nodes").catch((error) => toast(error.message)));

$("#globalAgent").addEventListener("click", () => navigateGlobal("agent").catch((error) => toast(error.message)));
$("#globalRuntime").addEventListener("click", () => navigateGlobal("runtime").catch((error) => toast(error.message)));
for (const id of ["globalAccounts", "agentManageAccounts"]) $("#" + id).addEventListener("click", () => navigateGlobal("nodes").then(() => codexAccounts.focusNode("")).catch(error => toast(error.message)));
for (const id of ["conversationAccount", "conversationDetailsAccount"]) $("#" + id).addEventListener("change", event => selectConversationAccount(event.target.value));

$("#agentRuntimeAccount").addEventListener("change", event => {
  if (agent.threadId && isNativeEngine(engineOf(agent.threadId))) { closeAgentSocket(); return; }
  selectConversationAccount(event.target.value);
});

$("#agentConsoleButton").addEventListener("click", () => openAgentConsole().catch((error) => toast(error.message)));
$("#runtimeOpenChat").addEventListener("click", () => navigateGlobal("agent").catch((error) => toast(error.message)));
$("#agentHome").addEventListener("click", () => navigateGlobal("nodes").catch((error) => toast(error.message)));
$("#resumeProgressCancel").addEventListener("click", () => {
  stopAgentRecovery();
  agent.resumeRequestedThreadId = null;
  setConversationNotice("已取消等待，输入已保留。后台恢复可能仍在完成。", "warning");
});
$("#agentLogout").addEventListener("click", () => $("#logoutButton").click());
$("#agentNavMenuToggle").addEventListener("click", event => openSidebarPopover($("#agentNavMenu"), event.currentTarget));
$("#agentAccountToggle").addEventListener("click", event => {
  accountSidebar.render();
  openSidebarPopover($("#agentAccountDetails"), event.currentTarget, true);
});
$("#agentAccount [data-account-list]").addEventListener("click", event => {
  const trigger = event.target.closest("[data-account-name]");
  if (!trigger) return;
  const changed = trigger.dataset.accountName !== accountSidebar.selectedName;
  if (changed && $("#agentAccountDetails").matches(":popover-open")) $("#agentAccountDetails").hidePopover();
  accountSidebar.selectGroup(trigger.dataset.accountName);
  openSidebarPopover($("#agentAccountDetails"), trigger, true);
});
$("#agentAccount [data-account-refresh]").addEventListener("click", () => {
  if (accountSidebar.groups?.length) void refreshAccountSidebarNodes();
});
$("#agentAccountDetails").addEventListener("toggle", event => {
  clearTimeout(accountNodesTimer); accountNodesTimer = null;
  accountNodesNextAt = event.newState === "open" ? 0 : Date.now() + 5 * 60_000;
  syncAccountSidebar();
  accountSidebar.render();
  for (const trigger of $("#agentAccount [data-account-list]").children) {
    trigger.setAttribute("aria-expanded", String(event.newState === "open" && trigger.dataset.accountName === accountSidebar.selectedName));
  }
});
for (const [panelId, triggerId] of [["agentNavMenu", "agentNavMenuToggle"], ["agentAccountDetails", "agentAccountToggle"]]) {
  $("#" + panelId).addEventListener("toggle", event => $("#" + triggerId).setAttribute("aria-expanded", String(event.newState === "open")));
}
$("#agentNavMenu").addEventListener("click", event => { if (event.target.closest("button")) $("#agentNavMenu").hidePopover(); }, { capture: true });
for (const button of document.querySelectorAll("[data-sidebar-layout]")) {
  button.addEventListener("click", () => {
    agentSidebarLayout = validSidebarLayout(button.dataset.sidebarLayout);
    try { localStorage.setItem(sidebarLayoutStorageKey, agentSidebarLayout); } catch { /* optional preference */ }
    syncSidebarLayout({ selected: true });
    if (agentSidebarLayout === "docked" && !agentSidebarDocked) toast("已选择常驻；窗口较窄，暂时使用抽屉");
  });
}
$("#agentNavMenu").addEventListener("keydown", event => {
  if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
  const buttons = [...event.currentTarget.querySelectorAll("button:not([disabled])")].filter(button => button.getClientRects().length);
  const index = buttons.indexOf(document.activeElement);
  const next = event.key === "Home" ? 0 : event.key === "End" ? buttons.length - 1 : (index + (event.key === "ArrowUp" ? -1 : 1) + buttons.length) % buttons.length;
  buttons[next]?.focus(); event.preventDefault();
});
document.addEventListener("click", event => event.target.closest("[data-close-popover]")?.closest("[popover]")?.hidePopover());
window.addEventListener("resize", closeSidebarPopovers);
installWakes(api, () => agent.threads.find(t => t.threadId === agent.menuThreadId));
$("#threadShowDetails").addEventListener("click", () => {
  $("#threadOptionsMenu").hidePopover();
  void openConversationDetails(agent.menuThreadId);
});
$("#conversationDetailsToggle").addEventListener("click", () => {
  if ($("#conversationDetails").open && !conversationDetailsCloseTimer) closeConversationDetailsPanel();
  else void openConversationDetails(agent.threadId);
});
$("#conversationDetailsClose").addEventListener("click", closeConversationDetailsPanel);
$("#conversationDetails").addEventListener("cancel", event => { event.preventDefault(); closeConversationDetailsPanel(); });
$("#conversationDetails").addEventListener("close", () => {
  if ($("#conversationDetails").open) return;
  clearTimeout(conversationDetailsCloseTimer);
  conversationDetailsCloseTimer = null;
  resetConversationDetailsDrag();
  $("#conversationDetails").classList.remove("revealed");
  $(".chat-shell").classList.remove("details-open");
  $("#conversationDetailsToggle").setAttribute("aria-expanded", "false");
  $("#conversationDetailsToggle").setAttribute("aria-label", "打开会话详情");
});
installConversationDetailsGestures();
conversationDetailsWide.addEventListener("change", () => {
  if (!$("#conversationDetails").open) return;
  $("#conversationDetails").close();
  showConversationDetailsPanel();
});
$("#agentThreadDrawerToggle").addEventListener("click", () => setAgentThreadDrawer(!$("#agentThreadDrawer").classList.contains("open")));
$("#agentThreadDrawerBackdrop").addEventListener("click", () => setAgentThreadDrawer(false));
installAgentDrawerSwipe();
installSidebarResize();
syncSidebarLayout();
$("#agentThreadList").addEventListener("scroll", scheduleSidebarCosts, { passive: true });
window.addEventListener("popstate", () => {
  if (["loginView", "setupView"].includes(document.body.dataset.view)) return;
  agent.selectionEpoch++;
  closeClaudeLive();
  void restoreBrowserRoute().catch((error) => setConversationNotice(error.message, "error"));
});
agentThreadDrawerWide.addEventListener("change", () => syncSidebarLayout());
agentSidebarCanDock.addEventListener("change", () => syncSidebarLayout());
window.addEventListener("storage", event => {
  if (event.key !== sidebarLayoutStorageKey && event.key !== null) return;
  agentSidebarLayout = validSidebarLayout(event.newValue);
  syncSidebarLayout();
});
document.addEventListener("keydown", (event) => {
  if (event.key !== "Escape" || document.querySelector("[popover]:popover-open")) return;
  if ($("#conversationDetails").open && conversationDetailsWide.matches) { closeConversationDetailsPanel(); return; }
  if (document.querySelector("dialog[open]")) return;
  if (event.key === "Escape" && $("#agentThreadDrawer").classList.contains("open")) setAgentThreadDrawer(false);
});
$("#agentRefresh").addEventListener("click", () => Promise.all([refreshAgentNodes(), loadAgentThreads()]).then(() => toast("Agent 状态已刷新")).catch((error) => toast(error.message)));
$("#agentRuntimeStart").addEventListener("click", () => startAgentRuntime().catch((error) => {
  setAgentRuntimeState(`启动失败：${error.message}`, "offline");
  setConversationNotice(error.message, "error");
}));
$("#agentRuntimeStop").addEventListener("click", () => stopAgentRuntime().catch((error) => toast(error.message)));
$("#agentRuntimeSaveCwd").addEventListener("click", () => saveAgentRuntimeDefaultCwd().catch((error) => toast(error.message)));
$("#agentRuntimeSaveDeveloperInstructions").addEventListener("click", () => saveAgentRuntimeDeveloperInstructionsFile().catch((error) => toast(error.message)));
$("#agentRuntimeNode").addEventListener("change", () => {
  refreshAccountChoices();
  agent.modelChoice = null;
  agent.effortChoice = null;
  agent.fastChoice = null; agent.lastAccountSettings = null;
  agent.threadReasoningEffort = null;
  syncAccountSidebar();
  if (agent.socketNodeId !== $("#agentRuntimeNode").value) stopAgentRecovery();
  const node = dashboardNodes.get($("#agentRuntimeNode").value);
  $("#agentRuntimeDefaultCwd").value = node?.desiredAppServer?.defaultCwd ?? "";
  $("#agentRuntimeDeveloperInstructionsFile").value = node?.desiredAppServer?.developerInstructionsFile ?? "";
  if (!agent.threadId) {
    $("#conversationCwd").value = node?.desiredAppServer?.defaultCwd ?? "";
    setConversationMeta($("#conversationCwd").value);
    newAgentThread({ chosen: true, project: projectForThread({ runtimeNodeId: node?.nodeId, cwd: $("#conversationCwd").value }) });
  }
  setAgentRuntimeState(`${node?.reportedAppServer?.status ?? "stopped"} · ${node ? nodeUserName(node) : ""}`, node?.status === "online" ? "online" : "offline");
  syncConversationSendUi();
  void loadConversationModels();
});

installComposerChoiceMenu($("#conversationModelSelect"), $("#conversationModelMenu"));
installComposerChoiceMenu($("#conversationEffortSelect"), $("#conversationEffortMenu"));
$("#conversationFast").addEventListener("click", () => {
  if (!conversationSupportsFast()) return;
  agent.fastChoice = conversationIsFast() ? "default" : "priority";
  renderConversationModel();
});
$("#conversationDetailsModel").addEventListener("change", event => {
  if (event.target.disabled || ($("#conversationDetails").dataset.threadId || null) !== (agent.threadId || null)) return;
  chooseConversationModel(event.target.value);
  renderConversationModel();
});
$("#conversationDetailsEffort").addEventListener("change", event => {
  if (event.target.disabled || ($("#conversationDetails").dataset.threadId || null) !== (agent.threadId || null)) return;
  agent.effortChoice = event.target.value;
  renderConversationModel();
});
window.addEventListener("resize", () => {
  for (const menu of [$("#conversationModelMenu"), $("#conversationEffortMenu")]) {
    if (menu.matches(":popover-open")) menu.hidePopover();
  }
});

function canTrimAndroidHistory() {
  return !agent.pendingJump && !agent.transcriptLoadingOlder && !agent.transcriptGap &&
    !conversationNavigation.isOpen && !$("#conversationTrace").querySelector("details[open], form, [data-pending-user]");
}

function useAndroidTail() {
  agent.transcriptItems = androidTail.items;
  agent.transcriptCursor = androidTail.cursor;
  agent.transcriptOlderError = null;
}

let androidReleaseTimer;
function releaseAndroidHistory() {
  if (!document.hidden || !androidReader) return;
  const threadId = agent.threadId;
  // Never reset the composer, selection, socket, active turn or question forms.
  // Preserve all loaded rows while reading back, and keep their measured heights.
  if (threadId && traceScroller().clientHeight && !agent.activeTurns.has(threadId) && !agent.sendPromise &&
      canTrimAndroidHistory() && traceNearBottom()) {
    const thread = currentAgentThread();
    if (isNativeEngine(thread?.engine)) {
      const runtime = nativeRuntime(thread.engine);
      if (!claudeHistoryJob && runtime.id === threadId && !thread.subpath && runtime.trimHistory(nativeHistoryPageSize)) {
        paintClaudeTranscript(threadId, thread, runtime.current(thread));
        updateMessageRail();
      }
    } else if (androidTail?.threadId === threadId && androidTail.generation === agent.transcriptGeneration &&
        androidTail.tailVersion === agent.transcriptTailVersion && agent.transcriptItems !== androidTail.items) {
      useAndroidTail();
      renderTranscript(null, { anchorBottom: true, preserveLive: true, trimHistory: true });
      updateMessageRail();
    }
  }
  traceViewport().suspend();
  traceImages.suspend();
}

if (androidReader) {
  const resume = () => {
    if (document.hidden) return;
    clearTimeout(androidReleaseTimer);
    traceImages.resume();
    traceViewport.renderer?.resume();
  };
  document.addEventListener("visibilitychange", () => {
    clearTimeout(androidReleaseTimer);
    if (document.hidden) androidReleaseTimer = setTimeout(releaseAndroidHistory, 60_000);
    else resume();
  });
  // A frozen WebView may never run its delayed timer.
  document.addEventListener("freeze", releaseAndroidHistory);
  document.addEventListener("resume", resume);
  window.addEventListener("pageshow", resume);
}

document.addEventListener("visibilitychange", () => {
  syncAccountSidebar();
  scheduleThreadActivity(0);
  if (document.hidden) {
    clearTimeout(agent.reconnectTimer);
    clearTimeout(agent.heartbeatTimer);
    closeClaudeLive();
  } else void recoverAgentSession({ probe: true });
});
window.addEventListener("pageshow", (event) => { syncAccountSidebar(); if (event.persisted) { scheduleThreadActivity(0); void recoverAgentSession({ probe: true }); } });
window.addEventListener("pagehide", () => { accountSidebar.select(null, false); clearTimeout(agent.activityTimer); void clientCache.flush(); });
document.addEventListener("visibilitychange", () => { if (document.hidden) void clientCache.flush(); });
document.addEventListener("resume", () => { scheduleThreadActivity(0); void recoverAgentSession({ probe: true }); });
window.addEventListener("online", () => { syncAccountSidebar(); scheduleThreadActivity(0); void recoverAgentSession({ probe: true }); });
window.addEventListener("offline", () => {
  closeAgentSocket();
  syncAccountSidebar();
  syncActiveTurnUi();
  clearTimeout(agent.reconnectTimer);
  clearTimeout(agent.heartbeatTimer);
  if (agent.connectionWanted) setAgentRuntimeState("网络已断开，恢复后将自动连接", "offline");
});

let conversationMeasureFrame = null;
function scheduleConversationMeasurements() {
  if (conversationMeasureFrame !== null) return;
  // Changing account notices and opening/closing the narrow details panel can
  // resize the scroller again. Write measurements outside ResizeObserver's
  // delivery phase so the resulting layout is observed on the next frame.
  conversationMeasureFrame = requestAnimationFrame(() => {
    conversationMeasureFrame = null;
    const card = $("#agentView .conversation-card"), scroll = traceScroller();
    const head = $("#agentView .conversation-head").getBoundingClientRect().bottom - card.getBoundingClientRect().top;
    const noticeHeight = $(".conversation-notices").getBoundingClientRect().height;
    const style = getComputedStyle(scroll);
    const values = {
      "--conversation-overlay-height": head + noticeHeight,
      "--conversation-table-width": Math.max(0, scroll.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight)),
      "--conversation-scrollbar-width": scroll.offsetWidth - scroll.clientWidth,
    };
    for (const [key, value] of Object.entries(values)) {
      if (card.style.getPropertyValue(key) !== `${value}px`) card.style.setProperty(key, `${value}px`);
    }
  });
}
const conversationOverlayObserver = new ResizeObserver(scheduleConversationMeasurements);
window.addEventListener("resize", scheduleConversationMeasurements);
conversationOverlayObserver.observe($("#agentView .conversation-head"));
conversationOverlayObserver.observe($("#conversationNotice"));
conversationOverlayObserver.observe($(".conversation-notices"));
const conversationWidthObserver = new ResizeObserver(scheduleConversationMeasurements);
conversationWidthObserver.observe(traceScroller());
traceScroller().addEventListener("scroll", scheduleOlderTranscriptLoad, { passive: true });
traceScroller().addEventListener("scroll", scheduleThreadRead, { passive: true });
window.addEventListener("focus", scheduleThreadRead);
window.addEventListener("blur", scheduleThreadRead);
document.addEventListener("visibilitychange", scheduleThreadRead);
$("#agentNewThread").addEventListener("click", () => { newAgentThread(); closeAgentThreadDrawerIfOverlaid(); });
$("#agentThreadList").addEventListener("click", (event) => {
  const project = event.target.closest("button[data-project-new]");
  if (project) {
    event.preventDefault();
    newAgentThread({ chosen: true, project: { key: project.dataset.projectNew, nodeId: project.dataset.projectNode, cwd: project.dataset.projectPath } });
    closeAgentThreadDrawerIfOverlaid();
    $("#conversationInput").focus();
    return;
  }
  const button = event.target.closest("button[data-thread-id]");
  if (button) {
    closeAgentThreadDrawerIfOverlaid();
    resumeAgentThread(button.dataset.threadId).catch((error) => setConversationNotice(error.message, "error"));
  }
});
$("#conversationTrace").addEventListener("click", (event) => {
  const dismiss = event.target.closest("[data-dismiss-diagnostic]");
  if (dismiss) {
    const diagnostic = agent.diagnostics.get(dismiss.dataset.dismissDiagnostic);
    if (diagnostic) diagnostic.dismissed = true;
    dismiss.closest("[data-diagnostic-key]").remove();
    return;
  }
  if (fileLinks.handleClick(event)) return;
  if (event.target.closest("button[data-load-older]")) {
    void loadOlderAgentTranscript();
  }
});
$("#conversationTrace").addEventListener("contextmenu", (event) => { fileLinks.handleContextMenu(event); });
$("#conversationTrace").addEventListener("pointerdown", (event) => { fileLinks.handlePointerDown(event); });
$("#sessionScan").addEventListener("click", () => scanLocalSessions().catch((error) => {
  $("#sessionScanState").textContent = `扫描失败：${error.message}`;
}));
$("#sessionSourceNode").addEventListener("change", () => {
  agent.sessionScanEpoch++;
  agent.sessionNodeId = null;
  agent.sessions = [];
  renderLocalSessions();
  $("#sessionScanState").textContent = "节点已切换，请重新扫描。";
});
for (const id of ["sessionSourceFilter", "sessionArchiveFilter", "sessionSearch"]) {
  $(`#${id}`).addEventListener("input", () => { agent.sessionVisibleLimit = 40; renderLocalSessions(); });
}
$("#sessionShowMore").addEventListener("click", () => { agent.sessionVisibleLimit += 40; renderLocalSessions(); });
$("#sessionImportCancel").addEventListener("click", () => agent.sessionImportController?.abort());
$("#localSessionList").addEventListener("click", (event) => {
  const button = event.target.closest("button[data-session-index]");
  if (button) importLocalSession(Number(button.dataset.sessionIndex), button).catch((error) => toast(error.message));
});
// A draft has no thread ID yet. Keep its choice scoped to the selected
// account/project until thread/start gives us the real ID.
const commandModes = new Map();
function commandModeKey() { return agent.threadId || "draft:" + conversationModelKey(); }
function commandMode() {
  if (conversationEngine() !== "codex") return null;
  const key = commandModeKey();
  if (commandModes.has(key)) return commandModes.get(key);
  try { if (agent.threadId && sessionStorage.getItem("mira.plan." + key)) return "plan"; } catch { /* optional storage */ }
  return null;
}
function setCommandMode(mode, key = commandModeKey()) {
  commandModes.set(key, mode);
  if (!key.startsWith("draft:")) {
    try {
      if (mode === "plan") sessionStorage.setItem("mira.plan." + key, "1");
      else sessionStorage.removeItem("mira.plan." + key);
    } catch { /* keep the in-memory choice */ }
  }
  syncCommandUi();
}

function composerCommands() {
  const engine = conversationEngine(), thread = currentAgentThread();
  let native = [];
  if (isNativeEngine(engine)) {
    const runtime = nativeRuntime(engine), node = selectedAccountNode();
    const same = thread && runtime.id === thread.threadId && thread.nodeAccountId === node?.nodeAccountId &&
      thread.runtimeNodeId === node?.nodeId && thread.cwd === $("#conversationCwd").value.trim();
    native = nativeCommands((same ? runtime.commandUpdate?.commands : null) ?? modelCatalogForConversation()?.commands);
  }
  return commandList({ engine, thread: agent.threadId, running: agent.activeTurns.has(agent.threadId),
    model: !$("#conversationModelSelect").disabled, effort: conversationEffortOptions().length,
    fast: conversationSupportsFast(), plan: commandMode() === "plan", native });
}

let skillLookup;
function composerSkills() {
  const key = conversationModelKey(), node = selectedAccountNode();
  if (!node || node.status !== "online") throw new Error("请选择在线的执行节点");
  if (skillLookup?.key === key && skillLookup.expires > Date.now()) return skillLookup.promise;
  const job = { key, expires: Date.now() + 30_000 };
  job.promise = readSkills(node.nodeId, node.nodeAccountId, $("#conversationCwd").value.trim()).then(skillCommands).catch(error => {
    if (skillLookup === job) skillLookup = null;
    throw error;
  });
  skillLookup = job;
  return job.promise;
}

const commandMenu = installCommandMenu({
  input: $("#conversationInput"), menu: $("#composerCommands"), commands: composerCommands, skills: composerSkills,
  enabled: () => !agent.sendPromise && !agent.threadActionPromise && !agent.forkPromise && !composerDraftLoading,
});
let commandUiKey;
function syncCommandUi() {
  const plan = $("#composerPlan");
  plan.hidden = commandMode() !== "plan";
  plan.disabled = agent.activeTurns.has(agent.threadId) || !!agent.sendPromise || !!agent.forkPromise || !!agent.threadActionPromise;
  if ($("#composerCommands").hidden) return;
  const key = JSON.stringify([agent.threadId, conversationModelKey(), plan.disabled, composerCommands()]);
  if (commandUiKey !== key) { commandUiKey = key; void commandMenu.refresh(); }
}
$("#composerPlan").addEventListener("click", () => { setCommandMode("default"); focusComposer(); });

function replaceCommandText(text) {
  const input = $("#conversationInput");
  commandMenu.hide();
  input.value = text;
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

// Local operations never enter the message/attachment submission pipeline.
function handleLocalCommand(command) {
  const { name, args, disabled } = command;
  if (disabled) throw new Error(disabled);
  if (command.native) return false;
  if (name === "compact" && isNativeEngine(conversationEngine())) return false;
  if (args && !["plan", "review", "model", "effort", "skills"].includes(name)) throw new Error("/" + name + " 不接受参数");
  if (name === "skills") {
    if (args) return false;
    focusComposer();
    replaceCommandText("/skills ");
    return true;
  }
  if (name === "review" || name === "compact") {
    if (agent.attachments.length || collaboration.pending) throw new Error("请先移除附件或取消模板，再执行此指令");
    return false;
  }
  if (name === "plan" && args) return false;
  if (name === "model" && args && !conversationModelDefinition(args)) throw new Error("当前账号没有这个模型");
  if (name === "effort" && args && !conversationEffortOptions().some(option => option.reasoningEffort === args)) throw new Error("当前模型不支持此思考强度");
  replaceCommandText("");
  switch (name) {
    case "new": openNewConversation(); break;
    case "fork": void forkConversation(agent.threadId).catch(error => setConversationNotice(error.message, "error")); break;
    case "status": void openConversationDetails(agent.threadId); break;
    case "fast": $("#conversationFast").click(); break;
    case "plan": case "default": setCommandMode(name); focusComposer(); break;
    case "model": case "effort": {
      if (args) {
        if (name === "model") chooseConversationModel(args);
        else agent.effortChoice = args;
        renderConversationModel();
      } else {
        const toggle = $("#conversationOptionsToggle");
        if (toggle.offsetWidth && toggle.getAttribute("aria-expanded") !== "true") toggle.click();
        const select = $(name === "model" ? "#conversationModelSelect" : "#conversationEffortSelect");
        select.focus({ preventScroll: true });
        select.click();
      }
      break;
    }
  }
  return true;
}

async function submitComposerMessage(text, attachments, progress, command) {
  if (isNativeEngine(conversationEngine())) return sendAgentMessage(text, attachments, progress);
  const action = command && codexAction(command);
  const mode = command?.name === "plan" ? "plan" : commandMode();
  const key = commandModeKey();
  let skill;
  if (command?.name === "skills") {
    const [name] = command.args.split(/\s+/, 1);
    const candidate = (await composerSkills()).find(item => item.name === name);
    if (!candidate) throw new Error("当前项目没有这个技能，输入 /skills 重新选择");
    skill = { type: "skill", name, path: candidate.path };
    text = "$" + command.args;
  }
  if (command?.name === "plan") text = command.args;
  try {
    await sendAgentMessage(text, attachments, progress, { action, mode, skill });
  } finally {
    // Even if the first turn fails, the thread may already own this draft.
    if (agent.threadId && key.startsWith("draft:") && commandModes.has(key)) {
      setCommandMode(commandModes.get(key), agent.threadId);
      commandModes.delete(key);
    }
  }
  if (command?.name === "plan") setCommandMode("plan");
}

$("#conversationForm").addEventListener("submit", async (event) => {
  event.preventDefault();
  if (!composerDraftKey || composerDraftLoading || agent.sendPromise || agent.forkPromise || agent.threadActionPromise) return;
  const submittedText = $("#conversationInput").value;
  if (conversationBatches.comparing) return;
  const text = collaboration.pending?.targets?.length && submittedText.trim() ? submittedText : submittedText.trim();
  const attachments = [...agent.attachments];
  if (!text && !attachments.length) return;
  setConversationNotice();
  if (submittedText === "/") { focusComposer(); void commandMenu.refresh(); return; }
  const command = submittedText.startsWith("/") ? parseCommand(submittedText, composerCommands()) : null;
  commandMenu.hide();
  try {
    if (command && handleLocalCommand(command)) return;
  } catch (error) {
    setConversationNotice(error.message, "error");
    return;
  }
  const progress = replyProgress.begin(agent.threadId, agent.turnId);
  agent.replySubmission = progress;
  renderReplyProgress();
  const sentNodeId = $("#agentRuntimeNode").value, sentAccount = $("#conversationAccount").value;
  const operation = submitComposerMessage(text, attachments, progress, command);
  agent.sendPromise = operation;
  syncConversationSendUi();
  try {
    await operation;
    rememberSendAccount(sentNodeId, sentAccount);
    if ($("#conversationInput").value === submittedText) {
      $("#conversationInput").value = "";
      agent.composerValue = "";
      resizeConversationInput();
    }
    agent.attachments = agent.attachments.filter((file) => !attachments.includes(file));
    renderComposerAttachments();
    saveComposerDraft();
    $("#conversationHint").textContent = "可粘贴或拖入图片与文件 · 上传支持取消";
  } catch (error) {
    replyProgress.finish(progress);
    renderReplyProgress();
    setConversationNotice(error.name === "AbortError" ? "已取消上传，未发送消息；附件仍保留。" : error.message, error.name === "AbortError" ? "" : "error");
    $("#conversationHint").textContent = "附件仍保留，可重试";
  } finally {
    if (agent.replySubmission === progress) agent.replySubmission = null;
    if (agent.sendPromise === operation) agent.sendPromise = null;
    syncConversationSendUi();
  }
});
$("#conversationInput").addEventListener("keydown", (event) => {
  composerShiftEnter = event.key === "Enter" && event.shiftKey;
  if (event.key === "Enter" && !event.shiftKey && !event.isComposing && event.keyCode !== 229) {
    event.preventDefault();
    if (!event.repeat && !agent.sendPromise && !agent.forkPromise && !agent.threadActionPromise && $("#agentRuntimeNode").value) $("#conversationForm").requestSubmit();
  }
});
// Some Android keyboards use beforeinput for the IME action instead of Enter.
let composerShiftEnter = false;
$("#conversationInput").addEventListener("keyup", () => { composerShiftEnter = false; });
$("#conversationInput").addEventListener("beforeinput", (event) => {
  if (!["insertParagraph", "insertLineBreak"].includes(event.inputType) || event.isComposing || composerShiftEnter) return;
  event.preventDefault();
  if (!commandMenu.accept() && !agent.sendPromise && !agent.forkPromise && !agent.threadActionPromise && $("#agentRuntimeNode").value) $("#conversationForm").requestSubmit();
});
$("#conversationInput").addEventListener("input", (event) => {
  resizeConversationInput();
  const value = event.currentTarget.value;
  if (value === agent.composerValue) return;
  agent.composerValue = value;
  saveComposerDraft();
  syncNewConversationSuggestions(true);
  const threadId = agent.threadId;
  if (!threadId || value.startsWith("/") || !value || agent.resumeRequestedThreadId === threadId) return;
  agent.resumeRequestedThreadId = threadId;
  void prepareEditedThread(threadId, agent.selectionEpoch);
});
$("#conversationAttach").addEventListener("click", () => $("#conversationFileInput").click());
$("#conversationOptionsToggle").addEventListener("click", (event) => {
  const toggle = event.currentTarget, open = toggle.getAttribute("aria-expanded") !== "true";
  toggle.setAttribute("aria-expanded", String(open));
  toggle.title = open ? "收起账号、模型与附件" : "展开账号、模型与附件";
  toggle.setAttribute("aria-label", toggle.title);
});
$("#conversationStatus").addEventListener("click", (event) => {
  setStatusDetails(event.currentTarget.getAttribute("aria-expanded") !== "true");
});
document.addEventListener("pointerdown", (event) => {
  if (!event.target.closest("#conversationStatus, #conversationStatusDetails")) setStatusDetails(false);
});
document.addEventListener("keydown", (event) => {
  if (event.key !== "Escape" || $("#conversationStatus").getAttribute("aria-expanded") !== "true") return;
  setStatusDetails(false);
  $("#conversationStatus").focus();
});
$("#conversationFileInput").addEventListener("change", (event) => {
  addComposerFiles(event.target.files ?? []);
  event.target.value = "";
});
$("#conversationAttachments").addEventListener("click", (event) => {
  if (event.target.closest("button[data-upload-cancel]")) {
    agent.uploadController?.abort();
    $("#conversationHint").textContent = "正在取消并清理当前上传…";
    return;
  }
  const button = event.target.closest("button[data-attachment-index]");
  if (!button || composerDraftLoading || agent.sendPromise) return;
  agent.attachments.splice(Number(button.dataset.attachmentIndex), 1);
  renderComposerAttachments();
  saveComposerDraft();
});
$("#conversationInput").addEventListener("paste", (event) => {
  const files = [...(event.clipboardData?.files ?? [])];
  if (!files.length) return;
  event.preventDefault();
  addComposerFiles(files);
});
$("#conversationDropZone").addEventListener("dragover", (event) => {
  if (!event.dataTransfer?.types.includes("Files")) return;
  event.preventDefault();
  event.currentTarget.classList.add("dragging");
});
$("#conversationDropZone").addEventListener("dragleave", (event) => event.currentTarget.classList.remove("dragging"));
$("#conversationDropZone").addEventListener("drop", (event) => {
  event.preventDefault();
  event.currentTarget.classList.remove("dragging");
  addComposerFiles(event.dataTransfer?.files ?? []);
});
function closeNodeFileDialog() {
  nodeFileReader?.rememberPosition();
  $("#nodeFileDialog").close();
}
$("#nodeFileClose").addEventListener("click", closeNodeFileDialog);
let nodeFileBackdropPointer = null;
function isNodeFileBackdrop(event) {
  const dialog = $("#nodeFileDialog");
  const bounds = dialog.getBoundingClientRect();
  return event.target === dialog && (event.clientX < bounds.left || event.clientX > bounds.right ||
    event.clientY < bounds.top || event.clientY > bounds.bottom);
}
$("#nodeFileDialog").addEventListener("pointerdown", (event) => {
  nodeFileBackdropPointer = event.isPrimary && event.button === 0 && isNodeFileBackdrop(event) ? event.pointerId : null;
});
$("#nodeFileDialog").addEventListener("pointercancel", () => { nodeFileBackdropPointer = null; });
$("#nodeFileDialog").addEventListener("click", (event) => {
  if (nodeFileBackdropPointer !== null && (event.pointerId === undefined || nodeFileBackdropPointer === event.pointerId) && isNodeFileBackdrop(event)) {
    closeNodeFileDialog();
  }
  nodeFileBackdropPointer = null;
});
$("#nodeFileDialog").addEventListener("close", () => {
  // A close event can arrive after the dock has already been reopened.
  if ($("#nodeFileDialog").open) return;
  nodeFileBackdropPointer = null; resetNodeFileDialog();
  if (nodeFileReturnFocus?.isConnected) nodeFileReturnFocus.focus({ preventScroll: true });
  nodeFileReturnFocus = null;
});
document.addEventListener("keydown", event => {
  if (event.key === "Escape" && $("#nodeFileDialog").open && $("#nodeFileDialog").classList.contains("file-dock")) {
    if ($("#nodeFileDialog").querySelector('.mp-root:is([data-screen="web"], [data-screen="full"], [data-lights-off="true"]), .mp-contextmenu.is-open, .mp-dialog:not([hidden])')) return;
    event.preventDefault(); closeNodeFileDialog();
  }
});
$("#agentInterrupt").addEventListener("click", async () => {
  const threadId = agent.threadId;
  const turnId = agent.turnId;
  const key = JSON.stringify([threadId, turnId]);
  if (!threadId || !turnId || agent.interruptRequests.has(key)) return;
  agent.interruptRequests.add(key);
  syncConversationSendUi();
  try {
    const thread = await readConversation(threadId);
    if (isNativeEngine(thread.engine)) { await nativeRuntime(thread.engine).call(`sessions/${thread.sessionId}/interrupt`, { expectedTurnId: agent.activeTurns.get(threadId) }); await loadClaudeTranscript(threadId, { poll: true }); }
    else await interruptThread({ threadId, turnId, nodeId: thread.runtimeNodeId, nodeAccountId: thread.nodeAccountId });
    void refreshThreadActivity();
  }
  catch (error) { toast(error.message); }
  finally { agent.interruptRequests.delete(key); syncConversationSendUi(); }
});

$("#conversationMenuToggle").addEventListener("click", (event) => openThreadMenu(agent.threadId, event.currentTarget));
installThreadListMenu();
$("#threadOptionsMenu").addEventListener("keydown", (event) => {
  const items = [...event.currentTarget.querySelectorAll('[role="menuitem"]:not(:disabled)')].filter(item => item.getClientRects().length);
  const index = items.indexOf(document.activeElement);
  const next = { ArrowDown: (index + 1) % items.length, ArrowUp: (index + items.length - 1) % items.length, Home: 0, End: items.length - 1 }[event.key];
  if (next !== undefined) { event.preventDefault(); items[next].focus(); }
});
$("#threadFork").addEventListener("click", forkThreadFromMenu);
$("#threadRename").addEventListener("click", () => editThreadTitle().catch((error) => toast(error.message)));
$("#threadRegenerateTitle").addEventListener("click", () => {
  const threadId = agent.menuThreadId;
  $("#threadOptionsMenu").hidePopover();
  void regenerateThreadTitle(threadId);
});
$("#threadCancelTitle").addEventListener("click", async () => {
  const threadId = agent.menuThreadId;
  const job = agent.titleJobs.get(threadId);
  $("#threadOptionsMenu").hidePopover();
  if (job) return job.controller.abort();
  if (engineOf(threadId) !== "antigravity") return;
  try {
    const summary = await api(`/v1/antigravity/sessions/${encodeURIComponent(threadId)}`, {
      method: "PATCH", body: JSON.stringify({ cancelAutoTitle: true }),
    });
    acceptClaudeSummary(summary);
    renderAgentThreads();
  } catch (error) { toast(error.message); }
});
$("#threadExport").addEventListener("click", openThreadExport);
$("#threadExportCancel").addEventListener("click", () => $("#threadExportDialog").close());
$("#threadExportDialog").addEventListener("close", () => { agent.exportJob?.controller?.abort(); agent.exportJob = null; });
$("#threadExportForm").addEventListener("submit", async (event) => {
  event.preventDefault();
  const job = agent.exportJob;
  if (!job || job.controller) return;
  job.controller = new AbortController();
  $("#threadExportConfirm").disabled = true;
  $("#threadExportTools").disabled = true;
  try {
    await exportThread(job.threadId, $("#threadExportTools").checked, job.controller.signal);
    if (agent.exportJob === job) { $("#threadExportDialog").close(); toast("对话已导出"); }
  } catch (error) {
    if (agent.exportJob !== job || job.controller.signal.aborted) return;
    setThreadExportStatus(`导出失败：${error.message}`, true);
    job.controller = null;
    $("#threadExportConfirm").disabled = false;
    $("#threadExportTools").disabled = false;
  }
});
$("#threadCopyId").addEventListener("click", async () => {
  try { await navigator.clipboard.writeText(agent.menuThreadId); $("#threadOptionsMenu").hidePopover(); toast("已复制对话 ID"); }
  catch { toast("复制失败，请允许剪贴板访问后重试。"); }
});
$("#threadOpenWindow").addEventListener("click", (event) => { openThreadWindow(event, event.currentTarget); $("#threadOptionsMenu").hidePopover(); });
$("#threadRenameCancel").addEventListener("click", () => $("#threadRenameDialog").close());
const threadMetadataChannel = typeof BroadcastChannel === "function" ? new BroadcastChannel("mira.thread.metadata") : null;
threadMetadataChannel?.addEventListener("message", (event) => {
  if (event.data?.action === "delete") removeThreadFromWindow(event.data.threadId, true);
  else if (["archive", "restore"].includes(event.data?.action)) {
    agent.pendingThreadSummaries.delete(event.data.threadId);
    const thread = agent.threads.find(thread => thread.threadId === event.data.threadId);
    if (thread) thread.archived = event.data.action === "archive";
  }
  if (["agentView", "runtimeView"].includes(document.body.dataset.view)) void loadAgentThreads().catch(() => {});
});
$("#threadArchive").addEventListener("click", archiveThreadFromMenu);
$("#threadDelete").addEventListener("click", () => showDeleteThreadDialog().catch(error => toast(error.message)));
$("#agentArchiveToggle").addEventListener("click", () => {
  agent.showArchived = !agent.showArchived;
  $("#agentArchiveToggle").setAttribute("aria-pressed", String(agent.showArchived));
  $("#agentArchiveToggle").setAttribute("aria-checked", String(agent.showArchived));
  $("#agentArchiveLabel").textContent = agent.showArchived ? "返回对话列表" : "归档对话";
  void loadAgentThreads().catch(error => toast(error.message));
});
$("#threadDeleteCancel").addEventListener("click", () => $("#threadDeleteDialog").close());
$("#threadDeleteForm").addEventListener("submit", async event => {
  event.preventDefault();
  const thread = agent.deleteTarget;
  if (!thread || agent.threadActionPromise || agent.sendPromise || agent.forkPromise) return;
  if (agent.activeTurns.has(thread.threadId)) { $("#threadDeleteError").textContent = "请先停止此对话的运行，再删除。"; return; }
  const operation = (async () => {
    await api(`/v1/codex/threads/${encodeURIComponent(thread.threadId)}?storeId=personal`, {
      method: "DELETE", body: JSON.stringify({ generation: thread.generation, itemCount: thread.itemCount, operationId: thread.operationId }),
    });
    removeThreadFromWindow(thread.threadId, true);
    threadMetadataChannel?.postMessage({ threadId: thread.threadId, action: "delete" });
    $("#threadDeleteDialog").close();
    toast("对话已删除");
  })();
  agent.threadActionPromise = operation; syncConversationSendUi();
  $("#threadDeleteConfirm").disabled = true;
  $("#threadDeleteConfirm").textContent = "正在删除…";
  try { await operation; } catch (error) { $("#threadDeleteError").textContent = error.message; }
  finally {
    agent.threadActionPromise = null; syncConversationSendUi();
    $("#threadDeleteConfirm").disabled = false; $("#threadDeleteConfirm").textContent = "永久删除";
  }
});
$("#threadRenameForm").addEventListener("submit", async (event) => {
  event.preventDefault();
  const rename = agent.rename;
  const save = $("#threadRenameSave");
  if (!rename || save.disabled) return;
  const name = $("#threadRenameInput").value.trim();
  if (rename.name !== name) { rename.name = name; rename.operationId = crypto.randomUUID(); }
  save.disabled = true;
  $("#threadRenameError").textContent = "";
  try {
    const thread = isNativeEngine(rename.engine) ? await (async () => {
      await api(`/v1/${rename.engine}/sessions/${rename.threadId}`, { method: "PATCH", body: JSON.stringify({ title: name }) });
      return readConversation(rename.threadId);
    })() : await api(`/v1/codex/threads/${encodeURIComponent(rename.threadId)}?storeId=personal`, {
      method: "PATCH", body: JSON.stringify({ name, expectedName: rename.expectedName, generation: rename.generation, operationId: rename.operationId }),
    });
    agent.threads = agent.threads.map((value) => value.threadId === thread.threadId ? { ...value, ...thread, listRoot: value.listRoot } : value);
    if (agent.threadId === thread.threadId) setConversationTitle(thread.title);
    renderAgentThreads();
    threadMetadataChannel?.postMessage({ threadId: thread.threadId });
    $("#threadRenameDialog").close();
    toast("标题已保存");
  } catch (error) { $("#threadRenameError").textContent = error.message; }
  finally { save.disabled = false; }
});
$("#agentNewProject").addEventListener("click", () => showProjectDialog().catch((error) => toast(error.message)));
$("#agentNewConversation").addEventListener("click", openNewConversation);
$("#projectCancel").addEventListener("click", () => $("#projectDialog").close());
$("#projectNode").addEventListener("change", () => { $("#projectPath").value = dashboardNodes.get($("#projectNode").value)?.desiredAppServer?.defaultCwd || ""; });
$("#projectForm").addEventListener("submit", (event) => {
  event.preventDefault();
  if (agent.sendPromise) return;
  const nodeId = $("#projectNode").value;
  const cwd = $("#projectPath").value.trim();
  const windows = dashboardNodes.get(nodeId)?.platform === "windows";
  if (!nodeId || !(windows ? /^(?:[a-z]:[\\/]|\\\\[^\\]+\\[^\\]+)/i.test(cwd) : cwd.startsWith("/"))) {
    $("#projectError").textContent = "请选择运行机器，并填写该机器上的绝对路径。";
    return;
  }
  newAgentThread({ chosen: true, project: projectForThread({ runtimeNodeId: nodeId, cwd }) });
  $("#projectDialog").close();
  closeAgentThreadDrawerIfOverlaid();
  $("#conversationInput").focus();
});

$("#refreshButton").addEventListener("click", () => loadDashboard().then(() => toast("状态已刷新")).catch((error) => toast(error.message)));
$("#showRevoked").addEventListener("change", () => loadDashboard().catch((error) => toast(error.message)));
$("#nodeMetadataCancel").addEventListener("click", () => { $("#nodeMetadataDialog").close(); nodeMetadataTarget = null; });
$("#nodeMetadataForm").addEventListener("submit", async event => {
  event.preventDefault();
  const save = $("#nodeMetadataSave");
  if (!nodeMetadataTarget || save.disabled) return;
  save.disabled = true;
  $("#nodeMetadataError").textContent = "";
  try {
    const value = nodeMetadataFormValue();
    await api(`/v1/admin/nodes/${encodeURIComponent(nodeMetadataTarget.nodeId)}/metadata`, {
      method: "PUT", body: JSON.stringify(value),
    });
    $("#nodeMetadataDialog").close();
    nodeMetadataTarget = null;
    await loadDashboard();
    toast("设备名称与标签已保存");
  } catch (error) {
    $("#nodeMetadataError").textContent = error.message;
  } finally {
    save.disabled = false;
  }
});
$("#workspaceBack").addEventListener("click", () => leaveWorkspace().catch((error) => toast(error.message)));
$("#claudeCacheForm").addEventListener("submit", event => { event.preventDefault(); void loadClaudeCacheSettings(true); });
$("#claudeCacheRefresh").addEventListener("click", () => { void loadClaudeCacheSettings(); });
$("#antigravityCacheForm")?.addEventListener("submit", event => { event.preventDefault(); void loadAntigravityCacheSettings(true); });
$("#antigravityCacheRefresh")?.addEventListener("click", () => { void loadAntigravityCacheSettings(); });
$("#workspaceRefresh").addEventListener("click", () => refreshWorkspace().then(() => toast("节点已刷新")).catch((error) => toast(error.message)));
$("#previewClose").addEventListener("click", clearPreview);

$("#fileRootSelect").addEventListener("change", (event) => {
  workspace.currentRoot = workspace.roots[Number(event.target.value)];
  workspace.currentPath = workspace.currentRoot?.configured;
  if (workspace.currentPath) loadDirectory(workspace.currentPath);
});
$("#fileRefresh").addEventListener("click", () => {
  if (workspace.currentPath) loadDirectory(workspace.currentPath);
  else loadFileRoots(true).catch((error) => toast(error.message));
});
$("#fileGallery").addEventListener("click", () => {
  if (workspace.currentPath) previewMedia(workspace.currentPath);
});
$("#fileBreadcrumbs").addEventListener("click", (event) => {
  const button = event.target.closest("button[data-path]");
  if (button) loadDirectory(button.dataset.path);
});
$("#fileList").addEventListener("click", (event) => {
  const button = event.target.closest("button[data-path]");
  if (!button) return;
  clearTimeout(workspace.folderClick);
  // Keep the row in place until a possible second mouse click. Keyboard
  // and touch navigation have a separate current-directory gallery button.
  if (button.dataset.type === "directory" && capabilityEnabled(workspace.node, "filePreviewV1") && event.detail && event.pointerType !== "touch") {
    if (event.detail === 1) workspace.folderClick = setTimeout(() => loadDirectory(button.dataset.path), 350);
    return;
  }
  void inspectFile(button.dataset.path, button.dataset.type);
});
$("#fileList").addEventListener("dblclick", (event) => {
  const folder = event.target.closest('button[data-type="directory"]');
  if (folder && capabilityEnabled(workspace.node, "filePreviewV1")) previewMedia(folder.dataset.path);
});

$("#shellConnect").addEventListener("click", () => connectShell().catch((error) => {
  setShellConnected(false, `连接失败：${error.message}`);
  toast(error.message);
}));
$("#shellDisconnect").addEventListener("click", () => disconnectShell());
$("#shellInterrupt").addEventListener("click", () => enqueuePTYInput("\u0003", { immediate: true }));
$("#shellClear").addEventListener("click", () => {
  const terminal = ensureTerminal();
  terminal.clear();
  terminal.write("\x1b[2J\x1b[H");
  if (workspace.sessionId) void enqueuePTYInput("\u000c", { immediate: true });
  terminal.focus();
});

$("#debugToolList").addEventListener("click", (event) => {
  const button = event.target.closest("button[data-debug-tool]");
  if (button) selectDynamicTool(button.dataset.debugTool);
});
$("#debugActions").addEventListener("click", (event) => {
  const button = event.target.closest("button[data-debug-action]");
  if (button && workspace.selectedDynamicTool) selectDynamicTool(workspace.selectedDynamicTool.name, button.dataset.debugAction);
});
$("#debugPresetFields").addEventListener("input", syncDebugJsonFromPresetFields);
$("#debugPresetFields").addEventListener("change", syncDebugJsonFromPresetFields);
$("#debugArguments").addEventListener("input", () => {
  const tool = workspace.selectedDynamicTool;
  if (!tool) return;
  const action = selectedDebugAction(tool);
  for (const button of document.querySelectorAll("[data-debug-action]")) button.classList.toggle("active", button.dataset.debugAction === action);
});
$("#debugForm").addEventListener("submit", async (event) => {
  event.preventDefault();
  const tool = workspace.selectedDynamicTool;
  if (!tool) return;
  const button = $("#debugRun");
  const output = $("#debugResult");
  const meta = $("#debugResultMeta");
  const image = $("#debugResultImage");
  let arguments_;
  try {
    arguments_ = $("#debugAdvanced").open ? JSON.parse($("#debugArguments").value) : debugArgumentsFromPresetFields();
    if (!arguments_ || typeof arguments_ !== "object" || Array.isArray(arguments_)) throw new Error("arguments 必须是 JSON object");
  } catch (error) {
    meta.textContent = "参数错误";
    meta.className = "debug-result-meta result-fail";
    output.textContent = error.message;
    return;
  }
  const timeoutMs = Number($("#debugTimeout").value);
  button.disabled = true;
  image.classList.add("hidden");
  image.removeAttribute("src");
  meta.textContent = "调用中…";
  meta.className = "debug-result-meta";
  output.textContent = `${workspace.dynamicNamespace?.name ?? "home_nodes"}.${tool.name} 正在所选节点上执行…`;
  const startedAt = performance.now();
  try {
    const result = await callDynamicTool(tool.name, arguments_, timeoutMs);
    renderDebugResult(result, tool.name, arguments_, performance.now() - startedAt);
  } catch (error) {
    meta.textContent = `失败 · ${Math.round(performance.now() - startedAt)} ms · ${error.code ?? `HTTP ${error.status ?? "—"}`}`;
    meta.className = "debug-result-meta result-fail";
    output.textContent = JSON.stringify({ error: error.message, code: error.code ?? null, status: error.status ?? null }, null, 2);
  } finally {
    button.disabled = false;
  }
});

document.addEventListener("click", (event) => {
  const tab = event.target.closest("button[data-workspace-tab]");
  if (tab) {
    activateWorkspaceTab(tab.dataset.workspaceTab);
    return;
  }
  const button = event.target.closest("button[data-action]");
  if (!button) return;
  button.disabled = true;
  let task;
  if (button.dataset.action === "revoke") task = revoke(button.dataset.id);
  else if (button.dataset.action === "metadata") task = Promise.resolve().then(() => showNodeMetadataDialog(button.dataset.id));
  else if (button.dataset.action === "workspace") task = openWorkspace(button.dataset.id);
  else if (button.dataset.action === "refresh-models") task = refreshNodeModels(button.dataset.id);
  else if (button.dataset.action === "accounts") task = navigateGlobal("nodes").then(() => codexAccounts.focusNode(button.dataset.id));
  else task = decide(button.dataset.id, button.dataset.action);
  task.catch((error) => toast(error.message)).finally(() => { button.disabled = false; });
});

function showStartupError(error) {
  if (isAdminSessionExpired(error)) {
    csrfToken = null;
    show("loginView");
    return;
  }
  $("#healthDot").classList.remove("ok");
  $("#healthDot").classList.add("bad");
  const denied = error.status === 403;
  $("#healthText").textContent = denied ? "请求权限不足" : "暂时无法加载控制台";
  $("#connectionError").textContent = denied
    ? "请求未通过权限校验，请重试。"
    : "暂时无法连接或加载 Mira，请检查网络后重试。";
  show("connectionView");
}

async function bootstrap() {
  $("#retryConnectionButton").disabled = true;
  $("#healthDot").classList.remove("ok", "bad");
  $("#healthText").textContent = "正在连接 Server";
  // The session check does not depend on health; start both at once.
  const sessionRequest = api("/v1/admin/session");
  sessionRequest.catch(() => {});
  try {
    const health = await api("/healthz");
    clientCache.setVersion(health.version);
    $("#healthDot").classList.add("ok");
    $("#healthText").textContent = `Server ${health.version ?? ""} 在线 · PostgreSQL`;
    const origin = window.location.origin;
    const releaseVersion = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(health.version ?? "") ? health.version : "";
    const linuxVersionArgument = releaseVersion ? ` --version '${releaseVersion}'` : "";
    const windowsVersionArgument = releaseVersion ? ` -Version '${releaseVersion}'` : "";
    $("#installServer").textContent = origin;
    $("#installLinux").textContent = `curl -fsSL https://raw.githubusercontent.com/ssine/mira/main/scripts/install.sh | sh -s -- --role node --server '${origin}'${linuxVersionArgument}`;
    $("#installWindows").textContent = `powershell.exe -NoProfile -ExecutionPolicy Bypass -Command "& ([scriptblock]::Create((irm 'https://raw.githubusercontent.com/ssine/mira/main/scripts/install.ps1'))) -Role node -Server '${origin}'${windowsVersionArgument}"`;
    if (releaseVersion) {
      $("#installAndroid").href = `https://github.com/ssine/mira/releases/download/v${releaseVersion}/mira_${releaseVersion}_android_arm64.apk`;
    }
    if (!health.adminConfigured) { show("setupView"); return; }
    const session = await sessionRequest;
    await acceptAdminSession(session.csrfToken);
    await restoreBrowserRoute();
  } catch (error) {
    showStartupError(error);
  } finally {
    $("#retryConnectionButton").disabled = false;
  }
}

$("#retryConnectionButton").addEventListener("click", () => void bootstrap());
routes.addEventListener("recovered", () => {
  if (document.body.dataset.view === "connectionView" && !$("#retryConnectionButton").disabled &&
      routes.times.some(Number.isFinite)) void bootstrap();
});

for (const button of document.querySelectorAll("[data-copy-install]")) {
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText($("#" + button.dataset.copyInstall).textContent);
      toast("安装命令已复制");
    } catch { toast("浏览器未允许复制，请选中命令手动复制"); }
  });
}

bots = installBots({
  api, toast,
  nodes: () => refreshAgentNodes({ maxAgeMs: 15_000 }),
  threads: () => agent.threads,
  file: (nodeId, path) => openNodeFile(path, null, { nodeId }),
  thread: id => { closeAgentThreadDrawerIfOverlaid(); return resumeAgentThread(id).catch(error => toast(error.message)); },
  navigate: (route, replace) => {
    if (agent.sendPromise || agent.forkPromise || agent.threadActionPromise) { toast("请等待当前操作完成"); return; }
    writeBrowserRoute(route.view, null, { route, replace });
    void restoreBrowserRoute().catch(error => toast(error.message));
  },
});

function openNotificationConversation(target) {
  if (agent.sendPromise || agent.forkPromise || agent.threadActionPromise || composerDraftLoading || document.querySelector("dialog[open]")) return false;
  // Capture text and attachments before the existing SPA route changes editors.
  // Failed IndexedDB writes stay in ComposerDrafts.pending in this same window.
  saveComposerDraft();
  if (!target.startsWith("/?")) {
    const url = new URL(target, location.origin);
    if (url.origin !== location.origin) return false;
    if (url.pathname !== "/") { location.assign(url.href); return true; }
    if (url.href === location.href) return true;
  }
  window.history.pushState(null, "", target);
  rememberAppRoute();
  agent.selectionEpoch++;
  closeClaudeLive();
  if (csrfToken) void restoreBrowserRoute().catch((error) => setConversationNotice(error.message, "error"));
  return true;
}

syncThemeControl();
initializeRouteControls();
initializePwa({ openNotification: openNotificationConversation });
completionNotifications = createCompletionNotifications(api, toast);
void bootstrap();
