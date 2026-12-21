// Exercise the shipped parser and the actual file reader in a real browser.
export async function runMarkdownChecks() {
  const { decorateMarkdown, marked } = await import('/markdown.js');
  const { FileReader } = await import('/file-preview.js');
  const { default: purify } = await import('/vendor/dompurify.js');
  const assert = (ok, message) => { if (!ok) throw new Error(message); };
  const waitForDiagrams = async root => {
    const end = Date.now() + 20000;
    while (root.querySelectorAll('.trace-diagram-preview img').length !== 2 ||
           !root.querySelector('.trace-diagram details[open]')) {
      if (Date.now() > end) throw new Error('File diagrams or source fallback missing');
      await new Promise(resolve => setTimeout(resolve, 50));
    }
  };
  const source = [
    '# 邮件草稿', '**主送：**account；reviewer', '**抄送：**finance',
    '**Review 时还需注意一处：**你贴出的回复。',
    String.raw`下面按**输入 $\rightarrow$ 处理 $\rightarrow$ 输出**介绍，甲 $\neq$ 乙。`,
    String.raw`$$\frac{1}{2}$$`,
    '$$' + 'x+'.repeat(120) + 'y$$',
    '| 部门 | 接口人 |\n|---|---|\n| **部门：**AI Infra | account |',
    '`**主送：**account`', '```md\n**抄送：**finance\n```',
    '```mermaid\nflowchart LR\n A[开始] --> B[结束]\n```',
    '```flowchart\nflowchart TD\n A --> B\n```',
    '```mermaid\nflowchart TD\n A[broken\n```',
    '| 甲 | 乙 | 丙 |\n|---|---|---|\n|' + '宽表内容'.repeat(10).concat('|').repeat(3),
    '<img src="data:," onerror="alert(1)">',
    '[unsafe](javascript:alert(1))',
  ].join('\n\n');
  const card = document.createElement('article');
  card.className = 'trace-card assistant';
  const conversation = document.createElement('div');
  conversation.className = 'trace-body markdown-body';
  card.append(conversation);
  const host = document.createElement('section');
  host.className = 'file-reader';
  host.style.width = '560px';
  document.body.append(card, host);
  const reader = new FileReader(host);
  reader.toolbar = document.createElement('div');
  reader.status = document.createElement('p');
  reader.body = document.createElement('div');
  reader.body.className = 'file-reader-body';
  host.append(reader.toolbar, reader.status, reader.body);
  reader.text = source;
  reader.stat = { size: new TextEncoder().encode(source).length };
  reader.markdown = true;
  reader.baseLine = 1;
  reader.ref = { nodeId: 'fixture', path: '/work/draft.md' };
  reader.enableTextMode();
  try {
    conversation.innerHTML = purify.sanitize(marked.parse(source));
    decorateMarkdown(conversation);
    reader.renderText();
    const file = host.querySelector('.file-markdown');
    for (const property of ['fontSize', 'lineHeight', 'fontFamily', 'overflowWrap']) {
      assert(getComputedStyle(file)[property] === getComputedStyle(conversation)[property], 'matching prose ' + property);
    }
    for (const root of [conversation, file]) {
      const bold = [...root.querySelectorAll('strong')].map(el => el.textContent);
      assert(JSON.stringify(bold) === JSON.stringify(['主送：', '抄送：', 'Review 时还需注意一处：', '输入 → 处理 → 输出', '部门：']), 'all CJK labels render bold');
      assert(Number(getComputedStyle(root.querySelector('strong')).fontWeight) > Number(getComputedStyle(root).fontWeight), 'bold is visually emphasized');
      assert(root.querySelectorAll('.trace-table-scroll > table').length === 2, 'tables scroll locally');
      assert(root.querySelector('pre code').textContent.trim() === '**抄送：**finance', 'fenced code stays literal');
      assert(root.querySelector('p code').textContent === '**主送：**account', 'inline code stays literal');
      const inline = [...root.querySelectorAll('math:not([display="block"])')];
      assert(inline.map(el => el.textContent).join('') === '→→≠', 'inline symbols render exactly once');
      for (const symbol of inline) {
        const style = getComputedStyle(symbol.parentElement);
        assert(style.overflowX === 'visible' && style.overflowY === 'visible', 'inline symbols cannot create scrollbars');
      }
      const [top, bottom] = root.querySelector('math mfrac').children;
      assert(top.getBoundingClientRect().bottom <= bottom.getBoundingClientRect().top, 'native MathML lays out the fraction');
      const wide = root.querySelectorAll('.math-display .katex')[1];
      assert(getComputedStyle(wide).overflowY === 'hidden', 'display math never has a vertical scrollbar');
      assert(wide.scrollWidth > wide.clientWidth && root.scrollWidth <= root.clientWidth + 1, 'wide math scrolls locally');
      assert(!root.querySelector('[onerror], a[href^="javascript:"]'), 'sanitization remains active');
    }
    await waitForDiagrams(file);
    const table = file.querySelectorAll('.trace-table-scroll')[1];
    assert(table.scrollWidth > table.clientWidth && file.scrollWidth <= file.clientWidth + 1, 'wide table stays inside file');
    const figure = file.querySelector('.trace-diagram');
    const image = figure.querySelector('img');
    assert(image.naturalWidth > 0 && !file.querySelector('svg'), 'decoded diagram stays isolated');
    assert(figure.querySelector('details pre > button') && !figure.querySelector('details').open, 'diagram source supports copying');
    assert(file.querySelector('details[open] code').textContent.includes('A[broken'), 'invalid graph exposes its source');
    figure.querySelector('.trace-diagram-zoom').click();
    reader.search.value = '开始';
    reader.search.dispatchEvent(new Event('input'));
    assert(image.isConnected && image.parentElement.classList.contains('trace-diagram-expanded'), 'search preserves diagram zoom');
    assert(reader.status.textContent.includes('匹配 1 次'), 'search counts the original Markdown');
    reader.source = true;
    reader.renderText();
    assert(!reader.status.textContent.includes('切换原文'), 'source mode clears the reading hint');
    assert(!host.querySelector('.file-markdown'), 'source view hides rendered output');
    assert(host.querySelector('.file-source').textContent.includes('**主送：**account'), 'source preserves original Markdown');
    reader.split = true;
    reader.renderText();
    await waitForDiagrams(host);
    const split = host.querySelector('.file-markdown');
    const original = host.querySelector('.file-source');
    if (getComputedStyle(reader.body).display === 'grid') {
      assert(split.getBoundingClientRect().right <= original.getBoundingClientRect().left, 'split preview stays in its column');
    }
    assert(original.querySelector('mark')?.textContent === '开始', 'source highlights the query');
    assert(host.querySelector('.file-markdown strong').textContent === '主送：', 'split view also renders CJK bold');
    assert(reader.text === source, 'rendering never rewrites the file source');
    return { passed: true, cases: ['prose typography', 'CJK bold', 'inline and display math', 'wide tables', 'file diagrams', 'search', 'literal code', 'sanitization', 'source and split views'] };
  } finally {
    card.remove();
    host.remove();
  }
}

