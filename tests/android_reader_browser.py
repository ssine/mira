"""Run the Android bridge branch of the real Web reader under Camoufox."""
import json
import os
from pathlib import Path
import subprocess
import time

ctl = os.environ["CAMOUFOXCTL"]
thread = "00000000-0000-4000-8000-0000000000a1"


def browser(*args):
    result = subprocess.run([ctl, *args], capture_output=True, text=True)
    if result.returncode:
        raise RuntimeError(result.stdout + result.stderr)
    return json.loads(result.stdout).get("value")


def scenario(script):
    browser("eval", "mw:void (" + script + ".then(value => window.readerResult = value))")
    for _ in range(100):
        value = browser("eval", "mw:window.readerResult")
        if value:
            return value
        time.sleep(.15)
    raise AssertionError("Reader did not finish")


fixture = subprocess.Popen(["node", str(Path(__file__).with_name("transcript_cache_fixture.mjs"))],
                           env={**os.environ, "MIRA_TEST_ANDROID_READER": "1"}, stdout=subprocess.PIPE, text=True)
opened = False
try:
    origin = fixture.stdout.readline().strip()
    browser("open", origin + "/__test/setup")
    opened = True
    browser("eval", """async () => {
      const {ClientCache}=await import("/client-cache.js"), db=new ClientCache();
      db.setVersion("cache-test");
      db.write("transcript:%s", await (await fetch("/__test/cache")).json());
      await db.flush();
    }""" % thread)
    browser("goto", origin + "/?thread=" + thread)
    result = scenario(Path(__file__).with_name("android_reader_scenarios.mjs").read_text())
    print(json.dumps(result), flush=True)
    assert result.get("passed")
    # Reopen behind a stalled Server. Both the reduced page and draft come from IndexedDB.
    browser("goto", origin + "/?thread=" + thread)
    result = scenario("""(async () => {
      for (let attempt=0; attempt<100; attempt++) {
        const agent = window.readerTest?.agent;
        if (agent?.transcriptItems.length && agent.attachments.length) return {
          count: agent.transcriptItems.length, last: agent.transcriptItems.at(-1).key,
          reads: window.cacheReads, text: document.querySelector("#conversationInput").value,
          file: await agent.attachments[0].text()
        };
        await new Promise(resolve=>setTimeout(resolve,50));
      }
    })()""")
    print(json.dumps(result), flush=True)
    assert result == dict(count=60, last="row-2550", reads=["tail:" + thread], text="unsent", file="saved")
finally:
    if opened:
        browser("close-tab")
    fixture.terminate()
    fixture.wait(timeout=10)
