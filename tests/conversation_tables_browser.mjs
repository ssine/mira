// Real-browser regression for wide conversation tables (top-level, list-nested,
// deeply nested, blockquote-nested, narrow/intermediate/overflowing, desktop and mobile).
// Usage: node tests/conversation_tables_browser.mjs [playwright-module]
import assert from "node:assert/strict";
import { startTranscriptFixture, threadId } from "./transcript_images_fixture.mjs";

const { chromium } = await import(process.argv[2] ?? "playwright");
const fixture = await startTranscriptFixture();
let browser;

const tableRow = (cols, prefix) => `| ${Array.from({ length: cols }, (_, i) => `${prefix} ${i + 1}`).join(" | ")} |`;
const makeTable = (cols, cellText) => [
  tableRow(cols, "列标题"),
  `| ${Array.from({ length: cols }, () => "---").join(" | ")} |`,
  `| ${Array.from({ length: cols }, (_, i) => `${cellText} ${i + 1}`).join(" | ")} |`,
].join("\n");

const indent = (text, spaces) => text.split("\n").map(line => " ".repeat(spaces) + line).join("\n");
const quote = (text) => text.split("\n").map(line => `> ${line}`).join("\n");

const wideTable = makeTable(6, "这是一段足够宽的表格内容用于验证超出正文栏后居中展开");
const hugeTable = makeTable(9, "超宽表格单元格内容用于验证达到可用宽度上限后横向滚动且不裁切");
const narrowTable = makeTable(2, "短内容");
const mediumTable = makeTable(4, "中等宽度单元格内容测试平滑对齐");

const assistantMarkdown = [
  "顶层宽表：",
  "",
  wideTable,
  "",
  "- 一级列表里的宽表：",
  "",
  indent(wideTable, 2),
  "",
  "- 一级列表里的窄表：",
  "",
  indent(narrowTable, 2),
  "",
  "- 一级列表里的中等表：",
  "",
  indent(mediumTable, 2),
  "",
  "- 一级列表里的超宽表：",
  "",
  indent(hugeTable, 2),
  "",
  "- 一级列表：",
  "  - 二级嵌套列表里的宽表：",
  "",
  indent(wideTable, 4),
  "",
  "> 引用块里的宽表：",
  ">",
  quote(wideTable),
  "",
  "<table><thead><tr><th>外层</th></tr></thead><tbody><tr><td><table><tr><td>内嵌</td></tr></table></td></tr></tbody></table>",
].join("\n");

