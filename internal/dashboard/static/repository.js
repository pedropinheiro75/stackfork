// The page of one repository: #project/NAME, /startup, /resources and /configuration.
// app.js calls enter() and leave() when the view changes and refresh() after every poll.
// The server writes the head, what waits for a person, Branches and Configuration
// (repository.go). This file asks for them. For the other two tabs it reads /api/project
// and /api/project/resources, and project-workflow.js and project-resources.js draw them.
(function () {
  "use strict";
  var TABS = ["branches", "startup", "resources", "configuration"], RANGES = ["15m", "1h", "6h"];
  var PARTS = ["rp-head", "rp-notices", "rp-branches", "rp-config", "rp-how", "rp-last"];
  // route is what the address names. It also has what belongs to this visit only: the
  // requests on their way and what they brought. An answer that comes after the person left
  // finds another route here, and changes nothing.
  var route = null;
  var shown = "";      // the repository and the tab that the parts of the page are of
  var filter = "all";  // of the branches
  var arriving = false, timer = null;

  function $(id) { return document.getElementById(id); }
  function all(sel) { return Array.prototype.slice.call(document.querySelectorAll(sel)); }
  function dash() { return window.sfDash; }
  function visible() { return document.visibilityState === "visible"; }
  function esc(s) { return String(s).replace(/[&<>"]/g, function (c) { return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]; }); }

  // parse reads the address. The name in it is encoded. One from before the page had tabs
  // names no tab, and what it asks for says which one it is about.
  function parse(hash) {
    var at = /^#project\/([^\/?]+)(?:\/([a-z]+))?(?:\?(.*))?$/.exec(hash || "");
    if (!at) return null;
    var q = new URLSearchParams(at[3] || ""), name = at[1], tab = at[2];
    try { name = decodeURIComponent(name); } catch (e) { return null; }
    if (!tab) tab = q.has("mode") || q.has("checkout") || q.has("step") ? "startup" : q.has("range") ? "resources" : "branches";
    if (TABS.indexOf(tab) < 0) return null;
    return { name: name, path: q.get("path") || "", tab: tab, mode: q.get("mode") || "", checkout: q.get("checkout"), step: q.get("step") || "",
      range: RANGES.indexOf(q.get("range")) >= 0 ? q.get("range") : "1h" };
  }
  function address(r) {
    var q = new URLSearchParams();
    if (r.path) q.set("path", r.path);
    if (r.tab === "startup") {
      if (r.mode) q.set("mode", r.mode);
      if (r.checkout !== null) q.set("checkout", r.checkout);
      if (r.step) q.set("step", r.step);
    }
    if (r.tab === "resources" && r.range !== "1h") q.set("range", r.range);
    var text = q.toString();
    return "#project/" + encodeURIComponent(r.name) + (r.tab === "branches" ? "" : "/" + r.tab) + (text ? "?" + text : "");
  }
  // keep writes what a person chose into the address, without a step in the history.
  function keep() { try { history.replaceState(null, "", address(route)); } catch (e) { /* the page works without it */ } }

  // show leaves one of these on the page: a tab, the words while there is no page yet, or
  // the ones for a page that is not there.
  function show(what) {
    $("content").dataset.tab = what;
    TABS.forEach(function (t) { $("rp-tab-" + t).hidden = what !== t; });
    $("rp-wait").hidden = what !== "wait";
    $("rp-gone").hidden = what !== "gone";
  }
  function wait(text) { $("rp-wait").textContent = text; show("wait"); }
  function clear() {
    PARTS.forEach(function (id) { dash().writePart(id, ""); });
    // the scripts that draw know a place by its element: another repository gets a new one
    ["rp-startup", "rp-resources"].forEach(function (id) { $(id).replaceWith($(id).cloneNode(false)); });
    shown = "";
  }
  function gone(status) {
    clear();
    show("gone");
    document.title = "stackfork";
    var twice = status === 409;
    $("rp-gone-title").textContent = twice ? "Two repositories have this name" : route ? "There is no repository " + route.name : "There is no such page";
    $("rp-gone-text").textContent = twice ? "Open the one that you mean from Repositories." : route ? "It moved, or its folder is not one that stackfork scans. Settings has the folders." : "The address names no repository.";
    settle();
  }

  function query(r) { return "name=" + encodeURIComponent(r.name) + (r.path ? "&path=" + encodeURIComponent(r.path) : ""); }
  function get(url) {
    return fetch(url, { credentials: "same-origin" }).then(function (res) {
      if (res.ok || res.status === 404 || res.status === 409) return res;
      throw new Error("status " + res.status);
    });
  }

  // refresh asks for the page. A second call while an answer is on its way waits for it and
  // asks again: that answer can be from before an action.
  function refresh() {
    var r = route;
    if (!r) return Promise.resolve();
    if (r.asking) { r.again = true; return r.asking; }
    r.asking = get("/fragments/repository?" + query(r) + "&tab=" + r.tab)
      .then(function (res) { return res.text().then(function (html) { return { ok: res.ok, status: res.status, html: html }; }); })
      .then(function (a) {
        if (r !== route) return null;
        r.came = true;
        if (!a.ok) { gone(a.status); return null; }
        shown = r.name + " " + r.path;
        show(r.tab);
        dash().writeParts(a.html);
        document.title = r.name + " \u00B7 stackfork";
        paintFilter();
        settle();
        return r.tab === "startup" ? startup(r) : null;
      })
      .catch(function () {
        // What came for this address stays, and the banner says when it is old. So does the
        // head of the repository when it is another tab that does not come.
        if (r !== route || r.came) return;
        wait("This page did not load. It is tried again every few seconds.");
      })
      .then(function () {
        r.asking = null;
        if (r === route && r.again) { r.again = false; return refresh(); }
      });
    return r.asking;
  }

  // settle comes once after a link: the page has the focus when what had it went away.
  function settle() {
    if (!arriving) return;
    arriving = false;
    var at = document.activeElement;
    if (at && at !== document.body && at.getClientRects().length) return;
    var name = document.querySelector("#view-project .bp-name") || $("rp-gone-title");
    if (name) name.focus({ preventScroll: true });
  }
  function ready() { var h = document.querySelector("#rp-head .bp-name"); return !!h && h.dataset.ready === "1"; }

  // --- Branches ---------------------------------------------------------------------

  function paintFilter() {
    var pills = all("#rp-branches .pill"), n = 0;
    if (!pills.length) return;
    pills.forEach(function (p) { p.setAttribute("aria-pressed", String(p.dataset.rpFilter === filter)); });
    all("#rp-branches .rp-row").forEach(function (row) {
      row.hidden = filter !== "all" && row.dataset.of !== filter;
      if (!row.hidden) n++;
    });
    $("rp-none").hidden = n > 0;
  }

  // --- Startup ----------------------------------------------------------------------

  function json(url) { return get(url).then(function (res) { if (!res.ok) throw new Error("status " + res.status); return res.json(); }); }

  // startup reads the plan and the last runs. The steps that the panel shows are of the
  // checkout that is chosen, so another choice reads again.
  function startup(r) {
    $("rp-steps").hidden = !ready(); // the notice says what to do first
    if (!ready()) return null;
    var of = r.checkout;
    return json("/api/project?" + query(r) + (of === null ? "" : "&checkout=" + encodeURIComponent(of))).then(function (p) {
      if (r !== route || of !== r.checkout) return;
      r.project = p;
      paintStartup();
    }).catch(function (e) { if (r === route && !r.project) $("rp-startup").innerHTML = '<p class="none">The startup steps did not load: ' + esc(e.message) + ".</p>"; });
  }
  // chosen is the checkout whose last run shows: the one of the address, or the one that the
  // server took while nobody chose.
  function chosen(p) {
    var key = route.checkout === null ? p.checkout : route.checkout;
    return p.checkouts.filter(function (c) { return c.key === key; })[0] || null;
  }
  function modeOf(p, c) {
    if (p.modes.indexOf(route.mode) >= 0) return route.mode;
    return c && c.last_run && p.modes.indexOf(c.last_run.mode) >= 0 ? c.last_run.mode : p.default_mode;
  }
  function paintStartup() {
    var p = route.project, c = chosen(p), mode = modeOf(p, c), run = c && c.last_run;
    var state = !run ? "" : run.outcome === "succeeded" ? ["ok", "dot", "Succeeded"] : run.outcome === "failed" ? ["failed", "slash", "Failed" + (run.failed_step ? " at " + run.failed_step : "")] :
      run.outcome === "running" ? ["busy", "arc", "Running"] : ["attention", "half", "Interrupted"];
    // the choices and the result are two parts: the time changes, and that must not close a
    // select that somebody has open
    dash().writePart("rp-how", (p.modes.length < 2 ? "" : '<fieldset class="segmented"><legend class="sr-only">Show the steps for</legend>' + p.modes.map(function (m) {
      return '<label><input type="radio" name="rp-steps" value="' + m + '" data-key="rp/steps/' + m + '"' + (m === mode ? " checked" : "") + "><span>" + (m === "hybrid" ? "Hybrid" : "Container") + "</span></label>";
    }).join("") + "</fieldset>") +
      '<label class="rp-of"><span class="bp-note">Last run of</span><span class="select"><select id="rp-run-of" data-key="rp/run-of"><option value="">no branch</option>' + p.checkouts.filter(function (x) { return x.last_run; }).map(function (x) {
        return '<option value="' + esc(x.key) + '"' + (c && x.key === c.key ? " selected" : "") + ">" + esc(x.branch) + "</option>";
      }).join("") + '</select><svg class="i" aria-hidden="true" focusable="false"><use href="#i-right"/></svg></span></label>');
    dash().writePart("rp-last", !run ? "" : '<span class="state state-' + state[0] + '"><svg class="g g-' + state[0] + '" aria-hidden="true" focusable="false"><use href="#g-' + state[1] + '"/></svg>' + esc(state[2]) + '</span><span class="bp-note">run ' + run.id + ", " + dash().agoText(run.started_at) +
        (run.outcome === "running" ? "" : ", " + dash().fmtDur(run.duration_ms)) + (run.mode !== mode ? ", in " + esc(run.mode) + " mode" : "") + "</span>" +
      (run.mode !== mode ? '<button type="button" class="btn btn-small" data-rp-mode="' + esc(run.mode) + '" data-key="rp/its-mode">Show ' + esc(run.mode) + "</button>" : ""));
    window.sfProjectWorkflow.render($("rp-startup"), p, { mode: mode, checkout: c ? c.key : "", node: route.step || null, project: c ? c.project : "",
      onSelect: function (id) { route.step = id || ""; keep(); }, onMode: function (m) { route.mode = m; keep(); paintStartup(); } });
  }

  // --- Resources --------------------------------------------------------------------

  function resources() {
    var r = route;
    if (!r || r.tab !== "resources") return;
    $("rp-resources").hidden = !ready();
    if (r.measuring || !ready()) return;
    var range = r.range;
    r.measuring = true;
    json("/api/project/resources?" + query(r) + "&range=" + range)
      .then(function (res) { if (r === route && range === r.range) { r.measures = res; paintResources(); } })
      .catch(function (e) { if (r === route && !r.measures) $("rp-resources").innerHTML = '<p class="none">The measures did not load: ' + esc(e.message) + ".</p>"; })
      .then(function () { r.measuring = false; if (r === route && range !== r.range) resources(); });
  }
  function paintResources() {
    window.sfProjectResources.render($("rp-resources"), route.measures, { range: route.range, onRange: function (x) { route.range = x; keep(); resources(); } });
  }

  // --- what a person does here ------------------------------------------------------

  // setting posts a choice of Configuration. The page is written again either way, so a
  // refusal shows what the server still has.
  function setting(op, value, word) {
    return dash().post("/api/config", { op: op, value: value })
      .then(function (res) { return res.json().then(function (b) { if (!res.ok || b.ok === false) throw new Error(b.message || "refused"); }); })
      .then(function () { dash().log(word, "ok"); }, function (e) { dash().log(word + ": " + e.message, "failed"); dash().toast("failed", e.message); })
      .then(function () { dash().forgetPart("rp-config"); return refresh(); });
  }

  function onClick(e) {
    function on(sel) { return e.target.closest(sel); }
    var el;
    if (!route) return;
    if ((el = on("[data-rp-filter]"))) { filter = el.dataset.rpFilter; paintFilter(); return; }
    if ((el = on("[data-rp-mode]"))) { route.mode = el.dataset.rpMode; keep(); paintStartup(); return; }
    if (on("[data-rescan]")) { setting("rescan", "", "scanning the folders").then(function () { setTimeout(refresh, 800); }); return; }
    if ((el = on("[data-secrets-check]"))) { dash().checkSecrets(el); return; }
    if ((el = on("[data-secret-set]"))) dash().setSecretValue(el);
  }
  function onChange(e) {
    var t = e.target;
    if (!route) return;
    if (t.name === "rp-steps") { route.mode = t.value; keep(); paintStartup(); return; }
    if (t.id === "rp-run-of") { route.checkout = t.value; route.mode = ""; keep(); startup(route); return; }
    if (t.dataset.modeFor) { setting("set-mode", t.dataset.modeFor + "=" + t.value, route.name + ": the default mode is " + t.value); return; }
    if (t.matches("select[data-cleanup-for], input[data-cleanup-grace], input[data-cleanup-delete]")) dash().postCleanup(t);
  }

  // --- lifecycle --------------------------------------------------------------------

  function enter() {
    var next = parse(location.hash), last = route;
    route = next;
    arriving = true;
    if (!next) { gone(0); return; }
    if (last && last.name === next.name && last.path === next.path) { next.project = last.project; next.measures = last.range === next.range ? last.measures : null; }
    // What is on the page of another repository goes at once: its buttons would act on what
    // the address does not name any more.
    if (shown !== next.name + " " + next.path) { clear(); filter = "all"; wait("Loading\u2026"); }
    else {
      show(next.tab);
      if (next.tab === "startup" && next.project) paintStartup();
      if (next.tab === "resources" && next.measures) paintResources();
    }
    refresh().then(resources);
    if (!timer) timer = setInterval(function () { if (visible()) resources(); }, 10000);
  }
  function leave() {
    if (route) document.title = "stackfork";
    route = null;
    arriving = false;
    clearInterval(timer);
    timer = null;
  }
  function wire() {
    $("view-project").addEventListener("click", onClick);
    $("view-project").addEventListener("change", onChange);
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();

  window.sfRepository = { enter: enter, leave: leave, refresh: refresh };
  if (typeof window.__sfRepositoryExport === "function") window.__sfRepositoryExport({ parse: parse, address: address, enter: enter, leave: leave, refresh: refresh, wire: wire });
})();
