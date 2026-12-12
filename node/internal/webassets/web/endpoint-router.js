// Only the embedded console can configure destinations. Storage contains an
// index/preference, never a URL, a session credential or a discovery response.
const preferences = ["auto", "ordinary", "direct"];
const preferenceKey = "mira.web.routing";
const unavailable = status => [502, 503, 504].includes(status);
const labels = ["普通", "直连"];

export class EndpointRouter extends EventTarget {
  constructor(origins, page, request = (...args) => fetch(...args)) {
    super();
    this.request = request;
    this.enabled = origins.length === 2 && origins.includes(page) && origins[0] !== origins[1]
      && origins.every(origin => {
        try { return origin.startsWith("https://") && new URL(origin).origin === origin; } catch { return false; }
      });
    this.origins = this.enabled ? origins : [];
    this.active = 0;
    this.preference = "auto";
    this.times = [];
    this.revision = 0;
    this.checkedAt = null;
    this.ready = null;
    if (!this.enabled) return;
    try {
      const saved = localStorage.getItem(preferenceKey);
      if (preferences.includes(saved)) this.preference = saved;
      if (localStorage.getItem(preferenceKey + ".last") === "1") this.active = 1;
    } catch {}
  }

  select(index) {
    if (index !== this.active) {
      this.active = index;
      try { localStorage.setItem(preferenceKey + ".last", String(index)); } catch {}
    }
    this.dispatchEvent(new Event("change"));
  }

  prefer(value) {
    if (!preferences.includes(value)) return;
    this.preference = value;
    try { localStorage.setItem(preferenceKey, value); } catch {}
    const index = preferences.indexOf(value) - 1;
    if (Number.isFinite(this.times[index])) this.select(index);
    return this.check();
  }

  async measure(index) {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), 6500);
    const start = performance.now();
    try {
      const result = await this.request(this.origins[index] + "/healthz", {
        credentials: "omit", cache: "no-store", redirect: "error", signal: controller.signal,
      });
      if (result.status !== 200 || (await result.json()).status !== "ok") throw new Error("Unhealthy endpoint");
      return Math.round(performance.now() - start);
    } finally { clearTimeout(timer); }
  }

  // Start as soon as one route is usable. A slow DNS lookup on the other
  // route must not delay the session, even on the first launch after roaming.
  check() {
    if (!this.enabled) return Promise.resolve();
    if (this.checking) return this.checking;
    const revision = this.revision;
    const baseline = this.active;
    const round = () => this.origins.map((_, i) => this.measure(i).catch(() => Infinity));
    const first = round();
    if (!this.ready) {
      this.ready = Promise.any(first.map(async (sample, i) => {
        if (!Number.isFinite(await sample)) throw new Error("Offline");
        return i;
      })).then(i => {
        if (revision === this.revision) this.select(i);
        return true;
      }, () => false);
    }
    this.checking = (async () => {
      let times = await Promise.all(first);
      if (revision !== this.revision) return;
      // Compare two warm samples, ignoring DNS/TLS setup. A small difference
      // on a LAN should never make a healthy connection flap.
      const faster = pair => pair[baseline] - pair[1 - baseline] >= 20
        && pair[1 - baseline] <= pair[baseline] * 0.7;
      let switchRoute = false;
      if (times.every(Number.isFinite) && this.preference === "auto") {
        const warm = await Promise.all(round());
        times = warm.every(Number.isFinite) ? await Promise.all(round()) : warm;
        switchRoute = faster(warm) && faster(times);
      } else if (!this.checkedAt) {
        // A lone surviving endpoint can have a long cold DNS/TLS delay.
        // Report a warm measurement in the dialog without delaying boot.
        const live = times.findIndex(Number.isFinite);
        if (live >= 0 && times[live] > 500) {
          times[live] = await this.measure(live).catch(() => Infinity);
        }
      }
      if (revision !== this.revision) return;
      const recovered = this.checkedAt && !this.times.some(Number.isFinite) && times.some(Number.isFinite);
      this.times = times;
      this.checkedAt = new Date();
      const preferred = preferences.indexOf(this.preference) - 1;
      if (Number.isFinite(times[preferred])) this.select(preferred);
      else if (times.every(Number.isFinite)) this.select(switchRoute ? 1 - baseline : baseline);
      else if (Number.isFinite(times[1 - this.active])) this.select(1 - this.active);
      else this.select(this.active);
      if (recovered) this.dispatchEvent(new Event("recovered"));
    })().finally(() => { this.checking = null; });
    return this.checking;
  }

  url(path, index = this.active) {
    if (!this.enabled) return path;
    const u = new URL(path, this.origins[index]);
    const socket = u.protocol === "wss:";
    if (socket) u.protocol = "https:";
    if (u.username || u.password || !this.origins.includes(u.origin) ||
        !(u.pathname.startsWith("/v1/") || u.pathname === "/healthz")) throw new TypeError("Invalid Mira API target");
    const target = this.origins[index] + u.pathname + u.search;
    return socket ? target.replace(/^https:/, "wss:") : target;
  }

  failed(index) {
    if (!this.enabled || this.active !== index) return;
    this.revision++;
    this.times[index] = Infinity;
    this.select(1 - index);
    // Coalesce concurrent failures and let any older probe finish first.
    if (!this.recheck) {
      this.recheck = setTimeout(async () => {
        await this.checking;
        await this.check();
        this.recheck = null;
      }, 1000);
    }
  }

  async fetch(path, options = {}) {
    if (!this.enabled) return this.request(path, options);
    if (!this.ready) void this.check();
    const starting = !this.checkedAt;
    if (!await this.ready && starting) throw new Error("Mira 线路均不可用");
    const index = this.active;
    const target = this.url(path, index);
    const endpoint = new URL(target).pathname;
    const read = ["GET", "HEAD"].includes((options.method ?? "GET").toUpperCase())
      && !endpoint.startsWith("/v1/transports/");
    const send = async url => {
      const init = { ...options, credentials: "include", redirect: "error" };
      // Bound only startup reads. Long polling, imports and streaming bodies
      // keep their own caller-owned cancellation and retry boundaries.
      if (read && ["/healthz", "/v1/admin/session"].includes(endpoint) && !init.signal && AbortSignal.timeout) {
        init.signal = AbortSignal.timeout(6500);
      }
      return this.request(url, init);
    };
    let response;
    try {
      response = await send(target);
      if (!unavailable(response.status) || options.signal?.aborted) return response;
    } catch (error) {
      if (options.signal?.aborted || error.name === "AbortError") throw error;
      this.failed(index);
      if (!read) throw error;
    }
    if (response) this.failed(index);
    if (!read) return response;
    void response?.body?.cancel().catch(() => {});
    return send(this.url(path, 1 - index));
  }
}

