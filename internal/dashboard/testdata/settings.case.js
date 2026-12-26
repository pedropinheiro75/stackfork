// A folder that the scan did not reach yet gets its number later. By then a person can be in
// a field of the page, so nothing else of it is written.
module.exports = function (ex, t) {
  const { el, doc, assert, ctx } = t, next = () => new Promise((r) => setImmediate(() => setImmediate(r)));
  const written = [], timers = [], reads = [];
  // the server sends the rows as "PATH=TEXT", and a "?" for one that it did not scan yet
  const rows = (html) => html.split(",").filter(Boolean).map((x) => el({ dataset: { key: "settings/folder/" + x.split("=")[0] }, textContent: x.split("=")[1] }));
  let page = [], answer = "", inside = false, focus = 0;
  const show = (list) => { page = list; page.forEach((r) => { r.replaceWith = (n) => { page[page.indexOf(r)] = n; }; }); };
  const text = () => page.map((r) => r.dataset.key.split("/").pop() + " " + r.textContent).join(", ");
  doc.getElementById = (id) => (id === "settings-body" ? { contains: () => inside, set innerHTML(html) { written.push(html); show(rows(html)); inside = false; }, querySelector: (sel) => (sel === 'form[data-config-op="add-root"] input' ? { focus() { focus++; } } : null) } : null);
  doc.querySelector = (sel) => (sel === "#settings-body [data-scanning]" && page.find((r) => r.textContent === "?") || null);
  doc.querySelectorAll = (sel) => (sel === "#settings-body [data-key]" ? page : []);
  doc.createElement = (tag) => { assert.equal(tag, "template"); let html = ""; return { set innerHTML(v) { html = v; }, content: { querySelectorAll: (sel) => (sel === ".folder-count" ? rows(html) : []) } }; };
  const waits = [];
  ctx.setTimeout = (f, ms) => { timers.push(f); waits.push(ms); };
  ctx.fetch = (url) => { reads.push(url); return answer === null ? Promise.reject(new Error("no answer")) : Promise.resolve({ ok: answer !== "broken", status: 500, text: () => Promise.resolve(answer) }); };

  answer = "a=3 repos,b=?";
  ex.loadSettings();
  return next().then(() => {
    assert.deepEqual([text(), written.length, timers.length, reads.splice(0)], ["a 3 repos, b ?", 1, 1, ["/fragments/settings"]]);
    show(page); // the ones on the page can be written over
    timers.shift()(); // the scan did not end yet
    return next();
  }).then(() => {
    assert.deepEqual([text(), written.length, timers.length], ["a 3 repos, b ?", 1, 1], "it asks again");
    show(page);
    answer = "a=4 repos,b=2 repos,c=1 repo"; // c is another change: it writes the page itself
    timers.shift()();
    return next();
  }).then(() => {
    assert.deepEqual([text(), written.length, timers.length], ["a 4 repos, b 2 repos", 1, 0], "every number is there, and nothing else changed");
    answer = "a=?";
    ex.loadSettings();
    return next();
  }).then(() => {
    assert.deepEqual(waits.splice(0), [500, 500, 500]);
    answer = null; // the dashboard does not answer
    timers.shift()();
    return next();
  }).then(() => {
    show(page);
    answer = "broken";
    timers.shift()();
    return next();
  }).then(() => {
    assert.deepEqual([text(), waits.splice(0)], ["a ?", [3000, 3000]], "it asks again, but not so often");
    show(page);
    answer = "a=5 repos";
    timers.shift()();
    return next();
  }).then(() => {
    assert.deepEqual([text(), timers.length, written.length, focus], ["a 5 repos", 0, 2, 0]);
    answer = "broken";
    ex.loadSettings();
    return next();
  }).then(() => {
    assert.deepEqual([text(), timers.length, written.length], ["a 5 repos", 0, 2], "the page is not written over with an error");

    // who added a folder goes on with the next one, and who changed a secret stays with it
    answer = "a=3 repos";
    inside = true;
    ex.loadSettings();
    return next();
  }).then(() => {
    assert.equal(focus, 1);
    inside = true;
    ex.loadSettings(true);
    return next();
  }).then(() => assert.equal(focus, 1));
};
