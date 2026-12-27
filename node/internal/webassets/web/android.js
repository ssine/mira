// Android owns its notification transport. Only the configured HTTPS main frame
// receives this origin-scoped bridge; it never carries cookies or Node secrets.
export const nativeAndroid = () => typeof window.MiraAndroid?.postMessage === "function";
let sequence = 0;
const pending = new Map();
let attached;
export function androidRequest(method, values = {}) {
  if (!nativeAndroid()) return Promise.reject(new Error("Android 应用接口不可用"));
  if (attached !== window.MiraAndroid) {
    attached = window.MiraAndroid;
    attached.onmessage = (event) => {
      let value;
      try { value = JSON.parse(event.data); } catch { return; }
      const request = pending.get(value.id);
      if (!request) return;
      pending.delete(value.id); clearTimeout(request.timer);
      if (value.error) request.reject(new Error(value.error)); else request.resolve(value.result);
    };
  }
  return new Promise((resolve, reject) => {
    const id = String(++sequence);
    const timer = setTimeout(() => { pending.delete(id); reject(new Error("Android 未响应，请返回应用重试")); }, ["downloadStart", "joinDevice"].includes(method) ? 300000 : 30000);
    pending.set(id, { resolve, reject, timer });
    try { attached.postMessage(JSON.stringify({ id, method, ...values })); }
    catch (error) { clearTimeout(timer); pending.delete(id); reject(error); }
  });
}

// Negotiate first: older APKs keep their native safe-area padding. Only a shell
// that supplies real Android insets enables the edge-to-edge reading surface.
export function installAndroidShell() {
  if (!nativeAndroid()) return;
  const root = document.documentElement;
  const apply = (state) => {
    if (state?.integrated !== true || !Number.isFinite(state.statusBarHeight) || state.statusBarHeight < 0 || state.statusBarHeight > 256) return;
    const changed = !root.classList.contains("android-app") || root.style.getPropertyValue("--android-status-bar-height") !== `${state.statusBarHeight}px`;
    root.style.setProperty("--android-status-bar-height", `${state.statusBarHeight}px`);
    root.classList.add("android-app");
    for (const button of document.querySelectorAll("[data-android-settings]")) {
      button.classList.remove("hidden");
      if (state.deviceSetup) {
        if (button.getAttribute("role") === "menuitem") button.textContent = "账号与本机";
        else { button.title = "账号与本机"; button.setAttribute("aria-label", button.title); }
      }
    }
    const server = document.getElementById?.("androidLoginServer");
    if (state.deviceSetup && server) {
      server.classList.remove("hidden");
      server.textContent = location.host + " · 服务器设置";
      server.onclick = () => androidRequest("address").catch(() => {});
    }
    if (changed) window.dispatchEvent(new Event("resize"));
  };
  const appearance = () => androidRequest("shell", { dark: root.dataset.theme === "dark" }).then(apply).catch(() => {});
  window.addEventListener("mira:native-insets", (event) => apply(event.detail));
  new MutationObserver(() => { void appearance(); }).observe(root, { attributes: true, attributeFilter: ["data-theme"] });
  for (const button of document.querySelectorAll("[data-android-settings]")) button.addEventListener("click", () => {
    button.closest("[popover]")?.hidePopover();
    if (openDevicePanel) void openDevicePanel();
    else void androidRequest("settings").catch(() => {});
  });
  void appearance();
}

export function installAndroidNavigation(openNotification) {
  if (!nativeAndroid()) return;
  window.addEventListener("mira:native-link", ({ detail: link }) => {
    if (typeof link !== "string") return;
    let accepted = false;
    try {
      const url = new URL(link);
      if (url.origin !== location.origin || url.username || url.password) return;
      accepted = openNotification?.(url.href) === true;
    } catch { /* retain the active editor */ }
    void androidRequest("navigation", { link, accepted }).catch(() => {});
  });
  window.addEventListener("mira:native-notification", (event) => {
    const threadId = event.detail;
    if (typeof threadId !== "string" || !/^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(threadId)) return;
    let accepted = false;
    try { accepted = openNotification?.(`/?thread=${threadId}`) === true; } catch { /* retain current editor */ }
    void androidRequest("navigation", { threadId, accepted }).catch(() => {});
  });
  document.addEventListener("click", (event) => {
    const link = event.target.closest?.("a[download]");
    if (!event.isTrusted || !link?.href.startsWith(`blob:${location.origin}/`)) return;
    event.preventDefault();
    void downloadBlob(link.href, link.download).catch(() => {});
  });
  void androidRequest("ready").catch(() => {});
}

