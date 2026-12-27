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
    return { dataset: { key }, disabled: false, getClientRects: () => (text === key ? [1] : []), focus() { focused.push(key); doc.activeElement = this; }, closest: () => null };
  };
  let controls = [];
  const fill = (id) => ({ writes: 0, contains: (e) => controls.indexOf(e) >= 0, querySelector: () => null, set innerHTML(h) { this.writes++; this.html = h; controls = h.split(" ").map(control); } });
  const part = fill("tree-pills"), engine = fill("engine-body"), content = { scrollTop: 120, getBoundingClientRect: () => ({ top: 100, bottom: 800 }) }, pill = control("filter/running"), popover = control("the popover");
  doc.getElementById = (id) => ({ "tree-pills": part, "engine-body": engine, content })[id] || null;
  const TREE = '#tree-pills .pill[aria-pressed="true"], #tree-list [aria-current="step"] :is(.btn-primary, .first-wait)'; // with no branch left the next step has it
  doc.querySelector = (sel) => ({ [TREE]: pill, "#engine-pop": popover })[sel] || null;
  doc.querySelectorAll = (sel) => (/^#(tree-pills .*|engine-body )\[data-key\]$/.test(sel) ? controls : []);
  assert.equal(ex.writePart("tree-pills", "p/down p/menu"), true);
  assert.equal(ex.writePart("tree-pills", "p/down p/menu"), false);
  assert.equal(part.writes, 1, "the same HTML writes nothing");
  ex.forgetPart("tree-pills");
  assert.equal(ex.writePart("tree-pills", "p/down p/menu"), true, "a choice that the server refused goes away");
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

  // The form of the first folder. A poll can bring another one, with another folder in it: what
  // a person typed stays, and so does the reason of a refusal. One that is sent waits.
  const folder = (name, value, why) => { const p = { textContent: why || "" }, f = { name, dataset: {}, elements: { value: { value: value || name, defaultValue: name } }, nextElementSibling: p, replaceWith(x) { way.form = x; } }; p.replaceWith = (x) => { way.why = x; }; return f; };
  const way = { form: null, why: null, writes: 0, contains: () => false, querySelector: (sel) => (sel === "[data-first-folder]" ? way.form : null), set innerHTML(h) { this.writes++; this.form = this.next; this.why = this.next && this.next.nextElementSibling; } };
  doc.getElementById = (id) => (id === "tree-pills" ? way : null);
  let n = 0;
  const poll = (was, now) => { way.form = was; way.next = now; const wrote = ex.writePart("tree-pills", "step " + ++n); return [wrote, way.form && way.form.name + "=" + way.form.elements.value.value, way.why && way.why.textContent]; };
  assert.deepEqual(poll(folder("~/Projects"), folder("~/code")), [true, "~/code=~/code", ""], "nobody touched it");
  assert.deepEqual(poll(folder("~/Projects", "~/other"), folder("~/code")), [true, "~/Projects=~/other", ""]);
  assert.deepEqual(poll(folder("~/Projects", "", "Why not"), folder("~/code")), [true, "~/Projects=~/Projects", "Why not"]);
  assert.deepEqual(poll(folder("~/Projects", "~/other"), null), [true, null, null], "the next step has no form");
  assert.deepEqual(poll(null, folder("~/code")), [true, "~/code=~/code", ""]);
  const sent = folder("~/code");
  sent.dataset.sent = "1";
  assert.deepEqual([poll(sent, folder("~/Projects"))[0], way.form === sent], [false, true]);
  delete sent.dataset.sent;
  assert.equal(ex.writePart("tree-pills", "step " + n), true, "and what the poll brought is written then");

  // The next step takes the focus. It can be under the page, and then the page goes there. A
  // control that has it again moves nothing.
  const moved = [], step = control("first/setup");
  step.closest = (sel) => { assert.equal(sel, ".first-step"); return { scrollIntoView: (how) => moved.push(how.block + " at " + content.scrollTop) }; };
  doc.getElementById = (id) => ({ "tree-pills": part, content })[id] || null;
  doc.querySelector = (sel) => (sel === TREE ? step : null);
  controls = [doc.activeElement = control("first/folder")];
  content.scrollTop = 120;
  ex.writePart("tree-pills", "nothing/here-");
  assert.deepEqual([focused.pop(), moved], ["first/setup", ["nearest at 120"]]);
  controls = [doc.activeElement = control("first/setup")];
  doc.querySelectorAll = (sel) => (/^#tree-pills .*\[data-key\]$/.test(sel) ? controls.map((c) => Object.assign(c, { closest: step.closest })) : []);
  ex.writePart("tree-pills", "first/setup first/repos");
  assert.deepEqual([focused.pop(), moved.length], ["first/setup", 1], "a poll moves nothing");

  // Processes: its script filters and sorts the new rows before the focus looks for a place,
  // and its own filter takes it when a row went to a closed group
  const procs = fill("proc-list"), all = control("procs/filter/all");
  ctx.window.sfProcesses = { written() { focused.push("written"); } };
  doc.getElementById = (id) => ({ "proc-list": procs, content })[id] || null;
  doc.querySelector = (sel) => (sel === '#proc-pills .pill[aria-pressed="true"]' ? all : null);
  doc.querySelectorAll = (sel) => (/^#proc-list \[data-key\]$/.test(sel) ? controls : []);
  focused.length = 0;
  controls = [doc.activeElement = control("p/service/host:web/stop")];
  ex.writePart("proc-list", "p/service/host:web/start- q/service/host:web/stop");
  assert.deepEqual(focused, ["written", "procs/filter/all"]);
  // the list of repositories does the same
  const repos = fill("repos-list");
  repos.querySelectorAll = () => [];
  ctx.window.sfRepositories = { written() { focused.push("written"); } };
  doc.getElementById = (id) => ({ "repos-list": repos, content })[id] || null;
  doc.querySelector = (sel) => (sel === '#repos-pills .pill[aria-pressed="true"], #repos-list .first-wait' ? all : null);
  doc.querySelectorAll = (sel) => (sel === "#repos-list [data-key]" ? controls : []);
  focused.length = 0;
  controls = [doc.activeElement = control("/r/a/live")];
  ex.writePart("repos-list", "/r/a/live /r/b/live");
  controls = [doc.activeElement = control("/r/a/live")];
  ex.writePart("repos-list", "/r/a/live- /r/b/live");
  assert.deepEqual(focused, ["written", "/r/a/live", "written", "procs/filter/all"]);
  // Settings: what is on its way stays on the buttons of the secrets, and a folder or a name
  // that went gives the focus to the field that adds another one
  const settings = {};
  ctx.window.sfSecrets = { paint() { focused.push("words"); } };
  ctx.window.sfDisk = { written() {} };
  focused.length = 0;
  for (const [id, home] of [["settings-folders", "#set-folder"], ["settings-skip", "#set-skip"], ["settings-secrets", "#settings-secrets [data-secret-add]"], ["settings-depth", "#view-title"], ["disk-kinds", '[data-key="disk/again"]'], ["disk-do", '[data-key="disk/again"]']]) {
    settings[id] = fill(id);
    doc.getElementById = (is) => ({ [id]: settings[id], content })[is] || null;
    doc.querySelector = (sel) => (sel === home ? control("to " + home) : null);
    doc.querySelectorAll = (sel) => (sel === "#" + id + " [data-key]" ? controls : []);
    controls = [doc.activeElement = control("settings/gone")];
    ex.writePart(id, "settings/another");
  }
  assert.deepEqual(focused, ["to #set-folder", "to #set-skip", "words", "to #settings-secrets [data-secret-add]", "to #view-title", 'to [data-key="disk/again"]', 'to [data-key="disk/again"]'], "and nothing to free leaves the button that measures again");
  doc.querySelectorAll = (sel) => (/^#proc-list \[data-key\]$/.test(sel) ? controls : []);
  // its last row went, and the filters with it: the name of the view has the focus
  const title = control("the name of the view");
  doc.getElementById = (id) => ({ "proc-list": procs, content, "view-title": title })[id] || null;
  doc.querySelector = () => null;
  controls = [doc.activeElement = control("procs/clear")];
  ex.writePart("proc-list", "procs/repos");
  assert.equal(focused.pop(), "the name of the view");
  // an open menu is open again, and not where nobody sees its row: a filter hides it, or it
  // changed its place and is out of the window
  const menu = { hidden: true, style: {}, classList: { contains: () => false, toggle() {} } };
  const trigger = (text, top) => Object.assign(control(text), { attrs: {}, nextElementSibling: menu, getAttribute: () => null, setAttribute(k, v) { this.attrs[k] = v; }, getBoundingClientRect: () => ({ top, bottom: top + 30, left: 0, right: 0 }) });
  doc.activeElement = null;
  procs.querySelector = (sel) => (/^\[aria-haspopup/.test(sel) ? { dataset: { key: "p/menu" } } : null);
  const opened = (text, top) => {
    const now = trigger(text, top), item = { dataset: { key: "p/menu/copy" }, getClientRects: () => (menu.hidden ? [] : [1]), focus() { focused.push("the item"); } };
    doc.querySelectorAll = (sel) => (/^#proc-list \[data-key\]$/.test(sel) ? [now, item] : []);
    menu.hidden = true;
    ex.writePart("proc-list", "again " + text + top);
    return [now.attrs["aria-expanded"], menu.hidden];
  };
  assert.deepEqual([opened("p/menu", 100), opened("p/menu-", 100)], [["true", false], [undefined, true]]);
  assert.deepEqual([71, 799].map((top) => opened("p/menu", top)), [["true", false], ["true", false]], "a part of its button shows");
  assert.deepEqual([70, 800, 2000].map((top) => opened("p/menu", top)), [[undefined, true], [undefined, true], [undefined, true]]);
  // the focus was in the menu: it does not follow it out of the window
  focused.length = 0;
  [300, 2000].forEach((top) => { controls = [doc.activeElement = control("p/menu/copy")]; opened("p/menu", top); });
  assert.deepEqual(focused, ["written", "the item", "written", "the name of the view"]);
  procs.querySelector = () => null;

  // --- a part of the page of a branch: what the server does not know is back before
  // the focus, a run that a person dismissed stays away, and the name of the
  // branch takes the focus when nothing else can
  const steps = fill("branch-steps"), name = control("the name"), notices = [];
  const notice = (run) => { const n = { gone: false, remove() { this.gone = true; } }; notices.push(n); return { dataset: { project: "p", dismissRun: run }, closest: () => n }; };
  steps.querySelectorAll = (sel) => (sel === "[data-dismiss-run]" ? [notice("12"), notice("13")] : []);
  ctx.localStorage = { getItem: (k) => (k === "sf-dismissed-runs" ? '{"p":12}' : null), setItem() {} };
  ctx.window.sfBranch = { written(id) { focused.push("written " + id); } };
  doc.getElementById = (id) => ({ "branch-steps": steps, content })[id] || null;
  doc.querySelector = (sel) => (sel === "#view-environment .bp-name" ? name : null);
  doc.querySelectorAll = (sel) => (/^#branch-steps \[data-key\]$/.test(sel) ? controls : []);
  focused.length = 0;
  controls = [doc.activeElement = control("p/run/4/seed/log")];
  ex.writePart("branch-steps", "p/run/4/seed p/run/4/seed/log");
  assert.deepEqual(focused, ["written branch-steps", "p/run/4/seed/log"]);
  assert.deepEqual(notices.map((n) => n.gone), [true, false]);
  ex.writePart("branch-steps", "p/run/5/up");
  assert.equal(focused.pop(), "the name");
  // the page of a repository does the same: a check of its secrets goes on, and its name
  // takes the focus
  const config = fill("rp-config"), its = control("the repository");
  config.querySelectorAll = (sel) => (sel === "[data-dismiss-run]" ? [notice("12")] : []);
  doc.getElementById = (id) => ({ "rp-config": config, content })[id] || null;
  doc.querySelector = (sel) => (sel === "#view-project .bp-name" ? its : null);
  doc.querySelectorAll = (sel) => (sel === "#rp-config [data-key]" ? controls : []);
  focused.length = 0;
  controls = [doc.activeElement = control("rp//r/live")];
  ex.writePart("rp-config", "rp//r/mode");
  assert.deepEqual([focused, notices.pop().gone], [["words", "the repository"], true]);
  ctx.localStorage = undefined;

  // --- the pages with branches and repositories hear a click
  const hears = [];
  doc.getElementById = (id) => ({ addEventListener: () => hears.push(id) });
  ex.wireActions();
  assert.deepEqual(hears, ["view-environments", "view-environment", "view-processes", "view-repos", "view-project", "view-disk", "disk-do", "view-settings", "settings-file", "palette"]);

  // --- an action: one request, busy buttons that keep the focus, and the new state at once
  const asked = [], said = [];
  const buttons = [];
  const button = (d) => {
    const b = { dataset: d, disabled: false, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; }, getAttribute(k) { return this.attrs[k] === undefined ? null : this.attrs[k]; } };
    buttons.push(b);
    return b;
  };
  doc.getElementById = (id) => (id === "proc-list" ? procs : id === "status-text" ? { set textContent(v) { said.push(v); } } : id === "status-when" ? {} : id === "activity-log" ? { firstChild: null, children: [], insertBefore() {} } : null);
  doc.createElement = () => ({ set innerHTML(_v) {}, querySelector: () => ({}) });
  doc.querySelectorAll = (sel) => (sel === ":is(#view-environments, #view-environment, #view-processes, #view-repos, #view-project, #view-disk, .page-head, .banners, #engine-pop) [data-action]" ? buttons : []);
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
  const again = button({ action: "down", project: "sf-1", key: "sf-1/down" });
  ex.writePart("proc-list", "written again");
  assert.equal(again.attrs["aria-busy"], "true", "a poll in the middle of it brings a button that is busy too");
  const after = () => new Promise((r) => setImmediate(() => setImmediate(r)));
  return after().then(() => {
    assert.deepEqual([stop, inMenu].map((b) => b.attrs["aria-busy"]), [undefined, undefined]);
    assert.equal(asked[1], "/api/instances", "the page asks for the new state at once");
    assert.equal(said.pop(), "acme-web / fix/login stopped");
    asked.length = 0;
    ex.clickAction(button({ action: "service-stop", project: "sf-1", service: "db", key: "sf-1/db/stop" }), ["host:web"]);
    assert.deepEqual(asked, ['/api/actions {"action":"service-stop","project":"sf-1","service":"db","also":["host:web"]}'], "what the question named goes along");
    return after();
  }).then(() => {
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

    // --- an action that takes minutes says so on its buttons, on the page and over it
    const free = (key, service, words) => { const b = Object.assign(button({ action: "free-space", service, doing: "Freeing\u2026", key }), { innerHTML: words, classList: { contains: () => false } }); return Object.defineProperty(b, "textContent", { get: () => b.innerHTML, set: (v) => { b.innerHTML = v; } }); };
    const says = (l) => l.map((b) => [b.innerHTML, b.attrs["aria-busy"]].join());
    const cache = free("disk/free/cache", "cache", "Free"), all = free("disk/free", undefined, "Free 9.6 GB");
    answer = { ok: true, message: "Freed 9.6 GB of build cache" };
    asked.length = 0;
    ex.clickAction(cache);
    ex.clickAction(all);
    assert.deepEqual([says([cache, all]), asked], [["Freeing\u2026,true", "Free 9.6 GB,true"], ['/api/actions {"action":"free-space","project":"","service":"cache"}']], "one kind after the other");
    const kinds = fill("disk-kinds"), find = doc.getElementById, now = free("disk/free/cache", "cache", "Free");
    kinds.querySelectorAll = () => [];
    doc.getElementById = (id) => (id === "disk-kinds" ? kinds : find(id));
    let drawn = 0;
    ctx.window.sfDisk = { written() { drawn++; } };
    ex.writePart("disk-kinds", "the same rows");
    assert.deepEqual([says([now]), drawn], [["Freeing\u2026,true"], 1], "a poll writes the button again");
    doc.getElementById = find;
    return after().then(() => assert.deepEqual([says([cache, all, now]), said.pop()], [["Free,", "Free 9.6 GB,", "Free,"], "Freed 9.6 GB of build cache"]));
  }).then(() => {

    // --- a command that a button runs: every button with the same one says so, also one that
    // a poll writes meanwhile. A second click does not ask again, and at the end each of them
    // has its words back
    const runs = [];
    const command = (run, words, item) => {
      const b = Object.assign(button({ run }), { innerHTML: words, classList: { contains: (c) => c === "menu-item" && !!item }, closest: () => null });
      runs.push(b);
      return Object.defineProperty(b, "textContent", { get: () => b.innerHTML, set: (v) => { b.innerHTML = v; } });
    };
    const trust = command("stackfork plan --trust", "Trust"), head = fill("branch-head"), scopes = fill("disk-scopes"), at = doc.getElementById;
    command("stackfork plan --trust", "<i></i>Trust them", true);
    command("git worktree remove x", "Remove");
    head.querySelectorAll = scopes.querySelectorAll = () => [];
    doc.getElementById = (id) => ({ "branch-head": head, "disk-scopes": scopes }[id] || at(id));
    doc.querySelectorAll = (sel) => (sel === "[data-run]" ? runs : []);
    asked.length = 0;
    ctx.fetch = (url, opts) => {
      asked.push(url + (opts && opts.body ? " " + opts.body : ""));
      const body = { "/api/run": { ok: true, message: "trusted" }, "/api/secrets/check": { secrets: [{ status: "resolves" }] } }[url];
      return body ? Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(body), text: () => Promise.resolve(JSON.stringify(body)) }) : new Promise(() => {});
    };
    ex.runCommand(trust);
    const looks = () => runs.map((b) => [b.innerHTML, b.attrs["aria-busy"], b.disabled].join());
    assert.deepEqual(looks(), ["Running\u2026,true,false", "<i></i>Trust them,true,false", "Remove,,false"], "a disabled button would lose the focus");
    ex.runCommand(command("stackfork plan --trust", "Trust\u2026"));
    ex.writePart("branch-head", "written again");
    assert.deepEqual(asked, ['/api/run {"command":"stackfork plan --trust","project":""}']);
    assert.equal(looks().pop(), "Running\u2026,true,false");
    command("stackfork plan --trust", "Preview");
    ex.writePart("disk-scopes", "the count is there");
    assert.equal(looks().pop(), "Running\u2026,true,false", "also in Disk");
    return after().then(after).then(() => {
      assert.deepEqual([looks(), said.pop()], [["Trust,,false", "<i></i>Trust them,,false", "Remove,,false", "Trust\u2026,,false", "Preview,,false"], "run: trusted"]);
    });
  }).then(() => polls(ex, t));
};

// The polls: an answer that is late, a dashboard that is gone, and one that was
// replaced by another version.
function polls(ex, t) {
  const { doc, assert, ctx } = t;
  const page = { "stale-banner": { hidden: true }, "view-environments": { classList: { toggle(_c, on) { this.on = on; } } }, "view-environment": { classList: { toggle(_c, on) { this.on = on; } } }, "view-processes": { classList: { toggle(_c, on) { this.on = on; } } }, "view-repos": { classList: { toggle(_c, on) { this.on = on; } } }, "view-project": { classList: { toggle(_c, on) { this.on = on; } } }, "docker-banner": {}, "proxy-banner": {}, version: { textContent: "1.0" } };
  const status = page["status-engine"] = { contains: () => false, querySelector: () => null, set innerHTML(h) { this.html = h; } };
  doc.getElementById = (id) => page[id] || null;
  doc.querySelector = () => null;
  doc.activeElement = null;
  doc.createElement = () => ({ content: { children: [] }, set innerHTML(h) { this.content.children = [{ dataset: { part: "status-engine" }, innerHTML: h }]; } });
  let reloads = 0;
  ctx.location.reload = () => { reloads++; };
  let unsaved = false;
  ctx.window.sfVars = { dirty: () => unsaved };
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
    }).then(() => {
      assert.equal(page["stale-banner"].hidden, false, "two in a row: the page says that it is old");
      assert.ok(["environments", "environment", "processes", "repos", "project"].every((v) => page["view-" + v].classList.on), "and what it shows fades");
    });
  }).then(() => {
    held.length = 0;
    const back = ex.poll();
    held[0].ok(inv("1.0"));
    return next().then(() => { held[1].ok("again"); return back; });
  }).then(() => {
    assert.equal(page["stale-banner"].hidden, true);
    // the page that shows, when it has a script of its own, is read again too
    const read = [], polled = (view) => { ex.state.view = view; held.length = 0; const p = ex.poll(); held[0].ok(inv("1.0")); return next().then(() => { held[1].ok("again"); return p; }); };
    ctx.window.sfBranch = { refresh: () => read.push("branch") };
    ctx.window.sfRepository = { refresh: () => read.push("repository") };
    ctx.window.sfRepositories = { refresh: () => read.push("repositories") };
    ctx.window.sfDisk = { refresh: () => read.push("disk") };
    return polled("environment").then(() => polled("project")).then(() => polled("repos")).then(() => polled("disk")).then(() => polled("environments")).then(() => assert.deepEqual(read, ["branch", "repository", "repositories", "disk"]));
  }).then(() => {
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
  }).then(() => {
    assert.equal(reloads, 1, "a person in a dialog is not interrupted");
    doc.querySelector = () => null;
    unsaved = true;
    held.length = 0;
    ex.poll();
    held[0].ok(inv("1.1"));
    return next();
  }).then(() => assert.equal(reloads, 1, "neither is one with a variable that is not saved"));
}