const configured = globalThis.document?.querySelector?.('meta[name="mira-origins"]')?.content;
export const routes = new EndpointRouter(configured?.split(" ") ?? [], globalThis.location?.origin);
export const miraFetch = (path, options) => routes.fetch(path, options);

if (routes.enabled) {
  const check = () => { if (!document.hidden) void routes.check(); };
  window.addEventListener("online", check);
  document.addEventListener("visibilitychange", check);
  navigator.connection?.addEventListener("change", check);
  setInterval(check, 60_000);
  void routes.check();
}

export function initializeRouteControls() {
  if (!routes.enabled) return;
  const dialog = document.getElementById("routeDialog");
  const mode = document.getElementById("routeMode");
  const refresh = document.getElementById("routeRefresh");
  const buttons = document.querySelectorAll("[data-route-settings]");
  const render = () => {
    const current = routes.checkedAt && !routes.times.some(Number.isFinite) ? "离线" : labels[routes.active];
    for (const button of buttons) button.textContent = "网络线路 · " + current;
    mode.value = routes.preference;
    document.getElementById("routeChecked").textContent = routes.checkedAt
      ? "上次测速 " + routes.checkedAt.toLocaleTimeString() : "正在检测线路…";
    document.getElementById("routeStatus").textContent = routes.origins.map((_, i) => {
      const ms = routes.times[i];
      return labels[i] + (current === labels[i] ? "（当前）" : " ") +
        (ms == null ? "测速中" : Number.isFinite(ms) ? ms + " ms" : "不可用");
    }).join("　");
  };
  for (const button of buttons) {
    button.classList.remove("hidden");
    button.addEventListener("click", () => dialog.showModal());
  }
  mode.addEventListener("change", () => void routes.prefer(mode.value));
  refresh.addEventListener("click", async () => {
    refresh.disabled = true;
    try { await routes.check(); } finally { refresh.disabled = false; }
  });
  routes.addEventListener("change", render);
  render();
}