// Never search by model, name or six-digit code alone. The running phone supplies
// the exact pending request only following a native confirmation on this page.
const requestId = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
async function enrollThisPhone(api, readLocal, choice, active, wait) {
  let target, approved = false;
  const check = () => {
    if (!active()) throw new Error("登录状态已改变，请重新确认接入");
  };
  for (let i = 0; i < 45; i++) {
    check();
    const local = await readLocal();
    check();
    if (local.failure) throw new Error(local.failure);
    if (local.nodeKey !== choice.nodeKey || local.mode !== choice.mode || local.phase === "FAILED") {
      throw new Error("节点配置已变化或启动失败，请检查设备设置");
    }
    if (requestId.test(local.nodeId) && local.phase === "CONNECTED") return local;
    if (local.enrollmentId) {
      if (target && target !== local.enrollmentId) throw new Error("申请已更新，请重新确认接入");
      target = local.enrollmentId;
      if (!requestId.test(target) || !/^\d{6}$/.test(local.verificationCode)) throw new Error("本机申请无效");
      if (!approved) {
        const { data } = await api("/v1/admin/enrollments?status=pending");
        check();
        const row = data.find(item => item.enrollmentId === target);
        if (!row || row.status !== "pending" || row.platform !== "android" || row.nodeMode !== "android"
            || row.nodeKey !== local.nodeKey || row.verificationCode !== local.verificationCode) {
          throw new Error("申请已失效或与本机不符，请查看设备设置");
        }
        const latest = await readLocal();
        check();
        if (latest.enrollmentId !== target || latest.verificationCode !== row.verificationCode
            || latest.nodeKey !== local.nodeKey || latest.mode !== local.mode || latest.phase !== "APPROVAL") {
          throw new Error("申请已改变，请重新确认接入");
        }
        // No automatic replay of an approval, even across a CSRF/session refresh.
        await api(`/v1/admin/enrollments/${target}/approve`, { method: "POST", body: "{}" }, false);
        approved = true;
      }
    }
    await wait();
  }
  throw new Error(approved ? "已批准，节点仍在连接，请查看设备设置" : "等待本机申请超时，请在设备设置中重试");
}

let openDevicePanel;
function androidDevicePanel(api, toast, active, onConnected) {
  const dialog = document.getElementById?.("androidDeviceDialog");
  if (!dialog) return null;
  const field = id => dialog.querySelector("#android" + id);
  const close = () => { if (dialog.open) dialog.close(); };
  let joining = false, offered = false;
  async function join() {
    const valid = active();
    if (joining || !valid) return;
    joining = true;
    try {
      const choice = await androidRequest("joinDevice");
      if (!choice.connect || !valid()) return;
      toast("正在接入这台手机…");
      const connected = await enrollThisPhone(api, () => androidRequest("registration"), choice, valid,
        () => new Promise(resolve => setTimeout(resolve, 1000)));
      if (!valid()) return;
      toast(choice.mode === "ADB Shell" ? "节点已连接，Shell 配对请前往「节点与系统权限」" : "本机节点已连接");
      await onConnected(valid, choice.notify && !connected.enabled);
    } catch (error) {
      if (valid()) await open(error.message);
    } finally { joining = false; }
  }
  async function open(problem = "") {
    const valid = active();
    if (!valid) return androidRequest("settings");
    const local = await androidRequest("context");
    if (!valid()) return;
    if (!local.setup) return androidRequest("settings"); // Older APK.
    const labels = { STOPPED: "已停止", STARTING: "正在启动", CONNECTING: "正在连接",
      APPROVAL: "等待批准", CONNECTED: "已连接", RETRYING: "正在重连", FAILED: "启动失败" };
    const consoleOnly = local.setup !== "configured";
    field("Problem").hidden = !problem;
    field("Problem").textContent = problem;
    field("Account").textContent = location.origin;
    field("Phone").textContent = local.device;
    field("State").textContent = consoleOnly ? "仅使用控制台" :
      [labels[local.phase] ?? "未知", local.mode, local.autoStart ? "自动启动" : "手动启动"].join(" · ");
    field("Connect").hidden = !consoleOnly && !["APPROVAL", "STOPPED"].includes(local.phase);
    field("Connect").textContent = consoleOnly ? "连接本机" : local.phase === "STOPPED" ? "启动本机节点" : "确认接入本机";
    field("Notify").hidden = consoleOnly || local.phase === "APPROVAL";
    if (!dialog.open) dialog.showModal();
    try {
      const session = await api("/v1/admin/session");
      if (valid() && session.user?.username) field("Account").textContent = session.user.username + " · " + location.origin;
    } catch { /* Local settings remain available during an outage. */ }
  }
  field("Connect").onclick = () => { close(); void join().catch(error => toast(error.message)); };
  field("Advanced").onclick = () => { close(); void androidRequest("settings").catch(error => toast(error.message)); };
  field("Devices").onclick = () => { close(); document.getElementById("globalNodes").click(); };
  field("Logout").onclick = () => { close(); document.getElementById("logoutButton").click(); };
  openDevicePanel = () => open().catch(() => androidRequest("settings").catch(() => {}));
  return {
    close,
    offer(state) {
      if (offered || state.setup !== "offer") return;
      offered = true;
      void join().catch(error => toast(error.message));
    },
  };
}

