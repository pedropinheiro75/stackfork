// Processes: the filter, the groups that open and close, the order of the rows, and
// Clear. The server writes the list (processes.go) with the parts of Environments, and
// app.js calls written() after it put a new one on the page.
(function () {
  "use strict";
  var filter = "all", order = "env", clearing = false;
  var chosen = {}; // the groups that a person opened or closed, also where the browser remembers nothing

  function dash() { return window.sfDash; }
  function $(id) { return document.getElementById(id); }
  function all(sel) { return Array.prototype.slice.call(document.querySelectorAll(sel)); }

  // A finished command is closed until somebody opens the group. The others are open.
  function isOpen(key) {
    var kept = key in chosen ? chosen[key] : dash().recall("stackfork:procs:" + key);
    return kept === null ? key !== "finished" : kept === "1";
  }

  var ORDERS = {
    env: function (a, b) { return a.dataset.at - b.dataset.at; },
    mem: function (a, b) { return b.dataset.mem - a.dataset.mem || ORDERS.env(a, b); },
    cpu: function (a, b) { return b.dataset.cpu - a.dataset.cpu || ORDERS.env(a, b); },
    name: function (a, b) { return a.dataset.name.localeCompare(b.dataset.name) || ORDERS.env(a, b); }
  };

  function paint() {
    var groups = all("#proc-list .procs");
    if (!groups.some(function (g) { return g.dataset.group === filter; })) filter = "all"; // its last row left
    groups.forEach(function (g) {
      var open = filter !== "all" || isOpen(g.dataset.group); // who filters wants to see the rows
      g.hidden = filter !== "all" && filter !== g.dataset.group;
      var fold = g.querySelector("[data-procs-toggle]");
      fold.setAttribute("aria-expanded", String(open));
      fold.disabled = filter !== "all"; // the only group on the page has nothing to fold
      var box = g.querySelector(".procs-rows");
      box.hidden = !open;
      var rows = Array.prototype.slice.call(box.children), want = rows.slice().sort(ORDERS[order]);
      if (want.some(function (r, i) { return r !== rows[i]; })) want.forEach(function (r) { box.appendChild(r); });
    });
    all("#proc-pills [data-procs-filter]").forEach(function (p) { p.setAttribute("aria-pressed", String(p.dataset.procsFilter === filter)); });
    all("[data-procs-sort]").forEach(function (b) { b.setAttribute("aria-checked", String(b.dataset.procsSort === order)); });
    $("procs-sort").hidden = !groups.length; // nothing to sort
    all("[data-procs-clear]").forEach(function (b) { dash().setBusy(b, clearing); });
  }

  // clear takes every finished command off the list, one after the other: a branch
  // takes one action at a time. The server refuses one that is another app by then.
  function clear() {
    var rows = all('#proc-list .procs[data-group="finished"] .proc').map(function (r) { return r.dataset; }), gone = 0, wrong = "";
    clearing = true;
    paint();
    return rows.reduce(function (before, d) {
      return before.then(function () {
        return dash().post("/api/actions", { action: "host-clear", project: d.project, service: d.service, app: d.app })
          .then(function (r) { return r.json(); })
          .then(function (b) { if (b.ok) gone++; else wrong = b.message || "refused"; }, function (e) { wrong = e.message; });
      });
    }, Promise.resolve()).then(function () {
      var text = gone + (gone === 1 ? " finished command" : " finished commands") + " removed from the list" + (wrong ? ", " + (rows.length - gone) + " not: " + wrong : "");
      dash().log(text, wrong ? "failed" : "ok");
      dash().toast(wrong ? "failed" : "ok", text);
      clearing = false;
      paint();
      return dash().poll();
    });
  }

  function onClick(e) {
    var el;
    if ((el = e.target.closest("[data-procs-filter]"))) { filter = el.dataset.procsFilter; paint(); return; }
    if ((el = e.target.closest("[data-procs-sort]"))) { order = el.dataset.procsSort; dash().remember("stackfork:procs-sort", order); paint(); return; }
    if ((el = e.target.closest("[data-procs-toggle]"))) {
      var key = el.dataset.procsToggle;
      chosen[key] = isOpen(key) ? "0" : "1";
      dash().remember("stackfork:procs:" + key, chosen[key]);
      paint();
      return;
    }
    if (e.target.closest("[data-procs-clear]") && !clearing) clear();
  }

  function wire() {
    order = dash().recall("stackfork:procs-sort");
    if (!Object.prototype.hasOwnProperty.call(ORDERS, order)) order = "env";
    document.addEventListener("click", onClick);
    paint();
  }

  window.sfProcesses = { written: paint };
  if (typeof window.__sfProcsExport === "function") window.__sfProcsExport({ onClick: onClick, paint: paint, wire: wire });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();
})();
