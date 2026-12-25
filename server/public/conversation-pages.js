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
    // An exhausted Codex cursor skips pages[0] on later pages; preserve paged
    // mode when continuing another engine's cursor while keeping legacy Codex
    // full-tree responses unpaged on initial reads.
    const paged = cursors && !cursors.codex
      ? pages.some(page => page.paged === true)
      : pages[0].paged === true;
    return { ...pages[0], data: pages.flatMap(page => page.data || []).sort((a,b) => time(b)-time(a)),
      ...(Object.keys(catalog).length ? { projects: [...projects.values()].sort((a,b) => time(b)-time(a)) } : {}),
      nextCursor: paged && Object.values(next).some(Boolean) ? JSON.stringify(next) : null,
      paged, removed: pages.flatMap(page => page.removed || []) };
  };
}

// Read the lightweight cross-engine directory alongside the global roots head.
// Older Servers still support the per-page POST lookup for loaded conversations.
async function collaborationDirectory(api, archived) {
  const query = new URLSearchParams({ archived });
  const signal = AbortSignal.timeout(5000);
  const edges = [];
  do {
    const page = await api(`/v1/collaboration/parents?${query}`, { signal });
    if (!Array.isArray(page.data)) return null;
    edges.push(...page.data);
    if (!page.nextCursor) return edges;
    query.set("cursor", page.nextCursor);
  } while (!signal.aborted);
  return null;
}

export function withCollaborationDirectory(readPage, api, current) {
  return async query => {
    const archived = query.get("archived") || "0";
    const head = query.get("view") === "roots" && !query.has("projectKey") && !query.has("cursor");
    const [page, directory] = await Promise.all([
      readPage(query),
      head ? collaborationDirectory(api, archived).catch(() => null) : undefined,
    ]);
    if (!page.paged) return page;
    const { threads, cached, edges } = current();
    // Keep the last successful directory for this filter across transient errors.
    if (directory) page.collaborationEdges = directory;
    const links = directory ?? edges;
    if (!links?.length) return page;

    // A child may be more recent than its host. Load just the missing ancestors
    // of the current page. Fetch older children only on expanding their host.
    const inScope = row => Boolean(row.archived) === (archived === "1");
    const known = new Set(threads.filter(t => !cached?.has(t.threadId) && inScope(t)).map(t => t.threadId));
    for (const row of page.data) known.add(row.threadId);
    const needed = new Map();
    const parent = query.get("parentThreadId");
    if (parent && !query.has("cursor")) {
      for (const edge of links) {
        if (edge.parentId === parent && !known.has(edge.threadId)) needed.set(edge.threadId, edge.engine);
      }
    } else if (!parent) {
      const byId = new Map(links.map(e => [e.threadId, e]));
      for (const id of known) {
        let edge = byId.get(id);
        while (edge && !known.has(edge.parentId) && !needed.has(edge.parentId)) {
          needed.set(edge.parentId, edge.parentEngine);
          edge = byId.get(edge.parentId);
        }
      }
    }
    if (!needed.size) return page;
    const signal = AbortSignal.timeout(10_000);
    const requests = [...needed];
    for (let offset = 0; offset < requests.length; offset += 4) {
      const rows = await Promise.all(requests.slice(offset, offset + 4).map(async ([id, engine]) => {
        try {
          const scope = engine === "codex" ? "?storeId=personal" : "";
          const row = await api(`${conversationPath(engine)}/${encodeURIComponent(id)}${scope}`, { signal });
          if (row.threadId === id && inScope(row)) return row;
        } catch (error) {
          // A failed ancestor read leaves the child visible in its own project.
          // Child expansions have the pager's normal error and retry control.
          if (parent && error.status !== 404) throw error;
        }
      }));
      page.data.push(...rows.filter(Boolean));
      if (signal.aborted) break;
    }
    return page;
  };
}
