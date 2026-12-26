// The page of one branch: #environment/PROJECT, /logs[/SERVICE], /variables[/SERVICE],
// /runs and /runs/ID[/STEP]. app.js calls enter() and leave() when the view changes and
// refresh() after every poll. The server writes the parts of the page
// (branchpage.go). This file asks for them, draws the measures and opens the log of
// a step. The lines of the logs are in logs.js, and the variables in variables.js.
(function () {
  "use strict";
  // route is what the address names. It also has what belongs to this visit only:
  // the requests on their way and the logs that were read. An answer that comes
  // after the person left finds another route here, and changes nothing.
  var route = null;
  var shown = null;           // the route that the parts of the page are of
  var filter = "all";         // of the list of runs
  var opened = {};            // the steps that a person opened or closed, by their key
  var measures = null, drawn = "";
  var timers = [];

  function $(id) { return document.getElementById(id); }
  function all(sel) { return Array.prototype.slice.call(document.querySelectorAll(sel)); }
  function dash() { return window.sfDash; }
  function logs() { return window.sfLogs; }
  function vars() { return window.sfVars; }
  function get(url) {
    return fetch(url, { credentials: "same-origin" }).then(function (res) {
      if (res.ok || res.status === 404) return res;
      throw new Error("status " + res.status);
    });
  }
  function visible() { return document.visibilityState === "visible"; }

  // parse reads the address. The names in it are encoded.
  function parse(hash) {
    var at = /^#environment\/([^\/]+)(?:\/(logs|variables|runs)(?:\/([^\/]+)(?:\/([^\/]+))?)?)?$/.exec(hash || ""), names;
    try { names = (at || []).slice(1).map(function (n) { return n ? decodeURIComponent(n) : ""; }); } catch (e) { return null; }
    if (!at) return null;
    var r = { project: names[0], tab: names[1] || "overview", run: 0, step: "", service: "", logs: {} };
    if (r.tab === "logs" || r.tab === "variables") { r.service = names[2]; return names[3] ? null : r; }
    if (!names[2]) return r;
    r.tab = "run";
    r.run = /^\d+$/.test(names[2]) ? Number(names[2]) : 0;
    r.step = names[3];
    return r.run ? r : null;
  }

  // Each tab has its own parts. The others are empty while they do not show.
  var PARTS = { overview: ["branch-services", "branch-about"], logs: ["branch-logs"], variables: ["branch-variables"], runs: ["branch-runs"], run: ["branch-steps", "branch-side"] };

  // show leaves one of these on the page: a tab, the words while there is no page
  // yet, or the ones for a page that is not there any more.
  function show(what) {
    $("content").dataset.tab = what.replace("tab-", ""); // for the styles, see branch.css
    ["tab-overview", "tab-logs", "tab-variables", "tab-runs", "tab-run", "wait", "gone"].forEach(function (id) { $("branch-" + id).hidden = id !== what; });
  }
  function wait(text) {
    $("branch-wait").textContent = text;
    show("wait");
  }
  function empty(ids) { ids.forEach(function (id) { dash().writePart(id, ""); }); }

  // refresh asks for the page. A second call while an answer is on its way waits
  // for it and asks again: that answer can be from before an action.
  function refresh() {
    var r = route;
    if (!r) return Promise.resolve();
    if (r.asking) { r.again = true; return r.asking; }
    r.asking = get("/fragments/environment?project=" + encodeURIComponent(r.project) + "&tab=" + r.tab + (r.run ? "&run=" + r.run : ""))
      .then(function (res) { return res.text().then(function (html) { return res.ok ? html : null; }); })
      .then(function (html) {
        if (r !== route) return;
        r.came = true;
        if (html === null) { gone(r); return; }
        shown = r;
        show("tab-" + r.tab);
        reading = places();
        dash().writeParts(html);
        paint();
        settle();
      })
      .catch(function () {
        // What came for this address stays, and the banner says when it is old. What
        // is from an earlier visit goes: its buttons can be about another state.
        if (r !== route || r.came) return;
        clear();
        wait("This page did not load. It is tried again every few seconds.");
      })
      .then(function () {
        r.asking = null;
        if (r !== route) return;
        if (r.again) { r.again = false; return refresh(); }
        // a run that runs now is read again before the next poll
        clearTimeout(r.soon);
        if (r.run && visible() && document.querySelector('#branch-steps [data-node="busy"]')) r.soon = setTimeout(refresh, 1500);
      });
    return r.asking;
  }

  // gone: the environment was removed, the run is older than the ones that
  // stackfork keeps, or the address names neither.
  function gone(r) {
    var run = r && r.run;
    show("gone");
    logs().close();
    vars().close();
    if (r && !run) vars().drop(r.project);
    clear(); // also for a person who comes back to this address
    document.title = "stackfork";
    $("branch-gone-title").textContent = run ? "Run " + run + " is gone" : r ? "This environment is not in the list any more" : "There is no such page";
    $("branch-gone-text").textContent = run ? "stackfork keeps the last 20 runs of an environment." : r ? "It was removed, or its record cannot be read." : "The address names no environment and no run.";
    $("branch-gone-link").href = run ? "#environment/" + encodeURIComponent(r.project) + "/runs" : "#environments";
    $("branch-gone-link").textContent = run ? "Show its runs" : "Show Environments";
    settle();
  }

  // settle comes once after a link: the step that it is about is in view, and the
  // page has the focus when what had it is not there any more.
  var arriving = false;
  function settle() {
    if (!arriving) return;
    arriving = false;
    var box = route && route.run && logBoxes().filter(function (s) { return route.step ? s.step === route.step : !s.box.hidden; })[0];
    if (box) box.row.scrollIntoView({ block: "nearest" });
    var at = document.activeElement;
    if (at && at !== document.body && at.getClientRects().length) return;
    var name = document.querySelector("#view-environment .bp-name") || $("branch-gone-title");
    if (name) name.focus({ preventScroll: true });
  }

  // written puts back what the server does not know in a part that app.js wrote,
  // before the focus goes back to it: a log that is closed cannot take it.
  function written(id) {
    if (id === "branch-runs") paintFilter();
    if (id === "branch-steps") paintSteps();
    if (id === "branch-logs") logs().written();
    vars().written(id);
  }

  // In these states nothing of the branch runs, so its logs do not grow.
  var QUIET = ["stopped", "sleeping", "missing-checkout", "missing-branch"];

  function paint() {
    var head = document.querySelector("#branch-head .bp-node");
    if (head) document.title = (route.run ? "Run " + route.run + " \u00B7 " : "") + head.dataset.branch + " \u00B7 stackfork";
    if (route.tab === "overview") paintMeasures();
    if (route.tab === "logs") logs().poll(!!head && QUIET.indexOf(head.dataset.state) >= 0);
    if (route.tab === "variables") vars().poll();
    if (route.tab === "run") { paintSteps(); readLogs(); }
    tick();
  }

  // tick counts the time of what runs now.
  function tick() {
    all("#view-environment [data-since]").forEach(function (el) {
      var text = dash().fmtDur(Math.max(1, Math.floor((Date.now() - el.dataset.since) / 1000)) * 1000);
      if (el.textContent !== text) el.textContent = text;
    });
  }

  // --- the measures of the last hour ----------------------------------------------

  function measure() {
    var r = route;
    if (!r || r.tab !== "overview" || r.measuring) return;
    r.measuring = true;
    get("/api/project/resources?range=1h&project=" + encodeURIComponent(r.project))
      .then(function (res) { return res.ok ? res.json() : null; })
      .then(function (res) { if (res && r === route) { measures = res; drawn = ""; paintMeasures(); } })
      .catch(function () { /* the last ones stay */ })
      .then(function () { r.measuring = false; });
  }

  function paintMeasures() {
    var head = document.querySelector("#branch-head .bp-node"), charts = window.sfProjectResources, el = $("branch-charts");
    if (!head || !charts) return;
    var unknown = head.dataset.state === "unknown", now = [head.dataset.fork, unknown, route.project].join(" ");
    if (drawn !== now) {
      drawn = now;
      el.className = "bp-charts " + head.dataset.fork;
      charts.render(el, measures || {}, { project: route.project, unknown: unknown, range: "1h", kindToggle: false });
    }
    if (!measures) return;
    all("#branch-services .svc").forEach(function (row) {
      var use = charts.use(measures, route.project, row.dataset.service);
      row.querySelector('[data-use="cpu"]').textContent = use.cpu;
      row.querySelector('[data-use="mem"]').textContent = use.mem;
      row.querySelector('[data-use="spark"]').innerHTML = use.spark;
    });
  }

  // --- the runs -----------------------------------------------------------------

  function paintFilter() {
    var pills = all("#branch-runs [data-runs-filter]");
    if (!pills.some(function (p) { return p.dataset.runsFilter === filter; })) filter = "all";
    pills.forEach(function (p) { p.setAttribute("aria-pressed", String(p.dataset.runsFilter === filter)); });
    all("#branch-runs tbody tr").forEach(function (row) { row.hidden = !runShown(row.dataset, filter); });
  }
  function runShown(d, by) { return by === "all" || (by === "bad" ? d.bad === "1" : d.kind === by); }

  // A step shows its log when a person opened it, when the address names it, or
  // when it is the one to look at: it failed, it stopped or it runs now.
  function stepOpen(key, node, id, named) {
    if (opened[key] !== undefined) return opened[key];
    return named ? id === named : node === "failed" || node === "stopped" || node === "busy";
  }

  // logBoxes are the steps that have a log, with what draws it.
  function logBoxes() {
    return all("#branch-steps .run-step").map(function (li) {
      var row = li.querySelector("[data-toggle-step]"), box = row && li.querySelector(".run-log");
      return box && { step: li.dataset.step, node: li.dataset.node, key: row.dataset.key, row: row, box: box, pre: box.querySelector("pre") };
    }).filter(Boolean);
  }

  // The page is written again when a step ends. A log that a person reads, away
  // from its end or with the focus in it, stays open and where it is.
  var reading = {};
  function places() {
    var at = {};
    logBoxes().forEach(function (s) {
      if (s.box.hidden) return;
      if (!atEnd(s.pre)) at[s.key] = s.pre.scrollTop;
      if (at[s.key] !== undefined || s.pre === document.activeElement) opened[s.key] = true;
    });
    return at;
  }
  function paintSteps() {
    logBoxes().forEach(function (s) {
      var open = stepOpen(s.key, s.node, s.step, route.step), log = route.logs[s.key];
      s.row.setAttribute("aria-expanded", String(open));
      s.box.hidden = !open;
      if (open && log && log.text !== undefined) writeLog(s.pre, log.text);
      if (open && reading[s.key] !== undefined) s.pre.scrollTop = reading[s.key];
    });
    reading = {};
  }

  // readLogs reads the logs that show, one request at a time for each: at every
  // poll while its step runs, and once more after it ended.
  function readLogs() {
    var r = route;
    logBoxes().forEach(function (s) {
      var log = r.logs[s.key] = r.logs[s.key] || {}, busy = s.node === "busy";
      if (s.box.hidden || log.whole || log.asking) return;
      log.asking = true;
      get("/api/runs/log?project=" + encodeURIComponent(r.project) + "&id=" + r.run + "&step=" + encodeURIComponent(s.step))
        .then(function (res) { if (!res.ok) throw new Error("status " + res.status); return res.text(); })
        .then(function (text) { log.text = text || (busy ? "(no output yet)" : "(no output)"); log.whole = !busy; })
        .catch(function (err) { if (log.text === undefined) log.text = "The log cannot be read: " + err.message; })
        .then(function () {
          log.asking = false;
          if (r !== route) return;
          paintSteps();
          // the step ended while this answer was on its way: its last lines are missing
          if (busy && logBoxes().some(function (now) { return now.key === s.key && now.node !== "busy"; })) readLogs();
        });
    });
  }

  // writeLog keeps the end in view for a person who is there.
  function writeLog(pre, text) {
    if (pre.log === text) return;
    var end = atEnd(pre);
    logs().write(pre, text);
    if (end) pre.scrollTop = pre.scrollHeight;
  }
  function atEnd(pre) { return !pre.textContent || pre.scrollHeight - pre.scrollTop - pre.clientHeight < 24; }

  // --- lifecycle ------------------------------------------------------------------

  function clear() {
    empty(["branch-head"].concat(PARTS.overview, PARTS.logs, PARTS.variables, PARTS.runs, PARTS.run));
    $("branch-charts").innerHTML = "";
    measures = null;
    drawn = "";
    shown = null;
  }

  function enter() {
    var next = parse(location.hash);
    if (route) clearTimeout(route.soon);
    route = next;
    arriving = true;
    if (!next) { gone(null); return; }
    if (next.step) delete opened[next.project + "/run/" + next.run + "/" + next.step]; // a link to a step opens it
    // The head and the steps of another run, or of another branch, go at once: their
    // buttons would act on what the address does not name any more.
    if (!shown || shown.project !== next.project) { clear(); filter = "all"; }
    else if (shown.run !== next.run) { empty(["branch-head"].concat(PARTS.run)); shown = null; }
    if (shown) show("tab-" + next.tab); else wait("Loading\u2026");
    if (next.tab === "logs") logs().open(next.project, next.service); else logs().close();
    if (next.tab === "variables") vars().open(next.project, next.service); else vars().close();
    refresh();
    measure();
    if (!timers.length) timers = [setInterval(function () { if (visible()) measure(); }, 10000), setInterval(tick, 1000)];
  }
  function leave() {
    if (route) { clearTimeout(route.soon); logs().close(); vars().close(); document.title = "stackfork"; }
    route = null;
    arriving = false;
    timers.forEach(clearInterval);
    timers = [];
  }

  function wire() {
    $("view-environment").addEventListener("click", function (e) {
      var step = e.target.closest("[data-toggle-step]");
      if (step) { opened[step.dataset.key] = step.getAttribute("aria-expanded") !== "true"; paintSteps(); readLogs(); return; }
      var pill = e.target.closest("[data-runs-filter]");
      if (pill) { filter = pill.dataset.runsFilter; paintFilter(); }
    });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();

  window.sfBranch = { enter: enter, leave: leave, refresh: refresh, written: written };
  if (typeof window.__sfBranchExport === "function") {
    window.__sfBranchExport({ parse: parse, runShown: runShown, stepOpen: stepOpen, enter: enter, leave: leave, refresh: refresh, written: written, tick: tick, wire: wire });
  }
})();
