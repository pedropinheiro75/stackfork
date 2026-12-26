// Environments on the page: which rows a filter and a search leave, the order of
// the repositories, a poll that writes the list under a person, and an action on
// its way.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;

  // --- which rows show
  const row = (branch, filterKey, problem) => ({ search: "acme-web sf-x " + branch, filterKey, problem });
  assert.equal(ex.twigShown(row("fix/login", "running"), "all", ""), true);
  assert.equal(ex.twigShown(row("fix/login", "running"), "running", "login"), true);
  assert.equal(ex.twigShown(row("fix/login", "running"), "stopped", ""), false);
  assert.equal(ex.twigShown(row("fix/login", "running"), "all", "invoices"), false);
  assert.equal(ex.twigShown(row("fix/login", "running"), "all", "acme"), true, "the search knows the repository");
  assert.equal(ex.twigShown(row("fix/login", "running", "1"), "problems", ""), true);
  assert.equal(ex.twigShown(row("fix/login", "running"), "problems", ""), false);

  // --- a page with two repositories; the first one folds its stopped branches
  function twig(branch, filterKey, folded) {
    return { dataset: Object.assign({ project: branch }, row(branch, filterKey)), hidden: false, closest: () => (folded ? {} : null) };
  }
  function tree(app, rank, used, twigs, fold) {
    return { dataset: { app, rank, used }, hidden: false, twigs, fold,
      querySelector: (s) => (s === ".fold" ? fold : null), querySelectorAll: (s) => (s === ".twig" ? twigs : []) };
  }
  const a = tree("web", "0", "50", [twig("main", "running"), twig("fix/login", "running"), twig("old/a", "stopped", true), twig("old/b", "stopped", true)], { dataset: { open: "0" } });
  const b = tree("Api", "1", "90", [twig("main", "stopped")], null);
  const list = { dataset: {}, trees: [a, b], querySelectorAll(s) { return s === ".tree" ? this.trees.slice() : []; }, appendChild(x) { this.trees = this.trees.filter((y) => y !== x).concat(x); } };
  const none = { hidden: true };
  doc.getElementById = (id) => ({ "tree-list": list, "tree-none": none })[id] || null;
  const shown = () => list.trees.map((x) => (x.hidden ? "" : x.dataset.app + ":" + x.twigs.filter((w) => !w.hidden).map((w) => w.dataset.project + (w.dataset.last ? "." : "")).join(","))).filter(Boolean).join(" ");
  const narrow = (filter, find) => { ex.state.filter = filter; ex.state.find = find; ex.narrowTree(); return shown(); };

  assert.equal(narrow("all", ""), "web:main,fix/login,old/a,old/b Api:main.", "the line of a fold ends the trunk by itself");
  assert.equal(list.dataset.narrowed, "0");
  a.fold.dataset.open = "1";
  assert.equal(narrow("all", ""), "web:main,fix/login,old/a,old/b. Api:main.");
  a.fold.dataset.open = "0";
  assert.equal(narrow("running", ""), "web:main,fix/login.", "a repository without a match goes away");
  assert.equal(list.dataset.narrowed, "1");
  assert.equal(narrow("stopped", ""), "web:old/a,old/b. Api:main.", "a filter looks in the fold");
  assert.equal(narrow("all", " LOGIN "), "web:fix/login.");
  assert.equal(none.hidden, true);
  assert.equal(narrow("all", "nothing like it"), "");
  assert.equal(none.hidden, false, "and the page says that nothing matches");

  // --- the order of the repositories
  const order = (by) => { ex.state.sort = by; ex.sortTree(); return list.trees.map((x) => x.dataset.app).join(" "); };
  assert.equal(order("name"), "Api web");
  assert.equal(order("rank"), "web Api");
  assert.equal(order("used"), "Api web", "the newest activity first");

  // --- a poll writes only a part that changed, and gives the focus back. A key
  // that ends in "-" is of a row that the filter hides.
  const focused = [];
  const control = (text) => {
    const key = text.replace(/-$/, "");
    return { dataset: { key }, disabled: false, getClientRects: () => (text === key ? [1] : []), focus() { focused.push(key); doc.activeElement = this; } };
  };
  let controls = [];
  const fill = (id) => ({ writes: 0, contains: (e) => controls.indexOf(e) >= 0, querySelector: () => null, set innerHTML(h) { this.writes++; this.html = h; controls = h.split(" ").map(control); } });
  const part = fill("tree-pills"), engine = fill("engine-body"), content = { scrollTop: 120 }, pill = control("filter/running"), popover = control("the popover");
  doc.getElementById = (id) => ({ "tree-pills": part, "engine-body": engine, "engine-pop": popover, content })[id] || null;
  doc.querySelector = (sel) => (sel.indexOf(".pill") === 0 ? pill : null);
  doc.querySelectorAll = (sel) => (/^#(tree-pills .*|engine-body )\[data-key\]$/.test(sel) ? controls : []);
  assert.equal(ex.writePart("tree-pills", "p/down p/menu"), true);
  assert.equal(ex.writePart("tree-pills", "p/down p/menu"), false);
  assert.equal(part.writes, 1, "the same HTML writes nothing");
  assert.deepEqual(focused, [], "a person who is elsewhere stays there");
  doc.activeElement = controls[0];
  ex.writePart("tree-pills", "p/open p/down");
  assert.deepEqual(focused, ["p/down"], "the new button of the same action has the focus");
  ex.writePart("tree-pills", "q/up p/up p/menu");
  assert.deepEqual(focused, ["p/down", "p/up"], "Stop is gone: the first action of its row takes the focus");
  doc.activeElement = control("p/service/db/stop");
  controls = [doc.activeElement];
  ex.writePart("tree-pills", "p/service/db/logs p/service/db/start");
  assert.equal(focused.pop(), "p/service/db/start", "Stop of a service becomes its Start");
  controls = [doc.activeElement = control("p/down")];
  ex.writePart("tree-pills", "p/up- p/menu- q/down");
  assert.equal(focused.pop(), "filter/running", "the filter hides the row that stopped: it takes the focus");
  controls = [doc.activeElement = control("engine/retry")];
  ex.writePart("engine-body", "engine/proxy");
  assert.equal(focused.pop(), "the popover", "Try again is gone: the focus stays in the popover");
  assert.equal(ex.writePart("no-such-part", "x"), false);

  // --- an action: one request, busy buttons that keep the focus, and the new state at once
  const asked = [], said = [];
  const buttons = [];
  const button = (d) => {
    const b = { dataset: d, disabled: false, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; }, getAttribute(k) { return this.attrs[k] === undefined ? null : this.attrs[k]; } };
    buttons.push(b);
    return b;
  };
  doc.getElementById = (id) => (id === "status-text" ? { set textContent(v) { said.push(v); } } : id === "status-when" ? {} : id === "activity-log" ? { firstChild: null, children: [], insertBefore() {} } : null);
  doc.createElement = () => ({ set innerHTML(_v) {}, querySelector: () => ({}) });
  doc.querySelectorAll = (sel) => (/data-action/.test(sel) ? buttons : []);
  ex.state.inventory = { docker: {}, proxy: {}, instances: [{ project: "sf-1", app: "acme-web", branch: "fix/login", root: "/r" }] };
  let answer = { ok: true, message: "down complete" };
  ctx.fetch = (url, opts) => {
    asked.push(url + (opts && opts.body ? " " + opts.body : ""));
    if (url !== "/api/actions") return new Promise(() => {}); // the poll that follows is not under test
    return Promise.resolve({ ok: answer.ok, status: 200, json: () => Promise.resolve(answer) });
  };
  const stop = button({ action: "down", project: "sf-1", key: "sf-1/down" }), inMenu = button({ action: "down", project: "sf-1", key: "sf-1/menu/down" });
  const other = button({ action: "down", project: "sf-2", key: "sf-2/down" });
  ex.clickAction(stop);
  ex.clickAction(stop);
  ex.clickAction(inMenu);
  assert.deepEqual(asked, ['/api/actions {"action":"down","project":"sf-1","service":""}'], "a second click does not ask again, here or in the menu");
  assert.deepEqual([stop, inMenu, other].map((b) => b.attrs["aria-busy"]), ["true", "true", undefined]);
  assert.equal(stop.disabled, false, "a disabled button would lose the focus");
  const after = () => new Promise((r) => setImmediate(() => setImmediate(r)));
  return after().then(() => {
    assert.deepEqual([stop, inMenu].map((b) => b.attrs["aria-busy"]), [undefined, undefined]);
    assert.equal(asked[1], "/api/instances", "the page asks for the new state at once");
    assert.equal(said.pop(), "acme-web / fix/login stopped");
    answer = { ok: false, message: "busy: a run is in progress" };
    ex.clickAction(button({ action: "service-start", project: "sf-1", service: "host:web", key: "sf-1/host:web/start" }));
    return after();
  }).then(() => {
    assert.equal(said.pop(), "acme-web / fix/login web: busy: a run is in progress", "a refusal says why");
    answer = { ok: true, message: "proxy stopped; restarted 2 local apps" };
    ex.clickAction(button({ action: "proxy-down", project: "", key: "engine/proxy" }));
    return after();
  }).then(() => {
    assert.equal(said.pop(), "proxy stopped; restarted 2 local apps", "an answer with more to tell goes as it is");
    return polls(ex, t);
  }).then(() => links(ex, t));
};

