import assert from "node:assert/strict";
import { startQuestionFixture, questionThread, siblingThread } from "./claude_questions_fixture.mjs";

const { chromium } = await import(process.argv[2] ?? "playwright");
const fixture = await startQuestionFixture({ engine: "antigravity" });
const browser = await chromium.launch({ headless: true });
try {
  const context = await browser.newContext({ viewport: { width: 1200, height: 900 } });
  await context.addInitScript(() => { try { localStorage.setItem("mira.timeline.pinned", "1"); } catch { /* No storage. */ } });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  const url = fixture.origin + "/?thread=" + questionThread;
  const waiting = async () => {
    await page.waitForFunction(() => document.querySelector("#conversationActivityText")?.textContent === "Antigravity 等待你的回答");
    for (const selector of ["#conversationStatusLive", "#conversationStatusTitle"])
      assert.equal(await page.locator(selector).textContent(), "Antigravity 等待你的回答");
    assert.match(await page.locator("#conversationInput").getAttribute("placeholder"), /^Antigravity 等待你的回答/);
  };
  await page.goto(url);
  await waiting();
  // Direct URL load of a pinned Antigravity timeline waits for engine detection
  // instead of querying the Codex timeline endpoint.
  await page.locator("#conversationTimeline .timeline-chart").waitFor();
  const initialState = await (await page.request.get(fixture.origin + "/__test/state")).json();
  assert.deepEqual(initialState.wrongEngineTimelineRequests, [], "direct URL reload must not hit the Codex timeline endpoint");
  assert.ok(initialState.timelineRequests.length >= 1, "Antigravity timeline endpoint is loaded");
  assert.equal(await page.locator(".trace-card.question").count(), 1, "automatic tool permission must not create a question card");
  const form = page.locator("form[data-claude-question]");
  assert.equal(await form.locator("fieldset").count(), 3);
  // Reload also covers the stored projection and narrow layout.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.reload();
  await waiting();
  const inputs = form.locator("textarea");
  for (let i = 0; i < 3; i++) await inputs.nth(i).fill(["WSL", "Browser tests", "Keep the backup"][i]);
  await form.locator('button[type="submit"]').click();
  await page.waitForFunction(() => !document.querySelector("form[data-claude-question]"));
  const state = await (await page.request.get(fixture.origin + "/__test/state")).json();
  assert.deepEqual(state.answers[0].answers, {
    "这次部署到哪里？": "WSL", "需要执行哪些检查？": "Browser tests", "还有哪些要求？": "Keep the backup",
  });
  // Requests already emitted by an older Node still display the right engine.
  await page.request.post(fixture.origin + "/__test/control", { data: { action: "legacy-permission" } });
  await waiting();
  await form.locator('input[type="radio"]').click();
  await form.locator('button[type="submit"]').click();
  await page.waitForFunction(() => !document.querySelector("form[data-claude-question]"));
  await page.reload();
  await page.waitForFunction(() => document.querySelectorAll(".trace-card.question").length === 2);
  assert.equal(await page.locator("form[data-claude-question]").count(), 0, "answered questions must stay answered after reload");

  // Live workflow steps (update_steps) appear above the composer and also drive
  // Antigravity timeline refreshes as polling observes new events.
  await page.setViewportSize({ width: 1200, height: 900 });
  const beforeTimeline = (await (await page.request.get(fixture.origin + "/__test/state")).json()).timelineRequests.length;
  await page.request.post(fixture.origin + "/__test/control", { data: { action: "steps", steps: [
    { status: "done", title: "Inspect timeline query" },
    { status: "in_progress", title: "Wire live steps panel" },
    { status: "pending", title: "Run regression suite" },
  ] } });
  const steps = page.locator("#conversationSteps");
  await steps.waitFor({ state: "visible" });
  assert.equal(await steps.evaluate(el => el.open), true, "active turn opens the workflow steps checklist");
  assert.equal(await page.locator("#conversationStepsSummary").textContent(), "1/3");
  assert.equal(await page.locator("#conversationStepsCurrent").textContent(), "Wire live steps panel");
  assert.equal(await steps.locator(".conversation-step").count(), 3);
  await page.waitForFunction(async prev => {
    const res = await fetch("/__test/state");
    return (await res.json()).timelineRequests.length > prev;
  }, beforeTimeline);

  // User collapse persists across subsequent step updates in the same running turn.
  await steps.locator("summary").click();
  await page.waitForFunction(() => !document.querySelector("#conversationSteps").open);
  await page.request.post(fixture.origin + "/__test/control", { data: { action: "steps", steps: [
    { status: "done", title: "Inspect timeline query" },
    { status: "done", title: "Wire live steps panel" },
    { status: "in_progress", title: "Run regression suite" },
  ] } });
  await page.waitForFunction(() => document.querySelector("#conversationStepsSummary")?.textContent === "2/3");
  assert.equal(await steps.evaluate(el => el.open), false, "user collapse stays collapsed across live updates");

  // Reading an image file renders an inline image card via the lazy /image endpoint.
  await page.request.post(fixture.origin + "/__test/control", { data: { action: "read-image" } });
  const img = page.locator(".trace-card.image img");
  await img.waitFor({ state: "visible" });
  await page.waitForFunction(() => {
    const el = document.querySelector(".trace-card.image img");
    return Boolean(el && el.complete && el.naturalWidth === 1 && el.naturalHeight === 1);
  });

  // When the turn completes with an assistant reply and all steps done, the
  // summary settles collapsed and the footer displays elapsed time, output speed, and cost.
  await page.request.post(fixture.origin + "/__test/control", { data: { action: "reply", text: "截图和步骤都已确认完成。" } });
  await page.request.post(fixture.origin + "/__test/control", { data: { action: "steps", steps: [
    { status: "done", title: "Inspect timeline query" },
    { status: "done", title: "Wire live steps panel" },
    { status: "done", title: "Run regression suite" },
  ] } });
  await page.request.post(fixture.origin + "/__test/control", { data: { action: "complete" } });
  await page.waitForFunction(() => document.querySelector("#conversationStepsSummary")?.textContent === "3/3" &&
    document.querySelector("#conversationStepsCurrent")?.textContent === "全部完成");
  assert.equal(await steps.evaluate(el => el.open), false, "completed steps settle collapsed");
  await page.waitForFunction(() => {
    const last = [...document.querySelectorAll(".trace-card.assistant")].at(-1);
    return Boolean(last &&
      last.querySelector(".trace-elapsed")?.textContent?.includes("30 秒") &&
      last.querySelector(".trace-rate")?.textContent?.includes("180 tok/s") &&
      last.querySelector(".trace-cost")?.textContent?.includes("$0.09"));
  });
  // An unopened Antigravity conversation receives projected token usage and
  // estimated price directly from GET /v1/antigravity/conversations with zero per-row fetches.
  await page.waitForFunction(id =>
    document.querySelector(`[data-thread-token-usage="${id}"]`)?.textContent === "45k in · 4k out" &&
    document.querySelector(`[data-thread-cost="${id}"]`)?.textContent === "· $0.14",
  siblingThread);

  // The title can arrive after the turn has finished with no change in
  // transcript length. Both the open conversation and the sidebar must follow it.
  await page.request.post(fixture.origin + "/__test/control", { data: { action: "title", status: "", title: "检查部署计划" } });
  await page.waitForFunction(id => document.querySelector("#conversationTitle")?.textContent === "检查部署计划" &&
    document.querySelector(`[data-thread-row="${id}"] strong`)?.textContent === "检查部署计划" &&
    document.querySelector(`[data-thread-cost="${id}"]`)?.textContent === "· $0.09", questionThread);
  const finalState = await (await page.request.get(fixture.origin + "/__test/state")).json();
  assert.ok(finalState.imageRequests.length >= 1, "Antigravity image endpoint was fetched");
  assert.ok(finalState.costRequests.some(p => p.startsWith(`/v1/antigravity/sessions/${questionThread}/costs`)), "Antigravity costs endpoint was fetched");
  assert.deepEqual(finalState.siblingSummaryRequests, [], "unopened Antigravity list row must not trigger per-row summary fetches");
  assert.deepEqual(finalState.wrongEngineTimelineRequests, []);
  assert.deepEqual(errors, []);
  console.log("PASS: Antigravity questions, pinned timeline, workflow steps, inline images, and turn metrics footer");
} finally {
  await browser.close();
  await fixture.close();
}
