// Search or run a command: the keys that open it, one request at a time with the last word for the
// last text, the arrows, and a choice that waits for the answer that it is about.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const said = [], gets = [], page = {}, on = {}, timers = [];
  ctx.setTimeout = (f, ms) => { timers.push({ f, ms }); return timers.length; };
  ctx.clearTimeout = (n) => { if (n) timers[n - 1] = null; };
  let list = [], other = null, slow = false; // slow: a browser sends the close event later
  const next = () => new Promise((r) => setImmediate(() => setImmediate(r))), take = (l) => l.splice(0);
  // a row is an option, and a click on it runs its action. One that is off runs nothing
  const row = (id, more) => Object.assign({ id, attrs: { "aria-selected": "false" }, dataset: {}, setAttribute(k, v) { this.attrs[k] = v; }, scrollIntoView: (how) => said.push(id + " " + how.block), closest(sel) { return sel === '[role="option"]' ? this : null; },
    click() { if (this.off) return; let goes = true, follows = true; on.palette["click first"]({ target: this, preventDefault() { follows = false; }, stopPropagation() { goes = false; } }); assert.equal(goes, follows, "a link follows its address without any listener"); if (goes) { said.push("click " + id); on.palette.click({ target: this }); } } }, more);
  const node = (id, more) => (page[id] = Object.assign({ id, attrs: {}, listeners: {}, textContent: "", setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; }, removeAttribute(k) { delete this.attrs[k]; }, addEventListener(type, f, first) { (on[id] = on[id] || {})[first ? type + " first" : type] = f; }, focus() { doc.activeElement = this; } }, more));
  const box = node("palette", { open: false, showModal() { this.open = true; }, close() { this.open = false; if (!slow) on.palette.close(); } });
  const text = node("palette-text", { value: "" }), field = node("palette-open"), count = node("palette-count");
  const found = node("palette-list", { scrollTop: 0, querySelectorAll: () => list, querySelector: () => list.find((r) => r.attrs["aria-selected"] === "true") || null });
  Object.defineProperty(found, "innerHTML", { set(html) { this.html = html; list = html && html[0] === "[" ? JSON.parse(html).map((r) => row(r.id, r)) : []; } });
  doc.getElementById = (id) => page[id];
  doc.querySelector = (sel) => (sel === "dialog[open]" ? other : null);
  doc.addEventListener = (type, f) => { (on.page = on.page || {})[type] = f; };
  ctx.fetch = (url) => new Promise((ok, no) => gets.push({ url, ok: (rows) => ok({ ok: true, text: () => Promise.resolve(typeof rows === "string" ? rows : JSON.stringify(rows)) }), status: (n) => ok({ ok: false, status: n }), no: () => no(new Error("gone")) }));
  let menus = 0;
  ctx.window.sfDash = { openerOf: () => "what had it", focusBack: (o) => said.push("focus " + o), closeMenus: (focus) => { assert.equal(focus, false); menus++; } };
  ctx.window.open = (url, where, how) => said.push(["opens", url, where, how].join(" "));
  ctx.window.setTheme = (theme) => said.push("theme " + theme);
  const wired = (keys) => { field.attrs["aria-keyshortcuts"] = keys; ex.wire(); };

  const press = (key, more, where) => { let stopped = false; on[where || "palette-text"].keydown(Object.assign({ key, preventDefault() { stopped = true; } }, more)); return stopped; };
  const shortcut = (key, more) => press(key, more, "page");
  const type = (value) => { text.value = value; on["palette-text"].input(); };
  const answer = (rows) => { gets.shift().ok(rows); return next(); };
  const chosen = () => { const r = list.filter((r) => r.attrs["aria-selected"] === "true"); assert.ok(r.length < 2); assert.equal(text.attrs["aria-activedescendant"], r[0] ? r[0].id : ""); return r[0] ? r[0].id : "none"; };
  const ROWS = [{ id: "a", dataset: { app: "http://a.localhost" } }, { id: "b" }, { id: "c", target: "_blank" }];

  // the keys of this system, and only them. A dialog that asks something comes first
  wired("Control+K");
  other = {};
  assert.deepEqual([shortcut("k", { metaKey: true }), shortcut("k", { ctrlKey: true })], [false, false]);
  other = null;
  assert.deepEqual([shortcut("k", { metaKey: true }), box.open, shortcut("k", { ctrlKey: true }), box.open], [false, false, true, true]);
  box.close();
  gets.shift().ok(ROWS);
  [said, list].forEach(take);
  wired("Meta+K");
  assert.equal(shortcut(undefined, { metaKey: true }), false, "a browser that fills a field sends that");
  assert.deepEqual([shortcut("k"), shortcut("k", { ctrlKey: true }), shortcut("j", { metaKey: true }), shortcut("k", { metaKey: true, altKey: true }), shortcut("k", { metaKey: true, shiftKey: true }), box.open], [false, false, false, false, false, false]);
  other = {};
  assert.deepEqual([shortcut("k", { metaKey: true }), box.open], [false, false]);
  other = null;
  text.value = "of last time";
  return next().then(() => {
    assert.deepEqual([shortcut("K", { metaKey: true }), box.open, text.value, doc.activeElement === text, gets.map((g) => g.url)], [true, true, "", true, ["/fragments/palette?q="]]);
    return answer(ROWS);
  }).then(() => {
    assert.deepEqual([chosen(), count.textContent, take(said), found.scrollTop], ["a", "3 results", [], 0]);

    // the arrows go round. The first one shows the title over it, the others come into sight
    found.scrollTop = 50;
    assert.deepEqual([press("ArrowDown"), chosen(), press("ArrowDown"), chosen(), press("ArrowDown"), chosen()], [true, "b", true, "c", true, "a"]);
    assert.deepEqual([take(said), found.scrollTop], [["b nearest", "c nearest"], 0]);
    assert.deepEqual([press("ArrowUp"), chosen(), press("x"), press("ArrowDown", { isComposing: true }), chosen()], [true, "c", false, false, "c"]);
    take(said);
    // a pointer that moves chooses too, and moves nothing
    on.palette.mousemove({ target: list[1] });
    on.palette.mousemove({ target: list[1] });
    on.palette.mousemove({ target: { closest: () => null } });
    assert.deepEqual([chosen(), take(said)], ["b", []]);
    // and a click leaves the focus in the field
    const down = (target) => { let stopped = false; on.palette.mousedown({ target, preventDefault() { stopped = true; } }); return stopped; };
    assert.deepEqual([down(list[1]), down({ closest: () => null })], [true, false]);

    // one request at a time. The texts in between are for nobody
    type("i");
    type("in");
    type("a & b");
    assert.equal(gets.length, 1);
    return answer([{ id: "old" }]);
  }).then(() => {
    assert.deepEqual([list.map((r) => r.id), chosen(), gets.map((g) => g.url)], [["a", "b", "c"], "none", ["/fragments/palette?q=a%20%26%20b"]], "the list of an older text does not show");
    // what is in sight is about the older text: nobody can choose there
    assert.equal(found.attrs["aria-busy"], "true");
    list[1].click();
    on.palette.mousemove({ target: list[1] });
    on.palette["click first"]({ target: { closest: () => null }, preventDefault() { assert.fail("it is beside the rows"); } });
    assert.deepEqual([box.open, chosen(), take(said)], [true, "none", []]);
    // Enter now: it is for what the last text finds
    assert.equal(press("Enter"), true);
    assert.deepEqual([box.open, take(said)], [true, []]);
    return answer([{ id: "new" }]);
  }).then(() => {
    assert.deepEqual([box.open, take(said), found.html, count.textContent, found.attrs["aria-busy"]], [false, ["click new"], "", "", undefined], "what was chosen says where the focus goes");

    // closed without a choice: the focus goes back, and an answer that is late writes nothing
    on["palette-open"].click();
    assert.equal(shortcut("k", { metaKey: true }), true);
    assert.deepEqual([box.open, take(said)], [false, ["focus what had it"]]);
    return answer(ROWS);
  }).then(() => {
    assert.deepEqual([found.html, gets], ["", []]);
    on["palette-open"].click();
    return answer(ROWS);
  }).then(() => {
    assert.equal(count.textContent, "3 results");
    on.palette.click({ target: box }); // beside it
    assert.deepEqual([box.open, take(said)], [false, ["focus what had it"]]);

    // the second key opens the app of a branch. Another row has none, and one that opens an app
    // by itself does it once
    on["palette-open"].click();
    return answer(ROWS);
  }).then(() => {
    press("Enter", { metaKey: true });
    assert.deepEqual([box.open, take(said)], [false, ["opens http://a.localhost _blank noopener"]]);
    on["palette-open"].click();
    return answer(ROWS);
  }).then(() => {
    press("ArrowDown");
    press("Enter", { ctrlKey: true });
    assert.deepEqual([box.open, take(said)], [true, ["b nearest"]]);
    press("ArrowDown");
    press("Enter", { metaKey: true });
    assert.deepEqual([box.open, take(said)], [false, ["c nearest", "click c"]]);

    // the key before the answer keeps what it was
    on["palette-open"].click();
    press("Enter", { metaKey: true });
    return answer(ROWS);
  }).then(() => {
    assert.deepEqual([box.open, take(said)], [false, ["opens http://a.localhost _blank noopener"]]);

    // Enter, and one more letter: the key was for the text before
    on["palette-open"].click();
    return answer(ROWS);
  }).then(() => {
    type("pro");
    press("Enter");
    type("prox");
    return answer(ROWS).then(() => answer(ROWS));
  }).then(() => {
    assert.deepEqual([box.open, chosen(), take(said)], [true, "a", []]);
    // an arrow too early, with or without Enter around it: nobody saw where it goes
    type("y");
    assert.equal(press("ArrowDown"), true);
    press("Enter");
    return answer(ROWS);
  }).then(() => {
    type("ya");
    press("Enter");
    press("ArrowUp");
    return answer(ROWS);
  }).then(() => {
    assert.deepEqual([box.open, chosen(), take(said)], [true, "a", []]);
    type("yam");
    press("ArrowDown");
    type("yams");
    press("Enter");
    return answer(ROWS).then(() => answer(ROWS));
  }).then(() => {
    assert.deepEqual([box.open, take(said)], [false, ["click a"]], "the next text is a new start");

    // an answer that takes long: the dialog says that it looks, and one that is there does not
    on["palette-open"].click();
    assert.equal(timers[timers.length - 1].ms, 400);
    timers[timers.length - 1].f();
    assert.match(found.html, /Looking at what is there/);
    return answer(ROWS);
  }).then(() => {
    assert.deepEqual([count.textContent, timers.filter(Boolean)], ["3 results", []]);
    type("slow");
    timers[timers.length - 1].f();
    assert.deepEqual([/Looking/.test(found.html), press("Enter"), box.open], [true, true, true], "nobody can choose what an older text found");
    return answer([]);
  }).then(() => {
    assert.deepEqual([chosen(), box.open, timers.filter(Boolean)], ["none", true, []]);
    box.close();
    on["palette-open"].click();
    box.close();
    assert.deepEqual([timers.filter(Boolean), take(said).length], [[], 2], "nothing writes in a dialog that is closed");
    // open again, with that answer still on its way: it says that it looks here too, one time
    on["palette-open"].click();
    type("again");
    assert.equal(timers.filter(Boolean).length, 1);
    timers.filter(Boolean)[0].f();
    assert.match(found.html, /Looking at what is there/);
    return answer(ROWS).then(() => answer(ROWS));
  }).then(() => {
    assert.deepEqual([count.textContent, box.open, timers.filter(Boolean)], ["3 results", true, []]);
    box.close();
    take(said);
    // a row that is off runs nothing, and the dialog stays. A theme is the only thing that this
    // script does itself
    on["palette-open"].click();
    return answer([{ id: "off", off: true }, { id: "dark", dataset: { themeTo: "dark" } }]);
  }).then(() => {
    press("Enter");
    assert.deepEqual([box.open, take(said)], [true, []]);
    on.palette.click({ target: { closest: () => null } });
    assert.equal(box.open, true, "a title is no choice");
    press("ArrowDown");
    press("Enter");
    assert.deepEqual([box.open, take(said)], [false, ["dark nearest", "click dark", "theme dark"]]);

    // nothing found, one thing found, and no answer
    on["palette-open"].click();
    return answer("Nothing here");
  }).then(() => {
    assert.deepEqual([chosen(), count.textContent, press("Enter"), press("ArrowDown"), box.open, take(said)], ["none", "0 results", true, true, true, []]);
    type("x");
    return answer([{ id: "x" }]);
  }).then(() => {
    assert.equal(count.textContent, "1 result");
    type("y");
    gets.shift().no();
    return next();
  }).then(() => {
    assert.match(found.html, /The dashboard does not answer/);
    type("z");
    gets.shift().status(500);
    return next();
  }).then(() => {
    assert.match(found.html, /The dashboard does not answer/);
    // an Enter that waited is for one answer, also when the row there is off
    type("off");
    press("Enter");
    return answer([{ id: "off", off: true }]);
  }).then(() => {
    type("on");
    return answer(ROWS);
  }).then(() => {
    assert.deepEqual([box.open, take(said)], [true, []]);
    // and not for the next time
    type("late");
    press("Enter");
    box.close();
    take(said);
    return answer(ROWS);
  }).then(() => {
    on["palette-open"].click();
    return answer(ROWS);
  }).then(() => {
    assert.deepEqual([box.open, take(said)], [true, []]);

    // the event of one that closed comes when it is open again
    slow = true;
    box.close();
    on["palette-open"].click();
    on.palette.close();
    return answer(ROWS);
  }).then(() => {
    assert.deepEqual([chosen(), take(said)], ["a", []]);
    assert.ok(menus > 10, "a menu that is open behind it would take its keys");
  });
};