// The polls: an answer that is late, a dashboard that is gone, and one that was
// replaced by another version.
function polls(ex, t) {
  const { doc, assert, ctx } = t;
  const page = { "stale-banner": { hidden: true }, "view-environments": { classList: { toggle(_c, on) { this.on = on; } } }, "docker-banner": {}, "proxy-banner": {}, version: { textContent: "1.0" } };
  const status = page["status-engine"] = { contains: () => false, querySelector: () => null, set innerHTML(h) { this.html = h; } };
  doc.getElementById = (id) => page[id] || null;
  doc.querySelector = () => null;
  doc.activeElement = null;
  doc.createElement = () => ({ content: { children: [] }, set innerHTML(h) { this.content.children = [{ dataset: { part: "status-engine" }, innerHTML: h }]; } });
  let reloads = 0;
  ctx.location.reload = () => { reloads++; };
  // hold keeps every answer until the test gives it
  const held = [];
  const hold = () => { ctx.fetch = (url) => new Promise((ok, no) => held.push({ url, ok: (v) => ok({ ok: true, status: 200, json: () => Promise.resolve(v), text: () => Promise.resolve(v) }), no })); };
  const next = () => new Promise((r) => setImmediate(() => setImmediate(r)));
  const inv = (version) => ({ version, docker: { reachable: true }, proxy: {}, instances: [] });
  hold();
  const slow = ex.poll(), fast = ex.poll();
  held[1].ok(inv("1.0"));
  return next().then(() => {
    assert.equal(held[2].url, "/fragments/environments");
    held[2].ok("new");
    return fast;
  }).then(() => {
    assert.equal(status.html, "new");
    held[0].ok(inv("1.0"));
    return slow;
  }).then(() => {
    assert.equal(held.length, 3, "the older answer asks for nothing more");
    assert.equal(status.html, "new", "and does not take the page back");

    const miss = () => { held.length = 0; const p = ex.poll(); held[0].no(new Error("refused")); return p; };
    // two polls that fail after a newer one was answered say nothing about the page
    held.length = 0;
    const late = [ex.poll(), ex.poll()], good = ex.poll();
    held[2].ok(inv("1.0"));
    return next().then(() => { held[3].ok("new"); return good; }).then(() => {
      held[0].no(new Error("timeout"));
      held[1].no(new Error("timeout"));
      return Promise.all(late);
    }).then(() => {
      assert.equal(page["stale-banner"].hidden, true, "a late failure does not make a fresh page old");
      return miss();
    }).then(() => {
      assert.equal(page["stale-banner"].hidden, true, "one miss is a restart");
      return miss();
    }).then(() => assert.equal(page["stale-banner"].hidden, false, "two in a row: the page says that it is old"));
  }).then(() => {
    held.length = 0;
    const back = ex.poll();
    held[0].ok(inv("1.0"));
    return next().then(() => { held[1].ok("again"); return back; });
  }).then(() => {
    assert.equal(page["stale-banner"].hidden, true);
    held.length = 0;
    const p = ex.poll();
    held[0].ok(inv("1.1"));
    return p;
  }).then(() => {
    assert.equal(reloads, 1, "another version brings its own styles and script");
    assert.equal(held.length, 1);
    doc.querySelector = (s) => (s === "dialog[open]" ? {} : null);
    held.length = 0;
    ex.poll();
    held[0].ok(inv("1.1"));
    return next();
  }).then(() => assert.equal(reloads, 1, "a person in a dialog is not interrupted"));
}

