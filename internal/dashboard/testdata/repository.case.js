// The page of a repository: its addresses, what a visit asks for and what it shows
// meanwhile, a repository that is gone, the filter of the branches, and what Startup,
// Resources and Configuration do with a choice.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  ctx.URLSearchParams = URLSearchParams;

  // --- the address. One from before the page had tabs opens the tab that it asks about.
  const at = (hash) => { const r = ex.parse(hash); return r && [r.name, r.path, r.tab, r.mode, r.checkout, r.step, r.range].join(" "); };
  assert.equal(at("#project/acme-web"), "acme-web  branches    1h");
  assert.equal(at("#project/my%20repo/startup?path=%2Fa%20b&mode=hybrid&checkout=&step=seed"), "my repo /a b startup hybrid  seed 1h");
  assert.equal(at("#project/a/resources?range=6h"), "a  resources    6h");
  assert.equal(at("#project/a/resources?range=7h"), "a  resources    1h");
  assert.equal(at("#project/a/configuration"), "a  configuration    1h");
  assert.deepEqual(["mode=hybrid", "checkout=fix%2Flogin", "step=up", "range=6h", "path=%2Fa"].map((q) => ex.parse("#project/a?" + q).tab), ["startup", "startup", "startup", "resources", "branches"]);
  assert.deepEqual(["#project/", "#project", "#projects/a", "#project/a/files", "#project/a/startup/x", "#project/%E0%A4%A", "#repos", ""].map(ex.parse), [null, null, null, null, null, null, null, null]);
  for (const hash of ["#project/my%20repo", "#project/a/startup?path=%2Fa+b&mode=hybrid&checkout=&step=seed", "#project/a/resources?range=6h", "#project/a/configuration?path=%2Fa"]) assert.equal(ex.address(ex.parse(hash)), hash);
  assert.equal(ex.address(ex.parse("#project/a/resources?mode=hybrid&range=1h")), "#project/a/resources", "what a tab does not use is not in its address");

  // --- a page that the test answers for
  const page = {}, wrote = [], said = [], focused = [], timers = [], made = [];
  const make = (id) => ({ id, dataset: {}, hidden: false, innerHTML: "", textContent: "", addEventListener(k, f) { this[k] = f; }, focus() { focused.push(id); doc.activeElement = this; }, getClientRects: () => [1], cloneNode: () => make(id), replaceWith(other) { page[id] = other; } });
  const el = (id) => page[id] || (page[id] = make(id));
  doc.getElementById = (id) => (id === "rp-none" && !pills.length ? null : el(id)); // it comes with the branches
  const name = { dataset: { ready: "1" }, focus() { focused.push("name"); doc.activeElement = this; }, getClientRects: () => [1] };
  let head = name, there = false, rows = [], pills = []; // the name is there once the head came
  doc.querySelector = (sel) => (there && (sel === "#view-project .bp-name" || sel === "#rp-head .bp-name") ? head : null);
  doc.querySelectorAll = (sel) => ({ "#rp-branches .pill": pills, "#rp-branches .rp-row": rows })[sel] || [];
  doc.body = doc.activeElement = { getClientRects: () => [1] };
  doc.visibilityState = "visible";
  ctx.setTimeout = (f, ms) => { timers.push([f, ms]); return timers.length; };
  ctx.setInterval = (f, ms) => { timers.push([f, ms, "every"]); return timers.length; };
  ctx.clearInterval = (n) => { if (n) timers[n - 1] = null; };
  ctx.history = { replaceState: (_s, _t, url) => made.push(url) };
  let posts = [], held = [], refused = null;
  ctx.window.sfDash = {
    writePart(id, html) { wrote.push([id, html]); if (id === "rp-head") there = !!html; }, writeParts(html) { wrote.push(["all", html]); there = true; }, forgetPart: (id) => said.push("forget " + id), fmtDur: (ms) => ms / 1000 + " s", agoText: (at) => at.slice(11, 16) + " ago", log: (m, tone) => said.push((tone || "log") + " " + m), toast: (tone, m) => said.push("toast " + m),
    post(url, body) { posts.push(url + " " + JSON.stringify(body)); return Promise.resolve({ ok: refused !== "status 500", json: () => Promise.resolve(refused ? { ok: refused === "status 500" ? undefined : false, message: refused } : { ok: true }) }); },
    checkSecrets: (b) => said.push("check " + b), setSecretValue: (b) => said.push("set " + b), postCleanup: (b) => said.push("cleanup " + b.name),
  };
  const drawn = [];
  ctx.window.sfProjectWorkflow = { render: (_el, p, o) => drawn.push(["steps", p, o]) };
  ctx.window.sfProjectResources = { render: (_el, p, o) => drawn.push(["measures", p, o]) };
  ctx.fetch = (url) => new Promise((ok, no) => held.push({ url, fail: () => no(new Error("network")), answer: (status, body) => ok({ ok: status === 200, status, text: () => Promise.resolve(body), json: () => Promise.resolve(body) }) }));
  ex.wire();
  const next = () => new Promise((r) => setImmediate(() => setImmediate(() => setImmediate(() => setImmediate(r)))));
  const go = (hash) => { held = []; wrote.length = said.length = drawn.length = made.length = 0; ctx.location.hash = hash; ex.enter(); };
  const answer = (status, body) => { held.shift().answer(status, body); return next(); };
  const urls = () => held.map((h) => h.url);
  const shows = () => ["tab-branches", "tab-startup", "tab-resources", "tab-configuration", "wait", "gone"].filter((id) => !el("rp-" + id).hidden).join();
  const part = (id) => wrote.filter((w) => w[0] === id).map((w) => w[1].replace(/<svg[\s\S]*?<\/svg>/g, "").replace(/<[^>]*>/g, "|").replace(/\|+/g, "|").replace(/^\||\|$/g, "")).pop();
  const raw = (id) => wrote.filter((w) => w[0] === id).pop()[1];
  const click = (sel, dataset) => el("view-project").click({ target: { closest: (s) => (s === sel ? { dataset: dataset || {}, toString: () => sel } : null) } });
  const change = (props) => el("view-project").change({ target: Object.assign({ dataset: {}, matches: () => false }, props) });

  assert.deepEqual(Object.keys(ctx.window.sfRepository), ["enter", "leave", "refresh"], "what app.js calls");
  go("#project/acme-web");
  assert.deepEqual([urls(), shows()], [["/fragments/repository?name=acme-web&tab=branches"], "wait"], "nothing shows before the first answer");
  const late = held[0];
  go("#project/api/configuration?path=%2Fr%2Fapi");
  assert.deepEqual(urls(), ["/fragments/repository?name=api&path=%2Fr%2Fapi&tab=configuration"]);
  late.answer(200, "acme-web");
  return next().then(() => {
    assert.deepEqual([shows(), wrote.filter((w) => w[1])], ["wait", []], "an answer for nobody");
    return answer(200, "api");
  }).then(() => {
    assert.deepEqual([shows(), wrote.pop(), doc.title, focused.pop(), el("content").dataset.tab], ["tab-configuration", ["all", "api"], "api \u00b7 stackfork", "name", "configuration"], "the link went away with its view: the name has the focus");

    // another tab of the same repository: what is there stays until the answer
    doc.activeElement = { getClientRects: () => [1] };
    go("#project/api?path=%2Fr%2Fapi");
    assert.deepEqual([shows(), wrote], ["tab-branches", []]);
    pills = ["all", "tree", "other"].map((f) => ({ dataset: { rpFilter: f }, setAttribute(k, v) { this[k] = v; } }));
    rows = ["tree", "tree", "other"].map((of) => ({ dataset: { of }, hidden: false }));
    return answer(200, "api");
  }).then(() => {
    const seen = () => [rows.map((r) => (r.hidden ? "" : r.dataset.of)).join(), pills.filter((p) => p["aria-pressed"] === "true").map((p) => p.dataset.rpFilter).join(), el("rp-none").hidden];
    assert.deepEqual([focused.pop(), seen()], [undefined, ["tree,tree,other", "all", true]], "a link that is still there keeps the focus");
    click("[data-rp-filter]", { rpFilter: "other" });
    assert.deepEqual(seen(), [",,other", "other", true]);
    rows = rows.slice(0, 2); // a poll, and the last one of that kind went away
    const poll = ex.refresh();
    ex.refresh();
    assert.equal(held.length, 1, "one request at a time");
    return answer(200, "api").then(() => {
      assert.deepEqual([seen(), held.length], [[",", "other", false], 1], "the filter stays, says that nothing is left, and what was asked meanwhile is read again");
      return answer(200, "api").then(() => poll);
    });
  }).then(() => {
    // the focus is lost only once: what goes away in a poll is not an arrival
    doc.activeElement = doc.body;
    focused.length = 0;
    ex.refresh();
    return answer(200, "api");
  }).then(() => {
    assert.deepEqual(focused, []);

    // a tab whose data nobody asked for yet draws nothing
    go("#project/api/startup?path=%2Fr%2Fapi");
    go("#project/api/resources?path=%2Fr%2Fapi");
    assert.deepEqual([shows(), drawn], ["tab-resources", []]);
    go("#project/api?path=%2Fr%2Fapi");
    return answer(200, "api");
  }).then(() => {
    // what does not come: the last page stays, and a first one says that it did not load
    ex.refresh();
    held.shift().fail();
    return next();
  }).then(() => {
    assert.equal(shows(), "tab-branches");
    el("rp-startup").innerHTML = el("rp-resources").innerHTML = "of api";
    go("#project/other");
    assert.deepEqual([wrote.map((w) => w.join("=")).join(" "), el("rp-startup").innerHTML + el("rp-resources").innerHTML], ["rp-head= rp-notices= rp-branches= rp-config= rp-how= rp-last=", ""], "nothing of another repository stays");
    held.shift().fail();
    return next();
  }).then(() => {
    assert.deepEqual([shows(), el("rp-wait").textContent], ["wait", "This page did not load. It is tried again every few seconds."]);
    ex.refresh();
    return answer(200, "other");
  }).then(() => {
    doc.activeElement = doc.body;
    go("#project/other/configuration"); // it was there a moment ago
    wrote.length = 0;
    return answer(404, "");
  }).then(() => {
    assert.deepEqual([wrote.length, focused.pop()], [6, "rp-gone-title"], "its parts go away, and the words have the focus");
    assert.deepEqual([shows(), el("rp-gone-title").textContent, el("rp-gone-text").textContent.slice(0, 8), doc.title], ["gone", "There is no repository other", "It moved", "stackfork"]);
    go("#project/other");
    assert.equal(shows(), "wait", "it can be there again");
    go("#project/twice");
    return answer(409, "");
  }).then(() => {
    assert.deepEqual([shows(), el("rp-gone-title").textContent, el("rp-gone-text").textContent], ["gone", "Two repositories have this name", "Open the one that you mean from Repositories."]);
    go("#project/a/files");
    assert.deepEqual([shows(), urls(), el("rp-gone-title").textContent, el("rp-gone-text").textContent], ["gone", [], "There is no such page", "The address names no repository."]);
    ex.refresh();
    assert.deepEqual(urls(), [], "a poll there asks for nothing");

    // Startup: the parts first, then the steps and the last runs
    go("#project/api/startup");
    return answer(200, "api");
  }).then(() => {
    assert.deepEqual([urls(), drawn], [["/api/project?name=api"], []]);
    return answer(200, P);
  }).then(() => {
    assert.deepEqual([drawn.length, drawn[0][1] === P, opts().mode, opts().checkout, opts().node, opts().project], [1, true, "container", "fix", null, "sf-fix"], "nobody chose: the one that the server took, whose runs the steps have");
    assert.equal(part("rp-last"), "Failed at seed|run 12, 10:00 ago, 10.1 s");
    assert.ok(raw("rp-last").includes('<span class="state state-failed"><svg class="g g-failed" aria-hidden="true" focusable="false"><use href="#g-slash"/>'));
    assert.equal(part("rp-how"), "Show the steps for|Container|Hybrid|Last run of|no branch|main|fix/login|feat/new", "a branch without a run is no choice");
    assert.deepEqual([(raw("rp-how").match(/value="[^"]*"[^>]* (?:selected|checked)/g) || []).map((m) => m.slice(7, m.indexOf('"', 7)))], [["container", "fix"]]);

    // a step goes into the address, and out of it
    opts().onSelect("seed");
    opts().onSelect(null);
    assert.deepEqual(made, ["#project/api/startup?step=seed", "#project/api/startup"]);

    // the other mode: the run stays where it was, and one click goes back to it
    change({ name: "rp-steps", value: "hybrid" });
    assert.deepEqual([opts().mode, opts().checkout, made.pop(), part("rp-last")], ["hybrid", "fix", "#project/api/startup?mode=hybrid", "Failed at seed|run 12, 10:00 ago, 10.1 s, in container mode|Show container"]);
    click("[data-rp-mode]", { rpMode: "container" });
    assert.deepEqual([opts().mode, made.pop()], ["container", "#project/api/startup?mode=container"]);
    opts().onMode("hybrid"); // a click on the other branch of the drawing
    assert.equal(opts().mode, "hybrid");

    // another branch: its own mode, and the runs of its steps are read again
    change({ id: "rp-run-of", value: "main" });
    assert.deepEqual([urls(), made.pop()], [["/api/project?name=api&checkout=main"], "#project/api/startup?checkout=main"]);
    const slow = held.shift();
    change({ id: "rp-run-of", value: "" });
    assert.deepEqual(urls(), ["/api/project?name=api&checkout="], "no branch is a choice too: the server takes none");
    slow.answer(200, P);
    return next().then(() => {
      assert.equal(opts().mode, "hybrid", "an answer about a branch that is not chosen any more");
      return answer(200, P);
    });
  }).then(() => {
    assert.deepEqual([opts().checkout, opts().project, opts().mode, part("rp-last")], ["", "", "container", ""], "no branch: only the plan");
    change({ id: "rp-run-of", value: "new" });
    return answer(200, P);
  }).then(() => {
    assert.deepEqual([opts().checkout, opts().mode, part("rp-last"), /class="g g-busy"[^>]*><use href="#g-arc"/.test(raw("rp-last"))], ["new", "hybrid", "Running|run 3, 12:00 ago", true], "one that runs now has no length");

    // the other results, the usual mode of a plan, and a poll that does not come
    const more = (last_run, more) => Object.assign({}, P, { checkout: "x", checkouts: [{ key: "x", branch: "x", project: "sf-x", last_run }] }, more), says = [];
    const look = (p) => { go("#project/api/startup"); return answer(200, "api").then(() => answer(200, p)).then(() => { says.push([opts().mode, part("rp-last").split("|")[0], /state-\w+/.exec(raw("rp-last"))[0], /#g-\w+/.exec(raw("rp-last"))[0]].join(" ")); }); };
    return look(more(run(4, "container", "succeeded", "10:00"), { default_mode: "hybrid" })).then(() => look(more(run(5, "hybrid", "failed", "10:00")))).then(() => look(more(run(6, "other", "interrupted", "10:00"), { default_mode: "hybrid" }))).then(() => {
      assert.deepEqual(says, ["container Succeeded state-ok #g-dot", "hybrid Failed state-failed #g-slash", "hybrid Interrupted state-attention #g-half"]);
      change({ name: "rp-steps", value: "container" });
      assert.equal(opts().mode, "container", "the first of the two is a choice too");
      el("rp-startup").innerHTML = "the drawing";
      ex.refresh();
      return answer(200, "api").then(() => answer(500, ""));
    });
  }).then(() => {
    assert.equal(el("rp-startup").innerHTML, "the drawing", "the last steps stay");

    // back to the tab: the steps are there at once. One that does not load says so.
    go("#project/api/startup");
    assert.equal(drawn.length, 1);
    el("rp-startup").innerHTML = "";
    go("#project/fresh/startup");
    return answer(200, "fresh");
  }).then(() => answer(500, "")).then(() => {
    assert.equal(el("rp-startup").innerHTML, '<p class="none">The startup steps did not load: status 500.</p>');
    const plain = { modes: ["container"], default_mode: "container", checkouts: [] };
    ex.refresh();
    return answer(200, "fresh").then(() => answer(200, plain));
  }).then(() => {
    assert.equal(part("rp-how"), "Last run of|no branch", "one mode is no choice");
    assert.deepEqual([opts().mode, part("rp-last"), el("rp-steps").hidden], ["container", "", false]);
    head = Object.assign({}, name, { dataset: {} });
    ex.refresh();
    return answer(200, "fresh");
  }).then(() => {
    assert.deepEqual([el("rp-steps").hidden, urls()], [true, []], "nobody set it up: there are no steps to read");
    go("#project/fresh/resources");
    return answer(200, "fresh");
  }).then(() => {
    assert.deepEqual([el("rp-resources").hidden, urls()], [true, []], "and nothing to measure");
    head = name;

    // Resources
    go("#project/api/resources?range=6h");
    return answer(200, "api");
  }).then(() => {
    assert.deepEqual(urls(), ["/api/project/resources?name=api&range=6h"]);
    return answer(200, { n: 1 });
  }).then(() => {
    assert.deepEqual([drawn.length, drawn[0][1], opts().range], [1, { n: 1 }, "6h"]);
    opts().onRange("15m");
    assert.deepEqual([made.pop(), urls()], ["#project/api/resources?range=15m", ["/api/project/resources?name=api&range=15m"]]);
    opts().onRange("1h"); // before the answer
    assert.equal(held.length, 1);
    return answer(200, { n: 2 });
  }).then(() => {
    assert.deepEqual([drawn.length, urls()], [1, ["/api/project/resources?name=api&range=1h"]], "an old range is not drawn");
    return answer(200, { n: 3 });
  }).then(() => {
    const tick = timers.filter(Boolean).pop();
    assert.deepEqual([drawn.pop()[1], tick.slice(1), el("rp-resources").hidden], [{ n: 3 }, [10000, "every"], false]);
    go("#project/api/resources");
    assert.deepEqual(drawn.map((d) => d[1]), [{ n: 3 }], "back on the tab they are there at once");
    held = [];
    doc.visibilityState = "hidden";
    tick[0]();
    assert.deepEqual(urls(), [], "nobody looks");
    doc.visibilityState = "visible";
    tick[0]();
    assert.equal(held.length, 1);
    return answer(500, "");
  }).then(() => {
    assert.equal(el("rp-resources").innerHTML, "", "the last measures stay");
    go("#project/api/resources?range=15m");
    assert.equal(drawn.length, 0, "the measures of another range are not shown");
    return answer(200, "api").then(() => answer(500, ""));
  }).then(() => {
    assert.equal(el("rp-resources").innerHTML, '<p class="none">The measures did not load: status 500.</p>');

    // Configuration: a choice is posted, and the page shows what the server has
    go("#project/api/configuration");
    return answer(200, "api");
  }).then(() => {
    change({ dataset: { modeFor: "/r/api" }, value: "hybrid" });
    return next();
  }).then(() => {
    assert.deepEqual([posts, said, urls()], [['/api/config {"op":"set-mode","value":"/r/api=hybrid"}'], ["ok api: the default mode is hybrid", "forget rp-config"], ["/fragments/repository?name=api&tab=configuration"]]);
    refused = "no such mode"; // the answer of the server has a status and a word
    said.length = 0;
    return answer(200, "api").then(() => { change({ dataset: { modeFor: "/r/api" }, value: "other" }); return next(); });
  }).then(() => {
    assert.deepEqual([said, held.length], [["failed api: the default mode is other: no such mode", "toast no such mode", "forget rp-config"], 1], "the page is read and written again, so the old choice is back");
    refused = "status 500";
    said.length = 0;
    return answer(200, "api").then(() => { change({ dataset: { modeFor: "/r/api" }, value: "other" }); return next(); });
  }).then(() => {
    assert.equal(said[0], "failed api: the default mode is other: status 500");
    refused = null;
    said.length = posts.length = timers.length = 0;
    change({ name: "grace", matches: (sel) => sel.includes("input[data-cleanup-grace]") });
    change({ name: "something else" });
    click("[data-secrets-check]");
    click("[data-secret-set]");
    click("[data-rescan]");
    click("the text");
    return next();
  }).then(() => {
    assert.deepEqual([said, posts, timers.length], [["cleanup grace", "check [data-secrets-check]", "set [data-secret-set]", "ok scanning the folders", "forget rp-config"], ['/api/config {"op":"rescan","value":""}'], 0]);
    return answer(200, "from before the click").then(() => answer(200, "api"));
  }).then(() => {
    assert.deepEqual(timers.map((t) => t[1]), [800], "a scan of the folders takes a moment, so it looks once more");

    // who left hears nothing any more
    ctx.setInterval = () => 7;
    let stopped = 0;
    ctx.clearInterval = (n) => { stopped = n; };
    ex.leave();
    held = [];
    ex.refresh();
    click("[data-rescan]");
    change({ dataset: { modeFor: "/r/api" }, value: "hybrid" });
    assert.deepEqual([urls(), posts.length, doc.title, stopped !== 0], [[], 1, "stackfork", true]);
    let began = 0;
    ctx.setInterval = () => ++began;
    go("#project/api");
    assert.equal(began, 1, "and who comes back is measured again");
    ex.leave();

    // the real drawing, in two repositories one after the other without a new page: each has
    // a place of its own, because the script knows what it drew by the place
    const fs = require("fs"), path = require("path"), { stubEl } = require("./fakes.js");
    require("vm").runInContext(fs.readFileSync(path.join(__dirname, "../static/project-workflow.js"), "utf8"), ctx);
    const steps = JSON.parse(fs.readFileSync(path.join(__dirname, "workflow.fixture.json"), "utf8"));
    const place = () => Object.assign(stubEl(doc), { hidden: false, cloneNode: place, replaceWith(other) { page["rp-startup"] = other; } });
    page["rp-startup"] = place();
    head = name;
    const seen = [], visit = (repo) => { go("#project/" + repo + "/startup"); return answer(200, repo).then(() => answer(200, steps)).then(() => { seen.push(!!el("rp-startup").card("up")); }); };
    return visit("one").then(() => visit("two")).then(() => visit("one")).then(() => assert.deepEqual(seen, [true, true, true]));
  });
  function opts() { return drawn[drawn.length - 1][2]; }
};
const run = (id, mode, outcome, at, more) => Object.assign({ id, mode, outcome, started_at: "2026-01-02T" + at + ":00Z", duration_ms: 10100 }, more);
const P = { modes: ["container", "hybrid"], default_mode: "container", checkout: "fix", checkouts: [
  { key: "main", branch: "main", project: "sf-main", last_run: run(1, "container", "succeeded", "09:00") },
  { key: "fix", branch: "fix/login", project: "sf-fix", last_run: run(12, "container", "failed", "10:00", { failed_step: "seed" }) },
  { key: "new", branch: "feat/new", project: "sf-new", last_run: run(3, "hybrid", "running", "12:00") },
  { key: "never", branch: "chore/x", project: "" },
] };
