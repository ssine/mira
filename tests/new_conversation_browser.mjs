// New conversation: shortcuts, directory suggestions and continuing an earlier
// conversation, against the real Web sources and IndexedDB drafts.
import assert from "node:assert/strict";
import { startDraftFixture } from "./composer_drafts_fixture.mjs";
import { sidebarAction } from "./sidebar_browser_helpers.mjs";
const { chromium } = await import(process.argv[2] ?? "playwright");

const a = "00000000-0000-4000-8000-0000000000a1", created = "00000000-0000-4000-8000-0000000000c3";
const alpha = "20000000-0000-4000-8000-00000000000a";
const nodeId = "00000000-0000-4000-8000-000000000001";
const accounts = { alpha: "10000000-0000-4000-8000-00000000000a", beta: "10000000-0000-4000-8000-00000000000b" };

const cwd = page => page.locator("#conversationCwd").inputValue();
const directories = page => page.locator(".suggest-directory").evaluateAll(buttons => buttons.map(button => ({
  name: button.querySelector(".suggest-directory-name").firstChild.textContent, why: button.querySelector(".suggest-directory-why").textContent,
  checked: button.getAttribute("aria-checked") === "true", key: button.querySelector("kbd").textContent })));
const focused = (page, selector) => page.locator(selector).evaluate(element => element === document.activeElement);
const state = async fixture => (await fetch(`${fixture.origin}/__test/suggest`)).json();
async function type(page, text) {
  await page.locator("#conversationInput").fill(text);
}
async function newConversation(page) {
  await page.keyboard.press("Alt+n");
  await page.locator("#newConversationSuggest:not([hidden]) .suggest-directory").first().waitFor();
  await page.waitForFunction(() => document.activeElement?.id === "conversationInput");
}

