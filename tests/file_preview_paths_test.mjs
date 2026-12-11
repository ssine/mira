import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import vm from 'node:vm';

// The UI module imports browser vendor assets. Exercise its path boundary in
// isolation without replacing DOM, network, decoding or rendering behavior.
const source = fs.readFileSync(new URL('../server/public/file-preview.js', import.meta.url), 'utf8')
  .replace(/^import .*;\n/gm, '').replace(/^export /gm, '');
const context = vm.createContext({ URL, URLSearchParams, TextDecoder, Uint8Array });
vm.runInContext(source, context);

test('document-relative paths preserve native roots and decode URL escapes once', () => {
  for (const [path, link, expected] of [
    ['/work/a #b.md', 'img%2520.png', '/work/img%20.png'],
    ['/work/docs/a.md', '../图片.png', '/work/图片.png'],
    ['C:\\work\\a.md', 'img.png', 'C:\\work\\img.png'],
    ['C:\\work\\a.md', '/img.png', 'C:\\img.png'],
    ['\\\\server\\share\\docs\\a.md', 'img.png', '\\\\server\\share\\docs\\img.png'],
    ['\\\\server\\share\\docs\\a.md', '/img.png', '\\\\server\\share\\img.png'],
  ]) assert.equal(context.relativeResource({ nodeId:'original', path }, link).path, expected);
  assert.equal(vm.runInContext("parentPath('C:\\\\a.md')", context), 'C:\\');
});

test('line references and ZIP document navigation retain the resource origin', () => {
  const ref = context.relativeResource({ nodeId:'original', path:'/work/a.md' }, 'code.go:42:3');
  assert.equal(ref.path, '/work/code.go');
  assert.equal(ref.line, 42);
  assert.equal(ref.nodeId, 'original');
  const entry = context.relativeResource({ nodeId:'original', path:'/work/bundle.zip', archive:true,
    archiveEntry:'docs/a.md', entryId:7, archiveVersion:'version' }, '../assets/pixel.png');
  assert.equal(entry.path, '/work/bundle.zip');
  assert.equal(entry.archiveEntry, 'assets/pixel.png');
  assert.equal(entry.entryId, undefined);
  assert.equal(entry.archiveVersion, 'version');
  for (const external of ['https://example.test/a.md', '//example.test/a.md', '#title', 'javascript:alert(1)']) {
    assert.equal(context.relativeResource(ref, external), null);
  }
});

