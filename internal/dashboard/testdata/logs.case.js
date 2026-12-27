// The logs of a branch: which lines are errors, the order of the lines, what a
// person asks for, Follow and a reader in the middle, a stream that ends, and logs
// that stay hidden.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;

  // --- one line
  assert.equal(ex.clean("\u001b[33mwarn\u001b[0m: a\u001b]0;title\u0007b\r"), "warn: ab");
  assert.equal(ex.clean("see \u001b]8;;http://x\u001b\\the page\u001b]8;;\u001b\\ now"), "see the page now", "a link of a terminal");
  assert.equal(ex.clean("10 %\r50 %\rdone \u0000\t."), "done \t.", "a progress bar leaves its last state");
  const levels = {
    error: ["error: TypeError: x", "Error: listen EADDRINUSE", "TypeError: Cannot read", "2026-12-26 14:02 UTC [71] ERROR:  relation \"users\" does not exist", "FATAL:  role \"x\" does not exist", "[error] 7#7: connect() failed",
      '{"level":"error","msg":"x"}', '{"level":50,"msg":"x"}', "time=x level=fatal msg=x", "npm ERR! missing script", "Uncaught Exception: x", "GET /invoices/1043 500 in 12 ms", '"POST /a HTTP/1.1" 502 157', "java.lang.IllegalStateException: x", "Traceback (most recent call last):", "sh: npm: not found", "/bin/sh: line 1: vite: command not found", "exit status 127"],
    warn: ["warn: SMTP_HOST is not set", "WARNING: x", "(node:1) DeprecationWarning: x", "[warn] x", '{"level":40}', "level=warning msg=x", "deprecated: use b"],
    "": ["GET /invoices 200 in 34 ms", "GET /500 200 in 3 ms", "0 errors, 0 warnings", '{"level":"info","error":null}', "level=info msg=\"no error: fine\"", "LOG:  statement: SELECT error FROM x", "errors: 0", "ERROR_CODE=0", "app listening on 5000", "", "    at formatTotal (/app/total.js:18:23)", "terror: a film", "GET /a 404 not found", "exit status 0"],
  };
  for (const want of Object.keys(levels)) for (const text of levels[want]) assert.equal(ex.levelOf(text, ""), want, JSON.stringify(text));
  for (const text of ["    at formatTotal (/app/total.js:18:23)", '  File "/app/a.py", line 3', "Caused by: x", "    ... 12 more", "   12 | const a"]) assert.equal(ex.levelOf(text, "error"), "error", text);
  assert.equal(ex.levelOf("GET / 200", "error"), "", "the line after a stack is not one of it");

  // --- a page, with rows of 10 px in a box of 100 px
  const byId = {};
  function node(tag) {
    return {
      tag, children: [], parent: null, dataset: {}, attrs: {}, hidden: false, text: "", on: {}, className: { baseVal: "" }, clientHeight: 100, top: 0,
      get end() { return Math.max(0, this.scrollHeight - this.clientHeight); }, // as far as it scrolls
      get scrollTop() { return Math.min(this.top, this.end); }, set scrollTop(v) { this.top = Math.max(0, Math.min(v, this.end)); },
      get textContent() { return this.text + this.children.map((c) => (typeof c === "string" ? c : c.textContent)).join(""); },
      set textContent(v) { this.children = []; this.text = v; },
      set innerHTML(v) { this.children = []; this.text = v; },
      append(...all) { all.forEach((c) => { if (c.tag === "fragment") { c.children.splice(0).forEach((x) => { x.parent = null; this.append(x); }); return; } if (typeof c !== "string") { c.remove(); c.parent = this; } this.children.push(c); }); },
      before(c) { c.remove(); c.parent = this.parent; this.parent.children.splice(this.parent.children.indexOf(this), 0, c); },
      remove() { if (this.parent) this.parent.children.splice(this.parent.children.indexOf(this), 1); this.parent = null; },
      get isConnected() { return !!this.parent; },
      get rows() { return this.children.filter((c) => c.className === "ln" && !c.hidden); },
      get scrollHeight() { return this.rows.length * 10; },
      get offsetTop() { return this.parent.rows.indexOf(this) * 10; }, offsetHeight: 10,
      setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k] === undefined ? null : this.attrs[k]; }, removeAttribute(k) { delete this.attrs[k]; },
      addEventListener(type, f) { this.on[type] = f; }, focus() { doc.activeElement = this; }, querySelector() { return node("found"); },
    };
  }
  const $ = (id) => byId[id] || (byId[id] = node(id));
  const pills = ["", "app", "db", "host:web"].map((of) => { const p = node("a"), n = node("n"); p.dataset.logOf = of; p.querySelector = () => n; p.n = n; return p; });
  doc.getElementById = $;
  doc.createElement = node;
  doc.createDocumentFragment = () => node("fragment");
  doc.querySelectorAll = (sel) => (sel === "#branch-logs [data-log-of]" ? pills : []);
  doc.visibilityState = "visible";
  let seen = null, frames = [];
  doc.addEventListener = (type, f) => { if (type === "visibilitychange") seen = f; };
  ctx.requestAnimationFrame = (f) => frames.push(f);
  let later = null; // the timer of a stream that says nothing
  ctx.setTimeout = (f, ms) => { later = { f, ms }; return later; };
  ctx.clearTimeout = (t) => { if (t === later) later = null; };
  const draw = () => { for (let i = 0; i < 3; i++) frames.splice(0).forEach((f) => f()); };
  ctx.TextDecoder = TextDecoder;
  ctx.AbortController = AbortController;
  let ahead = 0; // of the clock of the page
  ctx.Date = class extends Date { static now() { return Date.now() + ahead; } };
  const said = [], copied = [];
  let checked = null;
  ctx.window.sfDash = { log: (m) => said.push(m), copyText: (text) => copied.push(text) };
  ctx.window.sfSecrets = { check: (repo) => { said.push("check " + repo); return new Promise((r) => { checked = r; }); } };

  const streams = [];
  ctx.fetch = (url, opts) => new Promise((ok, no) => {
    const chunks = [], waiting = [];
    const s = { url, signal: opts.signal, gone: false,
      open(status, text, needs) { ok({ ok: status === 200, status: status || 200, headers: { get: () => (needs === undefined ? (status === 409 ? "secret-check" : null) : needs) }, text: () => Promise.resolve(text || ""), body: { getReader: () => ({ read: () => (chunks.length ? Promise.resolve(chunks.shift()) : new Promise((r) => waiting.push(r))) }) } }); },
      give(got) { if (waiting.length) waiting.shift()(got); else chunks.push(got); },
      send(...lines) { this.give({ value: new TextEncoder().encode(lines.map((l) => JSON.stringify(l) + "\n").join("")) }); },
      end() { this.give({ done: true }); } };
    opts.signal.addEventListener("abort", () => { s.gone = true; no(new Error("aborted")); });
    streams.push(s);
  });
  const last = () => streams[streams.length - 1];
  const next = () => new Promise((r) => setTimeout(r, 5)).then(draw);
  const at = (s, n) => "2026-12-26T14:02:" + String(s).padStart(2, "0") + "." + String(n || 0).padStart(9, "0") + "Z";
  const line = (service, s, text, more) => Object.assign({ service, time: at(s), text }, more);
  const box = $("log-box"), texts = () => box.rows.map((r) => r.children[4].textContent).join(" | ");
  const set = (id, type, value) => { $(id).value = value; $(id).on[type]({ target: $(id) }); draw(); };

  // --- the log of a step of a run
  const pre = node("pre"), shown = () => pre.children.filter((c) => typeof c !== "string").map((c) => (c.dataset.level ? "!" : "") + c.textContent).join(" | ");
  ex.write(pre, "> tsx seed.ts\n\u001b[31mError: boom\u001b[0m\n");
  const kept = pre.children[1];
  assert.deepEqual([shown(), pre.textContent], ["> tsx seed.ts | !Error: boom | ", "> tsx seed.ts\nError: boom\n"]);
  ex.write(pre, "> tsx seed.ts\n\u001b[31mError: boom\u001b[0m\n    at a (b.ts:1)\nexit status 1\n");
  assert.equal(pre.textContent, "> tsx seed.ts\nError: boom\n    at a (b.ts:1)\nexit status 1\n");
  assert.equal(shown(), "> tsx seed.ts | !Error: boom |  | !    at a (b.ts:1) | !exit status 1 | ");
  assert.equal(pre.children[1], kept, "a log that grew keeps the lines that a person can have selected");
  ex.write(pre, "another\n");
  assert.equal(pre.textContent, "another\n");

  ex.wire();
  ex.open("sf-a", "");
  assert.equal(last().url, "/api/logs?follow=1&tail=500&project=sf-a");
  assert.equal($("log-none").textContent, "Reading\u2026");
  last().open(200);
  return next().then(() => {
    assert.equal($("log-none").textContent, "No output yet.");
    // each container sends its last lines at once, and a local app has one time for its file
    last().send(line("app", 1, "one"), line("app", 5, "error: four"), line("app", 5, "    at x (y)"));
    last().send(line("db", 2, "two"), line("db", 9, "last"), line("host:web", 4, "Three a", { before: true }), line("host:web", 4, "three b"), { text: "db-1 exited with code 0" });
    return next();
  }).then(() => {
    assert.equal(texts(), "one | two | Three a | three b | error: four |     at x (y) | last | db-1 exited with code 0");
    assert.deepEqual(box.rows.map((r) => r.dataset.level || ""), ["", "", "", "", "error", "error", "", ""]);
    assert.deepEqual(box.rows.slice(2, 4).map((r) => !!r.children[0].textContent), [false, true], "a line has a time only when somebody knows it");
    assert.deepEqual(pills.map((p) => p.n.textContent), ["8", "3", "2", "2"]);
    assert.equal($("log-word").textContent + ". " + $("log-count").textContent, "Following. 8 lines. Secrets stay masked.");

    // --- what a person asks for
    ex.open("sf-a", "app");
    assert.equal(streams.length, 1, "another service is the same stream");
    assert.equal(texts(), "one | error: four |     at x (y) | db-1 exited with code 0");
    assert.deepEqual(pills.map((p) => p.attrs["aria-current"]), [undefined, "true", undefined, undefined]);
    ex.open("sf-a", "");
    set("log-level", "change", "error");
    assert.equal(texts(), "error: four |     at x (y)");
    set("log-level", "change", "all");
    set("log-find", "input", " THREE ");
    assert.equal(texts(), "Three a | three b");
    assert.deepEqual(box.rows[0].children[4].children.map((c) => (typeof c === "string" ? c : "<" + c.textContent + ">")), ["", "<Three>", " a"]);
    assert.match($("log-count").textContent, /^2 of 8 lines\./);
    $("log-copy").on.click({ currentTarget: null });
    assert.deepEqual(copied, ["web Three a\n" + at(4) + " web three b"]);
    set("log-find", "input", "nothing like it");
    assert.equal($("log-none").textContent, "No line matches.");
    set("log-find", "input", "");
    assert.equal(box.rows.length, 8);
    assert.deepEqual(box.rows.map((r) => !!r.children[0].textContent), [true, true, false, true, true, true, true, false], "nobody knows when docker said its words");

    // --- Follow, and a person who reads in the middle
    last().send(...Array.from({ length: 30 }, (_, i) => line("app", 10 + i, "row " + i)));
    return next();
  }).then(() => {
    assert.equal(box.scrollTop, box.end, "it stays at the end");
    for (const [top, word] of [[120, "Paused"], [box.end, "Following"], [120, "Paused"]]) {
      box.scrollTop = top;
      box.on.scroll();
      assert.equal($("log-word").textContent, word, "also back at the very place that the page chose");
    }
    last().send(line("app", 50, "new"), line("db", 3, "late"));
    return next();
  }).then(() => {
    assert.equal(box.scrollTop, 130, "a line that goes above does not move the one that they read");
    assert.match($("log-count").textContent, /^2 new lines\. 40 lines\./);
    // the browser tells of a scroll that the page did itself
    $("log-find").on.input({ target: { value: "late" } }); // one line is left, at the top
    box.on.scroll();
    assert.equal($("log-word").textContent, "Paused", "a search that leaves one line is not a scroll to the end");
    set("log-find", "input", "");
    box.scrollTop = box.end;
    box.on.scroll();
    assert.equal($("log-word").textContent, "Following", "back at the end it follows again");
    $("log-follow").on.click();
    assert.equal($("log-word").textContent, "Paused");
    $("log-follow").on.click();
    draw();
    assert.equal(box.scrollTop, box.end);
    last().send(...Array.from({ length: 2100 }, (_, i) => line("app", 51, "many " + i)));
    return next();
  }).then(() => {
    assert.deepEqual([box.rows.length, box.rows[0].children[4].textContent, box.rows[1999].children[4].textContent], [2000, "many 100", "many 2099"], "the page keeps the newest");
    assert.match($("log-count").textContent, /2,000 lines, the newest ones/);
    ex.poll(true);
    assert.equal($("log-word").textContent, "Nothing runs");
    ex.poll(false);

    // --- lines that come late: the newest ones stay, whatever comes first
    ex.close();
    ex.open("sf-a", "");
    last().open(200);
    return next();
  }).then(() => {
    last().send(line("db", 59, "the newest"));
    last().send(...Array.from({ length: 5000 }, (_, i) => line("app", 2, "old " + i)));
    return next();
  }).then(() => {
    assert.deepEqual([box.rows.length, box.rows[0].children[4].textContent, box.rows[1999].children[4].textContent], [2000, "old 3001", "the newest"]);
    last().send(line("db", 1, "too old"), line("host:web", 30, "between"));
    return next();
  }).then(() => {
    assert.deepEqual([box.rows.length, box.rows[0].children[4].textContent, box.rows[1998].children[4].textContent], [2000, "old 3002", "between"]);

    // --- a reader who scrolls up while every picture brings lines
    const frame = () => frames.splice(0).forEach((f) => f());
    const round = (i) => {
      last().send(line("app", 59, "more " + i));
      return new Promise((r) => setTimeout(r, 5)).then(() => {
        frame();
        box.on.scroll(); // of the page itself
        assert.equal($("log-word").textContent, "Following");
        if (i < 5) return round(i + 1);
        box.scrollTop -= 100;
        box.on.scroll();
        assert.equal($("log-word").textContent, "Paused", "a scroll counts at once");
      });
    };
    return round(0);
  }).then(() => {
    // the picture comes before the browser tells of the scroll
    $("log-follow").on.click();
    last().send(line("app", 59, "one more"));
    return next();
  }).then(() => {
    assert.equal($("log-word").textContent, "Following");
    box.scrollTop -= 700;
    const at = box.scrollTop;
    last().send(line("app", 59, "and one more"));
    return next().then(() => assert.deepEqual([$("log-word").textContent, box.scrollTop], ["Paused", at - 10], "one line at the top made place for it"));
  }).then(() => {
    box.scrollTop = box.end;
    box.on.scroll();
    assert.equal($("log-word").textContent, "Following");

    // --- one letter that is there a million times
    const x = "x".repeat(65536);
    last().send(line("app", 59, x), line("app", 59, "\u0130 ERROR: x"));
    return next().then(() => {
      set("log-find", "input", "x");
      const found = box.rows.map((r) => r.children[4]), marks = (el) => el.children.filter((c) => c.tag === "mark").length;
      assert.deepEqual([found.length, marks(found[0]), found[0].textContent === x, marks(found[1])], [2, 100, true, 1]);
      set("log-find", "input", "o");
      const all = box.rows.reduce((n, r) => n + marks(r.children[4]), 0);
      assert.deepEqual([all, box.rows.length], [1999, 1997]);
      last().send(...Array.from({ length: 60 }, () => line("app", 59, "o".repeat(200))));
      return next();
    }).then(() => {
      const marked = box.rows.map((r) => r.children[4].children.filter((c) => c.tag === "mark").length);
      assert.equal(marked.reduce((a, b) => a + b, 0), 4000);
      assert.deepEqual([box.rows.length, box.rows[box.rows.length - 1].children[4].textContent], [1997, "o".repeat(200)], "a line without marks shows");
      set("log-find", "input", "error"); // a letter before it has another length in small letters
      assert.deepEqual(box.rows[0].children[4].children.map((c) => (typeof c === "string" ? c : "<" + c.textContent + ">")), ["\u0130 ", "<ERROR>", ": x"]);
      set("log-find", "input", "a.b(");
      assert.equal(box.rows.length, 0, "the words are not a pattern");
      set("log-find", "input", "");
    });
  }).then(() => {
    // --- a stream that ends, and one that comes again with the same lines
    ahead = 60000;
    last().send(line("app", 59, "on its way"));
    last().end();
    return new Promise((r) => setTimeout(r, 5)); // no picture comes meanwhile
  }).then(() => {
    assert.equal(streams.length, 3, "one that was open for long starts again at once: the branch has other secrets");
    assert.match(last().url, /tail=2000&/, "it has as many lines as the page had");
    last().open(200);
    last().send(line("app", 59, "on its way"));
    return next();
  }).then(() => {
    assert.equal(texts(), "on its way", "the new stream has the last lines itself, once");
    last().end();
    return next();
  }).then(() => {
    assert.equal($("log-word").textContent, "Not connected", "one that ends at once waits for the next poll");
    assert.equal(texts(), "on its way", "what is there stays");
    ex.poll(false);
    assert.equal(streams.length, 4);
    last().open(500, "docker: boom");
    return next();
  }).then(() => {
    assert.match($("log-count").textContent, /The logs stopped: docker: boom\. It is tried again/);
    ex.poll(false);
    last().open(409, "another conflict", ""); // not the one that a check solves
    return next();
  }).then(() => {
    assert.match($("log-count").textContent, /The logs stopped: another conflict\. It is tried again/);
    assert.deepEqual([$("log-page").hidden, $("log-gate").hidden], [false, true]);
    ex.poll(false);
    last().open(200, "", "secret-check"); // only a refusal hides them
    return next();
  }).then(() => {
    assert.deepEqual([$("log-page").hidden, $("log-gate").hidden, texts()], [false, true, "on its way"]);
    assert.equal(later.ms, 5000);
    later.f();
    assert.deepEqual([texts(), $("log-none").textContent], ["", "No output yet."], "the lines of a stream that says nothing are gone");
    last().send(line("app", 59, "after"));
    return next();
  }).then(() => {
    assert.equal(texts(), "after");
    later.f();
    assert.equal(texts(), "after");
    // a local app that was added has a file of its own
    ex.written();
    assert.equal(streams.length, 6);
    pills.push(Object.assign(node("a"), { dataset: { logOf: "host:api" }, querySelector: () => node("n") }));
    ex.written();
    assert.equal(streams.length, 7);
    assert.equal(streams[5].gone, true);

    // --- a page that nobody sees has no stream, also when it only opens
    doc.visibilityState = "hidden";
    seen();
    assert.equal(last().gone, true);
    ex.poll(false);
    assert.equal(streams.length, 7);
    doc.visibilityState = "visible";
    seen();
    assert.equal(streams.length, 8);
    last().open(200);
    return next();
  }).then(() => {
    // a person reads something above, looks at another page, and comes back
    last().send(...Array.from({ length: 40 }, (_, i) => line("app", 53, "row " + i)));
    return next();
  }).then(() => {
    box.scrollTop = 120;
    box.on.scroll();
    const reads = box.rows[12].textContent;
    doc.visibilityState = "hidden";
    seen();
    assert.equal(last().gone, true);
    assert.equal(box.rows.length, 40, "what is there stays");
    doc.visibilityState = "visible";
    seen();
    assert.equal(streams.length, 9);
    last().open(200);
    last().send(...Array.from({ length: 50 }, (_, i) => line("app", 53, i < 10 ? "older " + i : "row " + (i - 10))));
    return next().then(() => assert.equal(box.rows[box.scrollTop / 10].textContent, reads, "the reader is at the same line of the new stream"));
  }).then(() => {
    // one that opens while nobody sees it waits
    ex.close();
    doc.visibilityState = "hidden";
    ex.open("sf-a", "");
    assert.equal(streams.length, 9);
    doc.visibilityState = "visible";
    seen();
    assert.equal(streams.length, 10);
    last().open(200);
    last().send(line("app", 54, "a line"));
    return next();
  }).then(() => {
    // --- hidden logs
    assert.equal(texts(), "a line");
    ahead += 60000;
    last().end();
    return next();
  }).then(() => {
    $("log-gate-note").textContent = "1Password may ask you to unlock it."; // of the card
    last().open(409, "<section>");
    return next();
  }).then(() => {
    assert.deepEqual([$("log-page").hidden, $("log-gate").hidden, $("log-gate").textContent, box.rows.length], [true, false, "<section>", 0], "what was on the page goes");
    ex.poll(false);
    assert.equal(streams.length, 11, "a poll does not ask while they are hidden");
    const b = node("button");
    b.dataset.repo = "/r/acme";
    const click = () => $("log-gate").on.click({ target: { closest: () => b } });
    click();
    click();
    assert.deepEqual(said, ["secrets: checking for the logs of sf-a", "check /r/acme"], "one check at a time");
    checked({ ok: false, message: "a check is already running" });
    return next().then(() => { assert.match($("log-gate-note").textContent, /did not run: a check is already running/); click(); checked({ ok: true }); return next(); });
  }).then(() => {
    assert.equal(streams.length, 12);
    assert.deepEqual([$("log-page").hidden, $("log-gate").hidden, $("log-gate-note").textContent], [true, false, "Checking\u2026"], "the card stays until the logs are there");
    $("log-gate-note").textContent = "Unlock 1Password, then check again.";
    last().open(409, "<section>");
    return next();
  }).then(() => {
    assert.equal($("log-gate-note").textContent, "The check ran, and a value is still missing. Unlock 1Password, then check again.");
    $("log-gate").on.click({ target: { closest: () => Object.assign(node("button"), { dataset: { repo: "/r/acme" } }) } });
    checked({ ok: true });
    return next();
  }).then(() => {
    last().open(200);
    return next();
  }).then(() => {
    assert.deepEqual([$("log-page").hidden, $("log-gate").hidden, doc.activeElement], [false, true, box]);
    ex.open("sf-b", "db");
    assert.equal(streams[12].gone, true);
    assert.equal(last().url.split("project=")[1], "sf-b");
    assert.equal(box.rows.length, 0, "another branch starts empty");
    ex.close();
    assert.equal(last().gone, true);
    ex.poll(false);
    assert.equal(streams.length, 14, "nothing is asked for a tab that does not show");
  });
};
