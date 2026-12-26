// Live mode on the page (add-live-mode D14): the toast rules for live runs,
// the Live switch keeping focus across a render, and the calls to the live endpoint.
module.exports = function (ex, t) {
  const { el, doc, assert, ctx } = t;
  const inst = (project, lr) => ({ project, app: "acme-web", branch: "feature-login", root: "/src/acme-web/.worktrees/feature-login", last_run: lr });
  const run = (id, outcome, step) => ({ id, command: "live", trigger: "live", outcome, failed_step: step });

  // --- toasts: none for a success, one for a failure, none for the runs the page opened with
  const said = [];
  const say = (tone, text) => said.push([tone, text]);
  ex.noteLiveRuns([inst("p1", run(5, "failed", "rebuild"))], say);
  assert.deepEqual(said, [], "a failure that was there when the page opened only shows on its row");
  ex.noteLiveRuns([inst("p1", run(5, "failed", "rebuild"))], say);
  assert.deepEqual(said, []);
  ex.noteLiveRuns([inst("p1", run(6, "running"))], say);
  ex.noteLiveRuns([inst("p1", run(6, "succeeded"))], say);
  assert.deepEqual(said, [], "a succeeded live run says nothing");
  ex.noteLiveRuns([inst("p1", run(7, "running"))], say);
  ex.noteLiveRuns([inst("p1", run(7, "failed", "migrate"))], say);
  assert.deepEqual(said, [["failed", "acme-web live mode paused: migrate failed"]]);
  ex.noteLiveRuns([inst("p1", run(7, "failed", "migrate"))], say);
  assert.equal(said.length, 1, "one toast for one failed run");
  ex.noteLiveRuns([inst("p1", { id: 8, command: "start-env", trigger: "dashboard", outcome: "failed", failed_step: "up" })], say);
  assert.equal(said.length, 1, "only live runs are announced here");
  ex.noteLiveRuns([inst("p1", run(9, "interrupted"))], say);
  assert.equal(said[1][1], "acme-web live mode paused: run 9 interrupted");

  // --- the Live switch keeps focus across a render
  const key = "/src/acme-web/live";
  const oldSwitch = el({ dataset: { key }, closest: (s) => (s === "#repos-list" ? {} : null) });
  const newSwitch = el({ dataset: { key }, closest: () => null, focus() { this.focused = true; } });
  let written = "";
  const list = el({}, { ".repo": [], ".repo-error": [] });
  Object.defineProperty(list, "innerHTML", { set(v) { written = v; }, get() { return written; } });
  const fakes = {
    "repos-list": list,
    "repos-meta": el({ dataset: { configured: "true", scanning: "false", count: "1" } }),
    "count-repos": el({}), "scan-state": el({}),
  };
  doc.getElementById = (id) => fakes[id] || null;
  doc.querySelector = (sel) => (sel.indexOf("aria-haspopup") >= 0 ? null : { content: "tok" });
  doc.querySelectorAll = (sel) => (sel === "#repos-list [data-key]" ? [newSwitch] : []);
  doc.activeElement = oldSwitch;
  const posts = [];
  ctx.fetch = (url, opts) => {
    if (opts && opts.method === "POST") {
      posts.push([url, JSON.parse(opts.body)]);
      return Promise.resolve({ status: 200, text: () => Promise.resolve(JSON.stringify({ ok: true, message: "live mode on for acme-web" })) });
    }
    if (url === "/api/instances") return new Promise(() => {}); // the poll after a call is not under test
    return Promise.resolve({ ok: true, text: () => Promise.resolve('<button role="switch" aria-checked="true" data-key="' + key + '">'), json: () => Promise.resolve({ instances: [] }) });
  };
  return ex.loadRepos().then(() => {
    assert.match(written, /role="switch"/);
    assert.equal(newSwitch.focused, true, "the new switch takes the focus the old one had");

    // --- a switch click posts the op for its repo; a second click while it is in flight does
    // nothing, also on a button that a poll wrote again meanwhile
    const live = [], button = (d) => { const b = el({ dataset: d, disabled: false }); live.push(b); return b; };
    doc.querySelectorAll = (sel) => (sel === "[data-live-op]" ? live : []);
    const btn = button({ key, liveOp: "on", repo: "/src/acme-web" }), other = button({ key: "/src/shop/live", liveOp: "on", repo: "/src/shop" });
    const twin = button({ key: "rp//src/acme-web/config/live", liveOp: "on", repo: "/src/acme-web" }), tree = button({ key: "/w/cleanup/clean", liveOp: "clean", repo: "/src/acme-web", path: "/w" });
    const first = ex.liveOp(btn);
    assert.equal(btn.attrs["aria-disabled"], "true", "it says at once that it works");
    ex.liveOp(btn);
    const again = button({ key, liveOp: "on", repo: "/src/acme-web" });
    fakes["branch-head"] = Object.assign(el({}), { contains: () => false });
    ctx.window.sfBranch = { written() {} };
    ex.writePart("branch-head", "written again");
    ex.liveOp(again);
    ex.liveOp(twin);
    assert.equal(posts.length, 1, "one call in flight for a repository, also from the other switch of its page");
    assert.deepEqual(posts[0], ["/api/live", { repo: "/src/acme-web", op: "on" }]);
    assert.deepEqual([btn, again, twin, other, tree].map((b) => [b.attrs["aria-disabled"], b.disabled]), [["true", false], ["true", false], ["true", false], [undefined, false], [undefined, false]], "a disabled button would lose the focus");
    return first.then(() => {
      assert.deepEqual([btn, again].map((b) => b.attrs["aria-disabled"]), [undefined, undefined], "enabled again once the call ends");
      ex.liveOp(el({ dataset: { key, liveOp: "on", repo: "/src/acme-web" }, disabled: true }));
      assert.equal(posts.length, 1, "another dashboard runs live mode");
      const clean = el({ dataset: { key: "/w/cleanup/clean", liveOp: "clean", repo: "/src/acme-web", path: "/w" }, disabled: false });
      return ex.liveOp(clean).then(() => assert.deepEqual(posts[posts.length - 1][1], { repo: "/src/acme-web", op: "clean", path: "/w" })).then(() => {
        // a cleanup setting that a person cancelled: the server brings the same page as before,
        // and it is written again, or the select would keep what nobody has
        fakes["rp-config"] = Object.assign(el({}), { contains: () => false });
        ex.writePart("rp-config", "suggest");
        assert.equal(ex.writePart("rp-config", "suggest"), false);
        const box = { querySelector: (q) => (q === "select[data-cleanup-for]" ? { value: "auto", dataset: { cleanupFor: "/src/acme-web" } } : null) };
        return ctx.window.sfDash.postCleanup({ closest: () => box }).then(() => {
          assert.deepEqual(posts[posts.length - 1][1], { repo: "/src/acme-web", op: "cleanup", mode: "auto" });
          assert.equal(ex.writePart("rp-config", "suggest"), true);
        }).then(() => {
          // what the answer of the server says to a person. Without a dialog there is a command
          const told = [], logged = [];
          fakes["toast-status"] = fakes["toast-alert"] = { appendChild() {} };
          fakes["activity-log"] = { firstChild: null, children: [], insertBefore(li) { logged.push([li.said, li.more || ""]); } };
          doc.createElement = (tag) => ({ setAttribute() {}, appendChild(pre) { this.more = pre.textContent; }, tag, querySelector(q) { const at = this; return { set textContent(v) { if (q === ".toast-text") told.push(at.className.split("-")[1] + ": " + v); if (q === "span") at.said = v; }, addEventListener() {} }; } });
          const says = (body) => { ctx.fetch = (url) => (url === "/api/live" ? Promise.resolve({ status: 200, text: () => Promise.resolve(JSON.stringify(body)) }) : new Promise(() => {})); return ex.liveOp(el({ dataset: { key, liveOp: "on", repo: "/src/new" }, disabled: false })); };
          return says({ ok: true }).then(() => says({ ok: false, message: "cancelled; live mode is still off" })).then(() => says({ ok: false })).then(() => says({ ok: false, message: "a rebase is in progress\nsecond line" }))
            .then(() => says({ ok: false, message: "no dialog here; live mode is still off.", command: "stackfork live on /src/new" })).then(() => {
              assert.deepEqual(told, ["ok: done", "ok: cancelled; live mode is still off", "failed: refused", "failed: a rebase is in progress", "failed: no dialog here; live mode is still off. Activity has the command for a terminal."]);
              assert.deepEqual(logged.slice(-2), [["live: a rebase is in progress\nsecond line", ""], ["live: no dialog here; live mode is still off.", "stackfork live on /src/new"]]);
            });
        });
      });
    });
  });
};
