import { sidebarAction, closeSidebar } from "./sidebar_browser_helpers.mjs";
// Real-browser shell regression against a disposable Mira Server.
// Usage: MIRA_SERVER_URL=http://127.0.0.1:8787 MIRA_TEST_ADMIN_PASSWORD=... node tests/web_shell_browser.mjs [playwright-module]
import assert from "node:assert/strict";
import fs from "node:fs/promises";

const { chromium } = await import(process.argv[2] ?? "playwright");
const serverUrl = (process.env.MIRA_SERVER_URL ?? "http://127.0.0.1:8787").replace(/\/$/, "");
const password = process.env.MIRA_TEST_ADMIN_PASSWORD ?? "mira-local-admin-password";
const screenshotDirectory = process.env.MIRA_WEB_SCREENSHOT_DIR;

let browser;
try {
  browser = await chromium.launch({ headless: true });
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } });
  const page = await context.newPage();
  const pageErrors = [];
  const cspErrors = [];
  const threadA = "00000000-0000-4000-8000-0000000000a1";
  const threadB = "00000000-0000-4000-8000-0000000000b2";
  // Keep navigation fixtures in the visible seven-day window as the date moves.
  const updatedAt = new Date().toISOString();
  const summary = (threadId) => ({ threadId, title: `Conversation ${threadId}`, updatedAt, itemCount: 1 });
  await page.route("**/v1/codex/threads?*", (route) => route.fulfill({ json: { data: [summary(threadA)] } }));
  await page.route(/\/v1\/codex\/threads\/[^/?]+\?storeId=personal$/, (route) => route.fulfill({ json: summary(threadB) }));
  await page.route("**/v1/codex/threads/*/transcript?*", (route) => {
    const threadId = new URL(route.request().url()).pathname.split("/").at(-2);
    const body = `History ${threadId}\n\n\`\`\`mermaid\nflowchart TD\n A["任务"] --> B["服务组生命周期"]\n\`\`\``;
    return route.fulfill({ json: { generation: 1, trace: [{ key: "message", turnId: "turn", kind: "assistant", body }] } });
  });
  page.on("pageerror", (error) => pageErrors.push(error.message));
  page.on("console", (message) => {
    if (message.type() === "error" && /content security policy/i.test(message.text())) cspErrors.push(message.text());
  });

  await page.goto(serverUrl, { waitUntil: "networkidle" });
  await page.locator("#loginView:not(.hidden)").waitFor();
  assert.equal(await page.locator("html").getAttribute("data-theme"), "light");
  await page.locator("#password").fill(password);
  await page.locator("#loginForm button[type=submit]").click();
  await page.locator("#dashboardView:not(.hidden)").waitFor();
  assert.equal(await page.locator("#globalNav").isVisible(), true);
  assert.equal(await page.locator("#globalNodes").getAttribute("aria-current"), "page");
  assert.equal(await page.locator(".metrics article").count(), 4);
  assert.equal(await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue("--highlight").trim()), "#086d69");

  if (screenshotDirectory) {
    await fs.mkdir(screenshotDirectory, { recursive: true });
    await page.screenshot({ path: `${screenshotDirectory}/dashboard-light.png`, fullPage: true });
  }

  await page.locator("#globalAgent").click();
  await page.locator("#agentView:not(.hidden)").waitFor();
  assert.equal(await page.locator("#globalAgent").getAttribute("aria-current"), "page");
  assert.equal(await page.locator(".chat-shell").count(), 1);
  assert.equal(await page.locator(".topbar").isVisible(), false, "chat has its own dedicated shell");
  assert.ok(await page.evaluate(() => document.documentElement.scrollHeight <= window.innerHeight + 1));
  assert.equal(await page.locator("#agentThreadDrawer").getAttribute("aria-hidden"), "false");
  assert.equal(await page.locator("#agentNavMenuToggle").isVisible(), true);
  assert.equal(await page.locator("#agentThreadDrawer").evaluate(el => getComputedStyle(el).colorScheme), "light");
  assert.equal(await page.locator(".conversation-card").evaluate(el => getComputedStyle(el, "::before").content), "none",
    "no solid header covers the transcript");
  await closeSidebar(page);
  assert.equal(await page.locator("#agentThreadDrawer").getAttribute("aria-hidden"), "true");
  await page.locator("#agentThreadDrawerToggle").click();
  if (screenshotDirectory) await page.screenshot({ path: `${screenshotDirectory}/agent-light.png`, fullPage: true });

  await page.locator(`[data-thread-id="${threadA}"]`).click();
  await page.waitForURL(`**/?thread=${threadA}`);
  await page.locator(".trace-card.assistant").filter({ hasText: `History ${threadA}` }).waitFor();
  await page.locator(".trace-card.assistant .trace-diagram-preview img").waitFor();
  assert.ok(await page.locator(".trace-diagram-preview img").evaluate(image => image.naturalWidth > 0));
  await page.locator(".trace-diagram summary").click();
  assert.equal(await page.locator(".trace-diagram code").isVisible(), true);
  await page.reload({ waitUntil: "networkidle" });
  await page.locator(".trace-card.assistant").filter({ hasText: `History ${threadA}` }).waitFor();
  // A bookmarked conversation outside the recent list must still resolve.
  await page.goto(`${serverUrl}/?thread=${threadB}`, { waitUntil: "networkidle" });
  await page.locator(".trace-card.assistant").filter({ hasText: `History ${threadB}` }).waitFor();
  await page.goBack();
  await page.locator(".trace-card.assistant").filter({ hasText: `History ${threadA}` }).waitFor();
  await page.locator("#agentNewThread").click();
  await page.waitForURL("**/?view=agent");
  await page.goBack();
  await page.locator(".trace-card.assistant").filter({ hasText: `History ${threadA}` }).waitFor();
  await sidebarAction(page, "agentHome");
  await page.locator("#logoutButton").click();
  await page.locator("#loginView:not(.hidden)").waitFor();
  await page.goto(`${serverUrl}/?thread=${threadA}`);
  await page.locator("#loginView:not(.hidden)").waitFor();
  await page.locator("#password").fill(password);
  await page.locator("#loginForm button[type=submit]").click();
  await page.locator(".trace-card.assistant").filter({ hasText: `History ${threadA}` }).waitFor();

  await sidebarAction(page, "agentMotionToggle");
  assert.equal(await page.locator("html").getAttribute("data-motion"), "reduced");
  await sidebarAction(page, "agentThemeToggle");
  assert.equal(await page.locator("html").getAttribute("data-theme"), "dark");
  assert.equal(await page.evaluate(() => localStorage.getItem("mira.theme")), "dark");
  await page.reload({ waitUntil: "networkidle" });
  assert.equal(await page.locator("html").getAttribute("data-theme"), "dark");
  await page.locator("#agentView:not(.hidden)").waitFor();
  assert.equal(await page.locator("html").getAttribute("data-motion"), "reduced");
  assert.equal(await page.locator("#conversationScroll").evaluate(el => getComputedStyle(el).transitionDuration), "0s");
  assert.equal(await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue("--accent").trim()), "#d3b3f7");
  await sidebarAction(page, "agentHome");

  await page.setViewportSize({ width: 390, height: 844 });
  assert.equal(await page.locator("#globalNodes").isVisible(), true);
  assert.equal(await page.locator("#logoutButton").isVisible(), true);
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1));
  if (screenshotDirectory) await page.screenshot({ path: `${screenshotDirectory}/dashboard-mobile-dark.png`, fullPage: true });

  assert.deepEqual(pageErrors, []);
  assert.deepEqual(cspErrors, []);
  console.log("PASS: Mira shell login, CSP-safe theme bootstrap, global navigation, theme persistence and narrow layout");
} finally {
  await browser?.close();
}
