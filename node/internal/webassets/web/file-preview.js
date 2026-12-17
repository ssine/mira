import { miraFetch, routes } from "./endpoint-router.js";
import { mountVideo, thumbnailQueue } from './file-media.js';
import DOMPurify from '/vendor/dompurify.js';
import { decorateMarkdown, marked } from '/markdown.js';

const chunkBytes = 128 * 1024;
export const fileName = ref => (ref.archive && ref.archiveEntry || ref.path).replace(/[\\/]+$/, '').split(/[\\/]/).at(-1) || ref.path;
export const parentPath = value => {
  const parent = value.replace(/[\\/][^\\/]*$/, '') || '/';
  return /^[A-Za-z]:$/.test(parent) ? parent + (value.includes('\\') ? '\\' : '/') : parent;
};
export function resourceURL(ref, action = 'content', extra = {}) {
  const query = new URLSearchParams();
  for (const [key, value] of Object.entries({ ...ref, ...extra })) {
    if (['nodeId', 'path', 'archive', 'archiveEntry', 'archiveVersion', 'entryId', 'executionContext', 'userSessionId', 'action', 'cursor', 'download'].includes(key) && value != null) query.set(key, String(value));
  }
  return routes.url(`/v1/files/${action}?${query}`);
}
export function workspaceURL(ref, { site = false, sourceThreadId = '', line = null } = {}) {
  return `/files.html?${new URLSearchParams({ nodeId: ref.nodeId, path: ref.path, ...(ref.archive ? { archive: 'true', archiveEntry: ref.archiveEntry || '' } : {}), ...(ref.archiveVersion ? { archiveVersion:ref.archiveVersion } : {}), ...(ref.entryId != null ? { entryId: ref.entryId } : {}), ...(line ? { line } : {}), ...(ref.executionContext ? { executionContext: ref.executionContext } : {}), ...(ref.userSessionId != null ? { userSessionId: ref.userSessionId } : {}), ...(sourceThreadId ? { sourceThreadId } : {}), ...(site ? { view: 'site' } : {}) })}`;
}
export function relativeResource(ref, link) {
  if (!link || link.startsWith('#')) return null;
  const lineMatch = link.match(/(?:#L|:)(\d+)(?::(\d+))?$/);
  if (lineMatch) link = link.slice(0,-lineMatch[0].length);
  if (/^(?:[a-z][a-z0-9+.-]*:|\/\/)/i.test(link)) return null;
  const pathname = link.split(/[?#]/)[0];
  const current = ref.archive ? ref.archiveEntry : ref.path;
  const windows = /^[A-Za-z]:[\\/]|^\\\\/.test(current);
  const unc = current.startsWith('\\\\');
  const normalized = current.replaceAll('\\', '/');
  const base = normalized.replace(/^\/+/, '').split('/').map(encodeURIComponent).join('/');
  let value;
  try { value = decodeURIComponent(new URL(pathname, `https://resource.invalid/${base}`).pathname); } catch { return null; }
  if (windows && /^[A-Za-z]:/.test(normalized) && pathname.startsWith('/')) value = '/' + normalized.slice(0,2) + value;
  if (unc && pathname.startsWith('/')) value = '/' + normalized.split('/').filter(Boolean).slice(0,2).join('/') + value;
  if (windows || ref.archive) value = value.slice(1);
  if (unc) value = '\\\\' + value;
  if (windows) value = value.replaceAll('/', current.includes('\\') ? '\\' : '/');
  return { ...ref, ...(ref.archive ? { archiveEntry: value, entryId: undefined } : { path: value }), line: lineMatch ? Number(lineMatch[1]) : undefined };
}
const el = (tag, cls, text) => { const node = document.createElement(tag); if (cls) node.className = cls; if (text != null) node.textContent = text; return node; };
const button = (text, action) => { const b = el('button', 'ghost', text); b.type = 'button'; b.addEventListener('click', action); return b; };

// One set of actions for a Node file, wherever it is shown: the conversation
// link menu, the reader beside the conversation and the file workspace page.
// `type` is the Node's stat type when known; without it only the name decides.
export function fileActions(ref, { type = '', node = null, nodeName = '', sourceThreadId = '', surface = 'menu' } = {}) {
  const path = ref.archive ? ref.archiveEntry : ref.path;
  const directory = type === 'directory' || (!type && /[\\/]$/.test(path));
  const website = !ref.line && (directory || /\.html?$/i.test(path));
  const actions = [];
  if (surface === 'menu') actions.push({ id: 'preview', label: '在对话旁预览', short: '预览' });
  if (surface !== 'workspace') actions.push({ id: 'workspace', label: '在文件工作区打开', short: '文件工作区', href: workspaceURL(ref, { sourceThreadId, line: ref.line }), newTab: true });
  if (website) actions.push({ id: 'site', label: directory ? '将此目录作为网站打开' : '作为网站打开', short: '网站预览', href: workspaceURL(ref, { site: true, sourceThreadId }), newTab: surface !== 'workspace' });
  // The file manager opens on the Node's own desktop, which is this computer
  // only when the console is used on the machine the Node runs on.
  if (!ref.archive && node?.capabilities?.desktopRevealV1 === true) actions.push({ id: 'reveal', label: '在资源管理器中显示', short: '资源管理器',
    title: `在 ${nodeName || '该 Node'} 的桌面上打开资源管理器并定位到这里` });
  actions.push({ id: 'copy', label: '复制路径', short: '复制路径' });
  if (type && !directory) actions.push({ id: 'download', label: '下载', short: '下载', href: resourceURL(ref, 'content', { download: true }), download: fileName(ref) });
  return actions;
}

// Navigations are real links, so the browser opens them without a script
// popup; the remaining actions call `run(id)`.
export function renderFileActions(host, actions, run, { short = false } = {}) {
  host.replaceChildren();
  for (const action of actions) {
    const control = el(action.href ? 'a' : 'button', `ghost file-action${action.primary ? ' file-action-primary' : ''}`, short ? action.short : action.label);
    control.dataset.fileAction = action.id;
    if (action.href) {
      control.href = action.href;
      if (action.newTab) { control.target = '_blank'; control.rel = 'noopener'; }
      if (action.download) control.download = action.download;
    } else {
      control.type = 'button';
      control.addEventListener('click', () => { void run(action.id, control); });
    }
    if (action.title || short && action.short !== action.label) control.title = action.title ?? action.label;
    host.append(control);
  }
}

// Copy and reveal behave the same on every surface. `post` is the page's own
// CSRF-carrying JSON request; `notify` reports the outcome.
export async function runFileAction(id, ref, { post, notify, nodeName = '' }) {
  if (id === 'copy') {
    const text = ref.archive ? `${ref.path} → ${ref.archiveEntry}` : ref.path;
    try { await navigator.clipboard.writeText(text); notify('路径已复制'); }
    catch { notify(`浏览器未允许复制，路径：${text}`); }
  } else if (id === 'reveal') {
    try {
      await post('/v1/files/reveal', { nodeId: ref.nodeId, path: ref.path,
        ...(ref.executionContext ? { executionContext: ref.executionContext } : {}),
        ...(ref.userSessionId != null ? { userSessionId: ref.userSessionId } : {}) });
      notify(`已在 ${nodeName || '该 Node'} 的资源管理器中显示`);
    } catch (error) { notify(`无法在资源管理器中显示：${error.message}`); }
  }
}
const pinExecutionIdentity = (ref, stat) => ({ ...ref,
  ...(['user','system'].includes(stat.executionContext) ? {executionContext:stat.executionContext} : {}),
  ...(stat.executionContext === 'user' && stat.userSessionId != null ? {userSessionId:stat.userSessionId} : {}) });

function highlightLine(row,line) {
  const tokens=/(\/\/.*$|#.*$)|("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')|\b(const|let|var|function|class|import|export|from|return|if|else|for|while|def|func|package|type|struct|public|private|true|false|null|nil|None|async|await|try|catch|throw)\b/g;
  let start=0;for(const match of line.matchAll(tokens)){row.append(document.createTextNode(line.slice(start,match.index)));row.append(el('span',match[1]?'syntax-comment':match[2]?'syntax-string':'syntax-keyword',match[0]));start=match.index+match[0].length;}row.append(document.createTextNode(line.slice(start)|| (line?'':' ')));
}

async function responseJSON(url, signal) { const r = await miraFetch(url, { signal, credentials: 'same-origin' }); const body = await r.json(); if (!r.ok) throw new Error(body.error || `HTTP ${r.status}`); return body; }
export const resourceMeta = (ref, extra, signal) => responseJSON(resourceURL(ref, 'meta', extra), signal);

export function mediaKind(name) {
  if (/\.(?:png|jpe?g|gif|webp|avif|bmp|svg|ico)$/i.test(name)) return 'image';
  if (/\.(?:mp4|webm|mov|mkv|m4v|ogv)$/i.test(name)) return 'video';
  if (/\.(?:mp3|wav|ogg|m4a|aac|flac|opus)$/i.test(name)) return 'audio';
  return '';
}

// The tree and the grid must open exactly the same resource, including a
// specific duplicate ZIP member and the Windows identity used to list it.
async function listDirectory(ref, cursor, signal) {
  const page = await resourceMeta(ref, { action: 'list', cursor }, signal);
  signal.throwIfAborted();
  const parent = pinExecutionIdentity(ref, page);
  const entries = (page.entries || []).map(entry => {
    const child = { ...parent, path: entry.path, archiveEntry: entry.archiveEntry, entryId: entry.entryId,
      archiveVersion: entry.archiveVersion ?? page.archiveVersion ?? ref.archiveVersion, line: undefined };
    return { child, type: entry.type, name: entry.name || fileName(child) };
  });
  entries.sort((a, b) => Number(b.type === 'directory') - Number(a.type === 'directory') || a.name.localeCompare(b.name, undefined, { numeric: true }));
  return { ...page, entries };
}

const encodingLabels = { 'utf-8': 'UTF-8', 'utf-16le': 'UTF-16LE', 'utf-16be': 'UTF-16BE', gb18030: 'GB18030' };
export const encodingLabel = encoding => encodingLabels[encoding] || String(encoding || '').toUpperCase();

function isAllAsciiBytes(bytes) {
  for (let i = 0; i < bytes.length; i++) if (bytes[i] >= 0x80) return false;
  return true;
}

function concatBytes(parts, total) {
  if (parts.length === 1) return parts[0];
  const merged = new Uint8Array(total);
  let offset = 0;
  for (const part of parts) { merged.set(part, offset); offset += part.length; }
  return merged;
}

// Allow whitespace and terminal escapes (TAB, LF, FF, CR, ESC); reject NUL
// immediately and reject dense control or noncharacter data.
export function isReadableText(text) {
  let controls = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code === 0) return false;
    if ((code < 0x20 && code !== 0x09 && code !== 0x0A && code !== 0x0C && code !== 0x0D && code !== 0x1B) ||
        code === 0x7F || (code >= 0x80 && code <= 0x9F && code !== 0x85) ||
        (code >= 0xFDD0 && code <= 0xFDEF) || code === 0xFFFE || code === 0xFFFF) {
      controls++;
    }
  }
  return text.length === 0 || controls * 200 <= text.length;
}

// Guard GB18030 fallback against short random binary blobs and Latin-1 text
// whose high bytes followed by ASCII letters happen to form rare GBK pairs.
function looksLikeGB18030(bytes, text) {
  let nonAscii = 0, gb2312 = 0, asciiTrail = 0;
  for (let i = 0; i < bytes.length; i++) {
    const b1 = bytes[i];
    if (b1 < 0x80) continue;
    if (i + 1 >= bytes.length) break;
    const b2 = bytes[i + 1];
    if (b2 >= 0x30 && b2 <= 0x39) {
      if (i + 3 >= bytes.length) break;
      nonAscii++;
      i += 3;
      continue;
    }
    nonAscii++;
    if (b1 >= 0xA1 && b1 <= 0xF7 && b2 >= 0xA1 && b2 <= 0xFE) gb2312++;
    else if (b2 >= 0x40 && b2 <= 0x7E) asciiTrail++;
    i++;
  }
  if (nonAscii === 0) return false;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code >= 0xE000 && code <= 0xF8FF) return false;
  }
  return gb2312 * 10 >= nonAscii * 8 && asciiTrail * 5 <= nonAscii;
}

function tryDecodeText(encoding, bytes, end, validate = null) {
  try {
    const decoder = new TextDecoder(encoding, { fatal: true });
    const text = decoder.decode(bytes, { stream: !end });
    if (!isReadableText(text)) return null;
    if (validate && !validate(bytes, text)) return null;
    return { encoding, decoder, text };
  } catch {
    return null;
  }
}

// Decide whether a leading byte chunk decodes cleanly as readable text.
// Passing `end: false` keeps an incomplete trailing multi-byte sequence
// buffered in the returned streaming decoder for the next Range chunk.
export function detectTextChunk(bytes, end = true) {
  const input = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
  if (!input.length) return { encoding: 'utf-8', decoder: new TextDecoder('utf-8', { fatal: true }), text: '' };
  if (input.length >= 3 && input[0] === 0xEF && input[1] === 0xBB && input[2] === 0xBF) {
    return tryDecodeText('utf-8', input, end);
  }
  if (input.length >= 2 && input[0] === 0xFF && input[1] === 0xFE && !(input.length >= 4 && input[2] === 0x00 && input[3] === 0x00)) {
    return tryDecodeText('utf-16le', input, end);
  }
  if (input.length >= 2 && input[0] === 0xFE && input[1] === 0xFF) {
    return tryDecodeText('utf-16be', input, end);
  }
  let evenZero = 0, oddZero = 0;
  for (let i = 0; i < input.length; i++) {
    if (input[i] === 0) { if (i & 1) oddZero++; else evenZero++; }
  }
  if (evenZero || oddZero) {
    const minZeros = Math.max(2, Math.floor(input.length / 4));
    if (input.length >= 4) {
      if (oddZero >= minZeros && evenZero === 0) return tryDecodeText('utf-16le', input, end);
      if (evenZero >= minZeros && oddZero === 0) return tryDecodeText('utf-16be', input, end);
    }
    return null;
  }
  return tryDecodeText('utf-8', input, end) ?? tryDecodeText('gb18030', input, end, looksLikeGB18030);
}

export class FileReader {
  // `website` and `download`: offer to serve an HTML file and to download;
  // false where the surrounding surface already has that action.
  constructor(host, { navigate = ref => this.open(ref), states = new Map(), onStat = null, openDirectory = null, website = true, download = true } = {}) {
    this.openDirectory = openDirectory;
    this.host = host; this.navigate = navigate; this.states = states; this.onStat = onStat; this.website = website; this.download = download; this.history = []; this.historyIndex = -1;
  }
  stateKey(ref) { return JSON.stringify([ref.nodeId, ref.path, ref.archiveEntry, ref.entryId, ref.executionContext, ref.userSessionId]); }
  rememberPosition() {
    // Disposable, bounded reader state preserves navigation without changing
    // the thread store or retaining arbitrarily large loaded documents.
    if (!this.ref || !this.stat || this.loading || this.binary || !this.offset || !this.body?.getClientRects().length || this.text.length > 2 * 1024 * 1024) return;
    const key = this.stateKey(this.ref);
    this.states.delete(key);
    this.states.set(key, { text:this.text, offset:this.offset, baseLine:this.baseLine, decoder:this.decoder, encoding:this.encoding,
      asciiOnly:this.asciiOnly, stoppedBinary:this.stoppedBinary, etag:this.etag, stat:this.stat, source:this.source, split:this.split, top:this.body.scrollTop });
    while (this.states.size > 12) this.states.delete(this.states.keys().next().value);
  }
  dispose() {
    this.rememberPosition();
    this.controller?.abort();
    this.player = null;
    for (const media of this.host.querySelectorAll('video,audio,img,iframe')) { media.removeAttribute('src'); if (media.load) media.load(); }
  }
  pause() {
    this.player?.setWebFullscreen(false);
    this.player?.setLightsOff(false);
    for (const media of this.host.querySelectorAll('video,audio')) media.pause();
  }
  enableTextMode() {
    if (this.textEnabled) return;
    this.textEnabled = true;
    if (this.markdown) {
      this.toolbar.append(button('阅读 / 原文', () => { this.source = !this.source; this.split = false; this.renderText(); }), button('分屏', () => { this.split = !this.split; this.renderText(); }));
    }
    this.search = el('input'); this.search.type = 'search'; this.search.placeholder = '搜索已加载内容'; this.search.setAttribute('aria-label', '搜索已加载内容');
    this.search.oninput = () => this.renderSearch();
    this.toolbar.append(this.search);
    this.more = button('继续读取', () => this.loadMore().catch(e => this.showError(e))); this.more.classList.add('file-reader-more'); this.more.hidden = true; this.host.append(this.more);
  }
  updateTextStatus() {
    if (this.stoppedBinary) {
      this.status.textContent = `${fileName(this.ref)} · 已读取 ${this.offset.toLocaleString()} 字节，后续内容无法按文本解码，已停止继续读取`;
      return;
    }
    const encoding = this.encoding && this.encoding !== 'utf-8' ? ` · ${encodingLabel(this.encoding)}` : '';
    const range = this.baseLine > 1 ? `从第 ${this.baseLine} 行显示` : `${Number(this.stat.size || 0).toLocaleString()} 字节`;
    this.status.textContent = `${fileName(this.ref)} · ${range}${encoding} · Node 上的当前内容`;
  }
  async open(ref, { remember = true, source = false, page = null } = {}) {
    this.dispose(); this.controller = new AbortController(); const signal = this.controller.signal;
    this.loading = false; this.stat = null; this.split = false; this.ref = { ...ref }; this.source = source || Boolean(ref.line);
    this.text = ''; this.baseLine = 1; this.offset = 0; this.decoder = null; this.encoding = null; this.asciiOnly = true;
    this.binary = false; this.stoppedBinary = false; this.textEnabled = false; this.search = null; this.more = null; this.etag = null;
    if (remember) { this.history.splice(++this.historyIndex); this.history.push({ ref: { ...ref } }); }
    this.host.replaceChildren(); this.host.classList.add('file-reader');
    const toolbar = this.toolbar = el('div', 'file-reader-toolbar');
    const back = button('←', () => this.travel(-1)); back.disabled = this.historyIndex <= 0; back.title = '返回上一文件';
    const forward = button('→', () => this.travel(1)); forward.disabled = this.historyIndex >= this.history.length - 1; forward.title = '下一文件';
    // Leaving this reader (workspace, website, file manager) belongs to the
    // surrounding surface's action bar; the toolbar only reads this file.
    const cancel = this.cancel = button('取消读取', () => this.controller.abort()); cancel.classList.add('file-toolbar-cancel');
    toolbar.append(back, forward, button('刷新', () => { const current=this.ref; this.dispose(); this.states.delete(this.stateKey(current)); this.stat=null; void this.open(current, { remember: false }); }), cancel);
    const download = el('a', 'ghost', '下载'); download.href = resourceURL(ref, 'content', { download: true }); download.download = fileName(ref); download.hidden = true; toolbar.append(download);
    this.status = el('p', 'file-status', '正在读取…'); this.status.setAttribute('role', 'status');
    this.body = el('div', 'file-reader-body'); this.host.append(toolbar, this.status, this.body);
    try {
      const stat = await resourceMeta(ref, {}, signal); if (signal.aborted) return;
      this.stat = stat;
      ref = pinExecutionIdentity(ref,this.stat); this.ref = ref; download.href = resourceURL(ref,'content',{download:true});
      download.hidden = !this.download || this.stat.type === 'directory'; cancel.hidden = true;
      this.onStat?.(this.stat, ref);
      this.status.textContent = this.stat.type === 'directory' ? `${fileName(ref)} · 目录` : `${fileName(ref)} · ${Number(this.stat.size || 0).toLocaleString()} 字节 · Node 上的当前内容`;
      if (this.stat.type === 'directory') {
        if (this.openDirectory) this.openDirectory(ref, stat);
        else await this.showDirectory(ref, page, signal);
        return;
      }
      if (!ref.archive && /\.zip$/i.test(ref.path)) {
        const open = el('a', 'primary', '打开文件工作区'); open.href = workspaceURL(ref); open.target = '_blank'; open.rel = 'noopener'; this.body.append(open); return;
      }
      const name = fileName(ref); const dot = name.lastIndexOf('.'); const ext = dot > 0 ? name.slice(dot + 1).toLowerCase() : '';
      const url = resourceURL(ref);
      const kind = mediaKind(name);
      if (kind === 'image' && !this.source) {
        const image = el('img', 'file-image'); image.alt = name; image.src = url; image.loading = 'lazy'; this.body.append(image); let zoom = 1;
        const resize = scale => { zoom = scale; image.style.maxWidth = 'none'; image.style.width = `${zoom * 100}%`; };
        toolbar.append(button('−', () => resize(Math.max(.1, zoom / 1.25))), button('+', () => resize(Math.min(10, zoom * 1.25))), button('原始尺寸', () => { image.style.width = 'auto'; image.style.maxWidth = 'none'; })); image.onerror = () => this.showError(new Error('图片读取失败或客户端不支持此格式')); return;
      }
      if (kind === 'video') {
        const host = el('div', 'file-video');
        this.body.classList.add('file-video-body');
        this.body.append(host);
        this.player = await mountVideo(host, {
          url, title: name, signal,
          identity: JSON.stringify([this.stateKey(ref), stat.archiveVersion, stat.size, stat.modifiedAt]),
          onError: () => this.showError(new Error('视频读取失败或客户端不支持此编码，可以下载查看')),
        });
        return;
      }
      if (kind === 'audio') {
        const media = el('audio', 'file-media'); media.controls = true; media.preload = 'metadata'; media.src = url; this.body.append(media);
        const speed = el('select'); speed.setAttribute('aria-label','播放速度'); for (const value of [.5,1,1.25,1.5,2]) { const o = el('option', '', `${value}×`); o.value = value; o.selected = value === 1; speed.append(o); } speed.onchange = () => { media.playbackRate = Number(speed.value); }; toolbar.append(speed); media.onerror = () => this.showError(new Error('媒体读取失败或客户端不支持此编码；可以下载查看')); return;
      }
      if (ext === 'pdf') {
        if (navigator.pdfViewerEnabled === false) {
          this.body.append(el('p', '', '当前浏览器未启用 PDF 预览，请下载后查看。'));
          return;
        }
        // Chromium blocks its native PDF viewer in sandboxed iframes. Keep
        // the authenticated stream URL and its server-enforced CSP and nosniff.
        const frame = el('iframe', 'file-pdf');
        frame.title = name;
        frame.src = url;
        this.body.append(frame);
        return;
      }
      if (['html','htm'].includes(ext) && this.website) { const site = el('a', 'ghost', '作为网站打开'); site.href = workspaceURL(ref, { site: true }); site.target = '_blank'; site.rel = 'noopener'; toolbar.insertBefore(site, download); }
      this.markdown = ['md','markdown','mdown'].includes(ext);
      const saved=this.states.get(this.stateKey(ref));
      if (saved && saved.stat.size === this.stat.size && saved.stat.modifiedAt === this.stat.modifiedAt && saved.stat.archiveVersion === this.stat.archiveVersion && (!ref.line || ref.line >= saved.baseLine)) {
        this.states.delete(this.stateKey(ref)); // Transfer the decoder's partial multi-byte state to this reader.
        this.text=saved.text; this.offset=saved.offset; this.baseLine=saved.baseLine; this.decoder=saved.decoder; this.encoding=saved.encoding||'utf-8';
        this.asciiOnly=saved.asciiOnly ?? false; this.stoppedBinary=Boolean(saved.stoppedBinary); this.etag=saved.etag;
        this.source=Boolean(ref.line)||saved.source; this.split=saved.split;
        this.enableTextMode(); this.renderText(); this.body.scrollTop=saved.top;
        this.more.hidden=this.stoppedBinary||this.offset>=Number(this.stat.size);this.more.textContent=`继续读取 · ${this.offset.toLocaleString()} / ${Number(this.stat.size).toLocaleString()} 字节`;
      } else if (Number(this.stat.size) === 0) {
        this.encoding = 'utf-8'; this.decoder = new TextDecoder('utf-8', { fatal: true });
        this.enableTextMode(); this.more.hidden = true; this.renderText();
      } else await this.loadMore();
      if (ref.line && !this.binary) {
        // Locate a distant source line with bounded retained text. Earlier
        // chunks are counted and discarded, preserving an unfinished line.
        while (!this.stoppedBinary && this.baseLine + this.text.split('\n').length - 1 < ref.line && this.offset < Number(this.stat.size)) {
          signal.throwIfAborted();
          const prevBase = this.baseLine, prevText = this.text, prevOffset = this.offset;
          const lines=this.text.split('\n');this.baseLine+=lines.length-1;this.text=lines.at(-1);
          this.status.textContent=`正在定位第 ${ref.line} 行 · 已扫描 ${this.offset.toLocaleString()} 字节`;await this.loadMore();
          if (this.stoppedBinary) { this.baseLine = prevBase; this.text = prevText; break; }
          if (this.offset === prevOffset) break;
        }
        this.updateTextStatus();
        this.host.querySelector(`[data-line="${Number(ref.line)}"]`)?.scrollIntoView({ block: 'center' });
      }
    } catch (e) {
      if (this.controller.signal !== signal) return;
      cancel.hidden = true;
      if (!signal.aborted) this.showError(e);
      else this.status.textContent = '读取已取消，可以刷新重试';
    }
  }
  async showDirectory(ref, page, signal) {
    const { cursor = 0, previous = [], modifiedAt, top = 0 } = page || {};
    this.cancel.hidden = false;
    this.status.textContent = '正在读取目录…';
    const result = await listDirectory(ref, cursor, signal);
    this.cancel.hidden = true;
    if (modifiedAt && result.modifiedAt && modifiedAt !== result.modifiedAt) throw new Error('目录已发生变化，请刷新后继续');
    const { entries, nextCursor, hasMore } = result;
    const current = { cursor, previous, modifiedAt: result.modifiedAt, top };
    const item = this.history[this.historyIndex];
    item.ref = ref;
    item.page = current;
    const go = (cursor, previous) => this.open(ref, { remember: false, page: { cursor, previous, modifiedAt: result.modifiedAt } });
    if (previous.length) this.toolbar.append(button('上一页', () => go(previous.at(-1), previous.slice(0, -1))));
    if (hasMore) this.toolbar.append(button('下一页', () => go(nextCursor, [...previous, cursor])));
    const range = cursor || hasMore ? `第 ${cursor + 1}–${cursor + entries.length} 项` : `${entries.length} 项`;
    this.status.textContent = `${fileName(ref)} · ${entries.length ? range : '空目录'}`;
    const grid = el('div', 'file-grid');
    const observe = thumbnailQueue(signal);
    for (const { child, type, name } of entries) {
      const kind = type === 'directory' ? 'directory' : mediaKind(name) || 'file';
      const label = child.entryId != null && type !== 'directory' ? `${name} · #${child.entryId}` : name;
      const tile = button('', event => {
        if (event.detail > 1) return;
        current.top = this.body.scrollTop;
        this.navigate(child);
      });
      tile.className = 'file-tile';
      tile.dataset.kind = kind;
      tile.title = label;
      const thumb = el('span', 'file-thumb');
      thumb.setAttribute('aria-hidden', 'true');
      if (kind === 'image' || kind === 'video') {
        thumb.textContent = kind === 'video' ? '视频' : '图片';
        observe(thumb, kind, resourceURL(child));
      } else if (kind !== 'directory') {
        thumb.textContent = kind === 'audio' ? '音频' : name.match(/\.([a-z0-9]{1,8})$/i)?.[1].toUpperCase() || '文件';
      }
      tile.append(thumb, el('span', 'file-tile-name', label));
      grid.append(tile);
    }
    this.body.append(grid);
    this.body.scrollTop = top;
  }
  travel(delta) {
    const next = this.historyIndex + delta;
    if (next < 0 || next >= this.history.length) return;
    const { ref, page } = this.history[next];
    this.historyIndex = next;
    void this.open(ref, { remember: false, page });
  }
  showError(error) { this.status.textContent = error.message; this.status.classList.add('error'); }
  async loadMore() {
    if (this.loading) return; this.loading = true; const signal = this.controller.signal; const more = this.more; const controller = this.controller; const cancel = this.cancel; if (more) more.disabled = true; cancel.hidden = false;
    try {
      const response = await miraFetch(resourceURL(this.ref), { signal, headers: { Range: `bytes=${this.offset}-${this.offset + chunkBytes - 1}`, ...(this.etag ? { 'If-Range': this.etag } : {}) } });
      if (!response.ok) throw new Error(`文件读取失败（HTTP ${response.status}）`);
      if (this.offset && response.status !== 206) throw new Error('文件已发生变化，请刷新以查看新内容');
      const rangeTotal = response.headers.get('Content-Range')?.match(/\/(\d+)$/)?.[1];
      if (rangeTotal != null && Number(rangeTotal) !== Number(this.stat.size)) { await response.body?.cancel(); throw new Error('文件大小已发生变化，请刷新以查看完整内容'); }
      const etag = response.headers.get('ETag'); if (this.etag && etag !== this.etag) throw new Error('文件已发生变化，请刷新'); this.etag = etag;
      // The HTTP data-plane serves bounded Range chunks; refuse unexpected full
      // responses before accumulating text from an incompatible deployment.
      if (Number(response.headers.get('Content-Length')) > chunkBytes) { await response.body?.cancel(); throw new Error('服务器未按范围读取，请升级后重试'); }
      let bytes = 0; const parts = [];
      if (response.body) {
        const reader = response.body.getReader();
        while (true) { const { value, done } = await reader.read(); if (done) break; bytes += value.length; if (bytes > chunkBytes) { await reader.cancel(); throw new Error('响应超过请求范围'); } parts.push(value); }
      } else {
        const buffer = new Uint8Array(await response.arrayBuffer());
        if (buffer.length > chunkBytes) throw new Error('响应超过请求范围');
        bytes = buffer.length; if (bytes) parts.push(buffer);
      }
      signal.throwIfAborted();
      const chunk = bytes ? concatBytes(parts, bytes) : new Uint8Array(0);
      const total = Number(this.stat.size || 0); const end = this.offset + bytes >= total || bytes < chunkBytes;
      if (this.offset === 0) {
        const detected = detectTextChunk(chunk, end);
        if (!detected) {
          this.binary = true;
          this.body.replaceChildren(el('p', '', '此文件内容无法按文本解码，暂不支持内置预览。'));
          return;
        }
        this.encoding = detected.encoding;
        this.decoder = detected.decoder;
        this.asciiOnly = detected.encoding === 'utf-8' && isAllAsciiBytes(chunk);
        this.offset += bytes;
        this.text = detected.text;
        this.enableTextMode();
        this.renderText();
        this.more.hidden = end;
        this.more.textContent = `继续读取 · ${this.offset.toLocaleString()} / ${total.toLocaleString()} 字节`;
        return;
      }
      let decoded = null;
      try {
        const text = this.decoder.decode(chunk, { stream: !end });
        if (isReadableText(text)) decoded = text;
      } catch {
        if (this.encoding === 'utf-8' && this.asciiOnly) {
          const upgraded = tryDecodeText('gb18030', chunk, end, looksLikeGB18030);
          if (upgraded) { this.encoding = upgraded.encoding; this.decoder = upgraded.decoder; decoded = upgraded.text; }
        }
      }
      if (decoded === null) {
        this.stoppedBinary = true;
        if (this.more) this.more.hidden = true;
        this.updateTextStatus();
        return;
      }
      if (this.asciiOnly && !isAllAsciiBytes(chunk)) this.asciiOnly = false;
      this.offset += bytes;
      this.text += decoded;
      this.renderText();
      this.more.hidden = end;
      this.more.textContent = `继续读取 · ${this.offset.toLocaleString()} / ${total.toLocaleString()} 字节`;
    } finally { if (this.controller === controller) this.loading = false; if (more) more.disabled = false; cancel.hidden = true; }
  }
  renderText() {
    const top = this.body.scrollTop; this.body.replaceChildren(); this.body.classList.toggle('file-split', Boolean(this.split));
    if (this.markdown && (!this.source || this.split)) {
      const render = el('article', 'markdown-body file-markdown');
      render.innerHTML = DOMPurify.sanitize(marked.parse(this.text), { FORBID_TAGS: ['iframe','style','form','input','button'], FORBID_ATTR: ['style'] });
      const headingIDs = new Map();
      const outline = el('nav','file-outline'); outline.setAttribute('aria-label','文档目录');
      for (const [i, heading] of [...render.querySelectorAll('h1,h2,h3,h4')].entries()) { const slug=heading.textContent.toLowerCase().trim().replace(/[^\p{L}\p{N}_ -]/gu,'').replace(/\s+/g,'-')||`heading-${i}`;const count=headingIDs.get(slug)||0;headingIDs.set(slug,count+1);const id=count?`${slug}-${count}`:slug;heading.id=id; const link = el('a','',heading.textContent); link.href = `#${id}`; link.onclick = e => { e.preventDefault(); heading.scrollIntoView({ block:'start' }); }; outline.append(link); }
      if (outline.childNodes.length) render.prepend(outline);
      for (const image of render.querySelectorAll('img')) { const ref = relativeResource(this.ref,image.getAttribute('src')); if (ref) image.src = resourceURL(ref); image.loading = 'lazy'; }
      for (const link of render.querySelectorAll('a[href]')) { const href = link.getAttribute('href'); const ref = relativeResource(this.ref,href); if (ref) { link.href = workspaceURL(ref); link.onclick = e => { e.preventDefault(); this.navigate(ref); }; } else if (href.startsWith('#')) { link.onclick=e=>{e.preventDefault();try{render.querySelector(`#${CSS.escape(decodeURIComponent(href.slice(1)))}`)?.scrollIntoView({block:'start'});}catch{}}; } else if (!href.startsWith('#')) { link.target = '_blank'; link.rel = 'noopener noreferrer'; } }
      for (const code of render.querySelectorAll('pre')) code.prepend(button('复制代码', () => navigator.clipboard.writeText(code.querySelector('code')?.textContent || '')));
      this.body.append(render);
      decorateMarkdown(render);
    }
    if (!this.markdown || this.source || this.split) {
      const pre = el('pre', 'file-source');
      pre.style.counterReset = `file-line ${this.baseLine - 1}`;
      this.body.append(pre);
    }
    this.renderSearch();
    this.body.scrollTop = top;
  }
  // Searching only changes the match count or the source highlights. Keep
  // rendered diagrams, their zoom and their expanded source in place.
  renderSearch() {
    const query = this.search?.value || '';
    const pre = this.body.querySelector(':scope > pre.file-source');
    if (!pre && query && !this.stoppedBinary) {
      this.status.textContent = `已加载内容中匹配 ${this.text.split(query).length - 1} 次；切换原文可定位`;
      return;
    }
    this.updateTextStatus();
    if (!pre) return;
    const rows = document.createDocumentFragment();
    for (const [i, line] of this.text.split('\n').entries()) {
      const row = el('span', 'file-source-line');
      row.dataset.line = i + this.baseLine;
      if (this.ref.line === i + this.baseLine) row.classList.add('selected');
      if (query && line.includes(query)) {
        line.split(query).forEach((part, index) => {
          if (index) row.append(el('mark', '', query));
          row.append(document.createTextNode(part));
        });
      } else highlightLine(row, line);
      rows.append(row);
    }
    pre.replaceChildren(rows);
  }
}

// A file tree beside tabbed readers. The tree root is the directory or ZIP
// that was opened; a file opens with its parent directory as the root.
export class FileWorkspace {
  constructor(host, options = {}) {
    const { onSelect = null, onRoot = null, ...reader } = options;
    this.host = host; this.onSelect = onSelect; this.onRoot = onRoot; this.readerOptions = reader;
    this.tabs = new Map(); this.controller = new AbortController();
  }
  dispose() { this.controller.abort(); for (const { reader } of this.tabs.values()) reader.dispose(); }
  pause() { this.tabs.get(this.active)?.reader.pause(); }
  async open(ref, stat = null) {
    stat ??= await resourceMeta(ref, {}, this.controller.signal);
    this.controller.signal.throwIfAborted();
    ref = pinExecutionIdentity(ref, stat);
    let root = { ...ref, line: undefined };
    if (!ref.archive && /\.zip$/i.test(ref.path) && stat.type === 'file') root = { ...root, archive: true, archiveEntry: '', entryId: undefined };
    else if (stat.type !== 'directory') {
      root = ref.archive ? { ...root, archiveEntry: parentPath(ref.archiveEntry), entryId: undefined } : { ...root, path: parentPath(ref.path) };
      if (root.archiveEntry === '/') root.archiveEntry = '';
    }
    this.host.replaceChildren(); this.host.classList.add('file-workspace');
    this.tree = el('aside', 'file-tree'); this.tree.setAttribute('aria-label', '文件树');
    const head = el('div', 'file-tree-head');
    this.up = button('↑', () => { const parent = this.parentRoot(); if (parent) void this.setRoot(parent); });
    this.up.title = '上级目录'; this.up.setAttribute('aria-label', '上级目录');
    this.rootLabel = button('', () => this.openEntry(this.root));
    this.rootLabel.classList.add('file-tree-root');
    const refresh = button('刷新', () => { void this.setRoot(this.root); }); refresh.title = '重新读取目录';
    head.append(this.up, this.rootLabel, refresh);
    this.listing = el('div', 'file-tree-body');
    this.tree.append(head, this.listing);
    this.area = el('section', 'file-tabs-area'); this.tabbar = el('nav', 'file-tabbar'); this.tabbar.setAttribute('aria-label', '已打开的文件');
    this.panes = el('div', 'file-tab-panes');
    this.empty = el('div', 'file-empty', '单击文件可预览，双击文件夹可查看缩略图。');
    this.empty.append(button('查看当前目录', () => this.openEntry(this.root)));
    this.panes.append(this.empty);
    this.area.append(this.tabbar, this.panes); this.host.append(this.tree, this.area);
    const opensFile = stat.type !== 'directory' && !(root.archive && !ref.archive);
    await Promise.all([this.setRoot(root, stat), opensFile ? this.file(ref) : null]);
  }
  parentRoot() {
    const root = this.root;
    if (root.archive) return root.archiveEntry ? { ...root, archiveEntry: parentPath(root.archiveEntry) === '/' || !/[\\/]/.test(root.archiveEntry) ? '' : parentPath(root.archiveEntry), entryId: undefined } : null;
    const parent = parentPath(root.path);
    return parent === root.path ? null : { ...root, path: parent };
  }
  async setRoot(root, stat = null) {
    this.root = { ...root };
    const location = root.archive ? root.archiveEntry || fileName({ path: root.path }) : root.path;
    this.rootLabel.textContent = fileName(root.archive && !root.archiveEntry ? { path: root.path } : root) || location;
    this.rootLabel.title = `查看缩略图 · ${root.archive ? `${root.path} → ${root.archiveEntry || '/'}` : root.path}`;
    this.up.disabled = !this.parentRoot();
    this.onRoot?.(this.root, stat);
    this.listing.replaceChildren();
    await this.directory(this.root, this.listing);
  }
  openEntry(ref) {
    void this.file(ref);
    this.onSelect?.(ref);
  }
  async directory(ref, container, cursor = 0, expectedModifiedAt = null) {
    const page = el('div', 'file-tree-page'); page.append(el('p', 'file-status', '正在读取目录…')); container.append(page);
    try {
      const result = await listDirectory(ref, cursor, this.controller.signal);
      page.replaceChildren();
      if (expectedModifiedAt && result.modifiedAt && expectedModifiedAt !== result.modifiedAt) {
        page.append(el('p', 'file-status', '目录已发生变化，请刷新后继续'), button('重新读取', () => { page.remove(); void this.directory(ref, container, 0); }));
        return;
      }
      const entries = result.entries || [];
      if (cursor || result.hasMore) page.append(el('p', 'file-status', `第 ${entries.length ? cursor + 1 : 0}–${cursor + entries.length} 项${result.hasMore ? ' · 还有更多' : ''}`));
      for (const { child, type, name } of entries) {
        const row = el('div', 'file-tree-row');
        if (type === 'directory') {
          const details = el('details'); const summary = el('summary', '', name);
          summary.title = `双击查看缩略图 · ${child.archiveEntry || child.path}`;
          summary.dataset.fileKey = this.tabKey(child);
          summary.classList.toggle('selected', summary.dataset.fileKey === this.active);
          // A double-click includes two native summary toggles. Keep the
          // first expansion and avoid collapsing the branch on the second.
          summary.addEventListener('click', event => { if (event.detail > 1) event.preventDefault(); });
          summary.addEventListener('dblclick', () => { details.open = true; this.openEntry(child); });
          const gallery = button('', () => this.openEntry(child));
          gallery.className = 'file-tree-gallery';
          gallery.title = '查看缩略图';
          gallery.setAttribute('aria-label', `查看 ${name} 的缩略图`);
          const children = el('div', 'file-tree-children'); details.append(summary, children);
          details.ontoggle = () => { if (details.open && !children.childNodes.length) void this.directory(child, children); };
          row.append(details, gallery);
        } else {
          const open = button(`${name}${child.entryId != null ? ` · #${child.entryId}` : ''}`, () => this.openEntry(child));
          open.title = child.archiveEntry || child.path; open.dataset.fileKey = this.tabKey(child);
          if (open.dataset.fileKey === this.active) open.classList.add('selected');
          row.append(open);
        }
        page.append(row);
      }
      if (result.hasMore) page.append(button('← 第一页', () => { page.remove(); void this.directory(ref, container, 0); }),
        button('下一页 →', () => { page.remove(); void this.directory(ref, container, result.nextCursor, result.modifiedAt); }));
      else if (cursor) page.append(button('← 第一页', () => { page.remove(); void this.directory(ref, container, 0); }));
      if (!entries.length) page.append(el('p', 'file-status', '空目录'));
    } catch (error) {
      if (this.controller.signal.aborted) return;
      page.replaceChildren(el('p', 'file-status error', error.message), button('重试', () => { page.remove(); void this.directory(ref, container, cursor); }));
    }
  }
  tabKey(ref) { return JSON.stringify([ref.path, ref.archiveEntry, ref.entryId]); }
  async file(ref) {
    const key = this.tabKey(ref); let tab = this.tabs.get(key);
    if (tab) {
      this.select(key);
      if (ref.line || ref.archiveVersion && ref.archiveVersion !== tab.reader.ref.archiveVersion) await tab.reader.open(ref, { remember: false });
      return;
    }
    const label = el('span', 'file-tab'); const select = button(fileName(ref), () => this.select(key)); select.title = ref.archiveEntry || ref.path;
    const close = button('×', () => this.close(key)); close.setAttribute('aria-label', `关闭 ${fileName(ref)}`);
    label.addEventListener('auxclick', event => { if (event.button === 1) { event.preventDefault(); this.close(key); } });
    label.append(select, close);
    const pane = el('div', 'file-tab-pane'); const reader = new FileReader(pane, { navigate: next => this.file(next), ...this.readerOptions });
    tab = { reader, pane, label }; this.tabs.set(key, tab); this.tabbar.append(label); this.panes.append(pane); this.select(key);
    await reader.open(ref);
  }
  close(key) {
    const tab = this.tabs.get(key); if (!tab) return;
    tab.reader.dispose(); tab.pane.remove(); tab.label.remove(); this.tabs.delete(key);
    this.select(this.active === key ? [...this.tabs.keys()].at(-1) ?? null : this.active);
  }
  select(key) {
    this.active = key; this.empty.hidden = this.tabs.size > 0;
    for (const [id, tab] of this.tabs) {
      if (id !== key && !tab.pane.hidden) tab.reader.pause();
      tab.pane.hidden = id !== key; tab.label.classList.toggle('selected', id === key);
      if (id === key) tab.label.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }
    for (const row of this.tree.querySelectorAll('[data-file-key]')) row.classList.toggle('selected', row.dataset.fileKey === key);
  }
}