export function createAndroidNotifications(api, toast) {
  const controls = [...document.querySelectorAll("[data-completion-notifications]")];
  let authenticated = false, enabled = false, busy = false, consoleOnly = false, epoch = 0;
  const sync = () => controls.forEach((button) => {
    if (consoleOnly) button.classList.add("hidden");
    else button.classList.remove("hidden");
    button.disabled = busy || consoleOnly;
    button.textContent = enabled ? "关闭完成通知" : "开启完成通知";
    button.setAttribute(button.getAttribute("role") === "menuitemcheckbox" ? "aria-checked" : "aria-pressed", String(enabled));
  });
  const save = (method, state) => api("/v1/push/node-subscription", { method, body: JSON.stringify({ nodeKey: state.nodeKey }) });
  const currentSession = () => {
    const start = epoch;
    return authenticated ? () => authenticated && start === epoch : null;
  };
  const enable = async valid => {
    const state = await androidRequest("permission");
    if (!valid()) return;
    if (state.permission !== "granted") throw new Error("请在 Android 设置中允许 Mira 通知");
    await androidRequest("setEnabled", { enabled: true });
    try {
      if (!valid()) throw new Error("登录状态已改变");
      await save("POST", state);
    } catch (error) {
      await androidRequest("setEnabled", { enabled: false }).catch(() => {});
      throw error;
    }
    if (valid()) {
      enabled = true; sync();
      toast("已开启完成通知，请允许 Mira 在后台运行");
    }
  };
  const panel = androidDevicePanel(api, toast, currentSession, async (valid, notify) => {
    consoleOnly = false;
    if (!notify) { sync(); return; }
    busy = true;
    sync();
    try { await enable(valid); }
    finally { busy = false; sync(); }
  });
  const refresh = async () => {
    if (!authenticated || busy) return;
    const current = epoch; busy = true; sync();
    try {
      const state = await androidRequest("context");
      if (current !== epoch || !authenticated) return;
      consoleOnly = state.setup === "offer" || state.setup === "console" || state.phase === "APPROVAL";
      if (consoleOnly) {
        enabled = false;
        panel?.offer(state);
        return;
      }
      enabled = false;
      if (state.enabled && state.permission === "granted") {
        await save("POST", state);
        if (current === epoch && authenticated) enabled = true;
      }
    } catch { /* Retain local opt-in through offline/authentication failures. */ }
    finally { busy = false; sync(); }
  };
  for (const button of controls) button.addEventListener("click", async () => {
    if (!authenticated || busy || consoleOnly) return;
    busy = true; sync();
    try {
      if (enabled) {
        const state = await androidRequest("setEnabled", { enabled: false });
        enabled = false;
        await save("DELETE", state);
        toast("已关闭这台设备的完成通知");
      } else {
        await enable(currentSession());
      }
    } catch (error) { toast(`通知设置失败：${error.message}`); }
    finally { busy = false; sync(); }
  });
  window.addEventListener("focus", () => { void refresh(); });
  document.addEventListener("visibilitychange", () => { if (!document.hidden) void refresh(); });
  sync();
  return {
    setAuthenticated(value) {
      if (authenticated === value) return;
      authenticated = value; epoch++;
      if (value) void refresh(); else { panel?.close(); enabled = false; sync(); }
    },
    async logout() {
      authenticated = false; enabled = false; epoch++; panel?.close(); sync();
      await androidRequest("setEnabled", { enabled: false });
    },
  };
}

let blobDownloadRunning = false;
async function downloadBlob(url, name) {
  if (blobDownloadRunning) return;
  blobDownloadRunning = true;
  let reader;
  try {
    await androidRequest("downloadStart", { name });
    const response = await fetch(url);
    if (!response.ok || !response.body) throw new Error("无法读取下载文件");
    reader = response.body.getReader();
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      for (let offset = 0; offset < value.length; offset += 49152) {
        const chunk = value.subarray(offset, offset + 49152);
        await androidRequest("downloadChunk", { data: btoa(String.fromCharCode(...chunk)) });
      }
    }
    await androidRequest("downloadFinish");
  } catch (error) {
    await androidRequest("downloadCancel").catch(() => {});
    // Use the existing page's live toast surface without exposing bridge internals.
    const notice = document.querySelector("#toast");
    if (notice) { notice.textContent = error.message; notice.classList.remove("hidden"); }
  } finally { await reader?.cancel().catch(() => {}); blobDownloadRunning = false; }
}
