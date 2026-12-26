// Repositories: the filter, the search and the order, over a poll that brings new rows, and
// Rescan, which ends when the list says that the scan did.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const kept = {}, posts = [], said = [], busy = [], wrote = [];
  let gets = [];
  ctx.fetch = (url) => new Promise((ok, no) => gets.push({ url, ok: (html) => ok({ ok: true, text: () => Promise.resolve(html) }), status: (n) => ok({ ok: false, status: n }), no: () => no(new Error("gone")) }));
  let refused = null;
  ctx.window.sfDash = { recall: (k) => (k in kept ? kept[k] : null), remember: (k, v) => { kept[k] = v; }, setBusy: (_b, on) => busy.push(on), setView: (v) => said.push("view " + v), writeParts: (html) => wrote.push(html),
    post: (url, body) => { posts.push(url + " " + JSON.stringify(body)); return Promise.resolve({ ok: !refused, json: () => Promise.resolve(refused || { ok: true }) }); },
    log: (m, tone) => said.push((tone || "") + " " + m), toast: (tone, m) => said.push("toast " + tone + " " + m), poll: () => { said.push("poll"); return "polled"; } };
  const control = (data) => ({ dataset: data, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; } });
  const page = { "repos-find": { value: "", focus() { doc.activeElement = this; }, addEventListener(type, f) { this[type] = f; } }, "repos-none": { hidden: true }, "repos-scan": { textContent: "" }, "count-repos": { textContent: "" } };
  doc.getElementById = (id) => page[id] || null;
  const sorts = ["at", "name", "folder"].map((s) => control({ reposSort: s }));
  let pills = [], box = null;
  doc.createElement = () => ({ className: "", textContent: "", remove() { box.children.splice(box.children.indexOf(this), 1); } });
  doc.querySelectorAll = (sel) => ({ "#repo-rows > .repo": box ? box.children.filter((c) => c.dataset) : [], "#repo-rows > .repo-group": box ? box.children.filter((c) => / ?repo-group /.test(c.className + " ")) : [], "[data-repos-filter]": pills, "[data-repos-sort]": sorts })[sel];
  // what the server writes: name, folder, filters and branches of each, what runs first
  const write = (list) => {
    box = page["repo-rows"] = { dataset: {}, children: list.map(([name, folder, filters, branches], at) => {
      const hit = { textContent: "" };
      return { dataset: { at: String(at), name, folder, in: "all " + filters, search: (name + " " + folder).toLowerCase(), branches: branches.join("\n") }, hidden: false, hit, querySelector: (sel) => (sel === ".repo-hit" ? hit : null) };
    }), appendChild(c) { this.children.splice(this.children.indexOf(c), 1); this.children.push(c); this.moved = true; }, insertBefore(c, at) { this.children.splice(this.children.indexOf(at), 0, c); } };
    pills = ["all", "running", "live", "setup"].filter((f) => list.some((r) => ("all " + r[2]).includes(f))).map((f) => control({ reposFilter: f }));
    ex.written();
  };
  const shows = () => box.children.filter((c) => !c.hidden).map((c) => (c.dataset ? c.dataset.name + (c.hit.textContent ? " (" + c.hit.textContent + ")" : "") : c.textContent + ":")).join(" ");
  const pressed = () => pills.filter((p) => p.attrs["aria-pressed"] === "true").map((p) => p.dataset.reposFilter).join() + "/" + sorts.filter((s) => s.attrs["aria-checked"] === "true").map((s) => s.dataset.reposSort).join();
  const click = (sel, el) => ex.onClick({ target: { closest: (s) => (s === sel ? el || {} : null) } });
  const choice = (sel, key, list) => click(sel, list.find((b) => Object.values(b.dataset)[0] === key));
  const find = (text) => { page["repos-find"].value = text; page["repos-find"].input(); return shows(); };
  const LIST = [["web", "~/code", "running live", ["main", "fix/login", "fix/logout"]], ["api", "~/code", "running", ["main"]], ["Notes", "~/code/own", "setup", ["main", "docs/login"]], ["api", "~/work", "", ["main"]]];

  kept["stackfork:repos-sort"] = "toString"; // what somebody else wrote there
  ex.wire();
  write(LIST);
  assert.deepEqual([shows(), pressed(), page["repos-none"].hidden, box.moved], ["web api Notes api", "all/at", true, undefined], "the order of the server costs nothing");

  // the order, over a poll. By folder each one has a heading over its first row that shows
  const order = (by) => { choice("[data-repos-sort]", by, sorts); write(LIST); return shows(); };
  assert.equal(order("name"), "api api Notes web");
  assert.equal(order("folder"), "~/code: api web ~/code/own: Notes ~/work: api");
  assert.deepEqual([kept["stackfork:repos-sort"], pressed(), box.dataset.by], ["folder", "all/folder", "folder"]);
  choice("[data-repos-filter]", "setup", pills);
  assert.deepEqual([shows(), pressed()], ["~/code/own: Notes", "setup/folder"], "no heading over nothing");
  choice("[data-repos-sort]", "at", sorts);
  assert.equal(box.children.map((c) => c.dataset.at).join(""), "0123", "back in the order of the server, without its headings");
  assert.equal(order("at"), "Notes", "the filter stays");

  // a filter whose last repository left shows all of them
  write(LIST.slice(0, 2));
  assert.deepEqual([shows(), pressed()], ["web api", "all/at"]);
  write(LIST);

  // the search looks in names, folders and branches. A row that is there for a branch says it
  assert.equal(find(" CODE "), "web api Notes");
  assert.equal(find("notes"), "Notes");
  assert.equal(find("LOGIN"), "web (fix/login) Notes (docs/login)");
  assert.equal(find("fix/"), "web (fix/login and 1 more)");
  write(LIST);
  assert.equal(shows(), "web (fix/login and 1 more)", "also over a poll");
  choice("[data-repos-filter]", "setup", pills);
  assert.deepEqual([shows(), page["repos-none"].hidden], ["", false], "nothing matches, and the page says so");
  click("[data-repos-all]");
  assert.deepEqual([shows(), page["repos-none"].hidden, page["repos-find"].value, doc.activeElement === page["repos-find"], pressed()], ["web api Notes api", true, "", true, "all/at"]);
  let held = 0;
  const escape = (key) => page["repos-find"].keydown({ key, target: page["repos-find"], preventDefault() { held++; } });
  find("web");
  escape("a");
  assert.deepEqual([shows(), held], ["web", 0]);
  escape("Escape");
  escape("Escape");
  assert.deepEqual([shows(), held], ["web api Notes api", 1], "the first Escape clears, the next one is for what is open");

  // a click on a row goes to its page, but not one on a control in it or the end of a selection
  let went = 0, selected = "";
  ctx.window.getSelection = () => ({ toString: () => selected });
  const row = { querySelector: (sel) => (sel === "h2 a" ? { click: () => went++ } : null) };
  const on = (...inside) => ex.onClick({ target: { closest: (s) => (s === ".repo" ? row : inside.some((i) => s.split(", ").includes(i)) ? {} : null) } });
  on();
  assert.equal(went, 1);
  on("a");
  on(".switch");
  on(".repo-actions > :not(.repo-in)");
  selected = "some text";
  on();
  click("the text elsewhere");
  assert.equal(went, 1);

  // nobody chose a folder yet: the page goes to Settings, once
  delete page["repo-rows"];
  delete page["repos-none"];
  box = null;
  pills = [];
  ex.written();
  assert.deepEqual(said, []);
  page["repos-first"] = {};
  ex.written();
  ex.written();
  assert.deepEqual(said.splice(0), ["view settings"]);
  delete page["repos-first"];

  // what a browser remembers is the order of the next visit
  kept["stackfork:repos-sort"] = "name";
  ex.wire();
  write(LIST);
  assert.deepEqual([shows(), pressed()], ["api api Notes web", "all/name"]);

  // --- one request at a time. One that comes meanwhile asks again
  const next = () => new Promise((r) => setImmediate(() => setImmediate(r)));
  const take = (l) => l.splice(0);
  let ended = 0;
  ex.refresh().then(() => ended++);
  assert.deepEqual(gets.map((g) => g.url), ["/fragments/repos"]);
  gets[0].ok("alone");
  let first, second;
  return next().then(next).then(() => {
    assert.deepEqual([take(wrote), gets.length, ended], [["alone"], 1, 1]);
    gets = [];
    first = ex.refresh();
    second = ex.refresh();
    ex.refresh();
    assert.equal(gets.length, 1);
    gets[0].ok("one");
    return next().then(next);
  }).then(() => {
    assert.deepEqual([take(wrote), gets.length], [["one"], 2]);
    gets[1].no();
    return Promise.all([first, second]);
  }).then(next).then(() => {
    assert.deepEqual([take(wrote), gets.length], [[], 2], "a dashboard that does not answer leaves the last list");
    gets = [];
    ex.refresh();
    gets[0].status(500);
    return next().then(next);
  }).then(() => {
    assert.deepEqual([take(wrote), gets.length], [[], 1]);

    // --- Rescan
    gets = [];
    const timers = [];
    ctx.setTimeout = (f, ms) => timers.push([f, ms]);
    page["repos-scan"].textContent = "Scanning the folders\u2026";
    page["count-repos"].textContent = "12";
    click("[data-rescan]");
    click("[data-rescan]");
    assert.deepEqual([take(posts), take(busy), take(said)], [['/api/config {"op":"rescan","value":""}'], [true], [" scanning the folders"]], "one at a time");
    return next().then(next).then(() => { gets[0].ok("still"); return next().then(next); }).then(() => {
      assert.deepEqual([take(wrote), timers.map((x) => x[1]), take(said), gets.length], [["still"], [400], [], 1], "the scan goes on");
      page["repos-scan"].textContent = "";
      timers[0][0]();
      return next();
    }).then(() => { gets[1].ok("done"); return next().then(next).then(next); }).then(() => {
      assert.deepEqual([take(wrote), take(said), take(busy)], [["done"], ["ok Scanned the folders: 12 repositories", "toast ok Scanned the folders: 12 repositories", "poll"], [false]]);
      page["count-repos"].textContent = "1";
      gets = [];
      click("[data-rescan]");
      return next().then(next);
    }).then(() => { gets[0].ok("one"); return next().then(next).then(next); }).then(() => {
      assert.equal(take(said)[1], "ok Scanned the folders: 1 repository");
      page["count-repos"].textContent = "";
      gets = [];
      click("[data-rescan]");
      return next().then(next);
    }).then(() => { gets[0].ok("none"); return next().then(next).then(next); }).then(() => {
      assert.equal(take(said)[1], "ok Scanned the folders: 0 repositories");
      gets = [];
      click("[data-rescan]");
      return next().then(next);
    }).then(() => { gets[0].no(); return next().then(next).then(next); }).then(() => {
      assert.deepEqual([take(said).slice(1), take(busy).pop()], [["failed scan: gone", "toast failed The folders were not scanned: gone", "poll"], false], "a dashboard that is gone does not keep the button busy");
      refused = { ok: false, message: "no token" };
      click("[data-rescan]");
      return next().then(next).then(next);
    }).then(() => {
      assert.deepEqual(take(said).slice(1), ["failed scan: no token", "toast failed The folders were not scanned: no token", "poll"]);
      refused = { message: "" };
      click("[data-rescan]");
      return next().then(next).then(next);
    }).then(() => {
      assert.equal(take(said)[1], "failed scan: refused");

      // a poll that began before the scan answers after it: its list is old
      refused = null;
      gets = [];
      take(wrote);
      ex.refresh();
      click("[data-rescan]");
      return next().then(next);
    }).then(() => { gets[1].ok("new"); return next().then(next).then(next); }).then(() => {
      gets[0].ok("old");
      return next().then(next);
    }).then(() => {
      assert.deepEqual([take(wrote), take(said).pop()], [["new"], "poll"]);
      gets = [];
      ex.refresh();
      gets[0].ok("the next one");
      return next().then(next);
    }).then(() => assert.deepEqual(take(wrote), ["the next one"]));
  });
};
