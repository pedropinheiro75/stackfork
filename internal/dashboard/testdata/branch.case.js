// The page of a branch: its addresses, what a visit asks for and what it shows
// meanwhile, a branch or a run that is gone, and the steps of a run.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;

  // --- the address
  const at = (hash) => { const r = ex.parse(hash); return r && [r.project, r.tab, r.run, r.step + r.service].join(" "); };
  assert.equal(at("#environment/sf-a"), "sf-a overview 0 ");
  assert.equal(at("#environment/sf-a/runs"), "sf-a runs 0 ");
  assert.equal(at("#environment/sf-a/runs/12"), "sf-a run 12 ");
  assert.equal(at("#environment/sf-a/runs/12/host%3Aweb"), "sf-a run 12 host:web");
  assert.equal(at("#environment/sf-a/logs"), "sf-a logs 0 ");
  assert.equal(at("#environment/sf-a/logs/a%2fb%20c"), "sf-a logs 0 a/b c");
  assert.equal(at("#environment/sf-a/variables"), "sf-a variables 0 ");
  assert.equal(at("#environment/sf-a/variables/web"), "sf-a variables 0 web");
  for (const no of ["#environment/", "#environments", "#environment/sf-a/files", "#environment/sf-a/runs/x", "#environment/sf-a/runs/0", "#environment/sf-a/logs/web/x", "#environment/sf-a/variables/web/X", "#environment/sf-a/runs/1/a/b", "#environment/%E0%A4%A"]) assert.equal(ex.parse(no), null, no);

  // --- which runs a filter leaves, and which steps show their log
  assert.deepEqual(["all", "start", "live", "bad"].map((f) => ex.runShown({ kind: "start", bad: "1" }, f)), [true, true, false, true]);
  assert.equal(ex.runShown({ kind: "live" }, "bad"), false);
  assert.deepEqual(["done", "failed", "stopped", "busy", "open"].map((n) => ex.stepOpen("k", n, "seed", "")), [false, true, true, true, false], "the one to look at is open");
  assert.deepEqual([ex.stepOpen("k", "done", "up", "up"), ex.stepOpen("k", "failed", "seed", "up")], [true, false], "a link to a step opens that one only");

  // --- a page that the test answers for
  const page = {}, wrote = [], focused = [], timers = [], stopped = [];
  const el = (id) => page[id] || (page[id] = { id, dataset: {}, hidden: false, innerHTML: "", addEventListener(_t, f) { this.click = f; }, focus() { focused.push(id); doc.activeElement = this; }, getClientRects: () => [1], setAttribute() {} });
  doc.getElementById = el;
  const name = { focus() { focused.push("name"); doc.activeElement = this; }, getClientRects: () => [1] };
  let steps = [], clocks = [], write = () => {};
  doc.querySelector = (sel) => ({
    "#view-environment .bp-name": name, "#branch-head .bp-node": { dataset: { branch: "fix/login", fork: "fork-2" } },
    '#branch-steps [data-node="busy"]': steps.filter((s) => s.dataset.node === "busy")[0] || null,
  })[sel] || null;
  doc.querySelectorAll = (sel) => ({ "#branch-steps .run-step": steps, "#view-environment [data-since]": clocks })[sel] || [];
  doc.body = doc.activeElement = { getClientRects: () => [1] };
  doc.visibilityState = "visible";
  ctx.setTimeout = (f, ms) => timers.push([f, ms]);
  ctx.clearTimeout = (id) => { if (id) stopped.push(id); };
  ctx.window.sfDash = { writePart(id, html) { wrote.push(id + "=" + html); }, writeParts(html) { wrote.push(html); write(); }, fmtDur: (ms) => ms / 1000 + " s" };
  let held = [], logs = [];
  ctx.window.sfLogs = { open: (project, service) => logs.push("open " + project + " " + service), close: () => logs.push("close"), poll: (quiet) => logs.push("poll " + quiet), written: () => logs.push("written"), write: (pre, text) => { pre.textContent = pre.log = text; } };
  const vars = [], drawn = [];
  ctx.window.sfVars = { open: (project, service) => vars.push("open " + project + " " + service), close: () => vars.push("close"), poll: () => vars.push("poll"), written: (id) => vars.push("written " + id), drop: (project) => vars.push("drop " + project) };
  const said = () => ["tab-overview", "tab-logs", "tab-variables", "tab-runs", "tab-run", "wait", "gone"].filter((id) => !el("branch-" + id).hidden).join();
  ctx.fetch = (url) => new Promise((ok, no) => held.push({ url, fail: () => no(new Error("network")), answer: (status, text) => ok({ ok: status === 200, status, text: () => Promise.resolve(text), json: () => Promise.resolve({}) }) }));
  ex.wire();
  const next = () => new Promise((r) => setImmediate(() => setImmediate(() => setImmediate(r))));
  const go = (hash) => { held = []; wrote.length = 0; ctx.location.hash = hash; ex.enter(); };
  // answers brings the oldest request that waits
  const answer = (status, text) => { held.shift().answer(status, text); return next(); };
  const urls = () => held.map((h) => h.url);

  go("#environment/sf-a");
  assert.deepEqual(urls(), ["/fragments/environment?project=sf-a&tab=overview", "/api/project/resources?range=1h&project=sf-a"]);
  assert.equal(said(), "wait", "nothing shows before the first answer");
  const first = held[0];
  go("#environment/sf-b/runs");
  assert.deepEqual(urls(), ["/fragments/environment?project=sf-b&tab=runs"], "only the overview has measures");
  assert.equal(wrote.filter((w) => w === "branch-head=").length, 1, "another branch starts with an empty page");
  first.answer(200, "sf-a");
  return next().then(() => {
    assert.equal(wrote.indexOf("sf-a"), -1, "a person who left does not get the old branch");
    return answer(200, "sf-b");
  }).then(() => {
    assert.equal(wrote.pop(), "sf-b");
    assert.equal(said(), "tab-runs");
    assert.deepEqual(focused, ["name"], "a link brought the person here: the page has the focus");
    assert.equal(doc.title, "fix/login \u00b7 stackfork");
    // an action asks for the new state while the answer of a poll is on its way
    ex.refresh();
    ex.refresh();
    ex.refresh();
    assert.equal(held.length, 1, "one request at a time");
    return answer(200, "before the action");
  }).then(() => {
    assert.equal(held.length, 1, "what came can be from before the action: it asks once more");
    return answer(200, "after the action");
  }).then(() => {
    assert.equal(wrote.pop(), "after the action");
    assert.equal(held.length, 0);
    assert.deepEqual(focused, ["name"], "a poll leaves the focus alone");

    // --- the logs have a script of their own
    logs = [];
    go("#environment/sf-b/logs/web");
    assert.deepEqual([said(), logs.join(), el("content").dataset.tab], ["tab-logs", "open sf-b web", "logs"], "they do not wait for the page");
    return answer(200, "logs");
  }).then(() => {
    ex.written("branch-logs");
    go("#environment/sf-b/logs");
    assert.deepEqual(logs, ["open sf-b web", "poll false", "written", "open sf-b "]);
    logs = [];
    vars.length = 0;
    go("#environment/sf-b");
    ex.leave();
    assert.deepEqual([logs, vars], [["close", "close"], ["close", "close"]]);

    // --- the variables have one too
    go("#environment/sf-b/variables/web");
    assert.equal(said(), "tab-variables");
    return answer(200, "variables");
  }).then(() => {
    ex.written("branch-head");
    ex.written("branch-variables");
    go("#environment/sf-b/logs");
    assert.deepEqual(vars.slice(2), ["open sf-b web", "poll", "written branch-head", "written branch-variables", "close"]);

    // --- a run that comes late, or not at all
    go("#environment/sf-b/runs/12");
    return answer(200, "run 12");
  }).then(() => {
    go("#environment/sf-b/runs/11");
    assert.deepEqual(wrote, ["branch-head=", "branch-steps=", "branch-side="], "the buttons of run 12 go at once");
    assert.equal(said(), "wait");
    held.shift().fail();
    return next();
  }).then(() => {
    assert.match(el("branch-wait").textContent, /did not load/);
    ex.refresh(); // the next poll
    return answer(200, "run 11");
  }).then(() => {
    assert.equal(said() + " " + wrote.pop(), "tab-run run 11");
    ex.refresh();
    held.shift().fail();
    return next();
  }).then(() => {
    assert.equal(said(), "tab-run", "a page that came stays when a later answer does not: the banner says that it is old");
    // the same run again after another view: what it had shows until the answer, and goes without one
    ex.leave();
    go("#environment/sf-b/runs/11");
    assert.equal(said(), "tab-run");
    return answer(500, "docker: boom");
  }).then(() => {
    assert.equal(said(), "wait");
    assert.ok(wrote.indexOf("branch-head=") >= 0, "a page from an earlier visit has buttons for another state");

    // --- gone
    go("#environment/sf-b/runs/3");
    return answer(404, "no such run");
  }).then(() => {
    assert.equal(said() + " " + el("branch-gone-title").textContent, "gone Run 3 is gone");
    assert.equal(el("branch-gone-link").href, "#environment/sf-b/runs");
    ex.leave();
    go("#environment/sf-b/runs/3");
    assert.equal(said(), "wait", "what it had does not come back with the address");
    return answer(404, "no such run");
  }).then(() => {
    assert.equal(vars.indexOf("drop sf-b"), -1, "the environment is still there");
    vars.length = 0;
    go("#environment/sf-gone/variables");
    assert.ok(wrote.indexOf("branch-variables=") >= 0, "the services of the other branch go at once");
    return answer(404, "no such environment");
  }).then(() => {
    assert.deepEqual(vars, ["open sf-gone ", "close", "drop sf-gone"], "nobody can save them any more");
    assert.equal(el("branch-gone-link").href, "#environments");
    go("#environment/sf-b/files");
    assert.equal(el("branch-gone-title").textContent, "There is no such page", "an address that nothing can read");
    assert.equal(held.length, 0);

    // --- the steps of a run
    const step = (id, node) => {
      const pre = { textContent: "", scrollHeight: 0, scrollTop: 0, clientHeight: 0 }, box = { hidden: true, querySelector: () => pre };
      const row = { dataset: { key: "sf-b/run/4/" + id }, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; }, scrollIntoView() { focused.push("at " + id); } };
      return { dataset: { node, step: id }, row, box, pre, querySelector: (s) => (s === ".run-log" ? box : row) };
    };
    focused.length = 0;
    doc.activeElement = { getClientRects: () => [] }; // a link in the list of runs, which does not show now
    steps = [step("up", "done"), step("seed", "failed"), step("migrate", "open")];
    steps[2].querySelector = () => null; // it wrote nothing
    go("#environment/sf-b/runs/4");
    return answer(200, "run");
  }).then(() => {
    assert.deepEqual(steps.slice(0, 2).map((s) => s.box.hidden), [true, false]);
    assert.deepEqual(urls(), ["/api/runs/log?project=sf-b&id=4&step=seed"]);
    return answer(200, "npm: not found");
  }).then(() => {
    assert.equal(steps[1].pre.textContent, "npm: not found");
    assert.deepEqual(focused, ["at seed", "name"], "the step to look at is in view, and the page has the focus");
    assert.equal(doc.title, "Run 4 \u00b7 fix/login \u00b7 stackfork");
    assert.equal(timers.length, 0, "a run that ended waits for the next poll");
    write = () => { steps.forEach((s) => { s.pre.textContent = s.pre.log = ""; s.pre.scrollTop = 0; s.box.hidden = true; }); ex.written("branch-steps"); };
    write();
    assert.deepEqual([steps[1].pre.textContent, steps[1].box.hidden], ["npm: not found", false], "a page that is written again has the log at once");
    // the person closes it, and it stays closed
    el("view-environment").click({ target: { closest: (sel) => (sel === "[data-toggle-step]" ? steps[1].row : null) } });
    write();
    assert.equal(steps[1].box.hidden, true);
    assert.equal(steps[1].row.attrs["aria-expanded"], "false");
    assert.equal(held.length, 0, "and nobody asks for the log again");
    // until a link to the step brings the person back
    focused.length = 0;
    go("#environment/sf-b/runs/4/seed");
    return answer(200, "run");
  }).then(() => {
    assert.deepEqual([steps[1].box.hidden, focused[0]], [false, "at seed"]);
    return answer(200, "npm: not found");
  }).then(() => {
    // --- the log of a step that runs grows
    steps[0].dataset.node = "busy";
    go("#environment/sf-b/runs/4");
    return answer(200, "run");
  }).then(() => {
    assert.equal(timers[timers.length - 1][1], 1500, "a run that runs is read again before the next poll");
    assert.deepEqual(urls().map((u) => u.split("step=")[1]), ["up", "seed"], "a new visit reads the logs again: the environment can be another one with the same name");
    ex.refresh();
    held.pop().answer(200, "run");
    return next();
  }).then(() => {
    assert.equal(held.length, 2, "a poll does not ask for a log that is on its way");
    return answer(200, "one");
  }).then(() => answer(200, "npm: not found")).then(() => {
    assert.equal(steps[0].pre.textContent, "one");
    // a person reads in the middle of it: the log stays there, also when its step ends
    Object.assign(steps[0].pre, { scrollHeight: 900, clientHeight: 300, scrollTop: 100 });
    ex.refresh();
    return answer(200, "run");
  }).then(() => {
    assert.deepEqual([steps[0].pre.textContent, steps[0].pre.scrollTop], ["one", 100]);
    steps[0].dataset.node = "done"; // the step ends while the answer is on its way
    return answer(200, "one two");
  }).then(() => {
    assert.equal(held.length, 1, "its last lines are read once more");
    return answer(200, "one two three");
  }).then(() => {
    assert.deepEqual([steps[0].pre.textContent, steps[0].box.hidden], ["one two three", false]);
    ex.refresh();
    return answer(200, "run");
  }).then(() => {
    assert.equal(held.length, 0, "and never again");
    focused.length = 0;
    go("#environment/sf-b/runs/4/seed");
    return answer(200, "run");
  }).then(() => {
    assert.deepEqual([steps[0].box.hidden, focused[0]], [false, "at seed"], "a link shows its step, also below another one that is open");
    return answer(200, "one two three").then(() => answer(200, "npm: not found"));
  }).then(() => {
    // --- the time of what runs now, and a person who leaves
    clocks = [{ dataset: { since: Date.now() - 41500 } }, { dataset: { since: Date.now() + 5000 } }];
    ex.tick();
    assert.deepEqual(clocks.map((c) => c.textContent), ["41 s", "1 s"]);
    steps[0].dataset.node = "busy";
    ex.refresh();
    return answer(200, "run");
  }).then(() => {
    stopped.length = 0;
    ex.leave();
    assert.deepEqual(stopped, [timers.length], "nothing is asked for a page that does not show");
    assert.equal(doc.title, "stackfork");
    held = [];
    return ex.refresh().then(() => assert.equal(held.length, 0));
  }).then(() => {
    // --- the measures: the cards are there before the first answer, and are drawn again only when
    // there is something new
    ctx.window.sfProjectResources = { render: (box, res, opts) => drawn.push([box.id, res, opts]), use: () => ({ cpu: "1 %", mem: "2 MB", spark: "" }) };
    go("#environment/sf-a");
    return answer(200, "page");
  }).then(() => {
    const opts = { project: "sf-a", unknown: false, range: "1h" };
    assert.deepEqual(drawn, [["branch-charts", null, opts]]);
    held.pop().answer(200, "{}");
    return next().then(() => {
      assert.deepEqual(drawn, [["branch-charts", null, opts], ["branch-charts", {}, opts]]);
      ex.refresh();
      return answer(200, "page");
    });
  }).then(() => assert.equal(drawn.length, 2));
};
