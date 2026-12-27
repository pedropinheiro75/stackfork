// Disk: the server writes the view (disk.go), and app.js asks for it after every poll while it
// shows. A measure and a count run in the server. While somebody waits for them, after a click
// on Measure again or at first, the page asks every second.
(function () {
  "use strict";
  var asked = 0, painted = 0, soon = 0; // the requests, the one on the page, and the timer of the next

  function dash() { return window.sfDash; }

  function refresh() {
    var mine = ++asked;
    return fetch("/fragments/disk", { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("status " + r.status); return r.text(); })
      .then(function (html) {
        if (mine < painted) return;
        painted = mine;
        dash().writeParts(html);
        clearTimeout(soon);
        var btn = document.querySelector("#disk-do [data-disk-again]");
        if (btn.getAttribute("aria-busy") === "true" && btn.offsetParent) soon = setTimeout(refresh, 1000);
      })
      .catch(function () { /* the last page stays, and the banner says when it is old */ });
  }

  // written gives the parts of the bar their width: the markup can have no style of its own.
  function written() {
    document.querySelectorAll("#disk-bar [data-w]").forEach(function (part) { part.style.flexBasis = part.dataset.w + "%"; });
  }

  function again(btn) {
    if (btn.getAttribute("aria-busy") === "true") return null;
    dash().setBusy(btn, true);
    return dash().post("/api/actions", { action: "measure-disk" })
      .then(function (r) { return r.ok; }, function () { return false; })
      .then(function (ok) { if (!ok) dash().toast("failed", "The dashboard does not answer, and nothing was measured"); })
      .then(function () { dash().setBusy(btn, false); return refresh(); });
  }

  function wire() {
    document.addEventListener("click", function (e) {
      var btn = e.target.closest("[data-disk-again]");
      if (btn) again(btn);
    });
  }

  window.sfDisk = { refresh: refresh, written: written };
  if (typeof window.__sfDiskExport === "function") window.__sfDiskExport({ refresh: refresh, written: written, wire: wire });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();
})();
