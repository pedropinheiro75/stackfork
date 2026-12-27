// Set up with your agent: what opens the dialog, what the click sends, and what a person
// hears when the window opens, when it does not, and when they left before that.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const on = {}, timers = [], said = [], gets = [];
  let byId = {}, radios = [], posts = [], slow = false; // slow: a browser sends the close event later
  const node = (id, more) => (byId[id] = Object.assign({ id, textContent: "", className: "", disabled: false, focus() { doc.activeElement = this; },
    set innerHTML(x) { this.html = x; this.textContent = x; this.lastChild = { set textContent(v) { byId[id].textContent = v; } }; }, get innerHTML() { return this.textContent; } }, more));
  const box = { open: false, addEventListener: (type, f) => { on[type] = f; }, focus() { doc.activeElement = box; },
    showModal() { assert.equal(this.open, false, "a dialog opens once"); this.open = true; }, close() { this.open = false; if (!slow) on.close(); },
    querySelector(sel) { assert.equal(sel, 'input[name="agent"]:checked'); return radios.find((r) => r.checked) || null; },
    // the server writes HTML; here it is a list of the agents
    set innerHTML(html) {
      this.html = html;
      byId = {}; radios = [];
      if (html.includes('id="setup-cancel"')) node("setup-cancel");
      if (html[0] !== "[") return;
      ["setup-status", "setup-error", "setup-cancel", "setup-copy"].forEach((id) => node(id));
      byId["setup-status"].textContent = "Saved in the repository";
      radios = JSON.parse(html).map((a, i) => ({ value: a, dataset: { name: a.toUpperCase() }, checked: !i, disabled: false, focus() { doc.activeElement = this; } }));
      if (radios.length) node("setup-do");
      node("setup-form", { querySelectorAll(sel) { assert.equal(sel, '#setup-do, input[name="agent"]:not([data-off])'); return radios.concat(byId["setup-do"]); } });
    } };
  doc.getElementById = (id) => (id === "setup" ? box : byId[id] || null);
  ctx.setTimeout = (f, ms) => { timers.push({ f, ms }); return timers.length; };
  ctx.clearTimeout = (n) => { if (n) timers[n - 1] = null; };
  ctx.fetch = (url) => new Promise((ok, no) => gets.push({ url, answer: (status, text) => ok({ status, text: () => Promise.resolve(text) }), fail: () => no(new Error("no answer")) }));
  ctx.window.sfDash = { openerOf: (b) => b, focusBack: (o) => said.push("focus " + (o ? o.name : "nothing")), log: (m, tone) => said.push(tone + " " + m), toast: (tone, m) => said.push("toast " + tone + " " + m), sentence: (s) => "S: " + s, copyText: (text, label, el) => said.push([label, text, el.name].join(" | ")),
    post: (path, body) => new Promise((ok, no) => posts.push({ path, body, answer: (text) => ok({ text: () => Promise.resolve(text) }), fail: () => no(new Error("gone")) })) };
  doc.addEventListener = (type, f) => { on["page " + type] = f; };
  ex.wire();

  const next = () => new Promise((r) => setImmediate(() => setImmediate(() => setImmediate(r))));
  const open = (name, path) => on["page click"]({ target: { closest: (s) => (s === "[data-setup]" && name ? { name, dataset: { setup: path } } : null) } });
  const answer = (v, status) => { gets.shift().answer(status || 200, typeof v === "string" ? v : JSON.stringify(v)); return next(); };
  const press = (sel) => on.click({ target: { closest: (s) => (s === sel ? {} : null) } });
  const enter = () => { let stopped = false; on.submit({ preventDefault() { stopped = true; } }); assert.ok(stopped, "a form that sends itself loads the page again"); };
  const back = (text) => { posts.shift().answer(text); return next(); };
  const take = () => said.splice(0), status = () => [byId["setup-status"].className, byId["setup-status"].textContent, byId["setup-error"].textContent, byId["setup-do"].disabled, radios.map((r) => r.disabled).join(), byId["setup-cancel"].textContent];

  open();
  open("button", "/a & b");
  open("button", "/c");
  assert.deepEqual([gets.map((g) => g.url), box.open, timers[0].ms], [["/fragments/setup?repo=%2Fa%20%26%20b"], false, 400], "one at a time, and a fast answer shows nothing before");
  timers[0].f();
  assert.deepEqual([box.open, /Looking for agents/.test(box.html), doc.activeElement.id], [true, true, "setup-cancel"]);
  return answer(["claude", "codex"]).then(() => {
    assert.deepEqual([doc.activeElement.value, timers[0]], ["claude", null]);
    radios[0].checked = false;
    radios[1].checked = true;
    enter();
    assert.deepEqual([posts[0].path, posts[0].body, status(), doc.activeElement === box], ["/api/learn", { repo: "/a & b", agent: "codex" }, ["ask-waits", "Opening CODEX\u2026", "", true, "true,true", "Close"], true], "nothing takes the window back, so the button does not say Cancel");
    enter();
    assert.equal(posts.length, 1, "it opens one window");
    return back('{"ok": false, "message": "no such app"}');
  }).then(() => {
    // it did not open: the reason, and everything as before
    assert.deepEqual([status(), doc.activeElement.id, take(), box.open], [["", "Saved in the repository", "S: no such app", false, "false,false", "Cancel"], "setup-do", ["failed S: no such app"], true]);
    enter();
    assert.equal(status()[2], "", "the reason of last time is gone");
    return back('{"ok": true, "message": "opened it"}');
  }).then(() => {
    assert.deepEqual([box.open, box.html, take()], [false, "", ["ok S: opened it", "focus button", "toast ok S: opened it"]]);

    // somebody leaves while it opens: the window comes all the same, and a toast says it
    open("button", "/a");
    return answer(["claude"]);
  }).then(() => {
    enter();
    press("[data-setup-cancel]");
    assert.deepEqual([box.open, take()], [false, ["focus button"]]);
    posts.shift().fail();
    return next();
  }).then(() => {
    assert.deepEqual(take(), ["failed S: gone", "toast failed S: gone"]);

    // no agent can open: the button that copies has the focus, and Enter sends nothing
    open("button", "/a");
    return answer([]);
  }).then(() => {
    assert.equal(doc.activeElement.id, "setup-copy");
    enter();
    press("#something");
    assert.deepEqual([posts, box.open, take()], [[], true, []]);
    on.click({ target: { closest: (s) => (s === "[data-copy]" ? { name: "the button", dataset: { copy: "the prompt" } } : null) } });
    assert.deepEqual([box.open, take()], [true, ["Copy prompt | the prompt | the button"]]);
    box.close(); // Escape
    assert.deepEqual(take(), ["focus button"]);

    // an answer that comes too late, and one that is no dialog
    open("button", "/a");
    timers[timers.length - 1].f();
    press("[data-setup-cancel]");
    return answer(["claude"]);
  }).then(() => {
    assert.deepEqual([box.open, take()], [false, ["focus button"]]);
    open("button", "/a");
    return answer("It is gone.\n", 404);
  }).then(() => {
    assert.deepEqual([box.open, take(), timers.filter(Boolean)], [false, ["failed It is gone.", "toast failed It is gone."], []], "and nothing opens later");
    open("button", "/a");
    press("[data-setup-cancel]");
    gets.shift().fail();
    return next();
  }).then(() => {
    assert.deepEqual(take(), []);
    open("button", "/a");
    timers[timers.length - 1].f();
    return answer("", 500);
  }).then(() => {
    assert.deepEqual([box.open, take()], [false, ["focus button", "failed status 500", "toast failed status 500"]]);
    press("[data-setup-cancel]");
    enter();
    // the server says something that is no answer to an action
    open("button", "/a");
    return answer(["claude"]);
  }).then(() => {
    enter();
    return back("missing or invalid token\n");
  }).then(() => {
    assert.equal(status()[2], "S: missing or invalid token");

    // the window of the one before is there: the dialog that is open now stays
    enter();
    press("[data-setup-cancel]");
    open("another", "/b");
    return answer(["claude"]);
  }).then(() => back('{"ok": true, "message": "opened it"}')).then(() => {
    assert.deepEqual([box.open, status()[1]], [true, "Saved in the repository"]);
    box.close();
    take();

    // Escape: the dialog closes at once, and an answer comes before the event that tells it
    slow = true;
    open("button", "/a");
    timers[timers.length - 1].f();
    box.close();
    return answer(["claude"]);
  }).then(() => {
    assert.deepEqual([box.open, /Looking for agents/.test(box.html)], [false, true], "it does not open again");
    on.close();
    assert.deepEqual([box.html, take()], ["", ["focus button"]]);
    open("button", "/a");
    timers[timers.length - 1].f();
    box.close();
    gets.shift().fail();
    return next();
  }).then(() => {
    on.close();
    assert.deepEqual(take(), ["focus button"], "who left does not hear of it");
    open("button", "/a");
    return answer(["claude"]);
  }).then(() => {
    enter();
    box.close();
    return back('{"ok": false, "message": "no such app"}');
  }).then(() => {
    assert.deepEqual(take(), ["failed S: no such app", "toast failed S: no such app"], "but of a window that did not open");
    on.close();
    assert.deepEqual([box.html, take()], ["", ["focus button"]]);

    // the event of one that closed, with the next one on its way
    open("button", "/a");
    timers[timers.length - 1].f();
    press("[data-setup-cancel]");
    open("another", "/b");
    on.close();
    gets.shift();
    return answer(["claude"]);
  }).then(() => {
    assert.deepEqual([box.open, gets, take()], [true, [], ["focus another"]]);

    // and with the next one on the page
    press("[data-setup-cancel]");
    open("the last", "/c");
    return answer(["codex"]);
  }).then(() => {
    on.close();
    assert.deepEqual([box.open, status()[1], doc.activeElement.value, take()], [true, "Saved in the repository", "codex", []]);
    press("[data-setup-cancel]");
    on.close();
    assert.deepEqual([box.open, box.html, take()], [false, "", ["focus the last"]]);
  });
};
