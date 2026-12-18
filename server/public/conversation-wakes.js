const endpoint = "/v1/collaboration/wake";
const labels = {queued: "排队中", dispatching: "正在投递", running: "运行中", completed: "已完成", failed: "失败", cancelled: "已取消", unknown: "结果待核实"};
const date = value => new Date(value).toLocaleString();
const interval = seconds => seconds % 3600 === 0 ? seconds / 3600 + " 小时" : seconds % 60 === 0 ? seconds / 60 + " 分钟" : seconds + " 秒";
function element(name, text, className = "") {
  const el = document.createElement(name);
  el.textContent = text;
  el.className = className;
  return el;
}

export function installWakes(api, currentThread) {
  const $ = id => document.getElementById(id);
  const dialog = $("wakeDialog"), list = $("wakeList"), form = $("wakeForm");
  const mode = $("wakeMode"), time = $("wakeTime"), message = $("wakeMessage");
  let threadId, revision = 0, timer, last, busy = false, pending;
  function status(text = "", error = false) {
    $("wakeStatus").textContent = text;
    $("wakeStatus").classList.toggle("error", error);
  }
  function render(w) {
    const row = document.createElement("article");
    const done = !w.nextAt && !w.periodSeconds && ["completed", "failed", "cancelled", "unknown"].includes(w.lastStatus);
    const state = done ? labels[w.lastStatus] : w.paused ? "已暂停" : w.nextAt ? date(w.nextAt) : labels[w.lastStatus];
    row.append(element("strong", state || "等待中"), element("span", w.periodSeconds ? " · 每轮结束后 " + interval(w.periodSeconds) : " · 单次", "muted"));
    row.append(element("p", w.message));
    if (w.lastUpdate) row.append(element("p", (labels[w.lastStatus] || "") + " · " + date(w.lastUpdate), "muted"));
    if (w.reason) row.append(element("p", w.reason, "chat-edit-error"));
    const button = (action, label) => {
      const el = element("button", label, "ghost");
      el.type = "button";
      el.addEventListener("click", () => {
        if (action === "cancel" && !done && !confirm("取消此唤醒计划？")) return;
        void update({action, id: w.id});
      });
      row.append(el);
    };
    if (!done) {
      if (w.nextAt && !w.paused) button("now", "立即唤醒");
      button(w.paused ? "resume" : "pause", w.paused ? "恢复" : "暂停");
    }
    button("cancel", done ? "移除记录" : "取消计划");
    return row;
  }
  async function refresh(clear = false) {
    const v = ++revision;
    clearTimeout(timer);
    try {
      const {data} = await api(endpoint + "?threadId=" + encodeURIComponent(threadId));
      if (v !== revision) return;
      const snapshot = JSON.stringify(data);
      if (last !== snapshot) {
        last = snapshot;
        list.replaceChildren(...(data.length ? data.map(render) : [element("p", "暂无唤醒计划", "muted")]));
      }
      if (clear) status();
    } catch (err) {
      if (v === revision) status(err.message, true);
    } finally {
      if (v === revision && dialog.open) timer = setTimeout(refresh, 5000);
    }
  }
  async function update(command) {
    if (busy) return;
    busy = true;
    const v = ++revision;
    clearTimeout(timer);
    form.querySelector("button[type=submit]").disabled = true;
    status("正在保存…");
    try {
      await api(endpoint, {method: "POST", body: JSON.stringify({threadId, ...command})});
      if (v !== revision) return;
      if (command.action === "create") { message.value = ""; pending = null; }
      status("已保存");
    } catch (err) {
      if (v === revision) status(err.message, true);
    } finally {
      if (v === revision) {
        busy = false;
        form.querySelector("button[type=submit]").disabled = false;
        void refresh();
      }
    }
  }
  mode.addEventListener("change", () => {
    const at = mode.value === "at";
    time.type = at ? "datetime-local" : "text";
    time.value = at ? "" : "6h";
    $("wakeTimeLabel").textContent = at ? "唤醒时间（本机时区）" : mode.value === "every" ? "间隔（至少 1 分钟）" : "等待时间";
  });
  form.addEventListener("submit", event => {
    event.preventDefault();
    const value = time.value.trim();
    if (!value) { status("请填写时间", true); return; }
    const input = {[mode.value]: mode.value === "at" ? new Date(value).toISOString() : value, message: message.value};
    const key = JSON.stringify(input);
    if (pending?.key !== key) pending = {key, id: crypto.randomUUID()};
    void update({action: "create", id: pending.id, ...input});
  });
  $("wakeClose").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => { ++revision; clearTimeout(timer); });
  $("threadWakes").addEventListener("click", () => {
    const thread = currentThread();
    $("threadOptionsMenu").hidePopover();
    if (!thread || thread.archived || thread.subpath) return;
    threadId = thread.threadId;
    $("wakeName").textContent = thread.title || threadId;
    last = pending = null;
    busy = false;
    form.reset();
    mode.dispatchEvent(new Event("change"));
    form.querySelector("button[type=submit]").disabled = false;
    list.replaceChildren();
    status("读取中…");
    dialog.showModal();
    void refresh(true);
  });
}
