// Set up with your agent: the dialog that opens a coding agent in a terminal window, in a
// repository, with the prompt that sets it up. A [data-setup] opens it, with the path of the
// repository. The server writes it (GET /fragments/setup, setup.go). The click posts to
// /api/learn, and the agent goes on in its own window.
(function () {
  "use strict";
  var LATE = 400; // ms until the dialog says that it reads: most answers are faster
  var WAIT = '<div class="ask-head"><div><h2 id="setup-title">Set up with your agent</h2><p id="setup-text">Looking for agents\u2026</p></div></div>' +
    '<div class="ask-foot"><button type="button" id="setup-cancel" class="btn btn-ghost" data-setup-cancel>Cancel</button></div>';
  var now = null, opener = null; // now is the dialog that is open, or on its way from the server

  function $(id) { return document.getElementById(id); }
  function dash() { return window.sfDash; }
  function chosen() { return $("setup").querySelector('input[name="agent"]:checked'); }

  function show(html) {
    now.shown = true;
    $("setup").innerHTML = html;
    if (!$("setup").open) $("setup").showModal();
  }

  // left says that a person closed it. With Escape the browser closes a dialog at once and
  // tells it later (the close event), so an answer can come in between.
  function left(q) { return now !== q || q.shown && !$("setup").open; }

  function open(btn) {
    if (now) return;
    opener = dash().openerOf(btn);
    var q = now = { repo: btn.dataset.setup };
    q.late = setTimeout(function () { show(WAIT); $("setup-cancel").focus(); }, LATE);
    fetch("/fragments/setup?repo=" + encodeURIComponent(q.repo), { credentials: "same-origin" })
      .then(function (res) { return res.text().then(function (text) { return { status: res.status, text: text.trim() }; }); })
      .then(function (a) {
        if (left(q)) return;
        clearTimeout(q.late);
        if (a.status !== 200) throw new Error(a.text || "status " + a.status);
        show(a.text);
        (chosen() || $("setup-copy")).focus();
      })
      .catch(function (err) {
        if (left(q)) return;
        end(q);
        dash().log(err.message, "failed");
        dash().toast("failed", err.message);
      });
  }

  // end closes the dialog. The focus goes back to what opened it.
  function end(q) {
    clearTimeout(q.late);
    if (now !== q) return;
    now = null;
    if ($("setup").open) $("setup").close();
  }

  // off is for the time until the window is there. Nothing can take it back: a person can
  // close the dialog, and the window comes all the same.
  function off(on) {
    Array.prototype.forEach.call($("setup-form").querySelectorAll('#setup-do, input[name="agent"]:not([data-off])'), function (b) { b.disabled = on; });
    $("setup-cancel").textContent = on ? "Close" : "Cancel";
  }

  function go(q) {
    var at = chosen(), status = $("setup-status"), was = status.innerHTML;
    if (!at || $("setup-do").disabled) return;
    status.className = "ask-waits";
    status.innerHTML = '<svg class="g g-busy" aria-hidden="true" focusable="false"><use href="#g-arc"/></svg><span></span>';
    status.lastChild.textContent = "Opening " + at.dataset.name + "\u2026";
    $("setup-error").textContent = "";
    off(true);
    $("setup").focus(); // a button that is off cannot keep it
    dash().post("/api/learn", { repo: q.repo, agent: at.value })
      .then(function (r) { return r.text(); })
      .then(function (t) { try { return JSON.parse(t); } catch (e) { return { ok: false, message: t.trim() }; } })
      .catch(function (e) { return { ok: false, message: e.message }; })
      .then(function (o) {
        var text = dash().sentence(o.message);
        dash().log(text, o.ok ? "ok" : "failed");
        if (o.ok || left(q)) { end(q); dash().toast(o.ok ? "ok" : "failed", text); return; }
        status.className = "";
        status.innerHTML = was;
        $("setup-error").textContent = text;
        off(false);
        $("setup-do").focus();
      });
  }

  function wire() {
    var box = $("setup");
    document.addEventListener("click", function (e) {
      var from = e.target.closest("[data-setup]");
      if (from) open(from);
    });
    box.addEventListener("submit", function (e) { e.preventDefault(); if (now) go(now); });
    box.addEventListener("click", function (e) {
      var copy = e.target.closest("[data-copy]");
      if (copy) dash().copyText(copy.dataset.copy, "Copy prompt", copy);
      if (now && e.target.closest("[data-setup-cancel]")) end(now);
    });
    box.addEventListener("close", function () {
      if (box.open) return; // it is about the one before
      if (now && now.shown) { clearTimeout(now.late); now = null; } // Escape
      dash().focusBack(opener);
      box.innerHTML = "";
    });
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();

  if (typeof window.__sfSetupExport === "function") window.__sfSetupExport({ wire: wire });
})();
