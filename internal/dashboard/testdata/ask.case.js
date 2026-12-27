// The question before a reset, a removal or a stop: it opens with what the server
// writes, or not at all, and it waits while macOS asks.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const byId = {};
  const node = (id, more) => Object.assign({ id, textContent: "", className: "", disabled: false, dataset: {}, focus() { doc.activeElement = this; }, append(x) { this.textContent += x; }, set innerHTML(x) { this.html = x; this.textContent = ""; }, closest: () => null }, more);
  let body = null, slow = false; // slow: a browser sends the close event later
  const on = {}, box = byId.ask = node("ask", { open: false, addEventListener: (type, f) => { on[type] = f; }, showModal() { assert.equal(this.open, false, "a dialog opens once"); this.open = true; }, close() { this.open = false; if (!slow) on.close(); }, querySelector: (sel) => (sel === ".ask-body" ? body : null), querySelectorAll: () => ["ask-cancel", "ask-do", "x"].map((id) => byId[id]).filter(Boolean) });
  Object.defineProperty(box, "innerHTML", { set(html) { // the ids that the server writes
    this.html = html;
    ["ask-cancel", "ask-do", "ask-status", "ask-error", "x"].forEach((id) => { delete byId[id]; if (html.includes(id)) byId[id] = node(id); });
    if (byId["ask-status"]) byId["ask-status"].textContent = "To keep the data, use Stop.";
    if (byId["ask-do"]) byId["ask-do"].dataset.system = "macOS";
  } });
  doc.getElementById = (id) => byId[id] || null;
  const QUESTION = "ask-cancel ask-do ask-status ask-error x", timers = [];
  ctx.setTimeout = (f, ms) => { timers.push({ f, ms }); return timers.length; };
  ctx.clearTimeout = (n) => { if (n) timers[n - 1] = null; };
  const said = [], ran = [];
  let asked = null; // what the action calls back
  ctx.window.sfDash = { openerOf: (b) => ({ node: b }), focusBack: (o) => said.push("focus " + o.node.dataset.key), branchName: (p) => "acme-web / " + p, keyed: (key) => (live[key] ? live[key] : null), sentence: (text) => "Sentence: " + text, copyText: (text) => said.push("copy " + text),
    log: (m, tone) => said.push(tone + " " + m), toast: (tone, m) => said.push("toast " + tone + " " + m),
    clickAction: (b, also) => { ran.push("click " + b.dataset.key + " " + JSON.stringify(also)); return "stopped"; }, removeBranch: (b, a) => { ran.push("remove " + b.dataset.key); asked = a; return "removed"; }, runRepoAction: (b, a) => { ran.push("reset " + b.dataset.key); asked = a; return "reset"; },
    removeMany: (b, a, also) => { ran.push("prune " + b.dataset.key + " " + JSON.stringify(also)); asked = a; return "gone"; } };
  const live = {};
  let gets = [];
  ctx.fetch = (url) => new Promise((ok, no) => gets.push({ url, answer: (status, text) => ok({ status, text: () => Promise.resolve(text || "") }), fail: () => no(new Error("network")) }));
  const next = () => new Promise((r) => setImmediate(() => setImmediate(() => setImmediate(r))));
  const button = (what, more) => { const b = node(what, { isConnected: true }); b.dataset = Object.assign({ ask: what, project: "sf-a", key: "k/" + what }, more); return b; };
  const answer = (status, text) => { gets.shift().answer(status, text); return next(); };
  const press = (sel) => on.click({ target: { closest: (s) => (s === sel ? byId["ask-do"] || {} : null) } });
  const take = (a) => a.splice(0);

  ex.wire();
  ex.open(button("remove"));
  ex.open(button("reset"));
  assert.deepEqual(gets.map((g) => g.url), ["/fragments/ask?what=remove&project=sf-a&service="], "one at a time");
  assert.deepEqual([box.open, timers[0].ms], [false, 400], "a fast answer shows nothing before");
  return answer(200, QUESTION).then(() => {
    assert.deepEqual([box.open, box.html, doc.activeElement.id, timers[0], ran], [true, QUESTION, "ask-cancel", null, []], "Enter alone deletes nothing");

    // Cancel, here
    press("[data-ask-cancel]");
    assert.deepEqual([box.open, box.html, take(said)], [false, "", ["focus k/remove"]]);

    // agree here, and cancel there
    ex.open(button("remove"));
    body = { scrollHeight: 300, clientHeight: 300 };
    return answer(200, QUESTION);
  }).then(() => {
    assert.equal(body.tabIndex, undefined, "a list that fits is no stop of Tab");
    on.cancel({ preventDefault() { assert.fail("Escape is a no"); } });
    press("#ask-do");
    assert.match(byId["ask-status"].html, /g-busy/);
    assert.deepEqual([take(ran), byId["ask-status"].textContent, byId["ask-status"].className, byId["ask-do"].disabled, byId["ask-cancel"].disabled, box.open], [["remove k/remove"], "Waiting for macOS", "ask-waits", true, true, true]);
    assert.equal(doc.activeElement, box, "the focus stays in the question");
    let kept = false;
    on.cancel({ preventDefault() { kept = true; } }); // Escape
    press("[data-ask-cancel]");
    press("#ask-do");
    assert.deepEqual([kept, box.open, ran], [true, true, []], "nothing here takes that question back");
    asked.refused({ ok: false, cancelled: true, message: "cancelled; nothing was changed" });
    assert.deepEqual([box.open, take(said)], [false, ["focus k/remove", "ok acme-web / sf-a: remove cancelled, nothing changed", "toast ok Cancelled. acme-web / sf-a keeps its data"]]);

    // something else is wrong: the words stay in the question, and one can try again
    ex.open(button("reset"));
    body = { scrollHeight: 420, clientHeight: 300 };
    return answer(200, QUESTION);
  }).then(() => {
    assert.deepEqual([body.tabIndex, doc.activeElement.id], [0, "ask-cancel"], "the arrow keys move a long one");
    press("#ask-do");
    doc.activeElement = null; // a browser takes the focus from a button that goes off
    asked.refused({ ok: false, message: "another action is still running" });
    assert.deepEqual([box.open, byId["ask-error"].textContent, byId["ask-status"].textContent, byId["ask-status"].className, byId["ask-do"].disabled, doc.activeElement.id, take(said)],
      [true, "Sentence: another action is still running", "To keep the data, use Stop.", "", false, "ask-cancel", ["failed acme-web / sf-a: another action is still running"]]);
    press("#ask-do");
    assert.equal(byId["ask-error"].textContent, "");
    asked.approved();
    assert.deepEqual([box.open, take(ran), take(said)], [false, ["reset k/reset", "reset k/reset"], ["focus k/reset"]], "the row says the rest");

    // a page that waits for the end hears of it when it begins, and not before
    const heard = [];
    ex.open(button("reset"), (done) => heard.push(done));
    return answer(200, QUESTION).then(() => {
      press("#ask-do");
      assert.deepEqual(heard, []);
      asked.approved();
      assert.deepEqual([heard, take(ran), take(said)], [["reset"], ["reset k/reset"], ["focus k/reset"]]);
    });
  }).then(() => {
    // a browser that closes it while macOS asks
    ex.open(button("reset"));
    return answer(200, QUESTION);
  }).then(() => {
    press("#ask-do");
    box.close();
    ex.open(button("remove"));
    assert.equal(gets.length, 0, "the other question is still open there");
    asked.refused({ ok: false, message: "boom" });
    assert.deepEqual(take(said), ["focus k/reset", "failed acme-web / sf-a: boom", "toast failed boom"]);
    take(ran);

    // nothing to ask about: the action runs at once, and a page can wait for its end
    let follows = null;
    ex.open(button("stop", { service: "host:web" }), (done) => { follows = done; });
    assert.equal(gets[0].url, "/fragments/ask?what=stop&project=sf-a&service=host%3Aweb");
    return answer(204).then(() => assert.deepEqual([box.open, take(ran), follows, take(said)], [false, ["click k/stop []"], "stopped", []], "the page saw that it stops alone"));
  }).then(() => {
    // a stop that takes others along has no second question. The list was written again meanwhile.
    const old = button("proxy", { project: undefined });
    ex.open(old);
    old.isConnected = false;
    live["k/proxy"] = button("proxy", { key: "k/new" });
    return answer(200, QUESTION);
  }).then(() => {
    byId["ask-do"].dataset.also = "api host:web";
    press("#ask-do");
    assert.deepEqual([box.open, take(ran), take(said)], [false, ['click k/new ["api","host:web"]'], ["focus k/proxy"]], "and here what goes along");

    // a row of the search is gone by now, and its key is the field that opens the search: the
    // action is the one of the row
    const found = button("proxy", { project: undefined });
    ex.open(found);
    found.isConnected = false;
    live["k/proxy"] = button("", { ask: undefined, key: "the field" });
    return answer(200, QUESTION);
  }).then(() => {
    press("#ask-do");
    assert.deepEqual([take(ran), take(said)], [["click k/proxy []"], ["focus k/proxy"]]);

    // so has space that is freed: it is about no branch, and says which volumes go
    ex.open(button("free", { project: undefined, service: "volumes" }));
    assert.equal(gets[0].url, "/fragments/ask?what=free&project=&service=volumes");
    return answer(200, QUESTION);
  }).then(() => {
    byId["ask-do"].dataset.also = "111111111111 222222222222";
    press("#ask-do");
    assert.deepEqual([box.open, take(ran), take(said)], [false, ['click k/free ["111111111111","222222222222"]'], ["focus k/free"]]);

    // a group of environments has a second question, as one of them has. It has no name
    ex.open(button("prune", { project: undefined, service: "stopped" }));
    assert.equal(gets[0].url, "/fragments/ask?what=prune&project=&service=stopped");
    return answer(200, QUESTION);
  }).then(() => {
    byId["ask-do"].dataset.also = "sf-a sf-b";
    press("#ask-do");
    assert.deepEqual([box.open, take(ran), byId["ask-status"].textContent, ran], [true, ['prune k/prune ["sf-a","sf-b"]'], "Waiting for macOS", []]);
    asked.refused({ ok: false, message: "they changed since the question. Nothing was removed" });
    assert.deepEqual([box.open, take(said)], [true, ["failed they changed since the question. Nothing was removed"]]);
    press("#ask-do");
    asked.refused({ ok: false, cancelled: true, message: "cancelled; nothing was changed" });
    assert.deepEqual([box.open, take(ran).length, take(said)], [false, 1, ["focus k/prune", "ok remove cancelled, nothing changed", "toast ok Cancelled. Every environment keeps its data"]]);
    ex.open(button("reset"));
    return answer(200, QUESTION);
  }).then(() => {
    press("#ask-do");
    asked.refused({ ok: false, cancelled: true, message: "cancelled; nothing was changed" });
    assert.deepEqual([take(ran).length, take(said)[1]], [1, "ok acme-web / sf-a: reset cancelled, nothing changed"]);

    // the server needs time: the dialog says so, and one can leave
    timers.length = 0;
    ex.open(button("reset-main"));
    timers[0].f();
    assert.match(box.html, /Looking at what is there/);
    assert.deepEqual([box.open, doc.activeElement.id], [true, "ask-cancel"]);
    press("[data-ask-cancel]");
    return answer(200, QUESTION);
  }).then(() => {
    assert.deepEqual([box.open, box.html, take(said)], [false, "", ["focus k/reset-main"]], "a late answer opens nothing");
    ex.open(button("reset-main"));
    timers[1].f();
    return answer(200, QUESTION);
  }).then(() => {
    assert.deepEqual([box.open, box.html], [true, QUESTION], "the answer takes the place of the wait");
    press("[data-ask-cancel]");
    take(said);
    ex.open(button("reset-main"));
    timers[2].f();
    box.close(); // Escape
    return answer(204);
  }).then(() => {
    assert.deepEqual([ran, take(said)], [[], ["focus k/reset-main"]], "nor does it act");
    ex.open(button("reset-main"));
    return answer(409, "the main checkout has no prepared instance; start it first\n");
  }).then(() => {
    assert.deepEqual([box.open, take(said)], [false, ["failed acme-web / sf-a: the main checkout has no prepared instance; start it first", "toast failed the main checkout has no prepared instance; start it first"]]);
    ex.open(button("proxy", { project: undefined }));
    gets.shift().fail();
    return next();
  }).then(() => {
    assert.deepEqual([take(said), timers[timers.length - 1]], [["failed network", "toast failed network"], null], "and nothing opens later");
    ex.open(button("reset"));
    timers[timers.length - 1].f();
    press("[data-ask-cancel]");
    gets.shift().fail();
    return next();
  }).then(() => {
    assert.deepEqual(take(said), ["focus k/reset"], "who left does not hear of it");
    ex.open(Object.assign(button("remove"), { disabled: true }));
    assert.equal(gets.length, 0);

    // on a system without a window for the question
    ex.open(button("remove"));
    return answer(200, "ask-cancel ask-status x");
  }).then(() => {
    on.click({ target: { closest: (s) => (s === "[data-copy]" ? { dataset: { copy: "stackfork x" } } : null) } });
    assert.deepEqual([take(said), box.open, ran], [["copy stackfork x"], true, []]);
    box.close();
    take(said);

    // Escape: the dialog closes at once, and an answer comes before the event that tells it.
    // The question does not open again, and nothing begins
    slow = true;
    ex.open(button("remove"));
    timers[timers.length - 1].f();
    box.close();
    return answer(200, QUESTION);
  }).then(() => {
    assert.deepEqual([box.open, /Looking at what is there/.test(box.html)], [false, true]);
    on.close();
    assert.deepEqual([box.html, take(said)], ["", ["focus k/remove"]]);
    ex.open(button("stop"));
    timers[timers.length - 1].f();
    box.close();
    return answer(204);
  }).then(() => {
    on.close();
    assert.deepEqual([ran, take(said)], [[], ["focus k/stop"]]);
    ex.open(button("stop"));
    timers[timers.length - 1].f();
    box.close();
    gets.shift().fail();
    return next();
  }).then(() => {
    on.close();
    assert.deepEqual(take(said), ["focus k/stop"]);

    // the event of one that closed, with the next one on its way
    ex.open(button("remove"));
    timers[timers.length - 1].f();
    press("[data-ask-cancel]");
    ex.open(button("reset"));
    on.close();
    gets.shift();
    return answer(200, QUESTION);
  }).then(() => {
    assert.deepEqual([box.open, box.html, gets, take(said)], [true, QUESTION, [], ["focus k/reset"]]);

    // and with the next one on the page
    press("[data-ask-cancel]");
    ex.open(button("remove"));
    return answer(200, QUESTION);
  }).then(() => {
    on.close();
    assert.deepEqual([box.open, box.html, doc.activeElement.id, take(said)], [true, QUESTION, "ask-cancel", []]);
    press("[data-ask-cancel]");
    on.close();
    assert.deepEqual([box.open, box.html, take(said)], [false, "", ["focus k/remove"]]);
  });
};
