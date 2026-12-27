// The views and their addresses: each link shows one view, marks its place in the
// sidebar, and tells the pages with a script of their own when a person comes and
// goes.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const page = {}, calls = [], made = [];
  const el = (id) => page[id] || (page[id] = { id, dataset: {}, classList: { toggle() {}, contains: () => false }, querySelectorAll: () => [], querySelector: () => null, getClientRects: () => [1], focus() { doc.activeElement = this; } });
  const items = ["environments", "processes", "repos", "disk", "settings"].map((view) => ({ dataset: { view }, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; } }));
  doc.getElementById = el;
  doc.querySelectorAll = (sel) => (sel === ".side-item" ? items : []);
  ctx.history = { pushState: (_s, _t, url) => made.push("push " + url), replaceState: (_s, _t, url) => made.push("replace " + url) };
  ctx.fetch = () => new Promise(() => {});
  const mine = (name) => ({ enter: () => calls.push("enter " + name), leave: () => calls.push("leave " + name) });
  ctx.window.sfRepository = mine("project");
  ctx.window.sfBranch = mine("environment");
  ctx.window.sfRepositories = { refresh: () => calls.push("read the list") };
  ctx.window.sfSettings = { refresh: () => calls.push("read the settings") };
  ctx.window.sfDisk = { refresh: () => calls.push("read the disk") };
  ctx.window.sfStart = { open: () => calls.push("which branch, over " + (el("view-environments").hidden ? "?" : "environments")) };
  // go follows an address and says what shows, what is marked and who was told
  const go = (hash, first) => {
    calls.length = made.length = 0;
    ctx.location.hash = hash;
    ex.showAddress(first);
    const shows = Object.keys(page).filter((id) => id.startsWith("view-") && page[id].hidden === false).map((id) => id.slice(5));
    assert.equal(el("content").dataset.view, shows.join(), "the styles follow the view");
    return [shows.join(), items.filter((i) => i.attrs["aria-current"]).map((i) => i.dataset.view).join(), calls.join(", "), made.join()].join(" | ");
  };
  assert.equal(go("", true), "environments | environments | leave project, leave environment | replace #environments");
  assert.equal(go("#environment/sf-a/runs/4"), "environment | environments | leave project, enter environment | ", "a page keeps its address");
  assert.equal(el("page-head").hidden, true, "it has a head of its own");
  assert.equal(go("#project/acme-web?mode=hybrid"), "project | repos | leave environment, enter project | ", "who leaves goes first: both write the title");
  assert.equal(el("page-head").hidden, true, "so does this one");
  assert.equal(go("#instances"), "environments | environments | leave project, leave environment | ", "a link from before the views had these names");
  assert.equal(go("#nothing-like-it"), "environments | environments | leave project, leave environment | ");
  assert.equal(go("#start-a-branch"), "environments | environments | leave project, leave environment, which branch, over environments | replace #environments", "Back does not ask again");
  assert.equal(go("#settings"), "settings | settings | read the settings, leave project, leave environment | ");
  assert.equal(go("#cleanup"), "disk | disk | read the disk, leave project, leave environment | ", "a link from before the views had these names");
  assert.equal(go("#processes"), "processes | processes | leave project, leave environment | ");
  assert.equal(el("view-title").textContent, "Processes");
  assert.equal(go("#repos"), "repos | repos | read the list, leave project, leave environment | ");
  assert.equal(el("page-head").hidden, false);

  // the theme: Settings shows the one that the button in the title bar chose, and the other
  // way round
  const themes = ["system", "light", "dark"].map((value) => ({ value, checked: false })), kept = {};
  ctx.localStorage = { setItem: (k, v) => { kept[k] = v; }, removeItem: (k) => { delete kept[k]; } };
  Object.assign(el("theme-toggle"), { setAttribute() {} });
  doc.documentElement.removeAttribute = () => { delete doc.documentElement.dataset.theme; };
  doc.querySelectorAll = (sel) => (sel === 'input[name="theme"]' ? themes : sel === ".side-item" ? items : []);
  const looks = (theme) => { ctx.window.setTheme(theme); return [themes.filter((r) => r.checked).map((r) => r.value).join(), doc.documentElement.dataset.theme, kept["stackfork-theme"], el("theme-toggle").dataset.themeMode, el("theme-toggle").title]; };
  assert.deepEqual([looks("light"), looks("dark"), looks("something else")], [["light", "light", "light", "light", "Theme: light. Switch to dark"], ["dark", "dark", "dark", "dark", "Theme: dark. Switch to system"], ["system", undefined, undefined, "system", "Theme: system. Switch to light"]]);

  // the focus: a link that is still there keeps it, and the name of the view takes it when
  // its place went away with the last view. The pages with a script do that themselves.
  const link = { getClientRects: () => [1] };
  const lands = (hash, was, first) => { doc.activeElement = was; go(hash, first); return doc.activeElement.id || (doc.activeElement === was ? "stays" : "?"); };
  doc.body = { getClientRects: () => [1] };
  assert.deepEqual([lands("#environments", link), lands("#environments", { getClientRects: () => [] }), lands("#disk", doc.body), lands("#environment/sf-a", doc.body), lands("#environments", doc.body, true)],
    ["stays", "view-title", "view-title", "stays", "stays"]);

  // a dialog gives the focus back to what opened it, also when a poll wrote that again: in
  // the list, on the page of a repository, in Settings, in the popover of the engine. An item
  // of a closed menu gives it to the button of the menu.
  const views = {}, was = doc.querySelectorAll;
  doc.querySelectorAll = (sel) => Object.keys(views).filter((v) => sel.includes(v) && sel.endsWith(" [data-key]")).flatMap((v) => views[v]);
  const control = (key, more) => Object.assign({ dataset: { key }, isConnected: true, offsetParent: {}, getClientRects: () => [1], focus() { doc.activeElement = this; } }, more);
  const back = (view, key, now) => {
    const opener = ex.openerOf(control(key));
    opener.node.isConnected = false;
    views[view] = now;
    doc.activeElement = null;
    ex.focusBack(opener);
    delete views[view];
    return doc.activeElement === null ? "lost" : doc.activeElement.dataset.key;
  };
  assert.deepEqual([
    back("#view-environments", "sf-a/service/db/stop", [control("sf-a/service/db/stop")]),
    back("#engine-pop", "engine/proxy", [control("engine/proxy")]),
    back("#view-environments", "sf-a/menu/reset", [control("sf-a/menu")]),
    back("#view-environments", "sf-a/menu/reset", [control("sf-b/menu")]),
  ], ["sf-a/service/db/stop", "engine/proxy", "sf-a/menu", "lost"]);
  go("#project/acme-web");
  assert.equal(back("#view-project", "rp//r/x/menu/reset", [control("rp//r/x/menu"), control("rp//r/x/menu/reset", { offsetParent: null })]), "rp//r/x/menu");
  assert.equal(back("#view-environments", "sf-a/menu/reset", [control("sf-a/menu")]), "lost", "the list has the same menu, and nobody sees it");
  assert.equal(back("#view-project", "rp//r/secret/KEY/map", [control("rp//r/secret/ANOTHER/set"), control("rp//r/secret/KEY/set")]), "rp//r/secret/KEY/set", "it has a reference now, and waits for a value");
  go("#environment/sf-a");
  assert.equal(back("#view-environment", "sf-a/menu/reset", [control("sf-a/menu")]), "sf-a/menu");
  go("#repos");
  assert.equal(back("#view-repos", "/r/setup", [control("/r/setup")]), "/r/setup");
  go("#settings");
  assert.equal(back("#view-settings", "settings/secrets/add", [control("settings/secrets/add")]), "settings/secrets/add");
  go("#processes");
  assert.equal(back("#view-processes", "sf-a/service/host:web/stop", [control("sf-a/service/host:web/stop")]), "sf-a/service/host:web/stop");
  assert.equal(back("#view-environments", "sf-a/service/host:web/stop", [control("sf-a/service/host:web/stop")]), "lost", "the list has the same button, and nobody sees it");
  go("#disk");
  assert.deepEqual([back("#view-disk", "disk/free/volumes", [control("disk/free/volumes")]), back(".page-head", "disk/free", [control("disk/free")]), back(".banners", "disk-banner/free", [control("disk-banner/free")])],
    ["disk/free/volumes", "disk/free", "disk-banner/free"], "also in the head of the page, and over every view");
  doc.querySelectorAll = was;

  // a button that works takes no second click
  const clicks = {};
  ["view-environments", "view-environment", "view-processes", "view-repos", "view-project", "view-disk", "disk-do", "view-settings", "settings-file", "palette"].forEach((id) => { el(id).addEventListener = (_t, f) => { clicks[id] = f; }; });
  doc.querySelectorAll = () => [];
  ex.wireActions();
  // what copies does so in every view, and the page head of Settings has one too
  const copied = [];
  ctx.navigator.clipboard = { writeText: (text) => { copied.push(text); return new Promise(() => {}); } };
  ["view-repos", "view-disk", "view-settings", "settings-file", "palette"].forEach((id) => clicks[id]({ target: { closest: (sel) => (sel === "[data-copy]" ? { dataset: { copy: "of " + id }, getAttribute: () => "Copy it" } : null) } }));
  assert.deepEqual(copied, ["of view-repos", "of view-disk", "of view-settings", "of settings-file", "of palette"]);
  // a button with words says that it copied. One with an icon has only its border
  const marks = [], copier = (icon) => ({ tagName: "BUTTON", id: "", dataset: {}, textContent: "Copy", classList: { contains: () => false, add: (c) => marks.push(c), remove() {} }, querySelector: (sel) => (icon && sel === ".i" ? {} : null) });
  ctx.navigator.clipboard = { writeText: () => ({ then: (yes) => yes() }) };
  Object.assign(el("activity-log"), { insertBefore() {}, children: [] });
  doc.createElement = () => ({ setAttribute() {}, querySelector: () => ({}), appendChild() {}, classList: { contains: () => false } });
  const word = copier(false), icon = copier(true);
  [word, icon].forEach((b) => ctx.window.sfDash.copyText("text", "Copy it", b));
  assert.deepEqual([word.textContent, icon.textContent, marks], ["Copied \u2713", "Copy", ["just-copied"]]);
  const posts = [], start = (busy) => ({ dataset: { repoAction: "start", repo: "/r", key: "k" }, textContent: "Start", classList: { contains: () => false }, getAttribute: (k) => (k === "aria-busy" ? busy : null), setAttribute() {}, removeAttribute() {}, insertAdjacentElement() {} });
  const wasMade = doc.createElement;
  Object.assign(el("activity-log"), { insertBefore() {}, children: [] });
  doc.createElement = () => ({ setAttribute() {}, querySelector: () => ({}), appendChild() {}, classList: { contains: () => false } });
  ctx.fetch = (url) => { posts.push(url); return new Promise(() => {}); };
  const after = (busy) => { const b = start(busy); clicks["view-repos"]({ target: { closest: (sel) => (sel === "button[data-repo-action]" ? b : null) } }); return posts.length; };
  assert.deepEqual([after("true"), after(null)], [0, 1]);
  doc.createElement = wasMade;
  doc.querySelectorAll = was;

  // the popover of the engine closes with a click elsewhere, and a question about the proxy is not elsewhere
  Object.assign(el("engine-pop"), { hidden: false });
  Object.assign(el("engine-card"), { setAttribute() {} });
  const click = (inside) => { ex.leaveEngine({ target: { closest: (sel) => (sel.split(", ").includes(inside) ? {} : null) } }); return el("engine-pop").hidden; };
  assert.deepEqual([click(".engine"), click("dialog"), click("#content")], [false, false, true]);

  // how long something took, as the page of a run says it (runcard.go)
  assert.deepEqual([320, 41000, 65000].map(ex.fmtDur), ["320 ms", "41 s", "1 m 5 s"]);

  // the count in the sidebar waits for the first scan. The way to the first branch did too, so
  // the page looks again then, and otherwise leaves it to the next poll
  let waits = {};
  doc.querySelector = (sel) => (sel === "#tree-list .first-wait" ? waits : null);
  ctx.fetch = (url) => { posts.push(url); return Promise.reject(new Error("the test ends here")); };
  ctx.window.sfRepositories.refresh = () => { posts.push("the scan"); return Promise.resolve(); };
  posts.length = 0;
  ex.countRepositories();
  assert.deepEqual(posts, ["the scan"]);
  const next = () => new Promise((r) => setImmediate(r));
  return next().then(() => {
    assert.deepEqual(posts.splice(0), ["the scan", "/api/instances"]);
    waits = null;
    ex.countRepositories();
    return next();
  }).then(() => assert.deepEqual(posts, ["the scan"]));
};
