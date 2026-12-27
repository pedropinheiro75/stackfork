// Start a branch: what the search and the other choices mean, what the click sends, and
// what a person sees until the run begins.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const byId = {}, on = {}, timers = [], said = [], kept = {};
  let gets = [], sent = null, all = [], inView = "", slow = false; // slow: a browser sends the close event later
  // node is an element. A radio that goes on turns the others of its name off.
  const node = (id, more) => {
    const n = Object.assign({ id, textContent: "", className: "", value: "", hidden: false, disabled: false, dataset: {}, attrs: {},
      focus() { doc.activeElement = this; }, set innerHTML(x) { this.html = x; this.textContent = ""; this.lastChild = { set textContent(v) { n.textContent = v; } }; }, closest: () => null,
      getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }, setAttribute(k, v) { this.attrs[k] = v; }, hasAttribute(k) { return k in this.attrs; } }, more);
    let checked = false;
    Object.defineProperty(n, "checked", { get: () => checked, set(v) { if (v && n.type === "radio") all.forEach((o) => { if (o !== n && o.name === n.name) o.checked = false; }); checked = v; } });
    if (id) byId[id] = n;
    all.push(n);
    return n;
  };
  const named = (name) => all.filter((n) => n.name === name);
  const box = { open: false, addEventListener: (type, f) => { on[type] = f; }, focus() { doc.activeElement = box; },
    showModal() { assert.equal(this.open, false, "a dialog opens once"); this.open = true; }, close() { this.open = false; if (!slow) on.close(); },
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
    querySelectorAll(sel) {
      const of = { ".pick": () => named("branch").map((n) => n.pick), "button, input, select": () => all.filter((n) => n.tag), 'input[name="mode"]': () => named("mode"),
        'input[name="branch"]': () => named("branch"), 'input[name="branch"]:checked': () => named("branch").filter((n) => n.checked) }[sel];
      assert.ok(of, "a selector of the test: " + sel);
      return of();
    },
    // the server writes HTML; here it is a list of what is in it
    set innerHTML(html) {
      this.html = html;
      Object.keys(byId).forEach((id) => { if (id !== "start") delete byId[id]; });
      all = [];
      if (html.includes('id="start-cancel"')) node("start-cancel", { tag: 1, attrs: { "data-start-cancel": "" } });
      if (html[0] !== "{") return;
      const v = JSON.parse(html);
      ["start-status", "start-error"].forEach((id) => node(id));
      node("start-cancel", { tag: 1, attrs: { "data-start-cancel": "" } });
      node("start-repo", { tag: 1, value: v.repo, selectedOptions: [{ dataset: { name: v.repo.slice(1) + ".com" } }] });
      if (!v.picks) return;
      ["start-address", "start-hint", "start-none", "start-word", "start-idle"].forEach((id) => node(id));
      node("start-find", { tag: 1 });
      node("start-do", { tag: 1, attrs: v.off ? { "data-off": "" } : {} });
      node("start-sleep", { tag: 1, attrs: { "aria-checked": "false" } });
      const radio = (name, value, dataset) => node("", { tag: 1, type: "radio", name, value, dataset });
      if (v.modes) { node("start-mode"); ["container", "hybrid"].forEach((m) => radio("mode", m)); }
      v.picks.forEach((p, i) => { const r = radio("branch", p[0], Object.assign({ branch: p[0], do: "Start", address: p[0] + ".localhost", modes: v.modes ? "container hybrid" : "container", mode: v.modes || "container" }, p[1])); r.pick = { hidden: false, querySelector: () => r, scrollIntoView: () => { inView = r.value; } }; r.closest = () => r.pick; r.checked = !i; });
    } };
  byId.start = box;
  doc.getElementById = (id) => byId[id] || null;
  ctx.setTimeout = (f, ms) => { timers.push({ f, ms }); return timers.length; };
  ctx.clearTimeout = (n) => { if (n) timers[n - 1] = null; };
  ctx.fetch = (url) => new Promise((ok, no) => gets.push({ url, answer: (status, text) => ok({ status, text: () => Promise.resolve(text || "") }), fail: () => no(new Error("no answer")) }));
  let act = null;
  ctx.window.sfDash = { openerOf: (b) => b, focusBack: (o) => said.push("focus " + (o ? o.name : "nothing")), recall: (k) => kept[k], remember: (k, v) => { kept[k] = v; }, setView: (v) => said.push("view " + v),
    log: (m, tone) => said.push((tone || "log") + " " + m), toast: (tone, m) => said.push("toast " + tone + " " + m), poll: () => said.push("poll"), sentence: (s) => "S: " + s, progressText: (s) => "P: " + s,
    runAction: (what, p) => { said.push(what + " " + p); return Promise.resolve(); },
    postLines: (body, line) => { sent = body; return new Promise((ok, no) => { act = { line, no }; }); } };

  const next = () => new Promise((r) => setImmediate(() => setImmediate(() => setImmediate(r))));
  const answer = (v, status) => { gets.shift().answer(status || 200, typeof v === "string" ? v : JSON.stringify(v)); return next(); };
  const mode = () => named("mode").filter((n) => n.checked).map((n) => n.value + (n.disabled ? " off" : "")).join() + (byId["start-mode"] && !byId["start-mode"].hidden ? "" : " hidden");
  const sleep = () => [byId["start-sleep"].attrs["aria-checked"], byId["start-sleep"].disabled, byId["start-idle"].textContent].join(" ");
  const urls = () => gets.map((g) => g.url), take = () => said.splice(0);
  const press = (sel) => on.click({ target: { closest: (s) => (s === sel ? byId[sel.slice(1)] || {} : null) } });
  const enter = () => { let stopped = false; on.submit({ preventDefault() { stopped = true; } }); assert.ok(stopped, "a form that sends itself loads the page again"); };
  const type = (text) => { byId["start-find"].value = text; on.input({ target: byId["start-find"] }); };
  const key = (k, target) => { let stopped = false; on.keydown({ key: k, target: target || byId["start-find"], preventDefault() { stopped = true; } }); return stopped; };
  const choose = (name, value) => { const r = named(name).find((n) => n.value === value); r.checked = true; on.change({ target: r }); };
  const repo = (path) => { byId["start-repo"].value = path; on.change({ target: byId["start-repo"] }); };
  const shown = () => named("branch").filter((n) => !n.pick.hidden).map((n) => n.value).join(" ");
  // what the choice means: its address, the line of the footer, the button and the hint
  const says = () => [byId["start-address"].textContent, byId["start-status"].textContent, byId["start-word"].textContent, byId["start-do"].disabled, byId["start-hint"].hidden ? "" : byId["start-hint"].textContent];
  const DEPS = ["chore/deps", { branch: "chore/deps", where: "Creates .worktrees/chore-deps" }], OLD = ["fix/old", { path: "/a/old", where: "Uses .worktrees/old" }], NAP = ["spike/NAP", { project: "sf-nap", do: "Wake", where: "Uses .worktrees/nap" }];
  const A = { repo: "/a", picks: [DEPS, OLD, NAP], modes: "container" }, B = { repo: "/b", picks: [["main", { branch: "main", path: "/b", where: "Uses the main checkout" }]] };

  const TWINS = { repo: "/a", picks: ["/a/one", "/a/two"].map((path) => ["detached @ 1", { branch: "detached-1", path, where: "Uses it" }]) };

  doc.addEventListener = (type, f) => { on["page " + type] = f; };
  ex.wire();
  // open is a click on a button that opens the dialog, or on something else
  const open = (name, path, want) => on["page click"]({ target: { closest: (s) => (s === "[data-start-branch]" && name ? { name, dataset: Object.assign({ startBranch: path || "" }, want) } : null) } });
  open();
  kept["stackfork:start-repo"] = "/a & b";
  open("button");
  open("button");
  assert.deepEqual([urls(), box.open, timers[0].ms], [["/fragments/start?last=%2Fa%20%26%20b"], false, 400], "one at a time, and a fast answer shows nothing before");
  timers[0].f();
  assert.deepEqual([box.open, /Looking at your repositories/.test(box.html), doc.activeElement.id], [true, true, "start-cancel"]);
  return answer(A).then(() => {
    assert.deepEqual([doc.activeElement.id, says()], ["start-find", ["chore/deps.localhost", "Creates .worktrees/chore-deps", "Start chore/deps", false, ""]]);

    // the search: what is hidden never starts
    type(" OLD ");
    assert.deepEqual([shown(), says()[2], byId["start-none"].hidden], ["fix/old", "Start fix/old", true]);
    type("zzz");
    assert.deepEqual([shown(), says(), byId["start-none"].hidden], ["", ["", "", "Start", true, ""], false]);
    enter();
    assert.deepEqual([sent, key("ArrowDown")], [null, false], "nothing is chosen");
    assert.deepEqual([key("Escape"), shown(), says()[2], key("Escape")], [true, "chore/deps fix/old spike/NAP", "Start chore/deps", false], "the first clears, the second closes");
    type("nap");
    assert.equal(shown(), "spike/NAP");
    type("");
    choose("branch", "fix/old");
    type("/");
    assert.deepEqual([says()[2], inView], ["Start fix/old", "fix/old"], "a choice that still matches stays");
    assert.deepEqual([key("ArrowDown"), doc.activeElement.value, key("a")], [true, "fix/old", false]);
    assert.deepEqual([key("Escape", doc.activeElement), doc.activeElement.value], [false, "fix/old"], "in the list it closes at once");

    // what sleeps has its mode and its sleep already
    choose("branch", "spike/NAP");
    assert.deepEqual([mode(), sleep()], ["container off", "false true 30"]);
    choose("branch", "fix/old");
    choose("mode", "hybrid");
    assert.deepEqual([says()[4], mode(), sleep()], ["Only this time. The repository uses container mode. Auto sleep needs a branch that runs only in Docker.", "hybrid", "false true 30"]);
    choose("branch", "spike/NAP");
    assert.deepEqual([says(), byId["start-hint"].hidden, named("mode").map((m) => m.disabled), sleep()], [["spike/NAP.localhost", "", "Wake spike/NAP", false, ""], true, [true, true], "false true 30"]);
    enter();
    return next();
  }).then(() => {
    assert.deepEqual([take(), box.open, box.html, sent, kept["stackfork:start-repo"]], [["focus button", "up sf-nap", "poll"], false, "", null, "/a"]);

    // another repository: the answer about the one before is late, and nothing of it starts
    kept["stackfork:start-sleep"] = "1";
    open("button", "/a");
    assert.deepEqual(urls(), ["/fragments/start?repo=%2Fa"]);
    return answer(A);
  }).then(() => {
    assert.deepEqual([sleep(), timers.filter(Boolean)], ["true false 30", []], "the choice of last time, and nothing comes over it");
    // what one chose here is for the branches that can have it
    choose("mode", "hybrid");
    repo("/c");
    repo("/b");
    enter();
    choose("branch", "fix/old");
    enter();
    assert.deepEqual([sent, byId["start-do"].disabled, kept["stackfork:start-repo"], urls()], [null, true, "/b", ["/fragments/start?repo=%2Fc", "/fragments/start?repo=%2Fb"]]);
    const c = gets.shift();
    return answer(B).then(() => { c.answer(200, JSON.stringify(A)); return next(); });
  }).then(() => {
    assert.deepEqual([doc.activeElement.id, says(), mode(), sleep()], ["start-repo", ["main.localhost", "Uses the main checkout", "Start main", false, ""], " hidden", "true false 30"]);
    press("the text");
    press("#start-sleep");
    assert.deepEqual([sleep(), kept["stackfork:start-sleep"]], ["false false 30", null]);

    // the click, until the branch has a row: nothing here takes it back
    enter();
    assert.deepEqual(sent, { action: "start", repo: "/b", branch: "main", path: "/b", mode: "container", sleep: false }, "the branch goes along: its checkout can be on another one by now");
    assert.deepEqual([byId["start-status"].textContent, byId["start-status"].className, /g-busy/.test(byId["start-status"].html), all.filter((n) => n.tag && !n.disabled), doc.activeElement], ["Starting main\u2026", "ask-waits", true, [], box]);
    sent = null;
    enter();
    press("[data-start-cancel]");
    let stopped = false;
    on.cancel({ preventDefault() { stopped = true; } });
    assert.deepEqual([sent, box.open, stopped], [null, true, true]);
    act.line({ line: "waiting for you" });
    assert.deepEqual([byId["start-status"].textContent, take()], ["S: P: waiting for you", ["log b.com / main: waiting for you"]]);
    // it runs: a person can close the dialog now, and its text says what goes on
    act.line({ run: { steps: [{ id: "sync", kind: "sync" }] } });
    act.line({ step: { id: "sync", kind: "sync", state: "running" } });
    assert.deepEqual([byId["start-status"].textContent, all.filter((n) => n.tag && !n.disabled).map((n) => n.id), byId["start-cancel"].textContent, take()], ["Preparing main: step sync\u2026", ["start-cancel"], "Close", ["log b.com / main is starting"]]);
    on.cancel({ preventDefault() { assert.fail("Escape closes it"); } });
    act.line({ step: { id: "install", kind: "exec", state: "running" } });
    act.line({ line: "npm ci", step: "install" });
    act.line({ step: { id: "install", kind: "exec", state: "succeeded" } });
    assert.deepEqual([box.open, byId["start-status"].textContent, byId["start-cancel"].disabled, take()], [true, "Preparing main: step install\u2026", false, ["log b.com / main: npm ci"]]);
    act.line({ step: { id: "recipe", kind: "prepare", state: "running" } });
    act.line({ step: { id: "recipe", kind: "prepare", state: "succeeded" } });
    assert.deepEqual([box.open, take()], [false, ["focus button", "poll"]], "from here on the row of the branch says it");
    act.line({ step: { id: "up", kind: "compose-up", state: "running" } });
    act.line({ line: "more" });
    act.line({ run: 7, ok: true, message: "started b.com. Sleep after 30 idle min: no port" });
    assert.deepEqual(take(), ["log b.com / main: more", "ok b.com / main started. Sleep after 30 idle min: no port", "toast ok b.com / main started. Sleep after 30 idle min: no port", "poll"]);

    // a start that fails before it begins: the same choices are there, with the reason
    open("button", "/a");
    return answer(A);
  }).then(() => {
    choose("branch", "fix/old");
    choose("branch", "chore/deps");
    choose("mode", "container");
    press("#start-sleep");
    assert.equal(sleep(), "true false 30");
    enter();
    assert.deepEqual(sent, { action: "start", repo: "/a", branch: "chore/deps", path: undefined, mode: "container", sleep: true });
    act.line({ line: "creating a worktree for chore/deps" });
    assert.equal(byId["start-status"].textContent, "Creating .worktrees/chore-deps\u2026");
    act.line({ line: "created /a/.worktrees/chore-deps" });
    assert.equal(byId["start-status"].textContent, "Starting chore/deps\u2026");
    act.line({ run: { steps: [] } });
    act.line({ step: { id: "prepare", kind: "prepare", state: "failed" } });
    act.line({ ok: false, failed_step: "prepare", message: "no compose file" });
    assert.deepEqual([urls(), box.open], [["/fragments/start?repo=%2Fa"], true], "no row says why, so the dialog does");
    return answer({ repo: "/a", picks: [OLD, ["chore/deps", { path: "/a/deps", where: "Uses .worktrees/chore-deps" }], NAP], modes: "hybrid" });
  }).then(() => {
    assert.deepEqual([says(), byId["start-error"].textContent, doc.activeElement.id, byId["start-sleep"].attrs["aria-checked"]],
      [["chore/deps.localhost", "Uses .worktrees/chore-deps", "Start chore/deps", false, "Only this time. The repository uses hybrid mode."], "S: no compose file", "start-do", "true"]);
    assert.equal(mode(), "container", "as one chose it before");
    on.cancel({ preventDefault() { assert.fail("Escape closes it again"); } });
    byId["start-cancel"].textContent = "Cancel";
    take();
    enter();
    assert.deepEqual([byId["start-error"].textContent, sent.path, sent.mode, byId["start-cancel"].textContent, byId["start-cancel"].disabled], ["", "/a/deps", "container", "Cancel", true]);

    // a person closes it while it runs, or a browser at the second Escape. The start goes
    // on, and does not write in a dialog that is open again
    box.close();
    const first = act;
    open("again");
    return answer(A).then(() => {
      take();
      first.line({ line: "created /a/x" });
      assert.deepEqual([says()[1], byId["start-do"].disabled], ["Creates .worktrees/chore-deps", false]);
      first.line({ run: {} });
      first.line({ step: { id: "sync", kind: "sync", state: "running" } });
      first.line({ step: { id: "prepare", kind: "prepare", state: "skipped" } });
      assert.deepEqual([says()[1], byId["start-do"].disabled], ["Creates .worktrees/chore-deps", false]);
      assert.deepEqual([box.open, take()], [true, ["log a.com / chore/deps: created /a/x", "log a.com / chore/deps is starting", "poll"]]);
      first.line({ run: 3, ok: false, failed_step: "up" });
      assert.deepEqual(take(), ["failed a.com / chore/deps failed at step up", "toast failed a.com / chore/deps failed at step up", "poll"]);
      first.line({ run: 4, ok: false, message: "docker: no space" }); // no step failed
      assert.equal(take()[0], "failed a.com / chore/deps failed: docker: no space");
      choose("mode", "hybrid");
      enter();
      assert.deepEqual([sent.mode, sent.sleep], ["hybrid", false], "it cannot sleep, so the start turns it off, as the switch says");
      box.close();
      act.no(new Error("no network"));
      return next();
    });
  }).then(() => {
    assert.deepEqual([take(), urls()], [["focus again", "failed a.com / chore/deps: no network", "toast failed a.com / chore/deps: no network"], []], "the reason goes where a person is");

    // the branch of a start that failed is not in the list any more: nothing is chosen, so
    // Enter does not start another one
    open("button", "/a");
    return answer(A);
  }).then(() => {
    enter();
    act.no(new Error("the dashboard stopped before it was done"));
    return next().then(() => answer({ repo: "/a", picks: [OLD, NAP] }));
  }).then(() => {
    assert.deepEqual([says(), doc.activeElement.id, named("branch").some((b) => b.checked), sleep()], [["", "", "Start", true, ""], "start-find", false, "true true 30"]);
    assert.equal(byId["start-error"].textContent, "S: the dashboard stopped before it was done. chore/deps is not in this list any more: look at its row in Environments.");
    sent = null;
    enter();
    assert.equal(sent, null);
    type("old");
    assert.equal(says()[2], "Start fix/old", "a choice of its own");
    enter();
    act.no(new Error("It has its own full stop."));
    return next().then(() => answer({ repo: "/a", picks: [NAP] }));
  }).then(() => {
    assert.equal(byId["start-error"].textContent, "S: It has its own full stop. fix/old is not in this list any more: look at its row in Environments.");
    box.close();
    take();

    // a worktree can have a plan of its own, and an environment has its sleep already
    open("button", "/a");
    return answer({ repo: "/a", modes: "container", picks: [DEPS, ["fix/one", { path: "/a/one", where: "", modes: "container", mode: "container", sleep: "0" }], ["fix/local", { path: "/a/local", where: "", modes: "hybrid", mode: "hybrid" }], ["fix/old", { path: "/a/old", where: "", sleep: "45" }]] });
  }).then(() => {
    const at = (b) => { choose("branch", b); return [mode(), sleep(), says()[4]]; };
    assert.deepEqual(at("chore/deps"), ["container", "true false 30", ""]);
    choose("mode", "hybrid");
    assert.deepEqual([at("fix/one"), at("fix/local"), at("fix/old")], [["container hidden", "false false 30", ""], ["hybrid hidden", "false true 30", "Auto sleep needs a branch that runs only in Docker."], ["hybrid", "false true 45", "Only this time. The repository uses container mode. Auto sleep needs a branch that runs only in Docker."]]);
    choose("mode", "container");
    assert.deepEqual([at("fix/old"), at("fix/one")], [["container", "true false 45", ""], ["container hidden", "false false 30", ""]]);
    press("#start-sleep");
    assert.deepEqual([sleep(), at("fix/old")[1]], ["true false 30", "true false 45"], "a choice of the person is for all of them");
    press("#start-sleep");
    assert.equal(at("fix/one")[1], "false false 30");
    choose("mode", "hybrid");
    choose("branch", "fix/one");
    repo("/a");
    return answer({ repo: "/a", modes: "container", picks: [DEPS, ["fix/one", { path: "/a/one", where: "", sleep: "45" }]] });
  }).then(() => {
    assert.equal(mode(), "container", "another repository, or the same one again, starts from its own");
    choose("branch", "fix/one");
    assert.equal(sleep(), "true false 45");
    press("#start-sleep");
    enter();
    assert.deepEqual([sent.mode, sent.sleep], ["container", false], "off goes along too");
    box.close();
    take();

    // nothing to choose: another repository can be, or the set up
    open("button", "/new");
    return answer({ repo: "/new" });
  }).then(() => {
    assert.equal(doc.activeElement.id, "start-repo");
    press("[data-setup]");
    assert.deepEqual([box.open, take()], [false, ["focus button"]]);
    open("button");
    timers[timers.length - 1].f();
    press("[data-start-cancel]");
    return answer(A);
  }).then(() => {
    open("button");
    press("[data-start-cancel]");
    gets.shift().fail();
    return next();
  }).then(() => {
    assert.deepEqual([box.open, take()], [false, ["focus button"]], "an answer for nobody, and an error for nobody");
    open("button");
    return answer(A);
  }).then(() => {
    enter();
    act.line({ ok: true, message: "started a.com" });
    assert.deepEqual([box.open, take()], [false, ["focus button", "ok a.com / chore/deps started", "toast ok a.com / chore/deps started", "poll"]], "one that was there already has no run");
    sent = null;
    open("button");
    return answer(Object.assign({ off: 1 }, A));
  }).then(() => {
    enter();
    assert.deepEqual([byId["start-do"].disabled, byId["start-word"].textContent, sent], [true, "Start chore/deps", null], "Docker does not answer");
    box.close();
    take();
    open("button");
    return answer("", 204);
  }).then(() => {
    assert.deepEqual([box.open, take()], [false, ["view repos"]], "there it says how to add a folder");
    open("button", "/gone");
    return answer("Not here.\n", 404);
  }).then(() => {
    assert.deepEqual([box.open, take()], [false, ["failed Not here.", "toast failed Not here."]]);
    open("button");
    gets.shift().fail();
    return next();
  }).then(() => {
    assert.deepEqual(take(), ["failed no answer", "toast failed no answer"]);
    ctx.window.sfStart.open(); // the address does it, without a button
    assert.deepEqual(urls(), ["/fragments/start?last=%2Fa"]);
    return answer(A);
  }).then(() => {
    press("[data-start-cancel]");
    assert.deepEqual(take(), ["focus nothing"]);

    // the row of a branch opens it with that one chosen, and Enter starts it
    inView = "";
    open("row", "/a", { branch: "fix/old", path: "/a/old", name: "fix/old" });
    assert.deepEqual(urls(), ["/fragments/start?repo=%2Fa"]);
    return answer(A);
  }).then(() => {
    assert.deepEqual([says()[2], doc.activeElement.id, inView, byId["start-error"].textContent], ["Start fix/old", "start-do", "fix/old", ""]);
    box.close();
    open("row", "/a", { branch: "fix/old", path: "/a/old", name: "fix/old" });
    return answer(Object.assign({ off: 1 }, A));
  }).then(() => {
    assert.deepEqual([says()[2], doc.activeElement.id], ["Start fix/old", "start-find"], "a button that is off takes no focus");
    box.close();
    open("row", "/a", { branch: "fix/gone", name: "fix/gone" });
    return answer(A);
  }).then(() => {
    assert.deepEqual([says()[2], byId["start-do"].disabled, doc.activeElement.id, byId["start-error"].textContent], ["Start", true, "start-find", "fix/gone is not in this list. It can run already."]);
    box.close();
    open("row", "/new", { branch: "fix/old", name: "fix/old" });
    return answer({ repo: "/new" });
  }).then(() => {
    assert.equal(doc.activeElement.id, "start-cancel", "nothing to choose there");
    box.close();

    // two worktrees at one commit have one name: the row says which one, also after a start
    // that failed. When that one is gone, the other one is not chosen in its place
    open("row", "/a", { branch: "detached-1", path: "/a/two", name: "detached @ 1" });
    return answer(TWINS);
  }).then(() => {
    enter();
    assert.equal(sent.path, "/a/two");
    act.no(new Error("no space"));
    return next().then(() => answer(TWINS));
  }).then(() => {
    enter();
    assert.equal(sent.path, "/a/two");
    act.no(new Error("no space"));
    return next().then(() => answer({ repo: "/a", picks: TWINS.picks.slice(0, 1) }));
  }).then(() => {
    assert.deepEqual([says()[2], byId["start-do"].disabled], ["Start", true]);
    assert.match(byId["start-error"].textContent, /^S: no space\. detached @ 1 is not in this list any more/);
    box.close();
    assert.deepEqual(timers.filter(Boolean), []);
    take();

    // Escape: the dialog closes at once, and an answer comes before the event that tells it
    slow = true;
    open("button", "/a");
    timers[timers.length - 1].f();
    box.close();
    return answer(A);
  }).then(() => {
    assert.deepEqual([box.open, /Looking at your repositories/.test(box.html)], [false, true], "it does not open again");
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
    return answer(A);
  }).then(() => {
    enter();
    act.line({ run: { steps: [] } });
    box.close();
    act.no(new Error("no space"));
    return next();
  }).then(() => {
    assert.deepEqual([gets, take().slice(1)], [[], ["failed a.com / chore/deps: no space", "toast failed a.com / chore/deps: no space"]], "but of a start that failed");
    on.close();
    take();

    // the event of one that closed, with the next one on its way
    open("button", "/a");
    timers[timers.length - 1].f();
    press("[data-start-cancel]");
    open("another", "/b");
    on.close();
    gets.shift();
    return answer(B);
  }).then(() => {
    assert.deepEqual([box.open, says()[2], gets, take()], [true, "Start main", [], ["focus another"]]);

    // and with the next one on the page
    press("[data-start-cancel]");
    open("the last", "/a");
    return answer(A);
  }).then(() => {
    on.close();
    assert.deepEqual([box.open, says()[2], doc.activeElement.id, take()], [true, "Start chore/deps", "start-find", []]);
    press("[data-start-cancel]");
    on.close();
    assert.deepEqual([box.open, box.html, take()], [false, "", ["focus the last"]]);
  });
};
