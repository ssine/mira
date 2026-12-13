import { decorateTraceDiagrams } from "./trace-diagrams.js";
import { Marked } from "./vendor/marked.js";
import markedCjkFriendly from "./vendor/marked-cjk-friendly.js";

// Share the same CJK delimiter rules in conversations and Markdown file previews.
// The tokenizer preserves source text, code spans/fences and normal GFM parsing.
const { emStrong } = markedCjkFriendly().tokenizer;
export const marked = new Marked({
  gfm: true,
  breaks: false,
  tokenizer: {
    emStrong(...args) {
      const token = emStrong.apply(this, args);
      // Keep CommonMark's whitespace rule: "**label **正文" cannot close bold.
      // marked-cjk-friendly 0.1.2 otherwise accepts this before a CJK character.
      return token && /\s$/u.test(token.text) ? false : token;
    },
  },
});

// Both readers sanitize and resolve their own links before adding interactive
// content. Only the conversation needs to preserve its follow-scroll behavior.
export function decorateMarkdown(root, beforeDiagramChange) {
  decorateTraceDiagrams(root, beforeDiagramChange);
  for (const table of root.querySelectorAll("table")) {
    if (table.parentElement?.closest("table, .trace-table-scroll")) continue;
    const scroll = document.createElement("div");
    scroll.className = "trace-table-scroll";
    scroll.tabIndex = 0;
    scroll.setAttribute("role", "region");
    scroll.setAttribute("aria-label", "表格，可横向滚动");
    table.replaceWith(scroll);
    scroll.append(table);
    let listDepth = 0, itemDepth = 0, quoteDepth = 0;
    for (let ancestor = scroll.parentElement; ancestor && ancestor !== root; ancestor = ancestor.parentElement) {
      if (ancestor.tagName === "UL" || ancestor.tagName === "OL") listDepth++;
      else if (ancestor.tagName === "LI") itemDepth++;
      else if (ancestor.tagName === "BLOCKQUOTE") quoteDepth++;
    }
    if (listDepth || itemDepth || quoteDepth) {
      const parts = [];
      if (listDepth) parts.push(`${listDepth} * var(--markdown-list-padding)`);
      if (itemDepth) parts.push(`${itemDepth} * var(--markdown-item-padding)`);
      if (quoteDepth) parts.push(`${quoteDepth} * var(--markdown-quote-inset)`);
      scroll.style.setProperty("--trace-table-inset", `calc(${parts.join(" + ")})`);
    }
  }
}
