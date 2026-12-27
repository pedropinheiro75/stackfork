// Settings: a change is saved at once, its row says why when the server refuses, the last choice
// of a list stays, and nothing that comes late takes something away from a person.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const next = () => new Promise((r) => setImmediate(() => setImmediate(r))), take = (l) => l.splice(0);
  const wrote = [], posts = [], said = [], busy = [], forgot = [], gets = [], lists = {};
  let writes = () => {}; // what an answer puts on the page
  let held = null; // the answers wait here when a test wants to give them
  ctx.fetch = (url) => new Promise((ok, no) => gets.push({ url, ok: (html) => ok({ ok: true, text: () => Promise.resolve(html) }), status: (n) => ok({ ok: false, status: n }), no: () => no(new Error("gone")) }));
  let answer = { ok: true, body: { ok: true, message: "saved" } };
  const reply = (a) => (a ? Promise.resolve({ ok: a.ok, json: () => Promise.resolve(a.body) }) : Promise.reject(new Error("no answer")));
  ctx.window.sfDash = { writeParts: (html) => { wrote.push(html); writes(); }, log: (m, tone) => said.push(tone + " " + m), forgetPart: (id) => forgot.push(id), sentence: (s) => s.charAt(0).toUpperCase() + s.slice(1), setBusy(el, on) { busy.push(on); el.attrs["aria-busy"] = on ? "true" : null; }, poll: () => { said.push("poll"); return Promise.resolve(); },
    post: (url, body) => { assert.equal(url, "/api/config"); posts.push(body.op + " " + body.value); return held ? new Promise((ok, no) => held.push((a) => reply(a).then(ok, no))) : reply(answer); } };
  ctx.window.sfRepositories = { refresh: () => said.push("the list again") };
  ctx.window.setTheme = (theme) => said.push("theme " + theme);

  // a control in a row of the page, and in a part when the server wrote it
  const row = () => { const error = { textContent: "from before" }; return { error, querySelector: (sel) => (sel === ".form-error" ? error : null) }; };
  const control = (r, part, more) => Object.assign({ attrs: {}, dataset: {}, getAttribute(k) { return this.attrs[k] || null; }, matches: () => false, closest(sel) { return { ".set": r, "[id^=settings-]": part && { id: part } }[sel] || (sel === more.is ? this : null); } }, more);
  const page = { listeners: {}, addEventListener(type, f) { this.listeners[type] = f; }, querySelector: (sel) => lists[/^select\[data-config-op="(.+)"\]$/.exec(sel)[1]] };
  doc.getElementById = (id) => (id === "view-settings" ? page : null);
  const anywhere = {};
  doc.addEventListener = (type, f) => { anywhere[type] = f; };
  ex.wire();
  const fire = (type, target) => { let stopped = false; page.listeners[type]({ target, preventDefault() { stopped = true; } }); return stopped; };
  const settle = () => next().then(next).then(() => { gets.splice(0).forEach((g) => { assert.equal(g.url, "/fragments/settings"); g.ok("what is set"); }); return next(); }).then(next);

  // one answer after the other
  ex.refresh();
  ex.refresh();
  gets[1].ok("the new one");
  return next().then(() => { gets[0].ok("the old one"); return next(); }).then(() => {
    assert.deepEqual(take(wrote), ["the new one"]);
    ex.refresh();
    ex.refresh();
    gets[2].no();
    gets[3].status(500);
    return next();
  }).then(() => {
    assert.deepEqual([take(wrote), take(gets).length], [[], 4], "the last page stays");

    // Remove a folder: other folders, other repositories
    const r = row(), remove = control(r, "settings-folders", { is: "button[data-config-op]", dataset: { configOp: "remove-root", value: "/src" } });
    fire("click", remove);
    fire("click", remove);
    assert.deepEqual([take(posts), take(busy), r.error.textContent], [["remove-root /src"], [true], ""], "one time");
    return settle().then(() => assert.deepEqual([take(said), take(busy), take(forgot), take(wrote)], [["ok settings: saved", "the list again"], [false], ["settings-folders"], ["what is set"]]));
  }).then(() => {
    fire("click", control(row(), "", { is: "nothing of this page" }));
    assert.deepEqual(posts, []);

    // the switch: the engine card has it too. Its refusal is in its row
    const r = row(), resume = control(r, "settings-resume", { is: "[data-resume]", dataset: { resume: "off" } });
    fire("click", resume);
    return settle().then(() => {
      assert.deepEqual([take(posts), take(said), take(forgot)], [["set-resume-on-start off"], ["ok settings: saved", "poll"], ["settings-resume"]]);
      answer = { ok: false, body: { message: "cannot write" } };
      fire("click", resume);
      return settle();
    }).then(() => { assert.equal(r.error.textContent, "Cannot write"); [posts, said, forgot, wrote, busy].forEach(take); });
  }).then(() => {
    // --- a list. The server refuses: the row says why, and the list has what is set
    const list = (r, op, part, set) => (lists[op] = control(r, part, { is: "", value: set, dataset: { configOp: op }, matches: (sel) => sel === "select[data-config-op]", options: ["1", "2", "3", "4"].map((value) => ({ value, defaultSelected: value === set })) }));
    const choose = (l, value) => { l.value = value; fire("change", l); };
    let r = row(), depth = list(r, "set-max-depth", "settings-depth", "2");
    answer = { ok: false, body: { message: "max depth must be a number" } };
    choose(depth, "4");
    return settle().then(() => {
      assert.deepEqual([take(posts), r.error.textContent, depth.value, take(said), take(forgot), take(wrote), take(busy)], [["set-max-depth 4"], "Max depth must be a number", "2", [], ["settings-depth"], ["what is set"], [true, false]]);
      answer = { ok: false, body: {} };
      choose(depth, "3");
      return settle();
    }).then(() => {
      assert.deepEqual([r.error.textContent, depth.value], ["Refused", "2"]);
      [posts, busy, forgot, wrote].forEach(take);
      answer = { ok: true, body: { message: "saved" } };
      choose(depth, "3");
      return settle();
    }).then(() => {
      assert.deepEqual([r.error.textContent, depth.value, take(posts), take(said)], ["", "3", ["set-max-depth 3"], ["ok settings: saved", "the list again"]]);
      // the dashboard is gone: nobody writes the list again, and it has the last one that was saved
      answer = null;
      choose(depth, "1");
      return next().then(next).then(() => { take(gets).forEach((g) => g.no()); return next(); });
    }).then(() => {
      assert.deepEqual([r.error.textContent, depth.value], ["The dashboard does not answer, and nothing was saved", "3"]);
      [posts, busy, forgot, wrote].forEach(take);

      // choices that come faster than the answers: one at a time, and the last one stays
      held = [];
      choose(depth, "1");
      choose(depth, "2");
      choose(depth, "4");
      assert.deepEqual([posts, busy], [["set-max-depth 1"], [true]]);
      held.shift()({ ok: true, body: { message: "saved" } });
      return next().then(next);
    }).then(() => {
      assert.deepEqual([take(posts), depth.value, busy, gets.length, take(said)], [["set-max-depth 1", "set-max-depth 4"], "4", [true], 0, ["ok settings: saved"]], "the one in between was for nobody");
      // a poll writes the list again. It has what is on its way, and nothing is around the old one
      depth.closest = () => null;
      writes = () => { depth = list(r, "set-max-depth", "settings-depth", "1"); };
      ex.refresh();
      return settle();
    }).then(() => {
      assert.equal(depth.value, "4");
      held.shift()({ ok: false, body: { message: "no" } });
      return next().then(next);
    }).then(() => {
      // nobody has to write it again for that: it has what is set, and one of them was saved
      assert.deepEqual([r.error.textContent, depth.value, take(busy), take(forgot), take(said)], ["No", "1", [true, false], ["settings-depth"], ["the list again"]]);
      return settle();
    }).then(() => {
      assert.equal(depth.value, "1");
      writes = () => {};

      // the other way round: the first one is refused, and the last one is what is set
      choose(depth, "2");
      choose(depth, "3");
      held.shift()({ ok: false, body: { message: "no" } });
      return next().then(next);
    }).then(() => {
      assert.equal(depth.value, "3");
      held.shift()({ ok: true, body: { message: "saved" } });
      return settle();
    }).then(() => {
      assert.deepEqual([r.error.textContent, depth.value, take(said)], ["", "3", ["ok settings: saved", "the list again"]]);
      choose(depth, "4");
      held.shift()({ ok: false, body: { message: "no" } });
      return settle();
    }).then(() => {
      assert.deepEqual([depth.value, take(said)], ["3", []]);
      // the page has a list by now that does not offer what the person went back to
      choose(depth, "4");
      depth = list(r, "set-max-depth", "settings-depth", "3");
      depth.options.pop();
      held.shift()({ ok: true, body: { message: "saved" } });
      return settle();
    }).then(() => {
      assert.deepEqual([depth.value, take(said)], ["4", ["ok settings: saved", "the list again"]]);
      take(posts);
      held = null;
      answer = { ok: true, body: { message: "saved" } };
      choose(list(row(), "set-hostname", "settings-address", "1"), "2");
      return settle();
    }).then(() => assert.deepEqual([take(said), take(posts).length], [["ok settings: saved"], 1], "the list of repositories is the same"));
  }).then(() => {
    fire("change", { name: "theme", value: "light" });
    fire("change", { name: "a field", matches: () => false });
    assert.deepEqual([take(said), posts], [["theme light"], []]);

    // --- a field: what was saved goes, what was refused stays, and the focus is there again
    const r = row(), add = control(r, "", { is: "" }), field = { value: "~/work", focus() { doc.activeElement = this; } }, elsewhere = {};
    doc.body = {};
    const form = { dataset: { configOp: "add-root" }, elements: { value: field }, querySelector: (sel) => (sel === "button" ? add : null), contains: (e) => e === field || e === add };
    const target = { closest: (sel) => (sel === "form[data-config-op]" ? form : null) };
    const enter = (value, at) => { field.value = value; doc.activeElement = at; assert.equal(fire("submit", target), true); };
    assert.equal(fire("submit", { closest: () => null }), false);
    enter("~/work", add);
    fire("submit", target);
    assert.deepEqual(take(posts), ["add-root ~/work"]);
    return settle().then(() => {
      assert.deepEqual([field.value, doc.activeElement === field, take(said)], ["", true, ["ok settings: saved", "the list again"]]);
      enter("~/work", doc.body); // Safari gives a button that somebody clicks no focus
      return settle();
    }).then(() => {
      assert.equal(doc.activeElement === field, true);
      // a person who is faster keeps the next one, and the place where they are
      held = [];
      enter("~/one", field);
      field.value = "~/two";
      doc.activeElement = elsewhere;
      held.shift()({ ok: true, body: { message: "saved" } });
      return settle();
    }).then(() => {
      assert.deepEqual([field.value, doc.activeElement === elsewhere], ["~/two", true]);
      held = null;
      answer = null;
      [said, forgot].forEach(take);
      enter("nowhere", field);
      return settle();
    }).then(() => assert.deepEqual([field.value, doc.activeElement === field, r.error.textContent, said, forgot], ["nowhere", true, "The dashboard does not answer, and nothing was saved", [], []]));
  }).then(() => {
    // --- the first folder, in Environments and in Repositories. A refusal stays in the form
    [posts, busy, wrote].forEach(take);
    const button = control(null, "", { is: "" }), field = { value: "~/nowhere", focus() { doc.activeElement = this; } }, error = { textContent: "from before" }, elsewhere = {};
    const form = { dataset: {}, matches: (sel) => sel === "[data-first-folder]", elements: { value: field }, nextElementSibling: error, querySelector: (sel) => (sel === "button" ? button : null),
      contains: (e) => e === field || e === button, reset() { said.push("as it was"); }, closest: (sel) => (sel === "#tree-list, #repos-list" ? { id: "tree-list" } : null) };
    const enter = (target) => { let stopped = false; anywhere.submit({ target, preventDefault() { stopped = true; } }); return stopped; };
    assert.equal(enter({ matches: () => false }), false, "the forms of the page have their own");
    answer = { ok: false, body: { message: "~/nowhere does not exist" } };
    doc.activeElement = button;
    assert.equal(enter(form), true, "a form that sends itself loads the page again");
    enter(form);
    assert.deepEqual([take(posts), take(busy), error.textContent, form.dataset], [["add-root ~/nowhere"], [true], "", { sent: "1" }], "one time, and no poll writes the form until the answer");
    let scanned = null;
    ctx.window.sfRepositories = { refresh: () => { said.push("the list again"); return new Promise((ok) => { scanned = ok; }); } };
    return next().then(next).then(() => {
      assert.deepEqual([error.textContent, field.value, doc.activeElement === field, take(busy), take(said), form.dataset], ["~/nowhere does not exist", "~/nowhere", true, [false], [], {}]);
      // a person who went elsewhere stays there. Safari gives a button that somebody clicks no focus
      enter(form);
      doc.activeElement = elsewhere;
      return next().then(next);
    }).then(() => {
      assert.equal(doc.activeElement, elsewhere);
      enter(form);
      doc.activeElement = doc.body;
      return next().then(next);
    }).then(() => {
      assert.equal(doc.activeElement, field);
      [posts, busy].forEach(take);
      // a yes: the button waits for the scan, and the poll after it brings the next step
      answer = { ok: true, body: { message: "added ~/code" } };
      field.value = "~/code";
      enter(form);
      return next().then(next);
    }).then(() => {
      assert.deepEqual([take(posts), take(busy), error.textContent, take(said), form.dataset.sent], [["add-root ~/code"], [true], "", ["ok settings: added ~/code", "the list again"], "1"]);
      take(forgot);
      scanned();
      return next();
    }).then(() => assert.deepEqual([take(said), take(busy), take(forgot), form.dataset, gets], [["as it was", "poll"], [false], ["tree-list"], {}, []], "the form is for the next folder, or gone"));
  });
};
