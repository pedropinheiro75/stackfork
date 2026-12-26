// Processes: the filter, the groups, the order, and Clear. The rows come from the server
// again in every poll, and what a person chose stays.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const kept = {}, posts = [], said = [];
  let answers = [], blocked = false;
  ctx.window.sfDash = { recall: (k) => (k in kept && !blocked ? kept[k] : null), remember: (k, v) => { if (!blocked) kept[k] = v; }, setBusy: (b, on) => { b.attrs["aria-busy"] = on ? "true" : undefined; },
    post: (url, body) => { posts.push(JSON.stringify(body)); const a = answers.shift(); return a instanceof Error ? Promise.reject(a) : Promise.resolve(a).then((b) => ({ json: () => Promise.resolve(b) })); },
    log: (m, tone) => said.push(tone + " " + m), toast: (tone, m) => said.push("toast " + tone + " " + m), poll: () => { said.push("poll"); return "polled"; } };
  const control = (data) => ({ dataset: data, attrs: {}, disabled: false, setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; } });
  const pills = [], clears = [], sorts = ["env", "mem", "cpu", "name"].map((s) => control({ procsSort: s }));
  let groups = [];
  // what the server writes: the groups, each with the names of its rows
  const write = (list) => {
    groups = Object.keys(list).map((key) => {
      const box = { hidden: false, children: list[key].map(([name, mem, cpu, project]) => ({ dataset: { name, mem: String(mem), cpu: String(cpu), project, service: "host:" + name, app: "run of " + name } })), appendChild(r) { this.children.splice(this.children.indexOf(r), 1); this.children.push(r); this.moved = true; } };
      const fold = control({ procsToggle: key });
      return { dataset: { group: key }, hidden: false, fold, box, querySelector: (sel) => (sel === ".procs-rows" ? box : fold) };
    });
    groups.flatMap((g) => g.box.children).forEach((r, i) => { r.dataset.at = String(i); });
    pills.splice(0, pills.length, control({ procsFilter: "all" }), ...Object.keys(list).map((key) => control({ procsFilter: key })));
    ex.paint();
  };
  doc.querySelectorAll = (sel) => (sel === "#proc-list .procs" ? groups : sel === "#proc-pills [data-procs-filter]" ? pills : sel === "[data-procs-sort]" ? sorts
    : sel === "[data-procs-clear]" ? clears
    : sel === '#proc-list .procs[data-group="finished"] .proc' ? groups.filter((g) => g.dataset.group === "finished").flatMap((g) => g.box.children) : []);
  const sort = { hidden: false };
  doc.getElementById = (id) => (id === "procs-sort" ? sort : null);
  const click = (sel, el) => ex.onClick({ target: { closest: (s) => (s === "[" + sel + "]" ? el : null) } });
  const shows = () => groups.map((g) => (g.hidden ? "-" : g.dataset.group + (g.fold.disabled ? "!" : "") + (g.box.hidden ? "" : " " + g.box.children.map((r) => r.dataset.name).join(","))) ).join(" | ");
  const pressed = (list, attr) => list.filter((b) => b.attrs[attr] === "true").map((b) => b.dataset.procsFilter || b.dataset.procsSort).join();
  const LIST = { running: [["web", 187, 4.2, "a"], ["api", 900, 1, "a"], ["docs", 187, 9.5, "b"]], problems: [["web", 0, 0, "b"]], finished: [["gen", 0, 0, "a"], ["lint", 0, 0, "b"]] };

  write({});
  assert.equal(sort.hidden, true, "nothing to sort");
  ex.wire();
  write(LIST);
  assert.equal(sort.hidden, false);
  assert.equal(shows(), "running web,api,docs | problems web | finished", "a finished command is closed until somebody asks");
  assert.deepEqual([pressed(pills, "aria-pressed"), pressed(sorts, "aria-checked"), groups[2].fold.attrs["aria-expanded"], groups[0].fold.attrs["aria-expanded"], groups[0].box.moved], ["all", "env", "false", "true", undefined], "the order of the server costs nothing");

  // open and close, over a poll
  click("data-procs-toggle", groups[2].fold);
  click("data-procs-toggle", groups[1].fold);
  write(LIST);
  assert.equal(shows(), "running web,api,docs | problems | finished gen,lint");
  assert.deepEqual(kept, { "stackfork:procs:finished": "1", "stackfork:procs:problems": "0" });
  blocked = true; // a browser that remembers nothing
  click("data-procs-toggle", groups[0].fold);
  write(LIST);
  assert.equal(shows(), "running | problems | finished gen,lint");
  click("data-procs-toggle", groups[0].fold);
  assert.equal(shows(), "running web,api,docs | problems | finished gen,lint");
  blocked = false;

  // the filter shows one group, open, and what was closed stays closed afterwards
  click("data-procs-filter", pills[2]);
  assert.deepEqual([shows(), pressed(pills, "aria-pressed")], ["- | problems! web | -", "problems"]);
  write(LIST);
  assert.equal(shows(), "- | problems! web | -", "a poll keeps the filter");
  write({ running: LIST.running });
  assert.deepEqual([shows(), pressed(pills, "aria-pressed")], ["running web,api,docs", "all"], "its last row left");
  write(LIST);
  assert.equal(shows(), "running web,api,docs | problems | finished gen,lint");

  // the order, in each group, with the one of the server for what is the same
  const order = (by) => { click("data-procs-sort", sorts.filter((s) => s.dataset.procsSort === by)[0]); return groups[0].box.children.map((r) => r.dataset.name).join(); };
  assert.deepEqual([order("mem"), order("cpu"), order("name"), order("env"), order("mem")], ["api,web,docs", "docs,web,api", "api,docs,web", "web,api,docs", "api,web,docs"]);
  assert.equal(kept["stackfork:procs-sort"], "mem");
  write(LIST);
  assert.deepEqual([groups[0].box.children[0].dataset.name, pressed(sorts, "aria-checked")], ["api", "mem"]);
  ["odd", "cpu"].forEach((v) => { kept["stackfork:procs-sort"] = v; ex.wire(); });
  assert.equal(pressed(sorts, "aria-checked"), "cpu", "the browser remembers it");
  kept["stackfork:procs-sort"] = "constructor";
  ex.wire();
  assert.equal(pressed(sorts, "aria-checked"), "env", "and nothing else");

  // Clear takes them one after the other, because a branch does one thing at a time
  let btn = clears[0] = control({}), first;
  answers = [new Promise((r) => { first = r; }), { ok: true }];
  click("data-procs-clear", btn);
  assert.deepEqual([posts.length, btn.attrs["aria-busy"]], [0, "true"]);
  btn = clears[0] = control({}); // a poll writes the button again
  write(LIST);
  assert.equal(btn.attrs["aria-busy"], "true");
  click("data-procs-clear", btn);
  const settle = () => new Promise((r) => setImmediate(() => setImmediate(r)));
  return settle().then(() => {
    assert.equal(posts.length, 1, "the second one waits");
    first({ ok: true });
    return settle().then(settle);
  }).then(() => {
    assert.deepEqual(posts.splice(0), ['{"action":"host-clear","project":"a","service":"host:gen","app":"run of gen"}', '{"action":"host-clear","project":"b","service":"host:lint","app":"run of lint"}']);
    assert.deepEqual([said.splice(0), btn.attrs["aria-busy"]], [["ok 2 finished commands removed from the list", "toast ok 2 finished commands removed from the list", "poll"], undefined]);
    answers = [{ ok: false, message: "another action is still running" }, { ok: true }];
    click("data-procs-clear", btn);
    return settle();
  }).then(() => {
    assert.deepEqual(said.splice(0), ["failed 1 finished command removed from the list, 1 not: another action is still running", "toast failed 1 finished command removed from the list, 1 not: another action is still running", "poll"]);
    answers = [new Error("no network"), { ok: false }];
    click("data-procs-clear", btn);
    return settle();
  }).then(() => {
    assert.equal(said.splice(0)[0], "failed 0 finished commands removed from the list, 2 not: refused");
    answers = [{ ok: true }, new Error("no network")];
    click("data-procs-clear", btn);
    return settle();
  }).then(() => {
    assert.equal(said[0], "failed 1 finished command removed from the list, 1 not: no network");
  });
};
