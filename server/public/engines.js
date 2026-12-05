export const conversationEngines = ["codex", "claude", "antigravity"];
export const engineLabel = engine => ({ claude: "Claude", antigravity: "Antigravity" })[engine] || "Codex";
export const isNativeEngine = engine => engine === "claude" || engine === "antigravity";
export const conversationPath = engine => isNativeEngine(engine) ? `/v1/${engine}/conversations` : "/v1/codex/threads";
