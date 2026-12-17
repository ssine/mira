"""Browser acceptance through the context-owned Camoufox daemon.
Run against the retained fixture from file_preview_e2e.mjs with
MIRA_FILE_FIXTURE=/private/task/browser-fixture.json and CAMOUFOX_CTL=... .
Does not launch another browser/profile or modify user tabs.
"""
import json
import os
from pathlib import Path
import shutil
import subprocess
import time
import uuid

fixture = json.loads(Path(os.environ['MIRA_FILE_FIXTURE']).read_text())
ctl = os.environ['CAMOUFOX_CTL']

def run(*args):
    result = subprocess.run([ctl, *args], capture_output=True, text=True)
    if result.returncode: raise AssertionError(result.stdout + result.stderr)
    data = json.loads(result.stdout)
    if not data.get('ok', True):
        raise AssertionError(data)
    return data

def activate(selector):
    # Keyboard activation avoids the shared daemon's spoofed viewport exceeding
    # its screenshot/input clip. It dispatches a real trusted activation event.
    evaluate('document.querySelector('+json.dumps(selector)+')?.focus()')
    run('press','Enter')

def evaluate(expression):
    result = run('eval', expression)
    return result.get('value', result.get('result'))

def wait(expression, timeout=20):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        try:
            if evaluate(expression):
                return
        except AssertionError as error:
            # Site launches replace the current document between polls.
            if 'Execution context was destroyed' not in str(error):
                raise
        time.sleep(.2)
    raise AssertionError('browser condition timed out: ' + expression)

def sample_pdf():
    # One page with a green square, generated locally without a PDF library.
    paint = '0 0.7 0.3 rg 20 20 160 160 re f'
    objects = [
        '<< /Type /Catalog /Pages 2 0 R >>',
        '<< /Type /Pages /Kids [3 0 R] /Count 1 >>',
        '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources <<>> /Contents 4 0 R >>',
        f'<< /Length {len(paint)} >>\nstream\n{paint}\nendstream',
    ]
    pdf = '%PDF-1.4\n'
    offsets = []
    for number, obj in enumerate(objects, 1):
        offsets.append(len(pdf))
        pdf += f'{number} 0 obj\n{obj}\nendobj\n'
    start = len(pdf)
    pdf += 'xref\n0 5\n0000000000 65535 f \n' + ''.join(f'{n:010} 00000 n \n' for n in offsets)
    return (pdf + f'trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n{start}\n%%EOF\n').encode('ascii')

root = Path(fixture['root'])
album = root / 'media samples'
album.mkdir(exist_ok=True)
shutil.copyfile(root / 'pixel.png', album / 'photo #1.PNG')
if fixture.get('media'):
    shutil.copyfile(root / 'sample.webm', album / 'clip.webm')
(album / 'broken.jpg').write_text('invalid image')
(album / 'empty').mkdir(exist_ok=True)
(root / '示例.pdf').write_bytes(sample_pdf())
thread = str(uuid.uuid4())
turn = str(uuid.uuid4())
rollout = root / 'codex-home' / 'sessions' / '2026' / '10' / '04' / f'rollout-2026-10-04-{thread}.jsonl'
rollout.parent.mkdir(parents=True, exist_ok=True)
message = '[Read document](readme.md)\n\n[Browse directory](' + str(root) + '/)\n\n[Browse ZIP](bundle.zip)\n\n[Website](site/pages/index.html)\n\n[Source](readme.md:3)'
message += '\n\n[Large source](big.txt)\n\n[Distant line](big.txt:15000)'
message += '\n\n[Website in new window](site/index.html)'
message += '\n\n[PDF](示例.pdf)'
if fixture.get('media'):
    message += '\n\n[Audio](sample.wav)\n\n[Video](sample.webm)'