// Standalone runner: node tests/markdown_browser.mjs [playwright-module]
if (typeof window === 'undefined') {
  const { default: assert } = await import('node:assert/strict');
  const { readFile } = await import('node:fs/promises');
  const { createServer } = await import('node:http');
  const root = new URL('../', import.meta.url);
  const source = await readFile(new URL('node/internal/webassets/webassets.go', root), 'utf8');
  const csp = source.match(/const contentSecurityPolicy = "([^"]+)"/)[1];
  const server = createServer(async (request, response) => {
    try {
      const path = new URL(request.url, 'http://localhost').pathname;
      const file = path === '/tests/markdown_browser.mjs' ? new URL('.' + path, root)
        : new URL('node/internal/webassets/web' + path, root);
      const data = path === '/' ? '<!doctype html><html data-theme="light"><meta charset="utf-8"><link rel="stylesheet" href="/styles.css"><link rel="stylesheet" href="/file-preview.css"><body></body></html>' : await readFile(file);
      response.writeHead(200, { 'Content-Type': path === '/' ? 'text/html' : path.endsWith('.css') ? 'text/css' : 'text/javascript', 'Content-Security-Policy': csp });
      response.end(data);
    } catch { response.writeHead(404); response.end(); }
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  let browser;
  try {
    const { chromium } = await import(process.argv[2] ?? 'playwright');
    browser = await chromium.launch({ headless: true });
    const page = await browser.newPage();
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => {
      if (message.type() === 'error' && /content security policy/i.test(message.text())) errors.push(message.text());
    });
    await page.goto(`http://127.0.0.1:${server.address().port}/`);
    const result = await page.evaluate(async () => (await import('/tests/markdown_browser.mjs')).runMarkdownChecks());
    assert.equal(result.passed, true);
    assert.deepEqual(errors, []);
    console.log('Markdown browser checks passed:', result.cases.join(', '));
  } finally {
    await browser?.close();
    await new Promise(resolve => server.close(resolve));
  }
}
