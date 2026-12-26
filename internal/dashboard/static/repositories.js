// Repositories: the filter, the search, the order of the rows, and Rescan. The server writes
// the list (repositories.go). app.js asks for it after every poll while it shows, and calls
// written() after it put a new one on the page.
(function () {
  "use strict";
  var filter = "all", order = "at", asking = null, again = false, scanning = false;
  var asked = 0, painted = 0; // the requests, and the one on the page
  var led = false; // to Settings, when stackfork knows no folder yet

  function dash() { return window.sfDash; }
  function $(id) { return document.getElementById(id); }
  function all(sel) { return Array.prototype.slice.call(document.querySelectorAll(sel)); }

  var ORDERS = {
    at: function (a, b) { return a.dataset.at - b.dataset.at; },
    name: function (a, b) { return a.dataset.name.localeCompare(b.dataset.name) || ORDERS.at(a, b); },
    folder: function (a, b) { return a.dataset.folder.localeCompare(b.dataset.folder) || ORDERS.name(a, b); }
  };

  // load asks for the list one time. An answer that comes after a newer one is dropped: a
  // poll that began before a scan does not take its result away.
  function load() {
    var mine = ++asked;
    return fetch("/fragments/repos", { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("status " + r.status); return r.text(); })
      .then(function (html) {
        if (mine < painted) return;
        painted = mine;
        dash().writeParts(html);
      });
  }
  // refresh asks for the list. A second call while an answer is on its way waits for it and
  // asks again: that answer can be from before an action.
  function refresh() {
    if (asking) { again = true; return asking; }
    asking = load()
      .catch(function () { /* the last list stays, and the banner says when it is old */ })
      .then(function () {
        asking = null;
        if (again) { again = false; return refresh(); }
      });
    return asking;
  }

  // paint puts back what the server does not know: the order, the filter and the search.
  function paint() {
    var rows = all("#repo-rows > .repo"), box = $("repo-rows"), find = $("repos-find").value.trim().toLowerCase(), folder = null, any = false;
    function inFilter(r) { return r.dataset.in.split(" ").indexOf(filter) >= 0; }
    if (!rows.some(inFilter)) filter = "all"; // its last repository left
    if (box) box.dataset.by = order;
    all("#repo-rows > .repo-group").forEach(function (g) { g.remove(); });
    var want = rows.slice().sort(ORDERS[order]);
    if (want.some(function (r, i) { return r !== rows[i]; })) want.forEach(function (r) { box.appendChild(r); });
    want.forEach(function (r) {
      var hits = find && r.dataset.search.indexOf(find) < 0 ? r.dataset.branches.split("\n").filter(function (b) { return b.toLowerCase().indexOf(find) >= 0; }) : null;
      r.hidden = !inFilter(r) || !!hits && !hits.length;
      var hit = r.querySelector(".repo-hit"); // why it is here, when its name does not say it
      hit.textContent = hits && hits.length ? hits[0] + (hits.length > 1 ? " and " + (hits.length - 1) + " more" : "") : "";
      if (r.hidden) return;
      any = true;
      if (order === "folder" && r.dataset.folder !== folder) {
        folder = r.dataset.folder;
        var head = document.createElement("p");
        head.className = "repo-group mono";
        head.textContent = folder;
        box.insertBefore(head, r);
      }
    });
    if ($("repos-none")) $("repos-none").hidden = any;
    all("[data-repos-filter]").forEach(function (p) { p.setAttribute("aria-pressed", String(p.dataset.reposFilter === filter)); });
    all("[data-repos-sort]").forEach(function (b) { b.setAttribute("aria-checked", String(b.dataset.reposSort === order)); });
  }

  function written() {
    paint();
    if (led || !$("repos-first")) return;
    led = true;
    dash().setView("settings");
  }

  // rescan reads the folders and every repository again. The answer comes at once, and the
  // list says when it is done.
  function rescan(btn) {
    if (scanning) return null;
    scanning = true;
    dash().setBusy(btn, true);
    dash().log("scanning the folders");
    return dash().post("/api/config", { op: "rescan", value: "" })
      .then(function (res) { return res.json().then(function (b) { if (!res.ok || b.ok === false) throw new Error(b.message || "refused"); }); })
      .then(function wait() {
        return load().then(function () {
          return $("repos-scan").textContent ? new Promise(function (done) { setTimeout(done, 400); }).then(wait) : null;
        });
      })
      .then(function () {
        var n = $("count-repos").textContent || "0", text = "Scanned the folders: " + n + (n === "1" ? " repository" : " repositories");
        dash().log(text, "ok");
        dash().toast("ok", text);
      }, function (e) { dash().log("scan: " + e.message, "failed"); dash().toast("failed", "The folders were not scanned: " + e.message); })
      .then(function () { scanning = false; dash().setBusy(btn, false); return dash().poll(); });
  }

  function onClick(e) {
    var el;
    if ((el = e.target.closest("[data-repos-filter]"))) { filter = el.dataset.reposFilter; paint(); return; }
    if ((el = e.target.closest("[data-repos-sort]"))) { order = el.dataset.reposSort; dash().remember("stackfork:repos-sort", order); paint(); return; }
    if (e.target.closest("[data-repos-all]")) { filter = "all"; $("repos-find").value = ""; paint(); $("repos-find").focus(); return; }
    if ((el = e.target.closest("[data-rescan]"))) { rescan(el); return; }
    // the row leads to the page, but not its controls and what is around them, or the end of a
    // selection
    if ((el = e.target.closest(".repo")) && !e.target.closest("a, .switch, .repo-actions > :not(.repo-in)") && !String(window.getSelection())) el.querySelector("h2 a").click();
  }

  function wire() {
    order = dash().recall("stackfork:repos-sort");
    if (!Object.prototype.hasOwnProperty.call(ORDERS, order)) order = "at";
    document.addEventListener("click", onClick);
    $("repos-find").addEventListener("input", paint);
    $("repos-find").addEventListener("keydown", function (e) {
      if (e.key !== "Escape" || !e.target.value) return;
      e.preventDefault(); // the first Escape clears, the next one closes what is open
      e.target.value = "";
      paint();
    });
  }

  window.sfRepositories = { refresh: refresh, written: written };
  if (typeof window.__sfRepositoriesExport === "function") window.__sfRepositoriesExport({ refresh: refresh, written: written, paint: paint, onClick: onClick, wire: wire });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();
})();
