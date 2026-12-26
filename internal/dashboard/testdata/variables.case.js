// The variables of a branch: what is a flag, drafts against what the server sends, what
// Save sends, and the page: a person who types while answers come, a save that is
// refused or fails, a variable that is added, and drafts that stay.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;

  // --- values
  for (const [n, v] of [["ENABLE_X", "true"], ["SIGNUP_ENABLED", "true"], ["FEATURE_BETA", "false"], ["VITE_ENABLE_MOCKS", ""], ["ENABLE_X", "1"], ["FOO", "true"]]) assert.equal(ex.isFlag(n, v), true, n + "=" + v + " has a switch");
  for (const [n, v] of [["LOG_LEVEL", "debug"], ["PORT", "1"], ["ENABLE_X", "beta"], ["ENABLE_X", null], ["FEATURE_FLAGS", "a,b"], ["API_URL", ""]]) assert.equal(ex.isFlag(n, v), false, n + "=" + v + " is text");
  assert.deepEqual(["true", "false", "1", "0", "", null].map(ex.flagNext), ["false", "true", "0", "1", "true", "true"], "a switch keeps the words of the app");
  assert.deepEqual(["", "x", "a:****b@c", "postgres://app:secret@db"].map(ex.wrong), ["", "", "", ""]);
  assert.match(ex.wrong("a\nb"), /one line/);
  assert.match(ex.wrong("a\r"), /one line/);
  assert.match(ex.wrong("\u00e9".repeat(2049)), /4,096 bytes/);
  assert.match(ex.wrong("postgres://app:****@db/app"), /Write the password/);
  // the same cases as TestMaskURLPassword
  assert.deepEqual(["postgres://u:pa/ss@h/db", "postgres://u:p@ss@h", "postgres://u:hunter2@db:5432", "http://h:80/path", "plain", "a://u:p@h b://u:q@h"].map(ex.hide), ["postgres://u:****@h/db", "postgres://u:****@h", "postgres://u:****@db:5432", "http://h:80/path", "plain", "a://u:****@h b://u:****@h"]);
  assert.deepEqual([["a"], ["a", "b"], ["a", "b", "c", "d"]].map(ex.names), ["a", "a and b", "a, b and 2 more"]);

  // --- drafts against what the server has
  const v = (name, origin, value, more) => Object.assign({ name, origin, value, masked: false, has_default: origin !== "override", default: origin === "override" ? null : value, source: "compose.yaml" }, more);
  const app = () => ({ name: "app", kind: "container", build: true, vars: [
    v("API_KEY", "override", null, { masked: true }), v("ENABLE_X", "project", "true"), v("LOG_LEVEL", "override", "debug", { has_default: true, default: "info" }),
    v("NPM_TOKEN", "vault", null, { masked: true, default: null }), v("ONLY_MINE", "override", "1"), v("URL", "env_file", "postgres://a:****@db"), v("VITE_X", "project", "a")] });
  const db = () => ({ name: "db", kind: "container", vars: [v("POSTGRES_DB", "project", "app")] });
  const old = () => ({ name: "old", kind: "unknown", vars: [v("X", "override", "1")] });
  let env = ex.envOf("model");
  env.services = [app(), db(), old()];
  const row = (name, service) => ex.rowsOf(env.services, env.draft).filter((r) => r.name === name && r.service === (service || "app"))[0];
  const body = () => ex.bodyOf(ex.rowsOf(env.services, env.draft));
  assert.deepEqual(ex.rowsOf(env.services, env.draft).filter((r) => r.here).map((r) => r.name), ["API_KEY", "LOG_LEVEL", "ONLY_MINE", "X"]);
  assert.deepEqual(body(), {}, "nothing to save");
  ex.edit(env, row("LOG_LEVEL"), "trace");
  assert.deepEqual([row("LOG_LEVEL").changed, row("LOG_LEVEL").value, body()], [true, "trace", { app: { set: { LOG_LEVEL: "trace" } } }]);
  ex.edit(env, row("LOG_LEVEL"), "debug");
  assert.deepEqual([row("LOG_LEVEL").draft, body()], [null, {}], "the stored value is no change");
  ex.edit(env, row("LOG_LEVEL"), "");
  assert.deepEqual(body(), { app: { set: { LOG_LEVEL: "" } } }, "an empty value is one");
  ex.reset(env, row("LOG_LEVEL"));
  ex.reset(env, row("ONLY_MINE"));
  ex.reset(env, row("X", "old"));
  assert.deepEqual(body(), { app: { unset: ["LOG_LEVEL", "ONLY_MINE"] }, old: { unset: ["X"] } });
  assert.deepEqual([row("LOG_LEVEL").reset, row("LOG_LEVEL").value], [true, "debug"]);
  ex.undo(env, row("ONLY_MINE"));
  ex.undo(env, row("X", "old"));
  // a variable of the project: a flag changes at once, a text when somebody types
  ex.change(env, row("VITE_X"));
  ex.change(env, row("ENABLE_X"));
  ex.change(env, row("URL"));
  assert.deepEqual([row("ENABLE_X").value, row("ENABLE_X").flag, row("VITE_X").value, row("VITE_X").changed], ["false", true, "a", false]);
  env.services[0].vars[6] = v("VITE_X", "project", "a2");
  assert.deepEqual([row("VITE_X").value, row("VITE_X").changed], ["a2", false], "nobody typed there: the project has another value now");
  ex.edit(env, row("VITE_X"), "mine");
  ex.edit(env, row("VITE_X"), "a2");
  env.services[0].vars[6] = v("VITE_X", "project", "a");
  assert.deepEqual([row("VITE_X").value, row("VITE_X").changed], ["a", false], "typed back to it is the same as untouched");
  assert.deepEqual(body(), { app: { unset: ["LOG_LEVEL"], set: { ENABLE_X: "false" } } });
  ex.edit(env, row("URL"), "postgres://a:****@db2");
  assert.equal(row("URL").changed && !!row("URL").wrong, true, "the page does not know the password");
  ex.edit(env, row("URL"), "true");
  assert.equal(row("URL").flag, false, "a field stays a field while somebody types");
  env.refused = "busy";
  ex.undo(env, row("URL"));
  assert.equal(env.refused, "", "the words were about another set of changes");

  // adding
  for (const [name, value, why] of [["1BAD", "x", /no digit at the start/], ["", "x", /letters/], ["A-B", "x", /letters/], ["API_TOKEN", "x", /looks like a secret.*Settings/], ["db_password", "x", /looks like a secret/],
    ["LONG", "a\nb", /one line/]]) assert.match(ex.add(env, "app", name, value), why, name);
  env.services[0].vars.push(v("SECRET_REF", "vault", null, { masked: true, default: null }), v("OLD_HIDDEN", "override", null, { masked: true }));
  assert.match(ex.add(env, "app", "SECRET_REF", "x"), /stays hidden\.$/);
  assert.match(ex.add(env, "app", "OLD_HIDDEN", "x"), /Reset it first/);
  assert.equal(ex.add(env, "app", " FEATURE_NEW ", ""), "");
  assert.equal(ex.add(env, "db", "PLAIN", "a b"), "");
  assert.equal(ex.add(env, "app", "VITE_X", "b"), "", "a name that is there gets the value in its row");
  assert.deepEqual([row("FEATURE_NEW").value, row("FEATURE_NEW").flag, row("PLAIN", "db").value, row("VITE_X").value], ["true", true, "a b", "b"]);
  assert.equal(ex.rowsOf(env.services, env.draft).filter((r) => r.name === "VITE_X").length, 1);
  assert.deepEqual(ex.ordered(ex.rowsOf(env.services, env.draft).filter((r) => r.here)).map((r) => r.name),
    ["API_KEY", "LOG_LEVEL", "ONLY_MINE", "OLD_HIDDEN", "X", "VITE_X", "ENABLE_X", "FEATURE_NEW", "PLAIN"], "what is stored, then the drafts as they came");

  // the server has it now, from here or from a terminal
  env.services = [Object.assign(app(), { vars: app().vars.filter((x) => x.name !== "LOG_LEVEL" && x.name !== "ENABLE_X").concat(v("LOG_LEVEL", "project", "info"), v("ENABLE_X", "override", "false", { has_default: true, default: "true" }), v("FEATURE_NEW", "override", "false")) }), db()];
  ex.settle(env);
  assert.deepEqual(Object.keys(env.draft).sort(), ["app FEATURE_NEW", "app VITE_X", "db PLAIN"], "a reset and a value that are done are no drafts; another value stays one");
  assert.deepEqual(body(), { app: { set: { FEATURE_NEW: "true", VITE_X: "b" } }, db: { set: { PLAIN: "a b" } } });
  // a terminal gave one that is open here a value: it has a field of its own now
  env.draft = {};
  env.services = [app()];
  ex.change(env, row("VITE_X"));
  env.services[0].vars[6] = v("VITE_X", "override", "t", { has_default: true, default: "a" });
  ex.settle(env);
  assert.deepEqual([env.draft, row("VITE_X").value], [{}, "t"]);
  // names that every object of the language has
  env.services = [app(), { name: "constructor", kind: "container", vars: [] }];
  for (const [service, name] of [["app", "__proto__"], ["app", "toString"], ["constructor", "A"]]) assert.equal(ex.add(env, service, name, "1"), "");
  assert.equal(JSON.stringify(body()), '{"app":{"set":{"__proto__":"1","toString":"1"}},"constructor":{"set":{"A":"1"}}}');
  env.draft = {};
  env.services = [app(), db()];
  ex.add(env, "db", "PLAIN", "a b");
  env.services = [app()];
  assert.match(row("PLAIN", "db").wrong, /db is not in this stack any more/);
  ex.drop("model");
  assert.equal(ex.dirty(), false);

  // --- a page: elements with just enough of a browser
  const byId = {};
  class El {
    constructor(tag) { this.tag = tag; this.children = []; this.parent = null; this.dataset = {}; this.attrs = {}; this.hidden = false; this.disabled = false; this.own = ""; this.on = {}; this.className = ""; this.style = {}; this.value = ""; this.scrollHeight = 18; }
    get classList() { return { contains: (c) => this.className.split(" ").includes(c) }; }
    get textContent() { return this.own + this.children.map((c) => (typeof c === "string" ? c : c.textContent)).join(""); }
    set textContent(x) { this.children.forEach((c) => { if (c.parent) c.parent = null; }); this.children = []; this.own = String(x); }
    get kids() { return this.children.filter((c) => typeof c !== "string"); }
    get firstElementChild() { return this.kids[0] || null; }
    append(...all) { all.forEach((c) => { if (typeof c !== "string") { c.remove(); c.parent = this; } this.children.push(c); }); }
    insertBefore(c, at) { c.remove(); c.parent = this; this.children.splice(at ? this.children.indexOf(at) : this.children.length, 0, c); }
    remove() { if (this.parent) { this.parent.children.splice(this.parent.children.indexOf(this), 1); if (this.contains(doc.activeElement)) doc.activeElement = doc.body; } this.parent = null; }
    contains(x) { for (let e = x; e; e = e.parent) if (e === this) return true; return false; }
    closest(sel) { for (let e = this; e; e = e.parent) if (e.is(sel)) return e; return null; }
    is(sel) { return sel === "tr" ? this.tag === "tr" : sel === "[data-var-do]" ? this.dataset.varDo !== undefined : sel === "template" || sel === "textarea" || sel === "button" ? this.tag === sel : sel[0] === "." && this.classList.contains(sel.slice(1)); }
    all() { return this.kids.flatMap((c) => [c].concat(c.all())); }
    querySelector(sel) { return this.all().filter((e) => sel.split(", ").some((s) => { const p = s.split(" "); return e.is(p[p.length - 1]) && (p.length < 2 || e.parent.closest(p[0])); }))[0] || null; }
    setAttribute(k, x) { this.attrs[k] = x; } getAttribute(k) { return this.attrs[k]; } removeAttribute(k) { delete this.attrs[k]; }
    addEventListener(type, f) { this.on[type] = f; }
    focus() { doc.activeElement = this; } select() { this.selected = true; }
    cloneNode() { const e = new El(this.tag); e.cloned = this; return e; }
  }
  const $ = (id) => byId[id] || (byId[id] = Object.assign(new El(id), { id }));
  doc.body = doc.activeElement = new El("body");
  doc.getElementById = $;
  doc.createElement = (tag) => new El(tag);
  const pill = (of, runs) => { const p = new El("a"), n = new El("span"); n.className = "pill-n"; p.dataset = { varOf: of, runs: runs ? "1" : undefined }; p.append(n); if (of) { const tpl = new El("template"); tpl.content = { firstElementChild: Object.assign(new El("tile"), { of }) }; p.append(tpl); } return p; };
  let pills = [pill(""), pill("app", true), pill("db", true), pill("cache", false)];
  const dot = { dataset: { unsaved: "sf-a" }, hidden: true };
  doc.querySelectorAll = (sel) => ({ "#branch-variables [data-var-of]": pills, "#branch-head [data-unsaved]": [dot] })[sel] || [];
  doc.querySelector = () => ({ dataset: { branch: "fix/login" } });
  $("var-bar").append($("var-save"), $("var-discard"));
  $("var-new").hidden = $("var-bar").hidden = true;
  let before = null;
  ctx.window.addEventListener = (type, f) => { if (type === "beforeunload") before = f; };
  const asks = () => { let asked = false; before({ preventDefault() { asked = true; } }); return asked; };
  const said = [], posts = [];
  ctx.window.sfDash = { log: (m, tone) => said.push(tone + " " + m), toast: (tone, m) => said.push("toast " + tone + " " + m), poll: () => said.push("poll"), runAddress: (p, id) => "#environment/" + p + "/runs/" + id,
    post: (url, b) => new Promise((ok, no) => posts.push({ url, body: JSON.parse(JSON.stringify(b)), answer: (status, b) => ok({ ok: status === 200, status, json: () => Promise.resolve(b) }), fail: () => no(new Error("network")) })) };
  let gets = [];
  ctx.fetch = (url) => new Promise((ok) => gets.push({ url, answer: (services, status) => ok({ ok: !status, status: status || 200, text: () => Promise.resolve(status ? services : JSON.stringify({ project: "x", services })) }) }));
  const next = () => new Promise((r) => setTimeout(r, 2));
  const answer = (...a) => { gets.shift().answer(...a); return next(); };
  const rows = (id) => $(id).children, names = (id) => rows(id).map((r) => r.row.name).join(" ");
  const at = (name) => rows("var-here").concat(rows("var-same")).filter((r) => r.row.name === name)[0];
  const field = (name) => at(name).querySelector(".var-field textarea, .var-field button"), button = (name) => at(name).querySelector(".var-act button");
  const type = (name, value) => { const f = field(name); f.focus(); f.value = value; $("branch-tab-variables").on.input({ target: f }); };
  const click = (b) => { b.focus(); $("branch-tab-variables").on.click({ target: b }); };
  const bar = () => ($("var-bar").hidden ? "" : [$("var-count").textContent, $("var-what").textContent, $("var-refused").textContent, $("var-save").textContent + ($("var-save").disabled ? " (off)" : "")].filter(Boolean).join(" | "));
  const small = () => [{ name: "app", kind: "container", build: true, vars: [v("ENABLE_X", "project", "true"), v("LOG_LEVEL", "override", "debug", { has_default: true, default: "info" }), v("NPM_TOKEN", "vault", null, { masked: true, default: null }), v("ONLY_MINE", "override", "1")] },
    { name: "cache", kind: "container", vars: [] }, { name: "db", kind: "container", vars: [v("POSTGRES_DB", "project", "app")] }];
  // more has a row of each kind. news are the ones that are another now.
  const more = (news) => [{ name: "app", kind: "container", build: true, vars: [v("API_KEY", "override", null, { masked: true, has_default: true, source: "secret, op://Dev/acme/key" }), v("LOG_LEVEL", "override", "debug", { has_default: true, default: "info" }),
    v("URL", "env_file", "postgres://a:****@db", { source: ".env.local" }), v("VITE_X", "override", "1", { has_default: true, default: "a" })].map((x) => Object.assign(x, (news || {})[x.name])) },
    { name: "old", kind: "unknown", vars: [v("X", "override", "1")] }];

  ex.wire();
  ex.open("sf-a", "");
  assert.deepEqual([gets.length, gets[0].url, $("var-none").textContent, $("var-add").disabled, $("var-here-part").hidden], [1, "/api/env?project=sf-a", "Reading\u2026", true, true]);
  return answer(small()).then(() => {
    assert.deepEqual([names("var-here"), names("var-same"), bar(), asks()], ["LOG_LEVEL ONLY_MINE", "ENABLE_X NPM_TOKEN POSTGRES_DB", "", false]);
    assert.match($("var-lede").textContent, /^2 variables differ from the project, only in this environment/);
    assert.deepEqual(pills.map((p) => p.children[0].textContent), ["5", "4", "1", "0"]);
    assert.deepEqual([button("LOG_LEVEL").textContent, button("ONLY_MINE").textContent, button("ENABLE_X").textContent, button("NPM_TOKEN")], ["Reset", "Remove", "Change", null], "a secret has nothing to press");
    assert.equal(at("NPM_TOKEN").children[1].textContent, "\u2022".repeat(8));
    assert.equal(at("LOG_LEVEL").children[3].children[0].children[0].cloned.of, "app", "the tile of the service is the one from the server");

    // --- a person types, and answers come
    type("LOG_LEVEL", "tra");
    const f = field("LOG_LEVEL"), line = at("LOG_LEVEL");
    assert.equal(bar(), "1 change not saved | LOG_LEVEL, only for fix/login | Save and restart app");
    assert.deepEqual([asks(), dot.hidden, button("LOG_LEVEL").textContent, ex.dirty("sf-a"), ex.dirty("sf-b")], [true, false, "Undo", true, false]);
    ex.poll();
    const data = small();
    data[0].vars[1].value = "warn"; // somebody saved another one in a terminal
    data[0].vars.push(v("ANOTHER", "project", "x"));
    return answer(data).then(() => {
      assert.deepEqual([field("LOG_LEVEL") === f, at("LOG_LEVEL") === line, f.value, doc.activeElement === f, names("var-same")], [true, true, "tra", true, "ENABLE_X NPM_TOKEN ANOTHER POSTGRES_DB"], "the field and the focus stay");
    });
  }).then(() => {
    type("LOG_LEVEL", "a\nb");
    assert.equal(bar(), "1 change not saved | LOG_LEVEL: A value is one line. | Save and restart app (off)");
    assert.deepEqual([field("LOG_LEVEL").attrs["aria-invalid"], at("LOG_LEVEL").querySelector(".var-note").textContent], ["true", "A value is one line."]);
    let stopped = false;
    $("branch-tab-variables").on.keydown({ key: "Enter", target: field("LOG_LEVEL"), preventDefault() { stopped = true; } });
    assert.equal(stopped, true, "Enter does not save");
    type("LOG_LEVEL", "trace");
    // a variable of the project comes up with its field, and a flag is changed at once
    click(button("POSTGRES_DB"));
    assert.deepEqual([names("var-here"), doc.activeElement === field("POSTGRES_DB"), field("POSTGRES_DB").selected, field("POSTGRES_DB").value], ["LOG_LEVEL ONLY_MINE POSTGRES_DB", true, true, "app"]);
    assert.equal(bar(), "1 change not saved | LOG_LEVEL, only for fix/login | Save and restart app", "nobody typed yet");
    type("POSTGRES_DB", "other");
    click(button("ENABLE_X"));
    assert.deepEqual([field("ENABLE_X").attrs["aria-checked"], field("ENABLE_X").textContent], ["false", "false"]);
    click(field("ENABLE_X"));
    assert.equal(field("ENABLE_X").attrs["aria-checked"], "true");
    click(field("ENABLE_X"));
    // a reset can be taken back until it is saved
    const b = button("ONLY_MINE");
    click(b);
    assert.deepEqual([b.textContent, doc.activeElement === b, at("ONLY_MINE").querySelector(".var-note").textContent, field("ONLY_MINE")], ["Undo", true, "Goes away.", null]);
    click(b);
    assert.deepEqual([b.textContent, field("ONLY_MINE").value], ["Remove", "1"]);
    assert.equal(bar(), "3 changes not saved | ENABLE_X, LOG_LEVEL and 1 more, only for fix/login | Save and restart app and db");

    // --- save
    $("var-save").on.click();
    $("var-save").on.click();
    assert.equal(posts.length, 1, "one at a time");
    assert.deepEqual([posts[0].url, posts[0].body], ["/api/env", { project: "sf-a", services: { app: { set: { ENABLE_X: "false", LOG_LEVEL: "trace" } }, db: { set: { POSTGRES_DB: "other" } } } }]);
    assert.equal(bar(), "Saving\u2026 | app and db start again. | Save and restart app and db (off)");
    assert.equal($("var-discard").disabled, true);
    gets = [];
    ex.poll();
    assert.equal(gets.length, 0, "an answer from before the save would bring the old values back");
    type("LOG_LEVEL", "error"); // while it saves
    doc.activeElement = doc.body; // the button that a person pressed waits, so it lost the focus
    posts[0].answer(200, { ok: true, message: "Variables saved. app and db started again.", run: 7 });
    return next();
  }).then(() => {
    assert.deepEqual([bar(), names("var-here"), field("ENABLE_X").textContent, field("POSTGRES_DB").value, gets.length], ["1 change not saved | LOG_LEVEL, only for fix/login | Save and restart app", "ENABLE_X LOG_LEVEL ONLY_MINE POSTGRES_DB", "false", "other", 1], "what was typed meanwhile is a new change, and the rest is stored");
    const data = small();
    data[0].vars[1].value = "trace";
    data[0].vars[0] = v("ENABLE_X", "override", "false", { has_default: true, default: "true" });
    data[2].vars[0] = v("POSTGRES_DB", "override", "other", { has_default: true, default: "app" });
    return answer(data);
  }).then(() => {
    assert.deepEqual([bar(), names("var-here")], ["1 change not saved | LOG_LEVEL, only for fix/login | Save and restart app", "ENABLE_X LOG_LEVEL ONLY_MINE POSTGRES_DB"], "the server says the same");
    assert.deepEqual(said.splice(0), ["ok sf-a: Variables saved. app and db started again.", "toast ok Variables saved. app and db started again.", "poll"]);
    assert.equal(doc.activeElement, $("var-add"));
    assert.equal(ctx.location.hash, "", "a save that goes well stays here");

    // --- a refusal keeps the draft, and the next change takes the words away
    $("var-save").on.click();
    posts[1].answer(409, { ok: false, message: "This environment is busy with another action. Save again when it ends." });
    return next();
  }).then(() => {
    assert.equal(bar(), "1 change not saved | This environment is busy with another action. Save again when it ends. | Save and restart app");
    assert.deepEqual([said, field("LOG_LEVEL").value], [[], "error"]);
    type("LOG_LEVEL", "errors");
    assert.equal($("var-refused").textContent, "");
    $("var-save").on.click();
    posts[2].fail();
    return next();
  }).then(() => {
    assert.match(bar(), /The dashboard does not answer: network/);
    // --- the values are saved, and the service does not start with them
    $("var-save").on.click();
    gets = [];
    posts[3].answer(200, { ok: false, message: "Variables saved, but app did not start again.", run: 9 });
    return next();
  }).then(() => {
    const data = small();
    data[0].vars[1].value = "errors";
    return answer(data);
  }).then(() => {
    assert.deepEqual([bar(), ctx.location.hash, said[1]], ["", "#environment/sf-a/runs/9", "toast failed Variables saved, but app did not start again."]);

    // --- drafts stay when a person leaves, and another branch has its own
    type("LOG_LEVEL", "draft");
    ex.close();
    assert.deepEqual([asks(), ex.dirty()], [true, true]);
    ex.open("sf-b", "db");
    assert.equal(names("var-here") + bar(), "", "nothing of the other branch");
    gets = gets.slice(-1);
    return answer(small());
  }).then(() => {
    assert.deepEqual([names("var-same"), dot.hidden, pills.map((p) => p.attrs["aria-current"])], ["POSTGRES_DB", false, [undefined, undefined, "true", undefined]], "the pill of the address");
    dot.dataset.unsaved = "sf-b";
    ex.written("branch-head"); // the head comes for every poll, without the dot
    assert.equal(dot.hidden, true, "the drafts are of another branch");
    dot.dataset.unsaved = "sf-a";
    ex.written("branch-head");
    assert.equal(dot.hidden, false);
    ex.open("sf-a", "");
    assert.equal(field("LOG_LEVEL").value, "draft");
    $("var-discard").on.click();
    assert.deepEqual([bar(), field("LOG_LEVEL").value, asks(), dot.hidden, doc.activeElement], ["", "errors", false, true, $("var-add")]);

    // --- one more variable
    $("var-add").on.click();
    assert.deepEqual([$("var-new").hidden, $("var-service").children.map((o) => o.value), $("var-service").value, doc.activeElement], [false, ["app", "cache", "db"], "app", $("var-name")]);
    assert.deepEqual($("var-names").children.map((o) => o.value), ["ENABLE_X", "LOG_LEVEL", "ONLY_MINE"], "a hidden one is not offered");
    const submit = () => $("var-new").on.submit({ preventDefault() {} });
    $("var-name").value = "API_TOKEN";
    submit();
    assert.match($("var-new-error").textContent, /API_TOKEN looks like a secret/);
    assert.equal($("var-new").hidden, false);
    $("var-find").on.input({ target: { value: "nothing like it" } });
    assert.equal($("var-none").textContent, "No variable matches.");
    $("var-service").value = "cache";
    $("var-service").on.change();
    assert.equal($("var-names").children.length, 0);
    $("var-name").value = " MAX_MEMORY ";
    $("var-value").value = "64mb";
    submit();
    assert.deepEqual([$("var-new").hidden, names("var-here"), doc.activeElement === field("MAX_MEMORY")], [true, "LOG_LEVEL ONLY_MINE MAX_MEMORY", true], "it shows, whatever somebody looked for");
    assert.equal(bar(), "1 change not saved | MAX_MEMORY, only for fix/login. In use after the next start | Save", "nothing of it runs");
    click(button("MAX_MEMORY"));
    assert.deepEqual([names("var-here"), doc.activeElement], ["LOG_LEVEL ONLY_MINE", $("var-add")], "one that never was is gone at once");

    // --- everything back, of what shows
    $("var-find").on.input({ target: { value: "log_" } });
    assert.deepEqual([names("var-here"), $("var-reset").hidden], ["LOG_LEVEL", true], "one has its own button");
    $("var-find").on.input({ target: { value: "" } });
    $("var-reset").on.click();
    assert.equal(bar(), "2 changes not saved | LOG_LEVEL and ONLY_MINE, only for fix/login | Save and restart app");
    assert.deepEqual([$("var-reset").hidden, names("var-same")], [true, "ENABLE_X NPM_TOKEN POSTGRES_DB"], "the others have nothing to give back");
    $("var-save").on.click();
    assert.deepEqual(posts[4].body.services, { app: { unset: ["LOG_LEVEL", "ONLY_MINE"] } });
    gets = [];
    posts[4].answer(200, { ok: true, message: "Variables saved. app started again.", run: 10 });
    return next();
  }).then(() => answer([{ name: "app", kind: "container", vars: [v("LOG_LEVEL", "project", "info")] }, { name: "old", kind: "unknown", vars: [v("X", "override", "1")] }, { name: "web", kind: "host", vars: [v("Y", "override", "true")] }])).then(() => {
    assert.deepEqual([bar(), names("var-here"), names("var-same")], ["", "X Y", "LOG_LEVEL"]);
    assert.deepEqual([field("X"), at("X").querySelector(".var-note").textContent, button("X").textContent], [null, "This stack has no old any more.", "Remove"], "it can only go");
    assert.equal(at("Y").children[1].textContent, "not known", "nobody knows what a local app gets from the shell");
    // the server draws the pills again
    const tile = at("Y").children[3];
    pills = pills.concat(pill("web", true));
    assert.equal(tile.querySelector("template"), null);
    ex.written("branch-variables");
    assert.equal(tile.children[0].children[0].cloned.of, "web");
    // an environment that is gone takes its drafts along
    click(field("Y"));
    assert.equal(ex.dirty(), true);
    ex.close();
    ex.drop("sf-a");
    assert.equal(ex.dirty(), false);
    gets = [];
    ex.open("sf-a", "");
    return answer("no such environment\n", 400);
  }).then(() => {
    assert.equal($("var-none").textContent, "The variables cannot be read: no such environment");
    ex.poll();
    return answer(small());
  }).then(() => {
    assert.equal($("var-none").hidden, true, "the next poll has them");
    $("var-find").on.input({ target: { value: "nothing like it" } });
    assert.equal($("var-none").textContent, "No variable matches.");
    $("var-find").on.input({ target: { value: "" } });
    // an answer that a newer question followed changes nothing
    ex.poll();
    ex.poll();
    const newer = small();
    newer[0].vars[1].value = "newer";
    gets[1].answer(newer);
    return next().then(() => { gets[0].answer(small()); return next(); });
  }).then(() => {
    assert.equal(field("LOG_LEVEL").value, "newer");

    // --- what a row says
    ex.open("sf-c", "");
    gets = gets.slice(-1);
    return answer(more());
  }).then(() => {
    const cell = (name, i) => at(name).children[i].children[0], note = (name) => at(name).querySelector(".var-note"), tag = (name) => at(name).querySelector(".tag");
    assert.deepEqual([field("API_KEY"), at("API_KEY").children[2].children[0].textContent, cell("API_KEY", 1).title, button("API_KEY").textContent], [null, "\u2022".repeat(8), "Hidden. This page never has the value", "Reset"], "a hidden one has no field");
    assert.deepEqual([at("LOG_LEVEL").children[1].title, cell("LOG_LEVEL", 1).title, note("VITE_X").textContent], ["compose.yaml", "info", "In use after the next build."]);
    click(button("LOG_LEVEL"));
    assert.equal(note("LOG_LEVEL").textContent, "Goes back to the value of the project.");
    click(button("LOG_LEVEL"));
    // a value that needs a password first is a word of advice until somebody types
    click(button("URL"));
    assert.deepEqual([tag("URL").hidden, note("URL").dataset.wrong, field("URL").attrs["aria-invalid"], bar()], [true, "", "false", ""]);
    assert.match(note("URL").textContent, /^Write the password/);
    ex.poll();
    return answer(more()).then(() => {
      assert.deepEqual([names("var-here"), doc.activeElement === field("URL")], ["API_KEY LOG_LEVEL VITE_X X URL", true], "it waits for the person");
      type("URL", "postgres://a:****@other");
      assert.deepEqual([tag("URL").hidden, note("URL").dataset.wrong, field("URL").attrs["aria-invalid"]], [false, "1", "true"]);
      click(button("URL"));
    });
  }).then(() => {
    // the project and a terminal change something: a field that a person is in waits
    field("VITE_X").focus();
    ex.poll();
    return answer(more({ LOG_LEVEL: { default: "warn" }, URL: { default: "redis://cache" }, VITE_X: { value: "2" } }));
  }).then(() => {
    assert.deepEqual([at("LOG_LEVEL").children[1].textContent, at("URL").children[1].textContent, field("VITE_X").value], ["warn", "redis://cache", "1"]);
    doc.activeElement = doc.body;
    ex.poll();
    assert.equal(field("VITE_X").value, "2");

    // --- find: a name, a value here or of the project, and where it is from
    gets = gets.slice(-1);
    const find = (text) => { $("var-find").on.input({ target: { value: text } }); return names("var-here") + "/" + names("var-same"); };
    assert.deepEqual([" WARN ", ".env.local", "op://", "old", "debug"].map(find), ["LOG_LEVEL/", "/URL", "API_KEY/", "X/", "LOG_LEVEL/"]);
    assert.match($("var-lede").textContent, /^4 variables differ/, "of all of them");
    // the server cannot answer for a moment: what is there stays, and nothing else is said
    find("nothing like it");
    return answer("busy\n", 500).then(() => {
      assert.equal($("var-none").textContent, "No variable matches.");
      ex.open("sf-c", "app");
      assert.equal($("var-none").textContent, "No variable matches.", "another service keeps what somebody looks for");
      gets = gets.slice(-1);
      return answer(more());
    });
  }).then(() => {
    // --- add: which service, and an empty form each time
    const chosen = (service, list) => { ex.envOf("sf-c").services = list; ex.open("sf-c", service); $("var-add").on.click(); const s = $("var-service"); const got = [s.children.map((o) => o.value).join(" "), s.value].join(": "); $("var-cancel").on.click(); return got; };
    const some = (name, more) => Object.assign({ name, kind: "container", vars: [] }, more), of = [some("a"), some("b", { build: true }), some("c", { vars: [v("Z", "override", "1")] }), some("old", { kind: "unknown", vars: [v("X", "override", "1")] })];
    assert.deepEqual([chosen("a", of), chosen("", of), chosen("", of.slice(0, 2)), chosen("", of.slice(0, 1))], ["a b c: a", "a b c: c", "a b: b", "a: a"]);
    ex.envOf("sf-c").services = more();
    $("var-find").on.input({ target: { value: "" } });
    ex.open("sf-c", "old");
    $("var-add").on.click();
    $("var-name").value = "HALF";
    $("var-value").value = "written";
    $("var-new").on.keydown({ key: "Escape", preventDefault() {} });
    assert.deepEqual([$("var-new").hidden, doc.activeElement], [true, $("var-add")]);
    $("var-add").on.click();
    assert.deepEqual([$("var-name").value, $("var-value").value], ["", ""]);
    // the page goes to where the new one shows
    ctx.location.hash = "#environment/sf-c/variables/old";
    $("var-name").value = "PAGE_SIZE";
    $("var-value").value = "50";
    $("var-service").value = "app";
    $("var-new").on.submit({ preventDefault() {} });
    assert.deepEqual([ctx.location.hash, names("var-here")], ["#environment/sf-c/variables", "API_KEY LOG_LEVEL VITE_X X PAGE_SIZE"]);
    // Reset all is for what shows
    $("var-discard").on.click();
    $("var-find").on.input({ target: { value: "_" } });
    $("var-reset").on.click();
    assert.equal(bar(), "3 changes not saved | API_KEY, LOG_LEVEL and 1 more, only for fix/login | Save and restart app");

    // --- a save that nobody waits for
    assert.equal($("toasts").dataset.over, "bar", "a failure does not lie on the buttons");
    ctx.location.hash = "";
    $("var-save").on.click();
    ["API_KEY", "LOG_LEVEL", "VITE_X"].forEach((name) => click(button(name)));
    assert.match(bar(), /^Saving/, "it goes on, whatever somebody takes back");
    ex.close();
    assert.equal($("toasts").dataset.over, "");
    gets = [];
    posts[posts.length - 1].answer(200, { ok: false, message: "Variables saved, but app did not start again.", run: 11 });
    return next();
  }).then(() => {
    assert.equal(ctx.location.hash, "", "a person who left stays where they are");
    ex.poll();
    assert.equal(gets.length, 0, "nobody looks");
    // --- what a person does while a save is on its way
    ex.open("sf-e", "");
    gets = gets.slice(-1);
    const data = small();
    data[0].vars.push(v("SPARE", "project", "s"));
    return answer(data);
  }).then(() => {
    type("LOG_LEVEL", "trace");
    click(button("ONLY_MINE")); // a reset
    $("var-add").on.click();
    [$("var-service").value, $("var-name").value, $("var-value").value] = ["app", "A_NEW", "1"];
    $("var-new").on.submit({ preventDefault() {} });
    click(button("ENABLE_X"));
    click(button("POSTGRES_DB"));
    type("POSTGRES_DB", "other");
    $("var-save").on.click();
    assert.deepEqual(posts[posts.length - 1].body.services, { app: { set: { LOG_LEVEL: "trace", A_NEW: "1", ENABLE_X: "false" }, unset: ["ONLY_MINE"] }, db: { set: { POSTGRES_DB: "other" } } });
    type("LOG_LEVEL", "debug"); // the one that is stored still, and not in a moment
    type("POSTGRES_DB", "app"); // the one of the project
    click(button("ONLY_MINE"));
    click(button("A_NEW"));
    click(button("ENABLE_X"));
    click(button("SPARE")); // it is not in the save
    click(button("SPARE"));
    assert.equal(names("var-same"), "NPM_TOKEN SPARE");
    gets = [];
    posts[posts.length - 1].answer(200, { ok: true, message: "Variables saved. app and db started again.", run: 12 });
    return next();
  }).then(() => {
    assert.deepEqual([field("LOG_LEVEL").value, ex.dirty("sf-e"), names("var-here"), bar()], ["debug", true, "A_NEW ENABLE_X LOG_LEVEL POSTGRES_DB ONLY_MINE", "5 changes not saved | A_NEW, ENABLE_X and 3 more, only for fix/login | Save and restart app and db"], "each of them takes the save back");
    $("var-save").on.click();
    assert.deepEqual(posts[posts.length - 1].body.services, { app: { set: { LOG_LEVEL: "debug", ONLY_MINE: "1" }, unset: ["A_NEW", "ENABLE_X"] }, db: { set: { POSTGRES_DB: "app" } } });
    posts[posts.length - 1].answer(200, { ok: true, message: "Variables saved. app started again.", run: 13 });
    return next();
  }).then(() => {
    assert.deepEqual([bar(), names("var-here"), names("var-same")], ["", "LOG_LEVEL ONLY_MINE POSTGRES_DB", "ENABLE_X NPM_TOKEN SPARE"]);
    type("LOG_LEVEL", "trace");
    $("var-save").on.click();
    type("LOG_LEVEL", "debug");
    assert.equal(bar(), "Saving\u2026 | app starts again. | Save and restart app (off)", "what is on its way, not what comes after it");
    type("LOG_LEVEL", "trace");
    gets = [];
    posts[posts.length - 1].answer(200, { ok: true, message: "Variables saved. app started again.", run: 14 });
    return next();
  }).then(() => {
    assert.equal(bar(), "", "the same value again is no change");
    // the answer after a save does not come: nothing of it is pending
    type("LOG_LEVEL", "traces");
    $("var-save").on.click();
    gets = [];
    posts[posts.length - 1].answer(200, { ok: true, message: "Variables saved. app started again.", run: 14 });
    return next();
  }).then(() => answer("busy\n", 500)).then(() => {
    assert.deepEqual([bar(), field("LOG_LEVEL").value, ex.dirty("sf-e")], ["", "traces", false]);
    // somebody saves another value in a terminal right after a save
    const data = small();
    data[0].vars[1].value = "warn";
    doc.activeElement = doc.body;
    gets = [];
    ex.poll();
    return answer(data);
  }).then(() => {
    assert.deepEqual([bar(), field("LOG_LEVEL").value], ["", "warn"], "it is the newer one, and no change of this page");
    type("ONLY_MINE", "2");
    $("var-save").on.click();
    assert.deepEqual(posts[posts.length - 1].body.services, { app: { set: { ONLY_MINE: "2" } } }, "an old save does not come back with it");
    // an address with a password: the server never sends that one back, and the page
    // does not keep it
    gets = [];
    posts[posts.length - 1].answer(200, { ok: true, message: "Variables saved. app started again.", run: 15 });
    return next();
  }).then(() => answer(small())).then(() => {
    type("ONLY_MINE", "postgres://a:pw@db");
    $("var-save").on.click();
    type("ONLY_MINE", "postgres://a:pw@db/");
    type("ONLY_MINE", "postgres://a:pw@db");
    doc.activeElement = doc.body;
    gets = [];
    posts[posts.length - 1].answer(200, { ok: true, message: "Variables saved. app started again.", run: 16 });
    return next();
  }).then(() => {
    assert.deepEqual([field("ONLY_MINE").value, bar(), gets.length], ["postgres://a:****@db", "", 1], "before the server says anything");
    return answer("busy\n", 500);
  }).then(() => {
    assert.deepEqual([field("ONLY_MINE").value, bar(), ex.dirty("sf-e")], ["postgres://a:****@db", "", false]);
    gets = [];
    ex.poll();
    const data = small();
    data[0].vars[3].value = "postgres://a:****@db";
    doc.activeElement = doc.body;
    return answer(data);
  }).then(() => {
    assert.deepEqual([bar(), field("ONLY_MINE").value], ["", "postgres://a:****@db"]);

    // an answer from before a save comes while it is on its way
    gets = [];
    ex.poll();
    type("LOG_LEVEL", "trace");
    $("var-save").on.click();
    type("LOG_LEVEL", "debug");
    return answer(small());
  }).then(() => {
    gets = [];
    posts[posts.length - 1].answer(200, { ok: true, message: "Variables saved. app started again.", run: 17 });
    return next();
  }).then(() => {
    assert.deepEqual([field("LOG_LEVEL").value, bar()], ["debug", "1 change not saved | LOG_LEVEL, only for fix/login | Save and restart app"], "it does not take the newer change away");
    $("var-discard").on.click();
    doc.activeElement = doc.body;
    return answer(small());
  }).then(() => {
    assert.equal(field("LOG_LEVEL").value, "debug");

    // --- a search for the value that somebody changes
    $("var-find").on.input({ target: { value: "debug" } });
    assert.equal(names("var-here"), "LOG_LEVEL");
    type("LOG_LEVEL", "t");
    assert.deepEqual([names("var-here"), doc.activeElement === field("LOG_LEVEL")], ["LOG_LEVEL", true], "the field stays under the hands of the person");
    doc.activeElement = $("var-find");
    ex.poll();
    assert.equal(names("var-here"), "", "until they go on");
    $("var-find").on.input({ target: { value: "" } });
    ex.drop("sf-e");

    // another branch starts with nothing of this one
    ex.open("sf-c", "");
    $("var-find").value = "vite";
    $("var-find").on.input({ target: $("var-find") });
    assert.equal(names("var-here"), "VITE_X");
    $("var-add").on.click();
    ex.envOf("sf-d").services = more();
    ex.open("sf-d", "");
    assert.deepEqual([$("var-find").value, names("var-here"), $("var-new").hidden], ["", "API_KEY LOG_LEVEL VITE_X X", true]);
    gets = gets.slice(-1);
    return answer([]);
  }).then(() => assert.deepEqual([$("var-none").textContent, $("var-lede").textContent], ["No service has a variable yet.", "A change here is only for this environment, and the repository stays untouched."]));
};
