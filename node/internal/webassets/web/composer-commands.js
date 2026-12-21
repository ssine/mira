// Only the first token is a command. Paths, pasted prose and unknown names stay
// on the ordinary send path (including native commands on older Nodes).
const commandName = /^[\p{L}\p{N}_.:-]+$/u;

export function nativeCommands(items) {
  const commands = [];
  if (!Array.isArray(items)) return commands;
  for (const item of items) {
    const name = typeof item === "string" ? item : item?.name;
    if (typeof name !== "string" || name.length > 128 || !commandName.test(name)) continue;
    const description = typeof item?.description === "string" ? item.description.slice(0, 240) : "";
    commands.push({ name, description: description || "原生指令", native: true });
  }
  return commands;
}

export function commandList({ engine, thread, running, model, effort, fast, plan, native = [] }) {
  const result = [];
  const idle = running && "请等待本轮结束";
  const existing = !thread && "请先打开已有对话";
  const add = (name, description, disabled = false) => result.push({ name, description, disabled });
  const codex = engine === "codex";
  add("compact", "压缩当前对话上下文", existing || idle);
  if (codex) {
    add("plan", "进入规划模式，可在后面输入任务", idle);
    add("default", "退出规划模式", idle || (!plan && "当前已是默认模式"));
    add("review", "审查未提交的改动，或指定审查要求", idle);
    add("skills", "选择当前项目可用的技能", idle);
  }
  add("model", "切换模型", idle || (!model && "模型列表暂不可用"));
  if (effort) add("effort", "调整思考强度", idle);
  if (fast) add("fast", "切换 Fast 模式", idle);
  add("status", "查看对话详情与用量");
  add("fork", "从当前对话创建分支", existing || idle);
  add("new", "新建对话");
  const reserved = new Set(result.map(c => c.name));
  if (!codex) for (const command of native) {
    if (reserved.has(command.name)) continue;
    reserved.add(command.name);
    result.push({ ...command, disabled: idle });
  }
  return result;
}

export function parseCommand(text, commands) {
  const match = /^\/([^\s/]+)(?:\s+([\s\S]*))?$/u.exec(text);
  if (!match) return null;
  const command = commands.find(c => c.name === match[1]);
  return command ? { ...command, args: match[2]?.trim() ?? "" } : null;
}

export function commandMatches(commands, query) {
  query = query.toLowerCase();
  function score({ name, description }) {
    const key = name.toLowerCase();
    if (key === query) return 0;
    if (key.startsWith(query)) return 1;
    if (key.includes(query)) return 2;
    if (description.toLowerCase().includes(query)) return 3;
    let next = 0;
    for (const char of query) {
      const index = key.indexOf(char, next);
      if (index < 0) return 5;
      next = index + 1;
    }
    return 4;
  }
  return commands.map(command => ({ command, score: score(command) }))
    .filter(item => item.score < 5).sort((a, b) => a.score - b.score).map(item => item.command);
}

export function skillCommands(result) {
  const skills = new Map();
  for (const entry of result?.data ?? []) for (const skill of entry.skills ?? []) {
    if (!skill.enabled || !skill.path || !skill.name || !commandName.test(skill.name) || skills.has(skill.name)) continue;
    skills.set(skill.name, { name: skill.name, path: skill.path,
      description: skill.interface?.shortDescription || skill.shortDescription || skill.description || "Codex 技能" });
  }
  return [...skills.values()];
}

export function codexAction(command) {
  if (command.name === "compact") return { method: "thread/compact/start", params: {} };
  if (command.name === "review") return { method: "review/start", params: {
    target: command.args ? { type: "custom", instructions: command.args } : { type: "uncommittedChanges" },
  } };
  return null;
}

