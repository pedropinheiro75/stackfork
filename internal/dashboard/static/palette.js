// Search or run a command: the dialog that finds a branch, a repository, a port or an action.
// The server writes what a text finds (GET /fragments/palette, palette.go). Each row is the
// control of its action, so a choice is a click on it, and the code that runs the buttons of
// the page runs it. The field keeps the focus, and the arrows move the choice in the list.
(function () {
  "use strict";
  var LATE = 400; // ms until the dialog says that it looks: most answers are faster
  var asking = false, again = false; // a request is on its way, and a person typed since
  // While it is, the rows are about an older text. They run nothing, and the arrows do not
  // move in them. An Enter right after the text waits: it is for the best row of that text.
  var enter = null, lost = false; // lost: an arrow came too early, so nobody knows what Enter means
  var opener = null, chose = false, late = 0;

  function $(id) { return document.getElementById(id); }
  function dash() { return window.sfDash; }
  function rows() { return Array.prototype.slice.call($("palette-list").querySelectorAll('[role="option"]')); }
  function chosen() { return $("palette-list").querySelector('[aria-selected="true"]'); }

  // choose marks a row. The list follows it, and with the first one the title over it.
  function choose(row, still) {
    var was = chosen();
    if (was) was.setAttribute("aria-selected", "false");
    if (row) row.setAttribute("aria-selected", "true");
    $("palette-text").setAttribute("aria-activedescendant", row ? row.id : "");
    if (!row || still) return;
    if (row === rows()[0]) $("palette-list").scrollTop = 0;
    else row.scrollIntoView({ block: "nearest" });
  }
  function move(by) {
    if (asking) { enter = null; lost = true; return; }
    var all = rows(), at = all.indexOf(chosen());
    if (all.length) choose(all[(at + by + all.length) % all.length]);
  }

  function write(html) {
    $("palette-list").innerHTML = html;
    var n = rows().length;
    $("palette-count").textContent = n === 1 ? "1 result" : n + " results";
    choose(rows()[0]);
  }

  // find asks for what the text finds, one request at a time: the last text has the last word.
  function find() {
    // also when the answer on its way is for a dialog that was closed since then
    late = late || setTimeout(function () { $("palette-list").innerHTML = '<p class="palette-none">Looking at what is there\u2026</p>'; }, LATE);
    if (asking) { again = true; return; }
    asking = true;
    $("palette-list").setAttribute("aria-busy", "true");
    fetch("/fragments/palette?q=" + encodeURIComponent($("palette-text").value), { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("status " + r.status); return r.text(); })
      .catch(function () { return '<p class="palette-none">The dashboard does not answer.</p>'; })
      .then(function (html) {
        disarm();
        asking = false;
        $("palette-list").removeAttribute("aria-busy");
        if (!$("palette").open) { again = false; return; }
        if (again) { again = false; find(); return; }
        write(html);
        if (enter) run(enter.app);
      });
  }
  function disarm() { clearTimeout(late); late = 0; }
  // typed is for a text that changed: what a person pressed was for the one before.
  function typed() {
    enter = null;
    lost = false;
    choose(null);
    find();
  }

  // run clicks the chosen row, or opens the app of the branch in it.
  function run(app) {
    if (asking) { enter = lost ? null : { app: app }; return; }
    var row = chosen();
    if (!row) return;
    if (!app || row.target === "_blank") { row.click(); return; }
    if (!row.dataset.app) return;
    window.open(row.dataset.app, "_blank", "noopener");
    leave();
  }

  function open() {
    opener = dash().openerOf();
    dash().closeMenus(false); // one that is open behind the dialog would take its keys
    chose = again = false;
    $("palette-text").value = "";
    $("palette").showModal();
    $("palette-text").focus();
    typed();
  }
  // leave closes it after a choice: what was chosen says where the focus goes.
  function leave() {
    chose = true;
    $("palette").close();
  }

  function wire() {
    var box = $("palette"), mac = $("palette-open").getAttribute("aria-keyshortcuts") === "Meta+K";
    $("palette-open").addEventListener("click", open);
    document.addEventListener("keydown", function (e) {
      var key = String(e.key).toLowerCase(); // a field that the browser fills sends an event without one
      if (key !== "k" || !(mac ? e.metaKey : e.ctrlKey) || e.altKey || e.shiftKey) return;
      if (box.open) box.close();
      else if (!document.querySelector("dialog[open]")) open();
      else return; // a question comes first
      e.preventDefault();
    });
    $("palette-text").addEventListener("input", typed);
    $("palette-text").addEventListener("keydown", function (e) {
      if (e.isComposing) return;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") move(e.key === "ArrowDown" ? 1 : -1);
      else if (e.key === "Enter") run(e.metaKey || e.ctrlKey);
      else return;
      e.preventDefault();
    });
    // a list that comes under a pointer that rests chooses nothing
    box.addEventListener("mousemove", function (e) {
      var row = e.target.closest('[role="option"]');
      if (row && !asking && row !== chosen()) choose(row, true);
    });
    // a click would take the focus out of the field
    box.addEventListener("mousedown", function (e) { if (e.target.closest('[role="option"]')) e.preventDefault(); });
    // before every other one that listens (app.js): what an older text found is no choice
    box.addEventListener("click", function (e) {
      if (!asking || !e.target.closest('[role="option"]')) return;
      e.preventDefault();
      e.stopPropagation();
    }, true);
    // app.js ran the action of the row by now, or does it next (a view, the start of a branch)
    box.addEventListener("click", function (e) {
      if (e.target === box) { box.close(); return; } // beside it
      var row = e.target.closest('[role="option"]');
      if (!row) return;
      if (row.dataset.themeTo) window.setTheme(row.dataset.themeTo);
      leave();
    });
    box.addEventListener("close", function () {
      if (box.open) return; // it is about the one before
      disarm();
      if (!chose) dash().focusBack(opener);
      $("palette-list").innerHTML = $("palette-count").textContent = "";
    });
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();

  if (typeof window.__sfPaletteExport === "function") window.__sfPaletteExport({ wire: wire });
})();
