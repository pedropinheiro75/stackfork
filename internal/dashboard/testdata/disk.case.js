// Disk: the newest answer stays, the page asks again while Docker measures, the bar gets its
// widths, and Measure again.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const next = () => new Promise((r) => setImmediate(() => setImmediate(() => setImmediate(r)))), take = (l) => l.splice(0);
  const wrote = [], gets = [], posts = [], said = [], timers = [];
  ctx.fetch = (url) => new Promise((ok, no) => gets.push({ url, ok: (html) => ok({ ok: true, text: () => Promise.resolve(html) }), status: (n) => ok({ ok: false, status: n }), no: () => no(new Error("gone")) }));
  ctx.setTimeout = (f, ms) => timers.push({ f, ms });
  ctx.clearTimeout = (n) => { if (n) timers[n - 1] = null; };
  const button = (busy) => ({ busy, offsetParent: {}, getAttribute(k) { return k === "aria-busy" && this.busy ? "true" : null; } });
  let head = button(false), answer = null;
  doc.querySelector = (sel) => (sel === "#disk-do [data-disk-again]" ? head : null);
  ctx.window.sfDash = { writeParts: (html) => wrote.push(html), setBusy(b, on) { b.busy = on; }, toast: (tone, text) => said.push(tone + " " + text),
    post: (url, body) => { posts.push(url + " " + JSON.stringify(body)); return answer; } };

  // an answer that is late, and none at all
  ex.refresh();
  ex.refresh();
  gets[1].ok("the new one");
  return next().then(() => { gets[0].ok("the old one"); return next(); }).then(() => {
    assert.deepEqual([gets.map((g) => g.url), take(wrote)], [["/fragments/disk", "/fragments/disk"], ["the new one"]]);
    take(gets);
    ex.refresh();
    ex.refresh();
    gets[0].no();
    gets[1].status(500);
    return next();
  }).then(() => {
    assert.deepEqual([wrote, timers], [[], []], "the last page stays");
    take(gets);

    // while Docker measures, the page asks every second. Nobody does for a view that is gone
    head = button(true);
    ex.refresh();
    gets[0].ok("measuring");
    return next();
  }).then(() => {
    assert.deepEqual([timers.length, timers[0].ms], [1, 1000]);
    ex.refresh();
    gets[1].ok("a poll, meanwhile");
    return next();
  }).then(() => {
    assert.deepEqual(timers.map((x) => !!x), [false, true], "one timer");
    take(gets);
    head = button(false);
    timers[1].f();
    gets[0].ok("done");
    return next();
  }).then(() => {
    assert.deepEqual([timers.map((x) => !!x), take(wrote)], [[false, false], ["measuring", "a poll, meanwhile", "done"]]);
    head = Object.assign(button(true), { offsetParent: null });
    ex.refresh();
    gets[1].ok("in another view");
    return next();
  }).then(() => {
    assert.equal(timers.filter(Boolean).length, 0);
    take(gets);

    // the widths: the markup cannot have them
    const parts = [{ dataset: { w: "34.1" }, style: {} }, { dataset: { w: "0" }, style: {} }];
    doc.querySelectorAll = (sel) => (sel === "#disk-bar [data-w]" ? parts : []);
    ex.written();
    assert.deepEqual(parts.map((p) => p.style.flexBasis), ["34.1%", "0%"]);

    // Measure again: the server starts, and the page asks what it knows
    let press = null;
    doc.addEventListener = (type, f) => { assert.equal(type, "click"); press = f; };
    ex.wire();
    const click = (b) => press({ target: { closest: (sel) => (sel === "[data-disk-again]" ? b : null) } });
    head = button(false);
    press({ target: { closest: () => null } });
    answer = new Promise((ok) => { t.done = () => ok({ ok: true }); });
    click(head);
    click(head);
    assert.deepEqual([posts, head.busy, gets.length], [['/api/actions {"action":"measure-disk"}'], true, 0], "one time");
    t.done();
    return next().then(() => {
      assert.deepEqual([head.busy, gets.length, said], [false, 1, []]);
      answer = Promise.reject(new Error("Load failed"));
      click(head);
      return next();
    }).then(() => {
      assert.deepEqual([head.busy, take(said)], [false, ["failed The dashboard does not answer, and nothing was measured"]]);
      answer = Promise.resolve({ ok: false });
      click(head);
      return next();
    }).then(() => assert.equal(said.length, 1));
  });
};