try {
  browser = await chromium.launch({ headless: true });
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 } });
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.on("console", message => {
    if (message.type() === "error" && /content security policy/i.test(message.text())) errors.push(message.text());
  });

  await page.goto(`${fixture.origin}/?thread=${threadId}`);
  await page.locator("#conversationTrace .trace-card.assistant").first().waitFor();
  await page.waitForFunction(() => {
    const card = document.querySelector("#agentView .conversation-card");
    return parseFloat(card?.style.getPropertyValue("--conversation-table-width") || "0") > 808;
  });

  await page.evaluate(({ assistantMarkdown, wideTable }) => {
    const { upsertTrace } = window.transcriptRegression;
    const card = upsertTrace("table-regression-assistant", "assistant", "Codex", assistantMarkdown, "完成", { turnId: "table-turn" });
    upsertTrace("table-regression-user", "user", "你", wideTable, "", { turnId: "table-turn" });
    card.scrollIntoView({ block: "start" });
  }, { assistantMarkdown, wideTable });

  await page.waitForSelector('.trace-card.assistant[data-trace-key="table-regression-assistant"] .trace-table-scroll');
  await page.locator('.trace-card.user[data-trace-key="table-regression-user"]').scrollIntoViewIfNeeded();
  await page.waitForSelector('.trace-card.user[data-trace-key="table-regression-user"] .trace-table-scroll');

  const measure = () => page.evaluate(() => {
    const scroll = document.getElementById("conversationScroll");
    const scrollStyle = getComputedStyle(scroll);
    const scrollRect = scroll.getBoundingClientRect();
    const contentLeft = scrollRect.left + parseFloat(scrollStyle.paddingLeft);
    const contentRight = scrollRect.left + scroll.clientWidth - parseFloat(scrollStyle.paddingRight);
    const contentWidth = contentRight - contentLeft;
    const card = document.querySelector('.trace-card.assistant[data-trace-key="table-regression-assistant"]');
    const cardRect = card.getBoundingClientRect();
    const wraps = [...card.querySelectorAll(".trace-table-scroll")].map(wrap => {
      const rect = wrap.getBoundingClientRect();
      const style = getComputedStyle(wrap);
      return {
        parentTag: wrap.parentElement.tagName,
        inset: wrap.style.getPropertyValue("--trace-table-inset"),
        left: rect.left,
        right: rect.right,
        width: rect.width,
        scrollWidth: wrap.scrollWidth,
        clientWidth: wrap.clientWidth,
        background: style.backgroundColor,
        nestedWraps: wrap.querySelectorAll(".trace-table-scroll").length,
      };
    });
    const userCard = document.querySelector('.trace-card.user[data-trace-key="table-regression-user"]');
    const userWrap = userCard.querySelector(".trace-table-scroll");
    const userCardRect = userCard.getBoundingClientRect();
    const userWrapRect = userWrap.getBoundingClientRect();
    return {
      canvasBg: getComputedStyle(document.querySelector("#agentView .conversation-card")).backgroundColor,
      contentLeft,
      contentRight,
      contentWidth,
      cardLeft: cardRect.left,
      cardRight: cardRect.right,
      cardWidth: cardRect.width,
      wraps,
      userCardWidth: userCardRect.width,
      userWrapWidth: userWrapRect.width,
      docOverflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  });

  const desktop = await measure();
  assert.equal(desktop.wraps.length, 8, "outer tables get wrapped once; inner nested HTML table is not re-wrapped");
  assert.equal(desktop.wraps[7].nestedWraps, 0, "table nested inside td does not create a second scroll wrapper");

  const [topWide, listWide, listNarrow, listMedium, listHuge, deepListWide, quoteWide] = desktop.wraps;
  assert.ok(desktop.contentWidth > 950, `desktop reading area should exceed prose width: ${desktop.contentWidth}`);
  assert.ok(topWide.width > desktop.cardWidth + 40, `top-level wide table expands past 808px: ${topWide.width}`);

  // Top-level, single-level list, two-level nested list and blockquote wide tables share the same expanded geometry.
  for (const [name, wrap] of [["listWide", listWide], ["deepListWide", deepListWide], ["quoteWide", quoteWide]]) {
    assert.ok(Math.abs(wrap.width - topWide.width) <= 2, `${name} width (${wrap.width}) matches top-level (${topWide.width})`);
    assert.ok(Math.abs(wrap.left - topWide.left) <= 2, `${name} left (${wrap.left}) matches top-level (${topWide.left})`);
    assert.ok(Math.abs(wrap.right - topWide.right) <= 2, `${name} right (${wrap.right}) matches top-level (${topWide.right})`);
    assert.ok(wrap.left >= desktop.contentLeft - 1, `${name} stays inside left reading bound`);
    assert.ok(wrap.right <= desktop.contentRight + 1, `${name} stays inside right reading bound`);
  }
  assert.equal(quoteWide.background, desktop.canvasBg, "blockquote breakout table paints on opaque canvas background");

  // Narrow table inside a list stays aligned with its list item text.
  assert.ok(listNarrow.width < desktop.cardWidth - 25, `narrow list table fits inside li: ${listNarrow.width}`);
  assert.ok(Math.abs(listNarrow.left - (desktop.cardLeft + 25)) <= 2, `narrow list table aligns with list inset: ${listNarrow.left} vs ${desktop.cardLeft + 25}`);

  // Medium table inside a list never overflows past the conversation bounds.
  assert.ok(listMedium.left >= desktop.contentLeft - 1 && listMedium.right <= desktop.contentRight + 1, "medium list table stays within bounds");

  // Overflowing list table clamps to the full reading width without right-edge clipping.
  assert.ok(Math.abs(listHuge.width - desktop.contentWidth) <= 2, `huge list table fills reading width: ${listHuge.width} vs ${desktop.contentWidth}`);
  assert.ok(Math.abs(listHuge.left - desktop.contentLeft) <= 2, `huge list table left aligns with scroll content: ${listHuge.left} vs ${desktop.contentLeft}`);
  assert.ok(Math.abs(listHuge.right - desktop.contentRight) <= 2, `huge list table right aligns with scroll content: ${listHuge.right} vs ${desktop.contentRight}`);
  assert.ok(listHuge.scrollWidth > listHuge.clientWidth, "huge list table scrolls locally once clamped");

  // User message table stays inside the user bubble.
  assert.ok(desktop.userWrapWidth <= desktop.userCardWidth + 1, "user message table does not break out");
  assert.ok(desktop.docOverflow <= 1, "desktop document has no horizontal overflow");

  // Mobile viewport: list-nested tables compensate list inset and stay within viewport bounds.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForFunction(() => {
    const card = document.querySelector("#agentView .conversation-card");
    const width = parseFloat(card?.style.getPropertyValue("--conversation-table-width") || "0");
    return width > 300 && width < 400;
  });
  await page.waitForTimeout(100);

  const mobile = await measure();
  const [mTopWide, mListWide, mListNarrow, , mListHuge, mDeepListWide, mQuoteWide] = mobile.wraps;
  for (const [name, wrap] of [["topWide", mTopWide], ["listWide", mListWide], ["listHuge", mListHuge], ["deepListWide", mDeepListWide], ["quoteWide", mQuoteWide]]) {
    assert.ok(Math.abs(wrap.width - mobile.contentWidth) <= 2, `mobile ${name} fills available width: ${wrap.width} vs ${mobile.contentWidth}`);
    assert.ok(wrap.left >= mobile.contentLeft - 1, `mobile ${name} does not clip left: ${wrap.left} vs ${mobile.contentLeft}`);
    assert.ok(wrap.right <= mobile.contentRight + 1, `mobile ${name} does not clip right: ${wrap.right} vs ${mobile.contentRight}`);
    assert.ok(wrap.scrollWidth > wrap.clientWidth, `mobile ${name} scrolls locally`);
  }
  assert.ok(Math.abs(mListNarrow.left - (mobile.cardLeft + 25)) <= 2, `mobile narrow list table stays indented: ${mListNarrow.left} vs ${mobile.cardLeft + 25}`);
  assert.ok(mobile.docOverflow <= 1, "mobile document has no horizontal overflow");

  assert.deepEqual(errors, []);
  console.log("PASS: top-level, list-nested, deeply nested and blockquote wide tables expand and stay bounded on desktop and mobile");
} finally {
  await browser?.close();
  await fixture.close();
}
