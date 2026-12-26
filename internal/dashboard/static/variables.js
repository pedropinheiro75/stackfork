// The variables of a branch, on its page (tab Variables): #environment/PROJECT/variables
// and /variables/SERVICE. branch.js calls open() and close(), and poll() after every poll.
// GET /api/env says what each service gets. What a person changes is a draft until Save:
// it stays while they look at another page, and what the server sends goes around it.
(function () {
  "use strict";
  var FLAG_NAME = /^(ENABLE_|FEATURE_|VITE_ENABLE_)|_ENABLED$/;
  // The server refuses the same names, and the ones of the secrets that are mapped.
  var SECRET_NAME = /^(TOKEN|SECRET|PASSWORD)$|_(TOKEN|SECRET|PASSWORD|PASSWD|KEY|CREDENTIALS)$/i;
  var NAME = /^[A-Za-z_][A-Za-z0-9_]*$/, MOST = 4096;
  var envs = {};    // by project: what the server sent, and the drafts, see envOf()
  var view = null;  // the project and the service that show
  var find = "";

  function $(id) { return document.getElementById(id); }
  function all(sel) { return Array.prototype.slice.call(document.querySelectorAll(sel)); }
  function dash() { return window.sfDash; }
  // sent has the drafts of a save that is on its way.
  function envOf(project) { return envs[project] || (envs[project] = { project: project, services: null, asked: 0, draft: {}, drafts: 0, sent: null, refused: "", lost: "" }); }

  // --- the rows ---------------------------------------------------------------------

  // isFlag is for what has a switch: a name like ENABLE_X with a value that can be one,
  // or any true and false.
  function isFlag(name, value) {
    return value === "true" || value === "false" || FLAG_NAME.test(name) && (value === "" || value === "1" || value === "0");
  }
  // The switch writes the words that the app already uses.
  function flagNext(v) { return { "true": "false", "false": "true", "1": "0", "0": "1" }[v] || "true"; }

  // wrong says why a value cannot be stored, in the row of its variable.
  function wrong(value) {
    if (/[\n\r\0]/.test(value)) return "A value is one line.";
    if (new TextEncoder().encode(value).length > MOST) return "A value is at most 4,096 bytes.";
    if (/:\*{4}@/.test(value)) return "Write the password in place of ****. This page never shows it.";
    return "";
  }

  // rowsOf joins what the server sent with the drafts: one row for each variable of
  // each service. here says that the row has a value of its own, or is about to. A draft
  // is a value, a reset, or an open field of the project that nobody typed in yet: that
  // one has no value of its own, so it is no change when the project gets another one.
  function rowsOf(services, draft) {
    var rows = [], known = {};
    function row(s, v) {
      var key = s.name + " " + v.name, d = draft[key] || null, mine = v.origin === "override";
      var r = { key: key, service: s.name, kind: s.kind, build: !!s.build, name: v.name, mine: mine, masked: !!v.masked, stored: v.value,
        has: !!v.has_default, project: v.default === undefined ? null : v.default, source: v.source || "", draft: d };
      r.here = mine || !!d;
      r.reset = !!d && !!d.reset;
      r.value = !d || r.reset || d.open ? v.value : d.value;
      r.flag = mine && !r.masked ? isFlag(v.name, v.value) : !!d && !!d.flag;
      r.changed = !!d && !d.open && d.value !== v.value; // a reset has no value
      r.wrong = !d || r.reset ? "" : s.kind === "gone" ? s.name + " is not in this stack any more." : wrong(r.value);
      known[key] = true;
      rows.push(r);
    }
    services.forEach(function (s) { (s.vars || []).forEach(function (v) { row(s, v); }); });
    Object.keys(draft).forEach(function (key) {
      var d = draft[key];
      if (known[key]) return;
      row(services.filter(function (s) { return s.name === d.service; })[0] || { name: d.service, kind: "gone" }, { name: d.name, value: null, origin: "", has_default: false });
    });
    return rows;
  }

  // ordered puts what is stored first and the drafts under it, as they came. A row that a
  // person works on does not jump.
  function ordered(rows) {
    return rows.filter(function (r) { return r.mine; }).concat(rows.filter(function (r) { return !r.mine; }).sort(function (a, b) { return a.draft.at - b.draft.at; }));
  }

  // bodyOf is what Save sends: only what is another value than the stored one. A service
  // or a variable can have any name, also one that every object has already.
  function bodyOf(rows) {
    var services = Object.create(null);
    rows.forEach(function (r) {
      if (!r.changed) return;
      var s = services[r.service] = services[r.service] || {};
      if (r.reset) (s.unset = s.unset || []).push(r.name);
      else (s.set = s.set || Object.create(null))[r.name] = r.draft.value;
    });
    return services;
  }

  // --- drafts -----------------------------------------------------------------------

  function put(env, r, d) {
    d.service = r.service;
    d.name = r.name;
    d.at = r.draft ? r.draft.at : ++env.drafts;
    env.draft[r.key] = d;
    env.refused = "";
  }
  // leaving says that a save has the row on its way. What is stored now is not what will
  // be stored in a moment, so going back to it is a change too.
  function leaving(env, r) { return !!env.sent && !!env.sent[r.key]; }

  // edit is for a value that a person typed. The stored one is no draft.
  function edit(env, r, value) {
    if (value !== r.stored || leaving(env, r)) put(env, r, { value: value, flag: r.flag });
    else if (r.mine) undo(env, r);
    else put(env, r, { open: true, flag: r.flag });
  }
  function reset(env, r) { put(env, r, { reset: true }); }
  function undo(env, r) {
    if (leaving(env, r)) { put(env, r, r.mine ? { value: r.stored, flag: r.flag } : { reset: true }); return; }
    delete env.draft[r.key];
    env.refused = "";
  }
  // change gives a variable of the project a value of its own. A flag has one other value.
  function change(env, r) {
    var flag = isFlag(r.name, r.project);
    put(env, r, flag ? { value: flagNext(r.project), flag: true } : { open: true });
  }

  // add gives back what is wrong. A name that the service has already gets the value in
  // its own row.
  function add(env, service, name, value) {
    name = name.trim();
    if (!NAME.test(name)) return "A name has letters, digits and underscores, and no digit at the start.";
    if (SECRET_NAME.test(name)) return name + " looks like a secret. Map it in Settings, under Secrets, and let the service read the reference.";
    var r = rowsOf(env.services, env.draft).filter(function (r) { return r.service === service && r.name === name; })[0] || { key: service + " " + name, service: service, name: name };
    if (r.masked) return name + " has a value that stays hidden." + (r.mine ? " Reset it first." : "");
    if (value === "" && FLAG_NAME.test(name)) value = "true";
    var why = wrong(value);
    if (why) return why;
    if (!r.mine) r.flag = isFlag(name, value);
    edit(env, r, value);
    return "";
  }

  // settle drops the drafts that say what the server has now: somebody saved the same in
  // a terminal.
  function settle(env) {
    rowsOf(env.services, env.draft).forEach(function (r) { if (r.draft && (r.reset ? !r.mine : r.mine && !r.changed)) delete env.draft[r.key]; });
  }

  // hide takes the password out of an address, as the server does in what it sends.
  function hide(value) { return value.replace(/(:\/\/[^:\/@\s]*:)\S*@/g, "$1****@"); }

  // stored is for a save that worked: what it sent is what the server has now. What a
  // person did meanwhile stays a draft.
  function stored(env) {
    Object.keys(env.sent).forEach(function (key) {
      var d = env.sent[key], now = env.draft[key], s = env.services.filter(function (s) { return s.name === d.service; })[0], v = s && s.vars.filter(function (v) { return v.name === d.name; })[0];
      if (now && now.value === d.value) delete env.draft[key]; // two resets have none
      if (!s) return;
      if (!v) s.vars.push(v = { name: d.name, has_default: false, default: null });
      v.origin = d.reset ? "project" : "override";
      v.value = d.reset ? v.default : hide(d.value);
      if (d.reset && !v.has_default) s.vars.splice(s.vars.indexOf(v), 1);
      s.vars.sort(function (a, b) { return a.name < b.name ? -1 : 1; });
    });
    env.sent = null;
  }

  function changes(env) { return env.services ? rowsOf(env.services, env.draft).filter(function (r) { return r.changed; }) : []; }
  // dirty says that something is not saved, here or in any environment.
  function dirty(project) {
    return Object.keys(envs).some(function (p) { return (!project || p === project) && changes(envs[p]).length > 0; });
  }

  // --- the page ---------------------------------------------------------------------

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
  }

  // valueOf is a value as text. A hidden one is never on the page.
  function valueOf(value, hidden) {
    var e = el("span", hidden || value === "" ? "var-no" : "mono", hidden ? "\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022" : value === "" ? "empty" : value);
    e.title = hidden ? "Hidden. This page never has the value" : value;
    return e;
  }

  // serviceOf has the tile that the server draws for the pill of the service.
  function serviceOf(name) {
    var e = el("span", "var-service"), pill = pills().filter(function (p) { return p.dataset.varOf === name; })[0], tile = pill && pill.querySelector("template");
    if (tile) e.append(tile.content.firstElementChild.cloneNode(true));
    e.append(el("span", "", name));
    return e;
  }

  function cell(tag, cls) { return el(tag, cls); }
  function fill(td, child) { td.textContent = ""; td.append(child); }

  // hereRow is a row with a value of its own. paint changes only what is another now, so
  // a person who types keeps the field, and the button that they pressed stays.
  function hereRow(r) {
    var tr = el("tr"), name = cell("th", "var-name"), project = cell("td", "var-project"), value = cell("td", "var-here"), service = cell("td", "var-of"), act = cell("td", "var-act");
    var tag = el("span", "tag tag-attention", "not saved"), field = el("div", "var-field"), note = el("p", "var-note"), button = el("button", "btn btn-small btn-ghost");
    name.scope = "row";
    name.append(el("span", "mono", r.name), " ", tag);
    note.id = "var-note-" + (hereRow.n = (hereRow.n || 0) + 1);
    value.append(field, note);
    button.type = "button";
    act.append(button);
    tr.append(name, project, value, service, act);
    tr.paint = function (r) {
      tr.row = r;
      tag.hidden = !r.changed;
      var was = [r.has, r.project, r.kind].join("\n");
      if (tr.was !== was) {
        tr.was = was;
        var none = el("span", "var-no", r.kind === "host" ? "not known" : "not set");
        if (r.kind === "host") none.title = "A local app also gets the variables of your shell. stackfork knows only the ones from here";
        fill(project, r.has ? valueOf(r.project, r.project === null) : none);
        if (r.source) project.title = r.source;
      }
      var control = r.reset ? "reset" : r.masked || r.kind === "unknown" ? "fixed" : r.flag ? "flag" : "text";
      if (tr.control !== control) {
        tr.control = control;
        fill(field, { reset: resetField, fixed: fixedField, flag: flagField, text: textField }[control](r, note.id));
      }
      field.firstElementChild.paint(r);
      var said = r.wrong || (r.reset ? (r.has ? "Goes back to the value of the project." : "Goes away.") : r.kind === "unknown" ? "This stack has no " + r.service + " any more." : r.build && /^VITE_/.test(r.name) ? "In use after the next build." : "");
      note.textContent = said;
      note.hidden = !said;
      note.dataset.wrong = r.wrong && r.changed ? "1" : ""; // before that it is a word of advice
      if (tr.tile !== drawn) { tr.tile = drawn; fill(service, serviceOf(r.service)); }
      var does = r.draft ? "undo" : "reset", word = r.draft ? "Undo" : r.has ? "Reset" : "Remove";
      if (button.dataset.varDo !== does || button.textContent !== word) {
        button.dataset.varDo = does;
        button.textContent = word;
        button.setAttribute("aria-label", word + " " + r.name + " of " + r.service);
        button.title = { Undo: "Leave it as it was", Reset: "Back to the value of the project", Remove: "The project does not have it" }[word];
      }
    };
    return tr;
  }

  function fixedField() { var e = el("span"); e.paint = function (r) { fill(e, valueOf(r.value, r.masked)); }; return e; }
  function resetField() { var e = el("s"); e.paint = function (r) { fill(e, valueOf(r.stored, r.masked)); }; return e; }

  function flagField(r) {
    var b = el("button", "switch");
    b.type = "button";
    b.dataset.varDo = "flag";
    b.setAttribute("role", "switch");
    b.setAttribute("aria-label", r.name + " for " + r.service);
    var track = el("span", "switch-track"), word = el("span", "mono");
    track.setAttribute("aria-hidden", "true");
    track.append(el("span", "switch-thumb"));
    b.append(track, word);
    b.paint = function (r) { b.setAttribute("aria-checked", String(r.value === "true" || r.value === "1")); word.textContent = r.value; };
    return b;
  }

  function textField(r, note) {
    var t = el("textarea", "var-value mono");
    t.rows = 1;
    t.spellcheck = false;
    t.autocapitalize = "off";
    t.setAttribute("autocomplete", "off");
    t.setAttribute("aria-label", "Value of " + r.name + " for " + r.service);
    t.setAttribute("aria-describedby", note);
    t.paint = function (r) {
      if (t.value !== r.value && t !== document.activeElement) t.value = r.value;
      t.setAttribute("aria-invalid", String(!!r.wrong && r.changed));
      fit(t);
    };
    return t;
  }
  // fit shows the whole value, however long it is, where the styles cannot.
  function fit(t) {
    if (window.CSS && CSS.supports("field-sizing", "content") || !t.scrollHeight) return;
    t.style.height = "auto";
    t.style.height = t.scrollHeight + 2 + "px";
  }

  function sameRow(r) {
    var tr = el("tr"), name = cell("th", "var-name"), value = cell("td", "var-project"), source = cell("td", "var-source"), service = cell("td", "var-of"), act = cell("td", "var-act");
    name.scope = "row";
    name.append(el("span", "mono", r.name));
    tr.append(name, value, source, service, act);
    tr.paint = function (r) {
      tr.row = r;
      var was = [r.project, r.masked, r.source, drawn].join("\n");
      if (tr.was === was) return;
      tr.was = was;
      fill(value, valueOf(r.project, r.masked));
      source.textContent = source.title = r.source;
      fill(service, serviceOf(r.service));
      act.textContent = "";
      if (r.masked) return;
      var b = el("button", "btn btn-small btn-ghost", "Change");
      b.type = "button";
      b.dataset.varDo = "change";
      b.setAttribute("aria-label", "Change " + r.name + " of " + r.service);
      act.append(b);
    };
    return tr;
  }

  // list puts rows in a table. A row that stays is not moved: it can have the focus.
  function list(body, rows, make) {
    var old = body.of || {}, now = {};
    rows.forEach(function (r) { now[r.key] = old[r.key] || make(r); });
    Object.keys(old).forEach(function (key) { if (!now[key]) old[key].remove(); });
    rows.forEach(function (r, i) {
      if (body.children[i] !== now[r.key]) body.insertBefore(now[r.key], body.children[i] || null);
      now[r.key].paint(r);
    });
    body.of = now;
  }

  function pills() { return all("#branch-variables [data-var-of]"); }
  var drawn = 0; // how often the server drew the pills, with the tiles
  function names(list) {
    return list.length < 3 ? list.join(" and ") : list.slice(0, 2).join(", ") + " and " + (list.length - 2) + " more";
  }
  function plural(n, word) { return n + " " + word + (n === 1 ? "" : "s"); }

  // editing is the row that a person is in. It stays when a search does not find the new
  // value.
  function editing() {
    var e = document.activeElement, tr = e && e.closest && e.closest("tr");
    return tr && tr.row ? tr.row.key : "";
  }

  function shows(r) {
    return (!view.service || r.service === view.service) &&
      (!find || [r.name, r.service, r.source, r.value, r.project].join("\n").toLowerCase().indexOf(find) >= 0);
  }

  function paint() {
    if (!view) return;
    var env = envOf(view.project), rows = env.services ? rowsOf(env.services, env.draft) : [], busy = editing(), shown = rows.filter(function (r) { return shows(r) || r.key === busy; });
    var here = ordered(shown.filter(function (r) { return r.here; })), same = shown.filter(function (r) { return !r.here; });
    list($("var-here"), here, hereRow);
    list($("var-same"), same, sameRow);
    $("var-here-part").hidden = !here.length;
    $("var-same-part").hidden = !same.length;
    var mine = rows.filter(function (r) { return r.mine; }).length;
    $("var-lede").textContent = !env.services ? "" : mine ? plural(mine, "variable") + (mine === 1 ? " differs" : " differ") + " from the project, only in this environment. The repository stays untouched."
      : (rows.some(function (r) { return r.has; }) ? "Every variable has the value of the project. " : "") + "A change here is only for this environment, and the repository stays untouched.";
    var none = shown.length ? "" : env.lost ? "The variables cannot be read: " + env.lost : !env.services ? "Reading\u2026" : rows.length ? "No variable matches." : "No service has a variable yet.";
    $("var-none").textContent = none;
    $("var-none").hidden = !none;
    $("var-add").disabled = !env.services;
    $("var-reset").hidden = here.filter(function (r) { return r.mine && !r.reset; }).length < 2;
    paintPills(rows);
    paintBar(env, rows);
    paintDot();
  }

  function paintPills(rows) {
    pills().forEach(function (p) {
      if (p.dataset.varOf === view.service) p.setAttribute("aria-current", "true"); else p.removeAttribute("aria-current");
      p.querySelector(".pill-n").textContent = rows.length ? rows.filter(function (r) { return !p.dataset.varOf || r.service === p.dataset.varOf; }).length : "";
    });
  }

  // paintBar is for the bar at the foot, which is there while something is not saved.
  function paintBar(env, rows) {
    var news = rows.filter(function (r) { return r.changed; }), bad = news.filter(function (r) { return r.wrong; })[0], saving = !!env.sent;
    var going = saving ? Object.keys(env.sent).map(function (key) { return env.sent[key].service; }) : news.map(function (r) { return r.service; }), head = document.querySelector("#branch-head .bp-node");
    var runs = pills().filter(function (p) { return p.dataset.runs === "1" && going.indexOf(p.dataset.varOf) >= 0; }).map(function (p) { return p.dataset.varOf; });
    $("var-bar").hidden = !news.length && !saving;
    lift(!$("var-bar").hidden);
    say($("var-count"), saving ? "Saving\u2026" : plural(news.length, "change") + " not saved");
    say($("var-what"), saving ? (runs.length ? names(runs) + (runs.length === 1 ? " starts" : " start") + " again." : "") : env.refused ? "" : bad ? bad.name + ": " + bad.wrong :
      names(news.map(function (r) { return r.name; })) + (head ? ", only for " + head.dataset.branch : "") + (runs.length ? "" : ". In use after the next start"));
    say($("var-refused"), saving ? "" : env.refused);
    say($("var-save"), runs.length ? "Save and restart " + names(runs) : "Save");
    $("var-save").disabled = saving || !!bad || !news.length;
    $("var-discard").disabled = saving;
  }
  function say(e, text) { if (e.textContent !== text) e.textContent = text; } // a screen reader reads each change
  // lift puts the toasts over the bar: a failure stays until somebody dismisses it.
  function lift(on) { $("toasts").dataset.over = on ? "bar" : ""; }

  // paintDot marks the tab while something is not saved: the drafts stay when a person
  // goes to another tab.
  function paintDot() {
    all("#branch-head [data-unsaved]").forEach(function (e) { e.hidden = !dirty(e.dataset.unsaved); });
  }

  // written puts back what the server does not know in a part that it wrote again.
  function written(id) {
    if (id === "branch-head") paintDot();
    if (id !== "branch-variables") return;
    drawn++;
    paint();
  }

  // --- the server -------------------------------------------------------------------

  // read asks for the variables. An answer that a newer question followed is from
  // before it, and changes nothing.
  function read(env) {
    var mine = ++env.asked;
    return fetch("/api/env?project=" + encodeURIComponent(env.project), { credentials: "same-origin" })
      .then(function (res) { return res.text().then(function (text) { if (!res.ok) throw new Error(text.trim() || "status " + res.status); return text; }); })
      .then(function (text) {
        if (mine !== env.asked) return;
        env.lost = "";
        env.services = JSON.parse(text).services || [];
        settle(env);
      })
      .catch(function (err) { if (!env.services) env.lost = err.message; });
  }
  function load() {
    var env = envOf(view.project);
    if (!env.sent) read(env).then(paint);
  }

  function save() {
    var env = envOf(view.project), rows = changes(env);
    if (env.sent) return;
    env.asked++; // an answer that is on its way is from before the save
    env.sent = {};
    rows.forEach(function (r) { env.sent[r.key] = r.draft; });
    paint();
    dash().post("/api/env", { project: env.project, services: bodyOf(rows) })
      .then(function (res) { return res.json().then(function (body) { return { ok: res.ok, body: body }; }, function () { return { ok: false, body: { message: "status " + res.status } }; }); })
      .catch(function (err) { return { ok: false, body: { message: "The dashboard does not answer: " + err.message } }; })
      .then(function (res) {
        if (res.ok) {
          stored(env);
          dash().log(env.project + ": " + res.body.message, res.body.ok ? "ok" : "failed");
          dash().toast(res.body.ok ? "ok" : "failed", res.body.message);
          dash().poll();
        } else {
          env.sent = null;
          env.refused = res.body.message || "The dashboard refused it.";
        }
        paint();
        if (!view || view.project !== env.project) return;
        load(); // somebody can have changed something else meanwhile
        if (document.activeElement === document.body) $(res.ok ? "var-add" : "var-save").focus({ preventScroll: true }); // a button that waits has no focus
        if (res.ok && !res.body.ok && res.body.run) location.hash = dash().runAddress(env.project, res.body.run); // its log says why
      });
  }

  // --- what a person does -----------------------------------------------------------

  // at finds a control of a row again, wherever the row is now.
  function focus(key, sel) {
    var row = [$("var-here"), $("var-same")].map(function (b) { return (b.of || {})[key]; }).filter(Boolean)[0];
    var e = row && row.querySelector(sel) || $("var-add");
    e.focus();
    if (e.select) e.select();
  }

  function act(button) {
    var env = envOf(view.project), r = button.closest("tr").row, does = button.dataset.varDo;
    if (does === "flag") edit(env, r, flagNext(r.value));
    if (does === "reset") reset(env, r);
    if (does === "undo") undo(env, r);
    if (does === "change") change(env, r);
    paint();
    if (does === "change") focus(r.key, ".var-field textarea, .var-field button");
    if (does === "undo" && !r.mine) focus(r.key, "button"); // back among the others, or gone
  }

  function openNew(on) {
    var env = envOf(view.project), select = $("var-service");
    $("var-new").hidden = !on;
    $("var-add").setAttribute("aria-expanded", String(on));
    say($("var-new-error"), "");
    if (!on) return;
    var choices = env.services.filter(function (s) { return s.kind !== "unknown"; });
    select.textContent = "";
    choices.forEach(function (s) { var o = el("option", "", s.name); o.value = s.name; select.append(o); });
    // the service of the pill, or one that a change is likely for
    var likely = [function (s) { return s.name === view.service; }, function (s) { return s.vars.some(function (v) { return v.origin === "override"; }); }, function (s) { return s.build || s.kind === "host"; }, function () { return true; }]
      .map(function (is) { return choices.filter(is)[0]; }).filter(Boolean)[0];
    if (likely) select.value = likely.name;
    $("var-name").value = $("var-value").value = "";
    offer();
    $("var-name").focus();
  }
  // offer has the names that the service gets from the project already.
  function offer() {
    var list = $("var-names"), env = envOf(view.project), of = env.services.filter(function (s) { return s.name === $("var-service").value; })[0];
    list.textContent = "";
    (of ? of.vars : []).forEach(function (v) { if (!v.masked) { var o = el("option"); o.value = v.name; list.append(o); } });
  }

  function wire() {
    var tab = $("branch-tab-variables");
    tab.addEventListener("click", function (e) { var b = e.target.closest("[data-var-do]"); if (b && view) act(b); });
    tab.addEventListener("input", function (e) {
      if (!e.target.classList.contains("var-value")) return;
      edit(envOf(view.project), e.target.closest("tr").row, e.target.value);
      paint();
    });
    // a value has one line, and Enter must not restart a service by accident
    tab.addEventListener("keydown", function (e) { if (e.key === "Enter" && e.target.classList.contains("var-value")) e.preventDefault(); });
    $("var-find").addEventListener("input", function (e) { find = e.target.value.trim().toLowerCase(); paint(); });
    $("var-reset").addEventListener("click", function () {
      var env = envOf(view.project);
      rowsOf(env.services, env.draft).filter(shows).forEach(function (r) { if (r.mine) reset(env, r); });
      paint();
      $("var-discard").focus();
    });
    $("var-add").addEventListener("click", function () { openNew($("var-new").hidden); });
    $("var-cancel").addEventListener("click", function () { openNew(false); $("var-add").focus(); });
    $("var-new").addEventListener("keydown", function (e) { if (e.key === "Escape") { e.preventDefault(); openNew(false); $("var-add").focus(); } });
    $("var-service").addEventListener("change", offer);
    $("var-new").addEventListener("submit", function (e) {
      e.preventDefault();
      var env = envOf(view.project), service = $("var-service").value, name = $("var-name").value.trim(), why = add(env, service, name, $("var-value").value);
      say($("var-new-error"), why);
      if (why) { $("var-name").focus(); return; }
      openNew(false);
      if (find || view.service && view.service !== service) { find = $("var-find").value = ""; if (view.service) location.hash = "#environment/" + encodeURIComponent(view.project) + "/variables"; view.service = ""; }
      paint();
      focus(service + " " + name, ".var-field textarea, .var-field button");
    });
    $("var-discard").addEventListener("click", function () { var env = envOf(view.project); env.draft = {}; paint(); $("var-add").focus(); });
    $("var-save").addEventListener("click", save);
    window.addEventListener("beforeunload", function (e) { if (dirty()) { e.preventDefault(); e.returnValue = ""; } });
  }

  // --- for branch.js ----------------------------------------------------------------

  function open(project, service) {
    var another = !view || view.project !== project;
    view = { project: project, service: service };
    if (another) { find = $("var-find").value = ""; openNew(false); }
    paint();
    load();
  }
  function close() { if (view) lift(false); view = null; }
  function poll() { if (view) { paint(); load(); } } // the tab may show only now
  // drop is for an environment that is gone.
  function drop(project) { delete envs[project]; }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();

  window.sfVars = { open: open, close: close, poll: poll, written: written, dirty: dirty, drop: drop };
  if (typeof window.__sfVarsExport === "function") {
    window.__sfVarsExport({ isFlag: isFlag, flagNext: flagNext, wrong: wrong, envOf: envOf, rowsOf: rowsOf, ordered: ordered, bodyOf: bodyOf, edit: edit, reset: reset, undo: undo, change: change, add: add, settle: settle, stored: stored, hide: hide,
      names: names, open: open, close: close, poll: poll, written: written, dirty: dirty, drop: drop, wire: wire });
  }
})();
