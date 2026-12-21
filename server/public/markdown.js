import { decorateTraceDiagrams } from "./trace-diagrams.js";
import { renderToString } from "./vendor/katex.js";
import { Marked } from "./vendor/marked.js";
import markedCjkFriendly from "./vendor/marked-cjk-friendly.js";

// Tokenize before Markdown consumes TeX escapes, subscripts or line breaks.
// Backticks and unescaped dollars end the search.
const inlineMath = /\$(?!\s)((?:\\.|[^\\$`\n])+)\$/;
const displayMath = /\$\$((?:\\[\s\S]|[^\\$`])+)\$\$/;
const mathPattern = `${displayMath.source}|${inlineMath.source}`;
const mathStart = new RegExp(`^(?:${mathPattern})`);
const mathMask = new RegExp(mathPattern, "g");
const mathBlock = new RegExp(`^ {0,3}${displayMath.source}[ \\t]*(?:\\n|$)`);

function validInline(text, next) {
  // Don't pair prices ($5–$10) or variables ($HOME/$USER). A TeX command
  // makes the intent clear even without spaces, as in A$\rightarrow$B.
  return !/\s$/.test(text) && (text.includes("\\") || !/[a-zA-Z0-9{\\]/.test(next));
}

function renderMath({ raw, text, display }) {
  try {
    // Keep only presentation MathML. DOMPurify unwraps semantics/annotation,
    // which would leave a second, visible copy of the TeX in both readers.
    const html = renderToString(text, {
      output: "mathml", displayMode: display, trust: false, strict: "ignore", maxSize: 20,
    }).replace("<semantics>", "").replace(/<annotation [^>]*>[\s\S]*?<\/annotation><\/semantics>/, "");
    return display ? `<span class="math-display">${html}</span>` : html;
  } catch {
    // Preserve malformed formulas as escaped text, including their delimiters.
    return this.parser.renderer.text({ text: raw });
  }
}

const mathExtensions = [
  {
    name: "inlineMath", level: "inline",
    start(src) { return src.indexOf("$"); },
    tokenizer(src) {
      // Marked also sets inLink while parsing plain-text image alt attributes.
      if (src[0] !== "$" || this.lexer.state.inRawBlock || this.lexer.state.inLink) return;
      const match = mathStart.exec(src);
      if (!match) {
        if (src.startsWith("$$")) return { type: "text", raw: "$$", text: "$$" };
        return;
      }
      const [raw, block, inline] = match;
      if (block ? !block.trim() : !validInline(inline, src.charAt(raw.length))) return;
      return { type: "inlineMath", raw, text: block ?? inline, display: !!block };
    },
    renderer: renderMath,
  },
  {
    name: "blockMath", level: "block",
    start(src) {
      // Marked passes the paragraph minus its first character. Only interrupt
      // at a real newline, never just after an opening backtick or backslash.
      // Limit the scan to this paragraph, leaving multiline code spans intact.
      const end = src.indexOf("\n\n");
      const paragraph = end < 0 ? src : src.slice(0, end);
      const index = paragraph.search(/\n {0,3}\$\$/);
      if (index >= 0 && !paragraph.includes("`")) return index + 1;
    },
    tokenizer(src) {
      const match = mathBlock.exec(src);
      if (!match || !match[1].trim()) return;
      return { type: "blockMath", raw: match[0], text: match[1], display: true };
    },
    renderer: renderMath,
  },
];

// Share the same CJK delimiter rules in conversations and Markdown file previews.
// The tokenizer preserves source text, code spans/fences and normal GFM parsing.
const { emStrong } = markedCjkFriendly().tokenizer;
export const marked = new Marked({
  gfm: true,
  breaks: false,
  extensions: mathExtensions,
  hooks: {
    // An asterisk inside $a*b$ must not close emphasis around the formula.
    emStrongMask(src) {
      return src.replace(mathMask, (raw, block, inline, offset) =>
        block || validInline(inline, src.charAt(offset + raw.length)) ? "a".repeat(raw.length) : raw);
    },
  },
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