test('content-based text detection accepts valid encodings and streaming boundaries', () => {
  const detect = (bytes, end = true) => context.detectTextChunk(new Uint8Array(bytes), end);

  // Empty, UTF-8, UTF-8 BOM, ANSI escapes, and form feed.
  const empty = detect([]);
  assert.equal(empty.encoding, 'utf-8');
  assert.equal(empty.text, '');

  const utf8 = detect(Buffer.from('hello 世界 😀\t\f\x1b[32mOK\x1b[0m\r\n', 'utf8'));
  assert.equal(utf8.encoding, 'utf-8');
  assert.equal(utf8.text, 'hello 世界 😀\t\f\x1b[32mOK\x1b[0m\r\n');

  const utf8Bom = detect(Buffer.concat([Buffer.from([0xEF, 0xBB, 0xBF]), Buffer.from('bom text\n', 'utf8')]));
  assert.equal(utf8Bom.encoding, 'utf-8');
  assert.equal(utf8Bom.text, 'bom text\n');

  // Split 3-byte UTF-8 character across chunk boundary: valid when streaming, rejected at EOF.
  const utf8Bytes = Buffer.from('你好世界', 'utf8');
  const split = detect(utf8Bytes.subarray(0, 5), false);
  assert.equal(split.encoding, 'utf-8');
  assert.equal(split.text, '你');
  assert.equal(split.decoder.decode(new Uint8Array(utf8Bytes.subarray(5)), { stream: false }), '好世界');
  assert.equal(detect(utf8Bytes.subarray(0, 5), true), null);

  // UTF-16LE / UTF-16BE with BOM, including split surrogate pair, and aligned BOM-less UTF-16.
  const utf16leFull = Buffer.concat([Buffer.from([0xFF, 0xFE]), Buffer.from('A😀中文\r\n', 'utf16le')]);
  const utf16leSplit = detect(utf16leFull.subarray(0, 6), false);
  assert.equal(utf16leSplit.encoding, 'utf-16le');
  assert.equal(utf16leSplit.text, 'A');
  assert.equal(utf16leSplit.decoder.decode(new Uint8Array(utf16leFull.subarray(6)), { stream: false }), '😀中文\r\n');
  assert.equal(detect(utf16leFull.subarray(0, 6), true), null);

  const utf16be = detect([0xFE, 0xFF, 0x4E, 0x2D, 0x65, 0x87, 0x00, 0x0A]);
  assert.equal(utf16be.encoding, 'utf-16be');
  assert.equal(utf16be.text, '中文\n');

  const utf16leNoBom = detect(Buffer.from('KEY=value\r\nOTHER=1\r\n', 'utf16le'));
  assert.equal(utf16leNoBom.encoding, 'utf-16le');
  assert.equal(utf16leNoBom.text, 'KEY=value\r\nOTHER=1\r\n');

  // GB18030 / GBK Chinese text, including streaming boundary split.
  const gbkBytes = [0xD6, 0xD0, 0xCE, 0xC4, 0xB2, 0xE2, 0xCA, 0xD4, 0x0A]; // 中文测试\n
  const gbk = detect(gbkBytes, true);
  assert.equal(gbk.encoding, 'gb18030');
  assert.equal(gbk.text, '中文测试\n');
  const gbkSplit = detect(gbkBytes.slice(0, 5), false);
  assert.equal(gbkSplit.encoding, 'gb18030');
  assert.equal(gbkSplit.text, '中文');
  assert.equal(gbkSplit.decoder.decode(new Uint8Array(gbkBytes.slice(5)), { stream: false }), '测试\n');
});

test('content-based text detection rejects binary payloads and mojibake traps', () => {
  const detect = (bytes, end = true) => context.detectTextChunk(new Uint8Array(bytes), end);

  for (const [label, payload] of [
    ['ELF binary', [0x7F, 0x45, 0x4C, 0x46, 0x02, 0x01, 0x01, 0x00, 0x00, 0x00]],
    ['PNG magic', Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/iZk9HQAAAABJRU5ErkJggg==', 'base64')],
    ['SQLite header', Buffer.from('SQLite format 3\0\x10\x00\x01\x01', 'latin1')],
    ['UTF-32LE BOM', [0xFF, 0xFE, 0x00, 0x00, 0x41, 0x00, 0x00, 0x00]],
    ['UTF-8 BOM with invalid bytes', [0xEF, 0xBB, 0xBF, 0xFF, 0xFE, 0x41]],
    ['UTF-8 BOM with NUL', [0xEF, 0xBB, 0xBF, 0x61, 0x00, 0x62]],
    ['NUL inside ASCII', Buffer.from('hello\0world')],
    ['dense control bytes', [0x01, 0x02, 0x03, 0x04, 0x05, 0x61, 0x62, 0x63]],
    ['little-endian uint16 array', [0x01, 0x00, 0x02, 0x00, 0x03, 0x00, 0x04, 0x00]],
    ['single random NUL in 16 bytes', [0x61, 0x00, 0x80, 0x90, 0xA0, 0xB0, 0xC0, 0xD0, 0xE0, 0xF0, 0x41, 0x42, 0x43, 0x44, 0x45, 0x46]],
    ['Latin-1 text not misread as GB18030', Buffer.from('über straße résumés\n', 'latin1')],
  ]) {
    assert.equal(detect(payload, true), null, label);
  }

  // Sparse BEL in a long log stays readable; NUL or noncharacters fail.
  assert.equal(context.isReadableText(`\x1b]0;build\x07\n${'ok line\n'.repeat(40)}`), true);
  assert.equal(context.isReadableText('abc\u0000def'), false);
  assert.equal(context.isReadableText('\uFFFE\uFFFF'), false);
});