// Keep focus (and the soft keyboard) in the textarea. Only an explicit
// selection may expand a partial name on Enter, so e.g. /src stays literal.
export function installCommandMenu({ input, menu, commands, skills, enabled }) {
  let choices = [], index = 0, moved = false, prefix = "/", dismissed = null, revision = 0;
  function hide() {
    revision++;
    menu.hidden = true;
    menu.replaceChildren();
    input.removeAttribute("aria-activedescendant");
    choices = [];
  }
  function select(next) {
    menu.children[index]?.setAttribute("aria-selected", "false");
    index = next;
    const option = menu.children[index];
    if (!option) return;
    option.setAttribute("aria-selected", "true");
    input.setAttribute("aria-activedescendant", option.id);
    if (option.offsetTop < menu.scrollTop) menu.scrollTop = option.offsetTop;
    else if (option.offsetTop + option.offsetHeight > menu.scrollTop + menu.clientHeight)
      menu.scrollTop = option.offsetTop + option.offsetHeight - menu.clientHeight;
  }
  function show(items, message) {
    input.removeAttribute("aria-activedescendant");
    choices = items;
    menu.replaceChildren();
    for (const [i, item] of items.entries()) {
      const option = document.createElement("button");
      option.type = "button";
      option.tabIndex = -1;
      option.id = "composer-command-" + i;
      option.setAttribute("role", "option");
      option.setAttribute("aria-selected", "false");
      const title = document.createElement("strong"), detail = document.createElement("span");
      title.textContent = (item.path ? "$" : "/") + item.name;
      detail.textContent = item.description;
      option.append(title, detail);
      option.title = item.description;
      option.addEventListener("click", () => choose(i, true));
      menu.append(option);
    }
    if (!items.length && message) menu.textContent = message;
    menu.hidden = !menu.childElementCount && !message;
    menu.scrollTop = 0;
    select(0);
  }
  async function refresh() {
    const value = input.value;
    hide();
    if (!enabled() || input.disabled || document.activeElement !== input || dismissed === value) return;
    const match = /^\/(skills[ \t]+)?([^\s/]*)$/u.exec(value);
    if (!match) return;
    const list = commands().filter(c => !c.disabled);
    moved = false;
    prefix = match[1] ? "/skills " : "/";
    if (!match[1]) return show(commandMatches(list, match[2]));
    if (!list.some(c => c.name === "skills" && !c.native)) return;
    const current = revision;
    show([], "正在读取技能…");
    try {
      const items = await skills();
      if (current === revision) show(commandMatches(items, match[2]), "没有匹配的技能");
    } catch (error) {
      if (current === revision) show([], error.message);
    }
  }
  function choose(i, execute) {
    const item = choices[i];
    if (!item || !enabled()) return;
    const complete = !execute || item.path || item.native || item.name === "skills";
    const value = prefix + item.name + (complete ? " " : "");
    hide();
    input.value = value;
    input.focus({ preventScroll: true });
    input.dispatchEvent(new Event("input", { bubbles: true }));
    if (!complete) input.form.requestSubmit();
  }
  function accept() {
    if (menu.hidden) return false;
    if (moved && choices[index]) { choose(index, true); return true; }
    if (input.value === "/") return true;
    return false;
  }
  input.addEventListener("keydown", event => {
    if (menu.hidden || event.isComposing || event.keyCode === 229 || event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return;
    if (event.key === "Enter") {
      if (!event.repeat && accept()) {
        event.preventDefault();
        event.stopImmediatePropagation();
      }
      return;
    }
    if (event.key === "Escape") { dismissed = input.value; hide(); }
    else if (event.key === "Tab" && choices.length) choose(index, false);
    else if (["ArrowDown", "ArrowUp"].includes(event.key) && choices.length) {
      moved = true;
      select((index + (event.key === "ArrowUp" ? -1 : 1) + choices.length) % choices.length);
    } else return;
    event.preventDefault();
    event.stopPropagation();
  });
  input.addEventListener("input", event => {
    dismissed = null;
    if (event.isComposing) hide(); else void refresh();
  });
  input.addEventListener("compositionend", refresh);
  input.addEventListener("focus", refresh);
  input.addEventListener("blur", hide);
  menu.addEventListener("mousedown", event => event.preventDefault());
  return { hide, refresh, accept };
}
