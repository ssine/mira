// Build all user and Agent supplied content with text nodes.
export function el(tag, cls = "", text) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  if (text != null) node.textContent = text;
  return node;
}

export function group(cls, ...children) {
  const node = el("div", cls);
  node.append(...children.filter(Boolean));
  return node;
}

export function button(text, action, cls = "ghost") {
  const node = el("button", cls, text);
  node.type = "button";
  node.onclick = async () => {
    if (node.disabled) return;
    node.disabled = true;
    try { await action(node); }
    catch (error) { node.dispatchEvent(new CustomEvent("bot-error", { bubbles: true, detail: error })); }
    finally { node.disabled = false; }
  };
  return node;
}

export function input(name, value = "", type = "text", required = false) {
  const node = el(type === "textarea" ? "textarea" : "input");
  if (type !== "textarea") node.type = type;
  node.name = name;
  if (type === "checkbox") node.checked = !!value;
  else node.value = value ?? "";
  node.required = required;
  return node;
}

export function select(name, choices, value) {
  const node = el("select");
  node.name = name;
  for (const [key, label] of choices) node.add(new Option(label, key));
  if (value != null) node.value = value;
  return node;
}

export function field(label, node, wide = false) {
  const wrap = el("label", wide ? "bot-field span-all" : "bot-field");
  wrap.append(el("span", "", label), node);
  return wrap;
}

export function tabs(choices, current, go, label) {
  const bar = group("bot-tabs");
  bar.setAttribute("role", "navigation");
  bar.setAttribute("aria-label", label);
  for (const [key, name] of choices) {
    const tab = button(name, () => go(key), "bot-tab");
    tab.dataset.key = key;
    if (current === key) tab.setAttribute("aria-current", "page");
    bar.append(tab);
  }
  return bar;
}

// Only reuse a request ID when retrying the exact same write after an
// uncertain response. Never replay a mutation automatically.
export function writer(api) {
  let last, requestId;
  return async (path, body, method = "POST") => {
    const key = JSON.stringify([method, path, body]);
    if (last !== key) requestId = crypto.randomUUID();
    last = key;
    const result = await api(path, { method, body: JSON.stringify({ ...body, requestId }) });
    last = null;
    return result;
  };
}

export function dialog(title, fields, submitLabel, submit) {
  const modal = el("dialog", "bot-dialog");
  modal.setAttribute("aria-label", title);
  const form = el("form", "bot-form");
  const error = el("p", "bot-error span-all");
  error.setAttribute("role", "alert");
  const cancel = button("取消", () => modal.close());
  const save = el("button", "primary", submitLabel);
  save.type = "submit";
  form.append(el("h2", "span-all", title), ...fields, error, group("bot-actions span-all", cancel, save));
  modal.append(form);
  modal.onclose = () => modal.remove();
  modal.oncancel = event => { if (save.disabled) event.preventDefault(); };
  form.onsubmit = async event => {
    event.preventDefault();
    if (save.disabled) return;
    save.disabled = cancel.disabled = true;
    error.textContent = "";
    try {
      await submit(new FormData(form));
      modal.close();
    } catch (e) { error.textContent = e.status === 409 ? "内容已更新，请关闭并刷新后再试。" : e.message; }
    finally { save.disabled = cancel.disabled = false; }
  };
  document.body.append(modal);
  modal.showModal();
  return modal;
}

export function external(text, link) {
  try {
    const url = new URL(link);
    if (["http:", "https:"].includes(url.protocol) && !url.username && !url.password) {
      const anchor = el("a", "bot-chip", text + " ↗");
      anchor.href = url.href;
      anchor.target = "_blank";
      anchor.rel = "noopener noreferrer";
      return anchor;
    }
  } catch { /* Display an unavailable reference as plain text. */ }
  return el("span", "muted", text + "（链接不可用）");
}

export function filePath(cwd, path) {
  if (/^(?:[A-Za-z]:[\\/]|[\\/])/.test(path)) return path;
  const separator = cwd.includes("\\") ? "\\" : "/";
  return cwd.replace(/[\\/]+$/, "") + separator + path.replaceAll("/", separator);
}
