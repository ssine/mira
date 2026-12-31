(async () => {
  const check = (ok, msg) => { if (!ok) throw Error(msg); };
  const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
  async function until(fn, msg) {
    for (let i = 0; i < 600; i++) { if (fn()) return; await delay(30); }
    throw Error("Timed out waiting for " + msg);
  }
  const control = changes => fetch("/__test/control", { method: "POST", body: JSON.stringify(changes) }).then(r => r.json());
  const $ = s => document.querySelector(s);
  const visible = shown => {
    Object.defineProperty(document, "hidden", { configurable: true, value: !shown });
    document.dispatchEvent(new Event("visibilitychange"));
  };
  const freeze = () => { visible(false); document.dispatchEvent(new Event("freeze")); };
  const report = {};
  try {
    await until(() => window.readerTest?.agent.transcriptItems.length, "initial page");
    const { agent, traceViewport, traceCardIndex, syncPersistedTranscript, openConversationAt,
      clientCache, transcriptCacheKey, addComposerFiles } = window.readerTest;
    const id = agent.threadId, scroll = $("#conversationScroll");
    const bottom = () => { scroll.scrollTop = scroll.scrollHeight; };
    await delay(250);
    const { requests } = await control({});
    report.items = agent.transcriptItems.length;
    report.nodes = document.querySelectorAll("#conversationTrace *").length;
    report.bytes = JSON.stringify(agent.transcriptItems).length;
    report.fullBytes = JSON.stringify((await (await fetch("/__test/cache")).json()).items).length;
    check(window.cacheReads.join() === "tail:" + id, "whole cache read");
    check(requests.length === 1 && requests[0].tail === "1" && !requests[0].outline && requests[0].toolDetails === "0", "unbounded read");
    check(report.items === 60 && agent.transcriptCursor === "t2:1:2341:2400", "initial cursor");
    const images = window.readerTest.traceImages.entries;
    const image = () => [...images.values()][0];
    await until(() => image()?.blob, "image decode");
    const first = image().objectUrl;
    freeze();
    check(!image().blob && !image().objectUrl, "image retained");
    visible(true);
    await until(() => image()?.blob && image().objectUrl !== first, "image remount");
    check((await control({})).imageRequests === 1, "freeze and resume downloaded the image again");
    const input = $("#conversationInput");
    input.value = "unsent"; input.dispatchEvent(new Event("input", { bubbles: true }));
    addComposerFiles([new File(["saved"], "note.txt")]);
    $(".tool-group").open = true;
    await until(() => $('[data-trace-key="row-2398"]'), "tool mounted");
    const tool = $('[data-trace-key="row-2398"]');
    tool.querySelector("details").open = true;
    await until(() => tool.textContent.includes("Message 2398"), "tool detail");
    check(!agent.transcriptItems.some(item => item.kind === "tool" && item.body), "detail leaked into history");
    tool.querySelector("details").open = false;
    await until(() => !tool.querySelector(".trace-body")._miraSource, "detail released");
    $(".tool-group").open = false;
    scroll.scrollTop = 0;
    await until(() => agent.transcriptItems.length === 120, "scroll back");
    await openConversationAt(id, 2250, "assistant");
    await until(() => $('[data-trace-key="row-2250"] .trace-body')?.textContent, "jump");
    await delay(350);
    const top = () => $('[data-trace-key="row-2250"]').getBoundingClientRect().top;
    const y = top();
    visible(false); visible(true);
    check(traceViewport().shown.size > 0, "short hide released page");
    freeze();
    check(!traceViewport().shown.size && !$("#conversationTrace .assistant .trace-body *") && !image().blob, "background bodies");
    visible(true);
    await delay(200);
    check(Math.abs(y - top()) < 3, "lost reading position");
    await control({ burst: 150 });
    await syncPersistedTranscript(id);
    check(agent.transcriptItems.length === 330 && agent.transcriptItems.every((item, i) => item.sourceItemSeq === 2221 + i), "gap");
    check(Math.abs(y - top()) < 3, "gap moved anchor");
    bottom();
    await delay(300);
    freeze();
    report.trimmed = agent.transcriptItems.length;
    report.index = traceCardIndex.size;
    check(report.trimmed === 60 && report.index <= 60 && agent.transcriptCursor === "t2:1:2491:2550", "trimmed page");
    visible(true);
    await until(() => $('[data-trace-key="row-2550"] .trace-body')?.textContent, "resume");
    check(input.value === "unsent" && await agent.attachments[0].text() === "saved", "draft");
    await clientCache.flush();
    const cache = await clientCache.read(transcriptCacheKey(id));
    check(cache.items.length === 60 && cache.cursor === agent.transcriptCursor, "snapshot");
    // Suspended rendering must not consume a live delta or duplicate the next one.
    const params = { threadId: id, turnId: "active", itemId: "stream" };
    window.__testNotify({ method: "turn/started", params: { threadId: id, turn: { id: "active" } } });
    const delta = text => window.__testNotify({ method: "item/agentMessage/delta", params: { ...params, delta: text } });
    delta("Before ");
    freeze();
    delta("during ");
    visible(true);
    delta("after");
    await until(() => $("#conversationTrace").textContent.includes("Before during after"), "live stream");
    check([...document.querySelectorAll(".trace-card.assistant")].filter(card => card.textContent.includes("Before")).length === 1, "duplicate");
    await control({ holdTail: true });
    report.passed = true;
  } catch (error) {
    report.error = String(error);
    report.stack = error.stack;
    report.page = document.body.innerText.slice(0,200); report.ready = document.readyState; report.errors = window.readerErrors;
    report.count = window.readerTest?.agent.transcriptItems.length;
    report.scrollTop = $("#conversationScroll")?.scrollTop;
  }
  return report;
})()