let browser;
const fixture = await startDraftFixture({ suggestTest: true });
const withAccounts = await startDraftFixture({ suggestTest: true, accountsTest: true });
try {
  browser = await chromium.launch({ headless: true });
  {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } });
    const page = await context.newPage(), errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(`${fixture.origin}/?thread=${a}`);
    await page.locator(".trace-card.assistant").waitFor();
    assert.equal(await page.locator("#newConversationSuggest").isHidden(), true, "an open conversation shows no suggestions");

    // Alt+N starts a new conversation where the user was and focuses the editor.
    await newConversation(page);
    assert.equal(new URL(page.url()).searchParams.get("thread"), null);
    assert.equal(await cwd(page), "/work");
    let list = await directories(page);
    assert.deepEqual(list.map(item => item.name), ["work", "alpha", "beta"], "the origin, then recently used directories");
    assert.deepEqual(list[0], { name: "work", why: "刚才所在的目录；默认目录", checked: true, key: "Alt+1" });
    assert.equal(list[1].why, "最近用过");
    assert.deepEqual(await page.locator("[data-suggest-other] option").allTextContents(), ["共 1 个，选一个…", "gamma — Draft fixture · /repo/gamma"]);
    assert.equal(await page.locator(".suggest-continuation").count(), 0, "an empty draft offers no continuation");

    assert.ok(await page.locator(".recent-thread").count() > 0, "recent conversations are available before typing");

    // A draft whose similar conversations concentrate elsewhere moves there on
    // its own, without disturbing the text or the caret.
    await type(page, "投影仪又连不上了");
    await page.waitForFunction(() => document.querySelector("#conversationCwd").value === "/repo/alpha");
    assert.equal(await page.locator("#conversationInput").inputValue(), "投影仪又连不上了");
    assert.equal(await focused(page, "#conversationInput"), true, "moving the draft keeps the editor focused");
    assert.equal(await page.locator(".suggest-note").textContent(), "已根据输入自动切换");
    list = await directories(page);
    assert.deepEqual(list.map(item => [item.name, item.checked]), [["alpha", true], ["work", false], ["beta", false]]);
    assert.equal(list[0].why, "和《投影仪排查 1》等 3 个对话相似");
    assert.equal(list[1].why, "和《Draft b2》相似；刚才所在的目录；默认目录");
    assert.deepEqual(await page.locator(".suggest-continuation-title").allTextContents(), ["投影仪排查 1", "投影仪排查 2", "投影仪排查 3", "Draft b2"]);
    assert.match(await page.locator("#conversationMeta").textContent(), /alpha/);
    // The draft follows the directory instead of staying behind under the old one.
    await page.waitForFunction(() => document.querySelector("#conversationDraftStatus").getAttribute("aria-busy") !== "true");
    const drafts = await page.evaluate(async () => {
      const { ComposerDrafts } = await import("/composer-drafts.js");
      const store = new ComposerDrafts(), key = cwd => `personal:new:${JSON.stringify(["00000000-0000-4000-8000-000000000001", cwd])}:`;
      return [await store.read(key("/work")), await store.read(key("/repo/alpha"))].map(draft => draft?.text ?? null);
    });
    assert.deepEqual(drafts, [null, "投影仪又连不上了"]);

    // Alt+2 picks another candidate; a manual choice is never overridden again.
    await page.keyboard.press("Alt+2");
    await page.waitForFunction(() => document.querySelector("#conversationCwd").value === "/work");
    assert.equal(await page.locator(".suggest-note").count(), 0);
    assert.equal(await page.locator("#conversationInput").inputValue(), "投影仪又连不上了");
    const before = (await state(fixture)).queries.length;
    await type(page, "投影仪又连不上了，再看看");
    await page.waitForFunction(async count => (await (await fetch("/__test/suggest")).json()).queries.length > count, before);
    await page.waitForTimeout(200);
    assert.equal(await cwd(page), "/work", "typing more does not undo a manual choice");

    // Enter sends the text unchanged from the selected directory.
    await page.keyboard.press("Enter");
    await page.waitForFunction(id => new URL(location.href).searchParams.get("thread") === id, created);
    let starts = (await state(fixture)).starts;
    assert.equal(starts.length, 1);
    assert.equal(starts[0].cwd, "/work");
    await page.waitForFunction(() => document.querySelector("#newConversationSuggest").hidden);

    // Evenly split evidence only reorders the candidates.
    await newConversation(page);
    assert.equal(await cwd(page), "/work");
    await type(page, "混合的问题");
    await page.locator(".suggest-continuation").first().waitFor();
    assert.equal(await cwd(page), "/work");
    assert.equal(await page.locator(".suggest-note").count(), 0);

    // A failing suggestion read leaves the plain candidates and never blocks sending.
    await fetch(`${fixture.origin}/__test/suggest`, { method: "POST", body: JSON.stringify({ fail: true }) });
    await type(page, "投影仪第三次");
    await page.waitForFunction(() => !document.querySelector(".suggest-continuation"));
    assert.deepEqual((await directories(page)).map(item => item.name), ["work", "alpha", "beta"]);
    await fetch(`${fixture.origin}/__test/suggest`, { method: "POST", body: JSON.stringify({ fail: false }) });

    // Any other directory can be chosen from the full list; it then leads the candidates.
    await type(page, "");
    await page.locator("[data-suggest-other]").selectOption({ label: "gamma — Draft fixture · /repo/gamma" });
    await page.waitForFunction(() => document.querySelector("#conversationCwd").value === "/repo/gamma");
    list = await directories(page);
    assert.deepEqual(list[0], { name: "gamma", why: "已选择", checked: true, key: "" });
    assert.deepEqual(list.slice(1).map(item => item.key), ["Alt+1", "Alt+2", "Alt+3"]);
    await page.locator('.suggest-directory:has-text("alpha")').click();
    await page.waitForFunction(() => document.querySelector("#conversationCwd").value === "/repo/alpha");

    // Continuing an earlier conversation moves the text into its editor, unsent.
    await type(page, "投影仪接着上次的");
    await page.locator(".suggest-continuation").first().waitFor();
    await page.locator(".suggest-continuation").first().click();
    await page.waitForFunction(id => new URL(location.href).searchParams.get("thread") === id, alpha);
    await page.waitForFunction(() => document.querySelector("#conversationInput").value === "投影仪接着上次的" && document.activeElement?.id === "conversationInput");
    starts = (await state(fixture)).starts;
    assert.equal(starts.length, 1, "continuing does not create a conversation");
    await newConversation(page);
    assert.equal(await page.locator("#conversationInput").inputValue(), "", "the new conversation keeps no copy of the moved text");

    // The menu entry and the sidebar search shortcut.
    await page.locator(`[data-thread-id="${a}"]`).click();
    await page.locator(".trace-card.assistant").waitFor();
    await sidebarAction(page, "agentNewConversation");
    await page.waitForFunction(() => document.activeElement?.id === "conversationInput" && !new URL(location.href).searchParams.get("thread"));
    assert.equal(await page.locator("#agentNavMenu").isVisible(), false);
    await page.keyboard.press("Control+k");
    assert.equal(await focused(page, "#agentThreadSearch"), true);
    // Shortcuts stay out of the way of modal dialogs.
    await page.keyboard.press("Escape");
    await sidebarAction(page, "agentNewProject");
    await page.locator("#projectDialog[open]").waitFor();
    await page.keyboard.press("Control+k");
    assert.equal(await focused(page, "#agentThreadSearch"), false);
    await page.keyboard.press("Escape");
    assert.deepEqual(errors, []);
    await context.close();
  }
  {
    // Narrow touch layout: the drawer opens for search and the panel fits.
    const context = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true });
    const page = await context.newPage(), errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(`${fixture.origin}/?thread=${a}`);
    await page.locator(".trace-card.assistant").waitFor();
    await sidebarAction(page, "agentNewConversation");
    await page.locator("#newConversationSuggest:not([hidden]) .suggest-directory").first().waitFor();
    assert.equal(await page.locator("#agentThreadDrawer").getAttribute("aria-hidden"), "true", "the overlaid sidebar closes");
    await type(page, "投影仪又连不上了");
    await page.waitForFunction(() => document.querySelector("#conversationCwd").value === "/repo/alpha");
    const fit = await page.evaluate(() => {
      const scroller = document.querySelector("#conversationScroll"), panel = document.querySelector("#newConversationSuggest").getBoundingClientRect();
      return { overflow: scroller.scrollWidth - scroller.clientWidth, left: panel.left, right: window.innerWidth - panel.right,
        targets: [...document.querySelectorAll(".suggest-directory, .suggest-continuation")].map(button => button.getBoundingClientRect().height) };
    });
    assert.equal(fit.overflow, 0);
    assert.ok(fit.left >= 0 && fit.right >= 0, JSON.stringify(fit));
    assert.ok(fit.targets.every(height => height >= 44), JSON.stringify(fit.targets));
    await page.keyboard.press("Control+k");
    assert.equal(await page.locator("#agentThreadDrawer").getAttribute("aria-hidden"), "false");
    assert.equal(await focused(page, "#agentThreadSearch"), true);
    assert.deepEqual(errors, []);
    await context.close();
  }
  {
    // A new conversation uses the account of the last message sent on this
    // machine, not the account of the conversation that happened to be open.
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } });
    const page = await context.newPage(), errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(`${withAccounts.origin}/?thread=${a}`);
    await page.locator(".trace-card.assistant").waitFor();
    assert.equal(await page.locator("#conversationAccount").inputValue(), accounts.alpha, "the open conversation shows its own account");
    // Without a record of this browser's own sends, the most recently active conversation decides.
    await newConversation(page);
    assert.equal(await page.locator("#conversationAccount").inputValue(), accounts.beta);
    await page.evaluate(([node, account]) => localStorage.setItem("mira.lastSendAccount", JSON.stringify({ [node]: { account, at: Date.now() } })), [nodeId, accounts.alpha]);
    await page.locator(`[data-thread-id="00000000-0000-4000-8000-0000000000b2"]`).click();
    await page.locator(".trace-card.assistant").waitFor();
    assert.equal(await page.locator("#conversationAccount").inputValue(), accounts.beta);
    await newConversation(page);
    assert.equal(await page.locator("#conversationAccount").inputValue(), accounts.alpha);
    // Changing the account of an unsent conversation keeps what was typed.
    await type(page, "换个账号也不丢");
    await page.locator("#conversationAccount").selectOption(accounts.beta);
    await page.waitForFunction(() => !document.querySelector("#conversationInput").disabled);
    assert.equal(await page.locator("#conversationInput").inputValue(), "换个账号也不丢");
    assert.deepEqual(errors, []);
    await context.close();
  }
  console.log("new conversation suggestions regression passed");
} finally {
  await browser?.close();
  await fixture.close();
  await withAccounts.close();
}