records = [
    {'type':'session_meta', 'payload':{'id':thread,'cwd':str(root),'source':'cli','cli_version':'0.159.3','history_mode':'paginated'},'timestamp':'2026-10-04T01:00:00Z'},
    {'type':'event_msg','payload':{'type':'task_started','turn_id':turn},'timestamp':'2026-10-04T01:00:01Z'},
    {'type':'turn_context','payload':{'turn_id':turn,'cwd':str(root)},'timestamp':'2026-10-04T01:00:02Z'},
    {'type':'event_msg','payload':{'type':'agent_message','message':message,'turn_id':turn},'timestamp':'2026-10-04T01:00:03Z'},
    {'type':'event_msg','payload':{'type':'task_complete','turn_id':turn},'timestamp':'2026-10-04T01:00:04Z'},
]
rollout.write_text(''.join(json.dumps(record) + '\n' for record in records))
baseline = {row['index'] for row in run('tabs')['tabs']}
owned = set()
try:
    own = run('open', fixture['base'])['active']; owned.add(own)
    # A disposable test account; no production cookies or credentials are read.
    wait("document.querySelector('#loginView:not(.hidden), #dashboardView:not(.hidden)') !== null")
    if evaluate("!document.querySelector('#loginView').classList.contains('hidden')"):
        run('fill', '#password', os.environ.get('MIRA_TEST_ADMIN_PASSWORD','mira-local-admin-password'))
        run('click', '#loginForm button[type=submit]')
        wait("!document.querySelector('#dashboardView').classList.contains('hidden')")
    workbench = 'button[data-action="workspace"][data-id="'+fixture['nodeID']+'"]'
    wait("!!document.querySelector("+json.dumps(workbench)+")")
    activate(workbench)
    activate('[data-workspace-tab="files"]')
    wait("!!document.querySelector('#fileList button[data-path$=\"media samples\"]')")
    evaluate("""() => {
      const row = document.querySelector('#fileList button[data-path$="media samples"]');
      for (const [type, detail] of [['click',1], ['click',2], ['dblclick',2]]) {
        row.dispatchEvent(new MouseEvent(type, {bubbles: true, cancelable: true, detail}));
      }
    }""")
    wait("document.querySelector('#fileMediaReader .file-tile[title=\"photo #1.PNG\"] canvas')?.width > 0")
    wait("document.querySelector('#fileMediaReader .file-tile[title=\"broken.jpg\"] .file-thumb')?.textContent === '无缩略图'")
    if fixture.get('media'):
        wait("document.querySelector('#fileMediaReader [data-kind=video] canvas')?.width > 0")
        assert evaluate("!document.querySelector('#fileMediaReader video')")
        activate('#fileMediaReader [data-kind=video]')
        wait("document.querySelector('#fileMediaReader [data-skin=bilibili] .mp-video')?.readyState >= 1")
        activate('#fileMediaReader button[title="返回上一文件"]')
        wait("document.querySelector('#fileMediaReader [data-kind=video] canvas')?.width > 0")
    activate('#fileMediaReader [data-kind=directory]')
    wait("document.querySelector('#fileMediaReader .file-status')?.textContent.includes('空目录')")
    activate('#previewClose')
    assert evaluate("document.querySelector('#fileMediaReader').childElementCount === 0")
    print('Device browser → double-click, image and video thumbnails, navigation, empty and broken files: passed')
    imported = evaluate("""async () => {
      const auth=await fetch('/v1/admin/session').then(r=>r.json());
      const r=await fetch(%s,{method:'POST',headers:{'Content-Type':'application/json','x-mira-csrf':auth.csrfToken},body:JSON.stringify({path:%s,storeId:'personal'})});
      const body=await r.json();return {ok:r.ok,status:r.status,error:body.error};
    }""" % (json.dumps('/v1/nodes/'+fixture['nodeID']+'/codex-session-imports'),json.dumps(str(rollout))))
    assert imported['ok'], imported
    run('goto', fixture['base']+'/?thread='+thread)
    wait("document.querySelector('a[data-node-file-path$=\"readme.md\"]') !== null")
    run('fill', '#conversationInput', 'Unsaved draft remains while reading files')
    activate('a[data-node-file-path$="readme.md"]')
    if evaluate("document.querySelector('#nodeFileReader')?.textContent.includes('请选择') || document.querySelector('#nodeFileReader')?.textContent.includes('请选')"):
        activate('#nodeFileReader button')
    wait("document.querySelector('#nodeFileReader h1')?.textContent === 'Preview document'")
    wait("document.querySelector('#nodeFileReader img')?.naturalWidth > 0")
    assert evaluate("document.querySelector('#nodeFileDialog').open && !document.querySelector('#nodeFileDialog').matches(':modal')")
    assert evaluate("document.querySelector('#nodeFileReader img').src.includes('/v1/files/content?')")
    evaluate("[...document.querySelectorAll('#nodeFileReader a')].find(a=>a.textContent==='Next document').focus()");run('press','Enter')
    wait("document.querySelector('#nodeFileReader h1')?.textContent === 'Second document'")
    evaluate("[...document.querySelectorAll('#nodeFileReader button')].find(a=>a.textContent==='←').focus()");run('press','Enter')
    wait("document.querySelector('#nodeFileReader h1')?.textContent === 'Preview document'")
    evaluate("[...document.querySelectorAll('#nodeFileReader button')].find(a=>a.textContent==='阅读 / 原文').focus()");run('press','Enter')
    assert evaluate("document.querySelector('#nodeFileReader .file-source-line')?.dataset.line === '1'")
    activate('#nodeFileClose')
    wait("!document.querySelector('#nodeFileDialog').open")
    assert evaluate("document.querySelector('#conversationInput').value === 'Unsaved draft remains while reading files'")
    print('Agent output → nonmodal Markdown, relative image, navigation and source: passed')

    def open_reference(selector):
        activate(selector)
        if evaluate("document.querySelector('#nodeFileReader')?.textContent.includes('请选择') || document.querySelector('#nodeFileReader')?.textContent.includes('请选')"):
            activate('#nodeFileReader button')

    open_reference('a[data-node-file-path$="示例.pdf"]')
    wait("document.querySelector('#nodeFileReader iframe.file-pdf') !== null")
    assert evaluate("!document.querySelector('#nodeFileReader iframe.file-pdf').hasAttribute('sandbox')"), \
        'Chromium blocks its native PDF viewer in sandboxed frames'
    assert evaluate("""async () => {
      const frame = document.querySelector('#nodeFileReader iframe.file-pdf');
      const download = document.querySelector('#nodeFileActions [data-file-action="download"]');
      const response = await fetch(frame.src, {headers: {Range: 'bytes=0-4'}});
      return frame.title === '示例.pdf' &&
        new URL(frame.src).pathname === '/v1/files/content' &&
        new URL(download.href).searchParams.get('download') === 'true' &&
        response.status === 206 && response.headers.get('Content-Type') === 'application/pdf' &&
        response.headers.get('Content-Security-Policy').includes('sandbox') &&
        await response.text() === '%PDF-';
    }"""), 'PDF preview must keep the protected stream and the separate download action'
    evaluate('mw:Object.defineProperty(navigator, "pdfViewerEnabled", {value:false, configurable:true}).pdfViewerEnabled')
    evaluate("[...document.querySelectorAll('#nodeFileReader button')].find(b=>b.textContent==='刷新').click()")
    wait("document.querySelector('#nodeFileReader .file-reader-body')?.textContent.includes('请下载后查看')")
    assert evaluate("!document.querySelector('#nodeFileReader iframe') && !!document.querySelector('#nodeFileActions a[download]')")
    evaluate('mw:delete navigator.pdfViewerEnabled')
    activate('#nodeFileClose')
    print('Agent PDF → native viewer frame, protected Range stream and download: passed')

    open_reference('a[data-node-file-path$="big.txt"]:not([data-node-file-line])')
    wait("document.querySelector('#nodeFileReader .file-source-line') !== null")
    evaluate("[...document.querySelectorAll('#nodeFileReader button')].find(b=>b.textContent.startsWith('继续读取')).focus()")
    run('press', 'Enter')
    wait("document.querySelectorAll('#nodeFileReader .file-source-line').length > 4000")
    evaluate("document.querySelector('#nodeFileReader .file-reader-body').scrollTop=500")
    reading_top = evaluate("document.querySelector('#nodeFileReader .file-reader-body').scrollTop")
    lines = evaluate("document.querySelectorAll('#nodeFileReader .file-source-line').length")
    run('press', 'Escape')
    wait("!document.querySelector('#nodeFileDialog').open")
    open_reference('a[data-node-file-path$="big.txt"]:not([data-node-file-line])')
    wait("document.querySelectorAll('#nodeFileReader .file-source-line').length === " + str(lines))
    restored_top = evaluate("document.querySelector('#nodeFileReader .file-reader-body').scrollTop")
    assert abs(restored_top - reading_top) < 2, (reading_top, restored_top)
    activate('#nodeFileClose')
    print('Reader → incremental loading, reopening position, Escape and draft preservation: passed')

    if fixture.get('media'):
        for name, tag in [('sample.wav', 'audio'), ('sample.webm', 'video')]:
            open_reference('a[data-node-file-path$="'+name+'"]')
            wait("document.querySelector('#nodeFileReader "+tag+"')?.readyState >= 1")
            assert evaluate("document.querySelector('#nodeFileReader "+tag+"').duration > 1")
            evaluate("document.querySelector('#nodeFileReader "+tag+"').currentTime = 1")
            wait("document.querySelector('#nodeFileReader "+tag+"').currentTime >= .9")
            if tag == 'video':
                assert evaluate("!!document.querySelector('#nodeFileReader [data-skin=bilibili] .mp-video:not([controls])')")
                evaluate("document.querySelector('#nodeFileReader .mp-rate-item[data-rate=\"1.5\"]').click()")
                wait("document.querySelector('#nodeFileReader .mp-video').playbackRate === 1.5")
                activate('#nodeFileReader .mp-btn-web')
                wait("document.querySelector('#nodeFileReader .mp-root').dataset.screen === 'web'")
                run('press', 'Escape')
                wait("document.querySelector('#nodeFileReader .mp-root')?.dataset.screen === 'normal'")
                assert evaluate("document.querySelector('#nodeFileDialog').open")
            activate('#nodeFileClose')
        print('Audio/video → native metadata decode and seek through file streaming: passed')

    open_reference('a[data-node-file-path$="big.txt"][data-node-file-line="15000"]')
    wait("document.querySelector('#nodeFileReader [data-line=\"15000\"]') !== null")
    assert evaluate("document.querySelector('#nodeFileReader .file-source-line').dataset.line !== '1'")
    activate('#nodeFileClose')
    print('Distant source reference → bounded scan and correct line: passed')

    before = {row['index'] for row in run('tabs')['tabs']}
    open_reference('a[data-node-file-path$="site/index.html"]')
    # Imported history can lack a producing Node. Choosing one opens the reader
    # where the user launches the site explicitly.
    if evaluate("document.querySelector('#nodeFileDialog').open"):
        activate('#nodeFileActions [data-file-action="site"]')
    popup = None
    for _ in range(60):
        added = [row for row in run('tabs')['tabs'] if row['index'] not in before]
        if added:
            popup = added[0]['index']; owned.add(popup); break
        time.sleep(.2)
    assert popup is not None, 'HTML click did not create an independent window'
    run('select', str(popup))
    wait("document.body.dataset.result === 'relative fetch works'",30)
    assert evaluate("window.opener === null")
    run('close-tab',str(popup)); owned.discard(popup); run('select',str(own))
    assert evaluate("document.querySelector('#conversationInput').value === 'Unsaved draft remains while reading files'")
    print('Agent HTML click → isolated new window, no opener, warm conversation draft: passed')
    run('goto',fixture['base']+'/files.html?nodeId='+fixture['nodeID']+'&path='+str(root/'site/pages/index.html')+'&root='+str(root/'site')+'&entry=pages/index.html&view=site&noauto=1')
    wait("!document.querySelector('#siteControls')?.hidden")
    # The launcher opens the website in its own tab: no popup permission is
    # involved, and Back returns to a launcher that still owns the session.
    activate('#siteOpen')
    wait("document.body.dataset.result === 'relative fetch works'",30)
    assert evaluate("location.hostname.endsWith('.preview.localhost')")
    evaluate("history.back()")
    wait("location.pathname === '/files.html' && document.querySelector('#siteStop') && !document.querySelector('#siteStop').hidden",30)
    assert evaluate("new URLSearchParams(location.search).get('noauto') === '1'")
    activate('#siteStop')
    wait("document.querySelector('#siteStop').hidden")
    print('Root adjustment → same-tab website, Back to the launcher, explicit stop: passed')
    run('goto',fixture['base']+'/files.html?nodeId='+fixture['nodeID']+'&path='+str(root))
    wait("document.querySelector('.file-tree-row summary[title$=\"media samples\"]') !== null")
    evaluate("""document.querySelector('.file-tree-row summary[title$="media samples"]').dispatchEvent(new MouseEvent('dblclick', {bubbles:true,detail:2}))""")
    wait("document.querySelector('.file-tile[title=\"photo #1.PNG\"] canvas')?.width > 0")
    if fixture.get('media'):
        wait("document.querySelector('.file-tile[data-kind=video] canvas')?.width > 0")
        activate('.file-tile[data-kind=video]')
        wait("document.querySelector('.file-tab-pane:not([hidden]) .mp-video')?.readyState >= 1")
        activate('.mp-btn-play')
        wait("document.querySelector('.mp-video').currentTime > 0")
        activate('.file-tab:first-child button')
        assert evaluate("document.querySelector('.mp-video').paused")
        activate('.file-tile[data-kind=video]')
        assert evaluate("document.querySelectorAll('.file-tab').length === 2")
        activate('.file-tab.selected button[aria-label]')
        wait("!document.querySelector('.mp-root')")
        assert evaluate("!!document.querySelector('.file-tab-pane:not([hidden]) .file-grid')")
    print('Workspace → folder grid, playback, pause on tab change and teardown: passed')
    query='?nodeId='+fixture['nodeID']+'&path='+str(root/'bundle.zip')
    run('goto',fixture['base']+'/files.html'+query)
    wait("document.querySelectorAll('.file-tree-row').length > 0")
    evaluate("[...document.querySelectorAll('.file-tree-row button')].find(a=>a.textContent==='readme.md · #0').focus()");run('press','Enter')
    wait("document.querySelector('.file-tab-pane:not([hidden]) h1')?.textContent === 'Preview document'")
    evaluate("[...document.querySelectorAll('.file-tree-row button')].find(a=>a.textContent==='other.md · #1').focus()");run('press','Enter')
    wait("document.querySelectorAll('.file-tab').length === 2")
    assert evaluate("document.querySelector('.file-tab-pane:not([hidden]) h1')?.textContent === 'Second document'")
    activate('.file-tree-root')
    wait("document.querySelector('.file-grid [data-kind=image] canvas')?.width > 0")
    assert evaluate("document.querySelectorAll('.file-tile[title^=\"duplicate.txt · #\"]').length === 2")
    print('ZIP workspace → virtual tree, relative assets and multiple tabs: passed')
    run('goto',fixture['base']+'/files.html?nodeId='+fixture['nodeID']+'&path='+str(root/'site/pages/index.html')+'&root='+str(root/'site')+'&entry=pages/index.html&view=site')
    wait("document.body.dataset.result === 'relative fetch works'",30)
    assert evaluate("location.hostname.endsWith('.preview.localhost') && typeof window.MiraAndroid === 'undefined'")
    assert evaluate("document.body.dataset.worker === 'blocked'")
    print('Isolated website → root paths, module, fetch, blocked Service Worker: passed')

    preview_url = evaluate('location.href')
    for selector, destination in [
        ('#local-link', preview_url + '?opened=1'),
        ('#external-link', fixture['base'] + '/healthz'),
    ]:
        before = {row['index'] for row in run('tabs')['tabs']}
        activate(selector)
        for _ in range(60):
            added = [
                row for row in run('tabs')['tabs']
                if row['index'] not in before and row['url'] == destination
            ]
            if added:
                break
            time.sleep(.2)
        assert added, 'Preview link did not open a new tab: ' + selector
        popup = added[0]['index']
        owned.add(popup)
        run('select', str(popup))
        assert evaluate('window.opener === null')
        run('close-tab', str(popup))
        owned.discard(popup)
        run('select', str(own))
        assert evaluate('location.href') == preview_url
    print('Preview links → same-origin and external new tabs with no opener: passed')
finally:
    # Indices only shift when closing; close this test's tracked pages backwards.
    tabs = run('tabs')['tabs']
    for row in sorted(tabs, key=lambda row:row['index'], reverse=True):
        if row['index'] in owned:
            run('close-tab', str(row['index']))