// A link to one branch, #environment/PROJECT, which the menu of the Mac opens.
function links(ex, t) {
  const { doc, assert, ctx } = t;
  const page = {}, focused = [], said = [];
  doc.getElementById = (id) => page[id] || (page[id] = { dataset: {}, classList: { toggle() {} }, contains: () => false, querySelector: () => null, querySelectorAll: () => [], appendChild() {}, insertBefore() {}, children: [] });
  doc.querySelector = () => null;
  doc.createElement = () => ({ content: { children: [] }, children: [], set innerHTML(_h) {}, querySelector: () => ({ addEventListener() {}, set textContent(v) { said.push(v); } }) });
  let there = [];
  const twig = (project) => ({ dataset: { project }, hidden: false, closest: () => null, querySelectorAll: () => [], scrollIntoView() {}, querySelector: () => ({ focus() { focused.push(project); } }) });
  doc.querySelectorAll = (sel) => (sel === "#tree-list .twig" ? there : []);
  ctx.history = { replaceState(_s, _t, hash) { ctx.location.hash = hash; }, pushState(_s, _t, hash) { ctx.location.hash = hash; } };
  let held = [];
  ctx.fetch = (url) => new Promise((ok) => held.push({ url, ok: (v) => ok({ ok: true, status: 200, json: () => Promise.resolve(v), text: () => Promise.resolve(v) }) }));
  const next = () => new Promise((r) => setImmediate(() => setImmediate(r)));
  const inv = { docker: { reachable: true }, proxy: {}, instances: [] };
  const answer = () => { held[0].ok(inv); return next().then(() => { held[1].ok(""); return next(); }); };
  const visit = (hash) => { held = []; ctx.location.hash = hash; ex.followHash(); };

  there = [twig("sf-main"), twig("sf-login")];
  visit("#environment/sf-login");
  assert.deepEqual(focused, ["sf-login"]);
  assert.equal(ctx.location.hash, "#environment/sf-login", "Back and Forward find it again");
  assert.equal(held.length, 0);
  visit("#environment/%E0%A4%A"); // no name: only the list
  assert.deepEqual(focused, ["sf-login"]);

  there = [];
  visit("#environment/sf-new");
  assert.equal(held[0].url, "/api/instances", "the list does not have it: the page asks at once");
  there = [twig("sf-new")];
  return answer().then(() => {
    assert.deepEqual(focused, ["sf-login", "sf-new"]);
    // a poll was on its way before the link: its answer does not have the branch
    there = [];
    held = [];
    ex.poll();
    held[0].ok(inv);
    return next();
  }).then(() => {
    const older = held;
    visit("#environment/sf-late");
    older[1].ok("");
    return next().then(() => {
      assert.deepEqual(said, [], "it says nothing about the link");
      there = [twig("sf-late")];
      return answer();
    });
  }).then(() => {
    assert.equal(focused.pop(), "sf-late");
    there = [];
    visit("#environment/sf-gone");
    said.length = 0;
    return answer();
  }).then(() => {
    assert.deepEqual(said, ["This branch is not in the list any more."]);
    assert.equal(held.length, 2, "one more try, then it says so");
    visit("#environment/sf-gone");
    ctx.location.hash = "#settings";
    ex.followHash();
    held = held.slice(0, 1);
    there = [twig("sf-gone")];
    return answer();
  }).then(() => assert.deepEqual(focused, ["sf-login", "sf-new"], "a person who went elsewhere stays there"));
}
