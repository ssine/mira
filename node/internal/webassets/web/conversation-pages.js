import { conversationEngines, conversationPath } from "./engines.js";

export function conversationPageReader(api, engineOf) {
  const directories = new Map();
  return async query => {
    if (query.get("view") === "children") {
      return api(`${conversationPath(engineOf(query.get("parentThreadId")))}?${query}`);
    }
    let cursors;
    if (query.has("cursor")) {
      try { cursors = JSON.parse(query.get("cursor")); } catch { throw new Error("会话分页已过期，请刷新"); }
    }
    const pages = await Promise.all(conversationEngines.map(async engine => {
      if (cursors && !cursors[engine]) return {};
      const q = new URLSearchParams(query);
      q.delete("cursor");
      if (cursors?.[engine]) q.set("cursor", cursors[engine]);
      try { return await api(`${conversationPath(engine)}?${q}`, { signal: AbortSignal.timeout(15_000) }); }
      catch (error) { if (engine !== "codex" && error.status === 404) return {}; throw error; }
    }));
    const scope = query.get("archived") || "0";
    const catalog = directories.get(scope) || {};
    const next = {};
    pages.forEach((page, i) => {
      const engine = conversationEngines[i];
      if (Array.isArray(page.projects)) catalog[engine] = page.projects;
      next[engine] = page.nextCursor || null;
    });
    directories.set(scope, catalog);
    const projects = new Map();
    const time = p => Date.parse(p?.updatedAt) || 0;
    for (const p of Object.values(catalog).flat()) {
      const prior = projects.get(p.key);
      projects.set(p.key, { ...p, count: (prior?.count || 0) + p.count, updatedAt: time(prior) > time(p) ? prior.updatedAt : p.updatedAt });
    }
    return { ...pages[0], data: pages.flatMap(page => page.data || []).sort((a,b) => time(b)-time(a)),
      ...(Object.keys(catalog).length ? { projects: [...projects.values()].sort((a,b) => time(b)-time(a)) } : {}),
      nextCursor: Object.values(next).some(Boolean) ? JSON.stringify(next) : null,
      paged: pages[0].paged === true, removed: pages.flatMap(page => page.removed || []) };
  };
}
