// The question before an action that takes something away. A button with data-ask opens
// it: reset, reset-main, remove, prune, stop, proxy or free. The server writes what goes and
// what stays (GET /fragments/ask, ask.go), or says that there is nothing to ask about: then
// the action runs at once. A reset and a removal, of one environment or of many (prune), have
// a second question, in a window of macOS or Windows. The dialog waits for the answer there.
(function () {
  "use strict";
  var LATE = 400; // ms until the dialog says that it reads: most answers are faster
  var WAIT = '<div class="ask-head"><div><h2 id="ask-title">Looking at what is there\u2026</h2><p id="ask-text">Nothing happens before you say so.</p></div></div>' +
    '<div class="ask-foot"><button type="button" id="ask-cancel" class="btn btn-ghost" data-ask-cancel>Cancel</button></div>';
  // now is the question that is open, or on its way from the server. opener gets the
  // focus back.
  var now = null, opener = null;

  function $(id) { return document.getElementById(id); }
  function dash() { return window.sfDash; }

  function show(html) {
    var box = $("ask");
    now.shown = true;
    box.innerHTML = html;
    if (!box.open) box.showModal();
    var body = box.querySelector(".ask-body");
    if (body && body.scrollHeight > body.clientHeight) body.tabIndex = 0; // the arrow keys move a long list
    $("ask-cancel").focus(); // nothing goes away with Enter alone
  }

  // left says that a person closed it. With Escape the browser closes a dialog at once and
  // tells it later (the close event), so an answer can come in between.
  function left(q) { return now !== q || q.shown && !$("ask").open; }

  // open asks about the action of a button. follow gets the promise of the action when it
  // begins, for a page that waits for its end.
  function open(btn, follow) {
    if (now || btn.disabled) return;
    var d = btn.dataset, q = now = { btn: btn, what: d.ask, project: d.project || "", service: d.service || "", follow: follow, waits: false, late: 0 };
    opener = dash().openerOf(btn);
    q.name = q.project && dash().branchName(q.project);
    q.late = setTimeout(function () { show(WAIT); }, LATE);
    fetch("/fragments/ask?what=" + q.what + "&project=" + encodeURIComponent(q.project) + "&service=" + encodeURIComponent(q.service), { credentials: "same-origin" })
      .then(function (res) { return res.text().then(function (text) { return { status: res.status, text: text.trim() }; }); })
      .then(function (a) {
        if (left(q)) return;
        clearTimeout(q.late);
        if (a.status === 204) { go(q); return; }
        if (a.status !== 200) throw new Error(a.text || "status " + a.status);
        show(a.text);
      })
      .catch(function (err) {
        if (left(q)) return;
        end(q);
        dash().log((q.name ? q.name + ": " : "") + err.message, "failed");
        dash().toast("failed", err.message);
      });
  }

  // end closes the question. The focus goes back to what opened it.
  function end(q) {
    clearTimeout(q.late);
    now = null;
    if ($("ask").open) $("ask").close();
  }

  // go runs the action. The button that asked can be another one now: a poll writes the
  // rows again. A row of the search is gone, and its key is the field that opens the search.
  function go(q) {
    var there = !q.btn.isConnected && dash().keyed(q.btn.dataset.key), done;
    var btn = there && there.dataset.ask === q.what ? there : q.btn;
    var also = $("ask-do") && $("ask-do").dataset.also; // what the person saw goes or stops too, and nothing else
    also = also ? also.split(" ") : [];
    if (["stop", "proxy", "free"].indexOf(q.what) >= 0) {
      end(q);
      done = dash().clickAction(btn, also);
      if (q.follow) q.follow(done);
      return;
    }
    wait(q, true);
    done = ({ remove: dash().removeBranch, prune: dash().removeMany }[q.what] || dash().runRepoAction)(btn, {
      approved: function () { end(q); if (q.follow) q.follow(done); },
      refused: function (o) { refused(q, o); }
    }, also);
  }

  // wait is for the time until somebody answers in the window of the system. Nothing here
  // can take that question back.
  function wait(q, on) {
    q.waits = on;
    var hint = $("ask-status"), all = $("ask").querySelectorAll("button");
    if (on) {
      q.hint = hint.textContent;
      hint.innerHTML = '<svg class="g g-busy" aria-hidden="true" focusable="false"><use href="#g-arc"/></svg>';
      hint.append("Waiting for " + $("ask-do").dataset.system);
    } else hint.textContent = q.hint;
    hint.className = on ? "ask-waits" : "";
    $("ask-error").textContent = "";
    Array.prototype.forEach.call(all, function (b) { b.disabled = on; });
    if (on) $("ask").focus(); // a button that is off cannot keep it
  }

  // refused is for an action that did not begin.
  function refused(q, o) {
    var of = q.name ? q.name + ": " : ""; // a group has no name
    if (o.cancelled) {
      end(q);
      dash().log(of + (q.what.indexOf("reset") === 0 ? "reset" : "remove") + " cancelled, nothing changed", "ok");
      dash().toast("ok", "Cancelled. " + (q.name || "Every environment") + " keeps its data");
      return;
    }
    dash().log(of + o.message, "failed");
    if (!$("ask").open) { end(q); dash().toast("failed", o.message); return; } // somebody closed it all the same
    wait(q, false);
    $("ask-error").textContent = dash().sentence(o.message);
    $("ask-cancel").focus();
  }

  function wire() {
    var box = $("ask");
    box.addEventListener("click", function (e) {
      var copy = e.target.closest("[data-copy]");
      if (copy) dash().copyText(copy.dataset.copy, "command", copy);
      if (now && !now.waits && e.target.closest("[data-ask-cancel]")) end(now);
      if (now && !now.waits && e.target.closest("#ask-do")) go(now);
    });
    box.addEventListener("cancel", function (e) { if (now && now.waits) e.preventDefault(); });
    box.addEventListener("close", function () {
      if (box.open) return; // it is about the one before
      if (now && now.shown && !now.waits) now = null; // Escape
      dash().focusBack(opener);
      box.innerHTML = "";
    });
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();

  window.sfAsk = { open: open };
  if (typeof window.__sfAskExport === "function") window.__sfAskExport({ open: open, wire: wire });
})();
