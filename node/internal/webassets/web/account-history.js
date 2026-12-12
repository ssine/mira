import { miraFetch } from "./endpoint-router.js";
import { googleWindowLabel } from "./account-quota.js";

const ns = "http://www.w3.org/2000/svg";
const rangeStorageKey = "mira.accountHistory.range";
const supportedRanges = new Set(["24h", "7d", "30d"]);
const percent = value => `${Number(value.toFixed(1))}%`;
const timeLabel = value => new Date(value).toLocaleString("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false });

export function quotaSegments(points) {
  // Missing samples mean that no change was observed. Keep the last known
  // value until the next real sample, where the step path changes vertically.
  const samples = points.filter(point => Number.isFinite(point.remaining));
  return samples.length ? [samples] : [];
}

export function quotaFlatTailTarget(points, to, idleIntervalMs) {
  if (!Array.isArray(points) || !points.length || !Number.isFinite(to)) return null;
  const last = points[points.length - 1];
  if (!Number.isFinite(last?.at) || !Number.isFinite(last?.remaining) || to <= last.at) return null;
  const maxHold = (Number.isFinite(idleIntervalMs) && idleIntervalMs > 0 ? idleIntervalMs : 5 * 60_000) + 5 * 60_000;
  return to - last.at <= maxHold ? to : null;
}

const hourMs = 3600_000;
const weekMs = 7 * 24 * hourMs;
const referencePeriods = new Map([
  ["weekly", { duration: weekMs, label: "7 天" }],
  ["5h", { duration: 5 * hourMs, label: "5 小时" }],
]);

// Each observed refill starts a new budget, even when an extra reset leaves
// resetsAt unchanged. Missing samples alone never imply a refill.
function weeklyQuotaCycles(points) {
  const cycles = [];
  let previous, cycle;
  for (const point of points) {
    if (!Number.isFinite(point.at) || !Number.isFinite(point.remaining)) continue;
    const inferred = Number.isFinite(point.resetsAt) ? point.resetsAt - weekMs : null;
    const refill = previous && point.remaining > previous.remaining;
    // resetsAt is an estimate: it jitters by seconds and may advance on every
    // sample while the quota stays full. A changed timestamp is not a refill.
    // Use it alone only when the previous deadline was actually crossed and a
    // new cycle starts inside this sampling gap (e.g. a missed weekly reset).
    const crossedWindow = previous && Number.isFinite(previous.resetsAt) &&
      Number.isFinite(inferred) && previous.at < previous.resetsAt &&
      point.at >= previous.resetsAt && inferred > previous.at && inferred <= point.at &&
      !(previous.remaining === 100 && point.remaining === 100);
    if (!previous || refill || crossedWindow) {
      // Prefer an observed refill over a deadline that may still describe the
      // old weekly window. A boundary inside the sampling gap is more precise.
      let start = inferred;
      if (previous) {
        start = inferred > previous.at && inferred <= point.at ? inferred : point.at;
      } else if (point.remaining === 100) {
        start = point.at;
      }
      cycle = null;
      if (Number.isFinite(start) && start <= point.at) {
        cycle = { start, end: start + weekMs };
        cycles.push(cycle);
      }
    } else if (!cycle && (point.remaining === 100 || (Number.isFinite(inferred) && inferred <= point.at))) {
      const start = point.remaining === 100 ? point.at : inferred;
      cycle = { start, end: start + weekMs };
      cycles.push(cycle);
    }
    previous = point;
  }
  return cycles;
}

// Google's reset deadline stays fixed while a window is in use, even when the
// remaining fraction rises slightly. While full, the deadline can slide forward
// on every sample until the next use fixes the actual start of the window.
function googleQuotaCycles(points, duration) {
  const cycles = [];
  let cycle, previous;
  for (const { at, remaining, resetsAt } of points) {
    if (!Number.isFinite(at) || !Number.isFinite(remaining)) continue;
    const full = remaining === 100;
    const refill = full && previous !== undefined && previous < 100;
    const stillFull = full && previous === 100;
    previous = remaining;
    const inferred = resetsAt - duration;
    const hasDeadline = Number.isFinite(resetsAt) && inferred <= at && at < resetsAt;
    if ((cycle && stillFull) || (!hasDeadline && !refill)) continue;
    const start = hasDeadline ? inferred : at;
    if (cycle && at < cycle.end && !(refill && start > cycle.start)) {
      if (cycle.startedFull && !full) {
        cycle.start = start;
        cycle.end = resetsAt;
        cycle.startedFull = false;
      }
      continue;
    }
    cycle = { start, end: start + duration, startedFull: full };
    cycles.push(cycle);
  }
  return cycles;
}

export function quotaReferences(points, from, to, googleWindow) {
  const period = referencePeriods.get(googleWindow === undefined ? "weekly" : googleWindow);
  if (!period) return [];
  const cycles = googleWindow === undefined ? weeklyQuotaCycles(points) : googleQuotaCycles(points, period.duration);
  return cycles.flatMap(({ start, end }, index) => {
    const left = Math.max(from, start), right = Math.min(to, end, cycles[index + 1]?.start ?? Infinity);
    return right > left ? [{
      from: left, to: right,
      remainingFrom: 100 * (1 - (left - start) / period.duration),
      remainingTo: 100 * (1 - (right - start) / period.duration),
    }] : [];
  });
}

export class AccountHistory {
  constructor(root) {
    this.root = root;
    const rangeSelect = root.querySelector("select");
    let savedRange;
    try { savedRange = localStorage.getItem(rangeStorageKey); } catch { /* optional preference */ }
    this.range = supportedRanges.has(savedRange) ? savedRange : rangeSelect.value;
    rangeSelect.value = this.range;
    this.cache = new Map();
    rangeSelect.addEventListener("change", event => {
      this.range = event.target.value;
      try { localStorage.setItem(rangeStorageKey, this.range); } catch { /* optional preference */ }
      this.select(this.node, this.account, true, true);
    });
    this.windowSelect = root.querySelector("[data-history-window]");
    this.windowSelect?.addEventListener("change", () => {
      this.windowID = this.windowSelect.value;
      this.select(this.node, this.account, true);
    });
    this.svg = root.querySelector("svg");
    this.svg.addEventListener("pointermove", event => {
      const rect = this.svg.getBoundingClientRect();
      this.inspect((event.clientX - rect.left) / rect.width * 600);
    });
    this.svg.addEventListener("pointerdown", event => {
      const rect = this.svg.getBoundingClientRect();
      this.inspect((event.clientX - rect.left) / rect.width * 600);
    });
    this.svg.addEventListener("pointerleave", event => {
      if (event.pointerType !== "touch") this.hidePoint();
    });
    this.svg.addEventListener("focus", () => {
      if (this.valid?.length) this.showPoint(this.valid[this.pointIndex ?? this.valid.length - 1]);
    });
    this.svg.addEventListener("blur", () => this.hidePoint());
    this.svg.addEventListener("keydown", event => {
      if (event.key === "Escape") this.hidePoint();
      if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key) || !this.valid?.length) return;
      event.preventDefault();
      this.pointIndex = event.key === "Home" ? 0 : event.key === "End" ? this.valid.length - 1 :
        Math.max(0, Math.min(this.valid.length - 1, (this.pointIndex ?? this.valid.length - 1) + (event.key === "ArrowLeft" ? -1 : 1)));
      this.showPoint(this.valid[this.pointIndex]);
    });
  }

  clear() {
    this.controller?.abort(); this.controller = null;
    this.key = this.node = this.account = this.data = null;
    this.cache.clear(); this.render();
  }

  select(node, account, active, refresh = false) {
    if (this.node?.nodeAccountId !== node?.nodeAccountId || this.node?.accountRevision !== node?.accountRevision) {
      this.windowID = "gemini-weekly";
      this.windowLabels = {};
    }
    this.node = node; this.account = account;
    const key = active && node?.nodeId ? this.historyKey(node, account) : null;
    if (this.key !== key) {
      this.controller?.abort(); this.controller = null; this.key = key;
      this.data = this.cache.get(key)?.data ?? null;
      this.message = "";
      this.render();
    }
    if (!key || this.controller || (!refresh && (this.cache.get(key)?.expiresAt ?? 0) > Date.now())) return;
    void this.load(key);
  }

  historyKey(node, account, range = this.range) {
    return JSON.stringify([node.engine ?? "codex", node.nodeId, node.nodeAccountId, node.accountRevision, node.reportedAppServer?.codexHome,
      node.reportedAppServer?.codexPath, account?.type, account?.email, range, node.engine === "antigravity" ? this.windowID : null]);
  }

  async load(key) {
    const controller = new AbortController();
    this.controller = controller;
    const timer = setTimeout(() => controller.abort(), this.timeoutMs ?? 15_000);
    try {
      const response = await miraFetch(this.historyURL(), { signal: controller.signal });
      if (!response.ok) throw new Error("history unavailable");
      const data = await response.json();
      if (this.key !== key || this.controller !== controller) return;
      this.data = data; this.message = "";
      this.cache.set(key, { data, expiresAt: Date.now() + this.cacheLifetime(data) });
      if (this.cache.size > 24) this.cache.delete(this.cache.keys().next().value);
    } catch {
      if (this.key !== key || this.controller !== controller) return;
      this.message = "历史记录暂不可用";
      this.cache.set(key, { data: this.data, expiresAt: Date.now() + 30_000 });
    } finally {
      clearTimeout(timer);
      if (this.controller === controller) { this.controller = null; this.render(); }
    }
  }

  historyURL() {
    if (this.node.engine === "antigravity") return `/v1/antigravity/accounts/${encodeURIComponent(this.node.nodeAccountId)}/usage-history?range=${this.range}&window=${encodeURIComponent(this.windowID)}`;
    // Claude.ai subscriptions are sampled by Mira Server from the account's plan usage.
    if (this.node.engine === "claude") return `/v1/claude/accounts/${encodeURIComponent(this.node.nodeAccountId)}/usage-history?range=${this.range}`;
    return `/v1/nodes/${encodeURIComponent(this.node.nodeId)}/${this.node.nodeAccountId ? `codex-accounts/${encodeURIComponent(this.node.nodeAccountId)}/quota-history` : "account-history"}?range=${this.range}`;
  }

  cacheLifetime(data) {
    return data.points?.some(point => Number.isFinite(point.remaining) || Number.isFinite(point.amount)) ? 5 * 60_000 : 30_000;
  }

  render() {
    const data = this.data;
    const google = this.node?.engine === "antigravity";
    if (this.windowSelect) {
      if (google && data?.windows) Object.assign(this.windowLabels, data.windows);
      this.windowSelect.hidden = !google || !Object.keys(this.windowLabels ?? {}).length;
      if (!this.windowSelect.hidden) {
        this.windowSelect.replaceChildren(...Object.entries(this.windowLabels).map(([id, value]) =>
          new Option(googleWindowLabel(value.group, value.window, value.name), id)));
        this.windowSelect.value = this.windowID;
      }
    }
    const sameAccount = google || this.node?.engine === "claude" || this.account?.type === "chatgpt" && this.account.email === data?.account?.email;
    // An offline Node can still show its last recorded account, explicitly named.
    const offline = this.node?.status === "offline" && !this.account;
    const points = (sameAccount || offline) && Array.isArray(data?.points) ? data.points : [];
    const segments = quotaSegments(points);
    this.valid = segments.flat(); this.pointIndex = null;
    this.svg.replaceChildren();
    this.marker = this.tooltip = null;
    this.svg.setAttribute("aria-label", `额度历史，${this.valid.length} 次采样。左右方向键查看采样点。`);
    const empty = this.root.querySelector("[data-history-empty]");
    empty.hidden = this.valid.length > 0;
    empty.textContent = this.message || (!this.key ? "选择运行节点后查看额度历史" : this.account?.type && this.account.type !== "chatgpt" ? "此登录方式不提供套餐额度" :
      data?.account && this.account?.email && !sameAccount ? "账号已切换，等待首次采样" : "这个时间段暂无记录，采样后会显示在这里");
    this.svg.classList.toggle("hidden", !this.valid.length);
    const googleWindow = google ? data?.windows?.[this.windowID]?.window ?? null : undefined;
    const references = quotaReferences(this.valid, data?.from, data?.to, googleWindow);
    const legend = this.root.querySelector("[data-history-legend]");
    legend.hidden = !references.length;
    legend.textContent = references.length ? `灰线 · ${referencePeriods.get(googleWindow ?? "weekly").label}匀速用完` : "";
    if (!this.valid.length) return;
    const el = (tag, attrs, text) => {
      const node = document.createElementNS(ns, tag);
      for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
      if (text !== undefined) node.textContent = text;
      this.svg.append(node); return node;
    };
    this.x = at => 42 + (at - data.from) / (data.to - data.from) * 540;
    this.y = remaining => 170 - remaining * 1.5;
    for (const value of [0, 50, 100]) {
      el("line", { x1: 42, x2: 582, y1: this.y(value), y2: this.y(value), class: "quota-grid" });
      el("text", { x: 34, y: this.y(value) + 4, "text-anchor": "end" }, `${value}%`);
    }
    for (const fraction of [0, .5, 1]) {
      const at = data.from + fraction * (data.to - data.from);
      const label = new Date(at).toLocaleString("zh-CN", this.range === "24h" ? { hour: "2-digit", minute: "2-digit", hour12: false } : { month: "2-digit", day: "2-digit" });
      el("text", { x: 42 + fraction * 540, y: 197, class: "quota-time-tick", "text-anchor": fraction === 0 ? "start" : fraction === 1 ? "end" : "middle" }, label);
    }
    for (const reference of references) {
      el("line", { x1: this.x(reference.from), y1: this.y(reference.remainingFrom),
        x2: this.x(reference.to), y2: this.y(reference.remainingTo), class: "quota-reference", "aria-hidden": "true" });
    }
    const tailTo = quotaFlatTailTarget(points, data?.to, data?.idleIntervalMs ?? data?.intervalMs);
    for (const segment of segments) {
      const first = segment[0];
      const tail = tailTo !== null ? `H${this.x(tailTo)}` : "";
      if (segment.length === 1) {
        if (tail) el("path", { d: `M${this.x(first.at)},${this.y(first.remaining)}${tail}`, class: "quota-line" });
        el("circle", { cx: this.x(first.at), cy: this.y(first.remaining), r: 3, class: "quota-dot" });
      } else {
        el("path", { d: `M${this.x(first.at)},${this.y(first.remaining)}${segment.slice(1).map(point => `H${this.x(point.at)}V${this.y(point.remaining)}`).join("")}${tail}`, class: "quota-line" });
      }
    }
    this.marker = el("circle", { r: 4, class: "quota-marker hidden" });
    this.tooltip = el("g", { class: "quota-tooltip hidden", "aria-hidden": "true" });
    this.tooltipTime = el("text", { x: 12, y: 23 });
    this.tooltipValue = el("text", { x: 12, y: 47, class: "quota-tooltip-value" });
    this.tooltip.append(el("rect", { width: 200, height: 60, rx: 5 }), this.tooltipTime, this.tooltipValue);
  }

  inspect(x) {
    if (!this.valid?.length) return;
    this.pointIndex = this.valid.reduce((best, point, index) => Math.abs(this.x(point.at) - x) < Math.abs(this.x(this.valid[best].at) - x) ? index : best, 0);
    this.showPoint(this.valid[this.pointIndex]);
  }

  showPoint(point) {
    const x = this.x(point.at), y = this.y(point.remaining);
    this.marker.setAttribute("cx", x); this.marker.setAttribute("cy", y);
    this.marker.classList.remove("hidden");
    // Flip the label at the plot edges so it stays beside the active point.
    const left = Math.max(8, x + 212 > 592 ? x - 212 : x + 12);
    const top = y - 72 < 8 ? y + 12 : y - 72;
    this.tooltip.setAttribute("transform", `translate(${left},${top})`);
    this.tooltipTime.textContent = timeLabel(point.at);
    this.tooltipValue.textContent = `剩余 ${percent(point.remaining)}`;
    this.tooltip.classList.remove("hidden");
    this.svg.setAttribute("aria-label", `额度历史，${this.valid.length} 次采样。${timeLabel(point.at)}，剩余 ${percent(point.remaining)}。左右方向键查看采样点。`);
  }

  hidePoint() {
    this.marker?.classList.add("hidden");
    this.tooltip?.classList.add("hidden");
  }
}
