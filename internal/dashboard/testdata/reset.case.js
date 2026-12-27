// The actions of a repository, and what comes from a question: a reset and a removal, of one
// environment or of a group (ask.js), show nothing on the page before the person agreed in macOS.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;

  // --- a page with one button, and answers that come piece by piece
  const said = [], toasts = [], tones = [], posts = [], reads = [], enc = new TextEncoder();
  ctx.TextDecoder = TextDecoder;
  doc.getElementById = (id) => (id === "status-text" ? { set textContent(v) { said.push(v); } } : id === "status-when" ? {} : id === "activity-log" ? { firstChild: null, children: [], insertBefore() {} } : /^toast-/.test(id) ? { appendChild() {} } : null);
  // a line of the log has its tone in an icon, and a toast in its class
  doc.createElement = () => ({ className: "", textContent: "", setAttribute() {}, set innerHTML(v) { tones.push("log " + (/class="g g-(\w+)"/.exec(v) || ["", "none"])[1]); },
    querySelector(sel) { return sel !== ".toast-text" ? { addEventListener() {} } : { set textContent(v) { toasts.push(v); tones[tones.length - 1] = this.of.className; }, of: this }; }, classList: { contains: () => true }, remove() { this.gone = true; } });
  // what a script puts before an element is there until it is removed
  const place = { get previousElementSibling() { return this.put && !this.put.gone ? this.put : null; }, insertAdjacentElement(_where, e) { this.put = e; } };
  const make = (data) => {
    const anchor = Object.create(place);
    return { anchor, dataset: data, disabled: false, attrs: {}, innerHTML: "Reset", classList: { contains: (c) => c === "menu-item" }, closest: () => anchor,
      getAttribute(k) { return this.attrs[k] || null; }, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; } };
  };
  let live = [];
  const beside = (b) => (b.closest(".menu-anchor") || b).previousElementSibling;
  doc.querySelectorAll = (sel) => (sel === "[data-repo-action]" ? live : sel === ".row-progress" ? live.map(beside).filter(Boolean) : []);
  ctx.fetch = (url, opts) => {
    if (url === "/api/instances") reads.push(url);
    if (url !== "/api/actions") return new Promise(() => {}); // what comes back is not under test
    return new Promise((ok, no) => {
      let give = null;
      const waits = [], push = (c) => { if (give) { const g = give; give = null; g(c); } else waits.push(c); };
      posts.push({ body: JSON.parse(opts.body), fail: () => no(new Error("network")),
        plain: (status, body) => ok({ ok: status === 200, status, headers: { get: () => "application/json" }, json: () => Promise.resolve(body) }),
        stream: () => ok({ ok: true, status: 200, headers: { get: () => "application/x-ndjson" }, body: { getReader: () => ({ read: () => new Promise((r) => { if (waits.length) r(waits.shift()); else give = r; }) }) } }),
        send: (text) => push({ done: false, value: enc.encode(text) }), end: () => push({ done: true }) });
    });
  };
  const next = () => new Promise((r) => setImmediate(() => setImmediate(() => setImmediate(() => setImmediate(r)))));
  const asked = () => { const got = []; return { got, approved: () => got.push("approved"), refused: (o) => got.push((o.cancelled ? "cancelled " : "refused ") + o.message) }; };
  const last = () => posts[posts.length - 1], take = (a) => a.splice(0);
  const busy = (b) => { assert.equal(b.disabled, false, "a disabled button would lose the focus"); return b.attrs["aria-busy"] === "true"; };
  const progress = (b) => (beside(b) ? beside(b).textContent : "");

  ex.state.inventory = { docker: {}, proxy: {}, instances: [{ project: "sf-a", app: "acme-web", branch: "fix/login", root: "/r" }] };
  const btn = make({ repoAction: "reset", project: "sf-a", repo: "/src/a", path: "/src/a/.worktrees/x", key: "k" });
  live = [btn];
  let q = asked();
  ex.runRepoAction(btn, q);
  assert.deepEqual([last().body, busy(btn), progress(btn), said], [{ action: "reset", repo: "/src/a", path: "/src/a/.worktrees/x", branch: "", project: "sf-a" }, false, "", []], "the row says nothing yet");
  last().stream();
  last().send('{"ok":false,"message":"cancelled; nothing was changed","cancelled":true}\n');
  last().end();
  return next().then(() => {
    assert.deepEqual([q.got, busy(btn), progress(btn), said], [["cancelled cancelled; nothing was changed"], false, "", []], "a no is no failure");

    // agreed: the row says what happens, in pieces that end anywhere
    q = asked();
    ex.runRepoAction(btn, q);
    last().stream();
    last().send('{"line":"trusted the host steps on this machine"}\n{"approved":tr'); // it asked about the commands too
    return next();
  }).then(() => {
    assert.deepEqual([q.got, busy(btn), take(reads).length, take(said)], [[], false, 0, ["acme-web / fix/login reset: trusted the host steps on this machine"]], "a line is no answer");
    last().send('ue}\n{"line":"removing sf-a with its volumes"}\n');
    return next();
  }).then(() => {
    assert.equal(take(reads).length, 1, "the page looks at once");
    assert.deepEqual([q.got, busy(btn), progress(btn), Object.keys(ex.state.starts)], [["approved"], true, "removing sf-a with its volumes", ["k"]]);
    last().send('{"run":{"id":7,"project":"sf-a","steps":[]}}\n');
    return next();
  }).then(() => {
    assert.equal(take(reads).length, 1, "and again for the steps of the run");
    last().send('{"step":{"id":"up","state":"running"}}\n{"ok":false,"message":"up failed","failed_step":"up","run":7}'); // no line break at the end
    last().end();
    return next();
  }).then(() => {
    assert.deepEqual([q.got, busy(btn), progress(btn), Object.keys(ex.state.starts)], [["approved"], false, "", []], "the question is over: the rest is on the row");
    assert.deepEqual([take(said).slice(-1), take(toasts)], [["acme-web / fix/login reset: failed - up failed"], ["acme-web / fix/login reset failed at step up"]], "its page has the step and the log");

    // refused at once, a dashboard that stops, and one that does not answer
    q = asked();
    ex.runRepoAction(btn, q);
    last().plain(409, { ok: false, message: "another action is still running" });
    return next();
  }).then(() => {
    ex.runRepoAction(btn, q);
    last().stream();
    last().end();
    return next();
  }).then(() => {
    ex.runRepoAction(btn, q);
    last().fail();
    return next();
  }).then(() => {
    ex.runRepoAction(btn, q);
    last().plain(500, {});
    return next();
  }).then(() => {
    assert.deepEqual([q.got, said.concat(toasts), busy(btn)], [["refused another action is still running", "refused the dashboard stopped before it was done", "refused network", "refused refused (status 500)"], [], false]);

    // without a question it begins at once, as a Start does
    ex.runRepoAction(btn);
    assert.deepEqual([busy(btn), progress(btn), said], [true, "resetting\u2026", ["acme-web / fix/login reset: started"]]);
    last().stream();
    last().send('{"approved":true}\n{"ok":true,"message":"reset a"}\n');
    last().end();
    return next();
  }).then(() => {
    assert.deepEqual([busy(btn), take(said), take(toasts)], [false, ["acme-web / fix/login reset: started", "acme-web / fix/login reset: done - reset a"], ["acme-web / fix/login reset is done"]]);
    // it began, and the dashboard stopped. The page asks what is there now
    ex.runRepoAction(btn);
    take(reads);
    last().stream();
    last().end();
    return next();
  }).then(() => {
    const text = "acme-web / fix/login reset: the dashboard stopped before it was done";
    assert.deepEqual([busy(btn), take(said).slice(1), take(toasts), take(reads).length], [false, [text], [text], 1]);
    const fetches = make({ repoAction: "fetch", repo: "/src/a", key: "f" });
    ex.runRepoAction(fetches);
    last().plain(200, { ok: true, message: "fetched a" });
    return next();
  }).then(() => {
    assert.deepEqual([take(said), take(toasts)], [["a fetch: started", "a fetch: fetched a"], ["a fetch: fetched a"]]);
    ex.runRepoAction(make({ repoAction: "fetch", repo: "/src/a", key: "f" }));
    last().plain(200, { ok: false, message: "no upstream" });
    return next();
  }).then(() => {
    assert.deepEqual([take(said).pop(), take(toasts)], ["a fetch: no upstream", ["a fetch: no upstream"]]);

    // --- a removal: the server says in the state of the branch that it goes
    const rm = make({ ask: "remove", project: "sf-a", key: "sf-a/menu/remove" });
    live = [rm];
    q = asked();
    ctx.location.hash = "#environment/sf-a/runs";
    take(reads);
    ex.removeBranch(rm, q);
    assert.deepEqual(last().body, { action: "remove", project: "sf-a" });
    last().stream();
    last().send('{"line":"looking"}\n{"approved":true}\n');
    return next().then(() => {
      assert.deepEqual([q.got, take(reads).length, take(said)], [["approved"], 1, ["acme-web / fix/login: looking"]], "the page looks at once");
      last().send('{"line":"Container sf-a-db-1 Removed"}\n');
      return next();
    }).then(() => {
      assert.deepEqual([take(said), reads.length], [["acme-web / fix/login: Container sf-a-db-1 Removed"], 0]);
      last().send('{"ok":true,"message":"removed acme-web fix/login"}\n');
      last().end();
      return next();
    }).then(() => {
      assert.deepEqual([take(said), take(toasts), ctx.location.hash, take(reads).length], [["acme-web / fix/login removed, with its data"], ["acme-web / fix/login removed, with its data"], "#environments", 1], "its page is gone too");

      // one that fails after the yes, and the page of another branch stays
      ctx.location.hash = "#environment/sf-b";
      ex.removeBranch(rm, q);
      last().stream();
      last().send('{"approved":true}\n{"ok":false,"message":"down exited with status 7"}\n');
      last().end();
      return next();
    }).then(() => {
      assert.deepEqual([take(said), take(toasts), ctx.location.hash, take(reads).length], [["acme-web / fix/login was not removed: down exited with status 7"], ["acme-web / fix/login was not removed: down exited with status 7"], "#environment/sf-b", 2]);
      ex.removeBranch(rm, q);
      last().stream();
      last().send('{"approved":true}\n');
      last().end();
      return next();
    }).then(() => {
      assert.deepEqual(take(said), ["acme-web / fix/login: the dashboard stopped before it was done"]);
      ex.removeBranch(rm, q);
      last().stream();
      last().send('{"approved":true}\n{"ok":true,"message":"removed acme-web fix/login"}\n');
      last().end();
      return next();
    }).then(() => {
      assert.deepEqual([take(said), ctx.location.hash], [["acme-web / fix/login removed, with its data"], "#environment/sf-b"], "who looks at another page stays there");
      take(q.got);
      take(reads);
      ex.removeBranch(rm, q);
      last().plain(404, { ok: false, message: "This environment is not in the list any more." });
      return next();
    }).then(() => {
      ex.removeBranch(rm, q);
      last().fail();
      return next();
    }).then(() => assert.deepEqual([q.got, said, reads.length], [["refused This environment is not in the list any more.", "refused network"], [], 0], "nothing began"));
  }).then(() => {

    // --- a group of environments: the ones of the question, one after the other. Its button
    // says that it goes on, the other groups wait, and the page looks after each of them
    const group = (service) => Object.defineProperty(Object.assign(make({ ask: "prune", action: "prune", service, doing: "Removing\u2026", key: "disk/preview/" + service }), { innerHTML: "Preview" }), "textContent", { set(v) { this.innerHTML = v; } });
    const stopped = group("stopped"), all = group("all"), free = Object.assign(group("cache"), { dataset: { action: "free-space", service: "cache" } }), look = doc.querySelectorAll;
    doc.querySelectorAll = (sel) => (/\[data-action\]$/.test(sel) ? [stopped, all, free] : look(sel));
    const looks = () => [stopped, all, free].map((b) => [b.innerHTML, busy(b)].join()).join(" ");
    q = asked();
    take(toasts);
    ex.removeMany(stopped, q, ["sf-a", "sf-b"]);
    assert.deepEqual(last().body, { action: "prune", service: "stopped", also: ["sf-a", "sf-b"] });
    last().stream();
    last().send('{"line":"looking"}\n');
    return next().then(() => {
      assert.deepEqual([looks(), take(said), reads.length], ["Preview,false Preview,false Preview,false", ["looking"], 0], "nobody agreed yet");
      last().send('{"approved":true}\n');
      return next();
    }).then(() => {
      assert.deepEqual([looks(), take(q.got), take(reads).length], ["Removing\u2026,true Preview,true Preview,false", ["approved"], 1]);
      last().send('{"line":"acme-web / one removed"}\n');
      return next();
    }).then(() => {
      assert.deepEqual([looks(), take(said), take(reads).length], ["Removing\u2026,true Preview,true Preview,false", ["acme-web / one removed"], 1], "one less in the list");
      take(tones);
      last().send('{"line":"acme-web / two was not removed: volume is in use"}\n{"ok":false,"message":"1 of 2 environments not removed. acme-web / two: volume is in use"}\n');
      last().end();
      return next();
    }).then(() => {
      assert.deepEqual([looks(), take(said).pop(), take(toasts), take(reads).length], ["Preview,false Preview,false Preview,false", "1 of 2 environments not removed. acme-web / two: volume is in use", ["1 of 2 environments not removed. acme-web / two: volume is in use"], 2]);
      assert.deepEqual(take(tones), ["log off", "log failed", "toast toast-failed"]);
      ex.removeMany(stopped, q, ["sf-b"]);
      last().stream();
      last().send('{"approved":true}\n{"ok":true,"message":"removed 1 environment"}\n');
      last().end();
      return next();
    }).then(() => {
      assert.deepEqual([looks(), take(said), take(toasts), take(q.got), take(tones)], ["Preview,false Preview,false Preview,false", ["Removed 1 environment"], ["Removed 1 environment"], ["approved"], ["log ok", "toast toast-ok"]]);
      take(reads);
      ex.removeMany(stopped, q, ["sf-b"]);
      last().stream();
      last().send('{"approved":true}\n');
      last().end();
      return next();
    }).then(() => {
      assert.deepEqual([looks(), take(said), take(q.got), take(reads).length, take(tones)], ["Preview,false Preview,false Preview,false", ["the dashboard stopped before it was done"], ["approved"], 2, ["log failed", "toast toast-failed"]]);
      take(toasts);
      ex.removeMany(stopped, q, []);
      last().plain(409, { ok: false, message: "they changed since the question. Nothing was removed" });
      return next();
    }).then(() => {
      ex.removeMany(stopped, q, ["sf-b"]);
      last().fail();
      return next();
    }).then(() => {
      assert.deepEqual([q.got, said, toasts, reads.length], [["refused they changed since the question. Nothing was removed", "refused network"], [], [], 0], "nothing began");
      doc.querySelectorAll = look;
    });
  }).then(() => {
    // the other actions of a repository say what they do, on their button and for a screen
    // reader. The words come back with their icon, also on a button that a poll wrote meanwhile
    const plain = (action) => Object.defineProperty(Object.assign(Object.create(place), make({ repoAction: action, repo: "/src/a", key: action }), { innerHTML: "<svg></svg>Go", classList: { contains: () => false }, closest: () => null }), "textContent", { set(v) { this.innerHTML = v; } });
    const looks = (b) => [b.innerHTML, busy(b), progress(b)].join();
    const says = (action) => { const b = plain(action); live = [b]; ex.runRepoAction(b); return looks(b); };
    assert.deepEqual(["start", "worktree-add", "fetch"].map(says), ["Starting\u2026,true,starting\u2026", "Creating\u2026,true,creating\u2026", "Fetching\u2026,true,fetching\u2026"]);
    const written = plain("fetch");
    live = [written];
    ex.paintStarts();
    assert.equal(looks(written), "Fetching\u2026,true,fetching\u2026");
    last().plain(200, { ok: true, message: "fetched a" });
    return next().then(() => assert.equal(looks(written), "<svg></svg>Go,false,"));
  });
};
