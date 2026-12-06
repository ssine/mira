import assert from "node:assert/strict";
import { startQuestionFixture, questionThread } from "./claude_questions_fixture.mjs";

const { chromium } = await import(process.argv[2] ?? "playwright");
const fixture = await startQuestionFixture({ engine: "antigravity" });
const browser = await chromium.launch({ headless: true });
try {
  const page = await browser.newPage({ viewport: { width: 1200, height: 900 } });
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
  assert.deepEqual(errors, []);
  console.log("PASS: Antigravity question labels, automatic permission projection, answer, reload and legacy permissions");
} finally {
  await browser.close();
  await fixture.close();
}
