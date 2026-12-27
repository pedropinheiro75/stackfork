// Start a branch: the dialog that picks a repository and one of its branches. Every
// [data-start-branch] opens it, with the path of a repository or nothing. data-branch,
// data-path and data-name say which branch is chosen in it. The server writes it
// (GET /fragments/start, start.go). The click posts the action start. The dialog says what
// happens until the environment is prepared: from then on its row does.
(function () {
  "use strict";
  var LATE = 400; // ms until the dialog says that it reads: most answers are faster
  var WAIT = '<div class="ask-head"><div><h2 id="start-title">Start a branch</h2><p id="start-text">Looking at your repositories\u2026</p></div></div>' +
    '<div class="ask-foot"><button type="button" id="start-cancel" class="btn btn-ghost" data-start-cancel>Cancel</button></div>';
  // now is the dialog that is open, or on its way from the server. mode and sleep are what a
  // person chose in it. Without that a branch has its own.
  var now = null, opener = null;

  function $(id) { return document.getElementById(id); }
  function dash() { return window.sfDash; }
  function all(sel) { return Array.prototype.slice.call($("start").querySelectorAll(sel)); }
  function chosen() { return $("start").querySelector('input[name="branch"]:checked'); }

  function show(html) {
    now.shown = true;
    $("start").innerHTML = html;
    if (!$("start").open) $("start").showModal();
  }

  // left says that a person closed it. With Escape the browser closes a dialog at once and
  // tells it later (the close event), so an answer can come in between.
  function left(q) { return now !== q || q.shown && !$("start").open; }

  // open shows the dialog. repo is the path of a repository, or nothing: then it is the
  // one of last time. want is the branch that a person clicked, if any: branch and path as
  // Git has them, and its name.
  function open(btn, repo, want) {
    if (now) return;
    opener = dash().openerOf(btn);
    var q = now = { waits: false };
    q.late = setTimeout(function () { show(WAIT); $("start-cancel").focus(); }, LATE);
    load(q, repo ? "repo=" + encodeURIComponent(repo) : "last=" + encodeURIComponent(dash().recall("stackfork:start-repo") || ""), want && function () {
      var there = pick(want), go = $("start-do");
      if (!there) $("start-error").textContent = want.name + " is not in this list. It can run already.";
      (there && !go.disabled ? go : $("start-find") || $("start-cancel")).focus();
    });
  }

  // pick chooses the checkout that a person meant, or the branch while it had none: two
  // checkouts can have one name. When the list does not have it nothing is chosen, because
  // Enter must not start another one.
  function pick(want) {
    var at = chosen(), it = all('input[name="branch"]').filter(function (i) { return i.dataset.branch === want.branch && (!want.path || i.dataset.path === want.path); })[0];
    if (it) {
      it.checked = true;
      it.closest(".pick").scrollIntoView({ block: "nearest" });
    } else if (at) at.checked = false;
    paint();
    return !!it;
  }

  // load asks for the dialog of a repository. after gets the page back to where it was.
  function load(q, query, after) {
    var mine = q.asked = (q.asked || 0) + 1;
    q.reads = true; // what is on the page is about another repository
    fetch("/fragments/start?" + query, { credentials: "same-origin" })
      .then(function (res) { return res.text().then(function (text) { return { status: res.status, text: text.trim() }; }); })
      .then(function (a) {
        if (left(q) || mine !== q.asked) return; // or somebody chose another repository
        clearTimeout(q.late);
        q.reads = false;
        if (a.status === 204) { end(q); dash().setView("repos"); return; } // it says how to add a folder
        if (a.status !== 200) throw new Error(a.text || "status " + a.status);
        show(a.text);
        paint();
        if (after) after();
        else ($("start-find") || $("start-repo")).focus();
      })
      .catch(function (err) {
        if (left(q) || mine !== q.asked) return;
        end(q);
        dash().log(err.message, "failed");
        dash().toast("failed", err.message);
      });
  }

  // end closes the dialog. The focus goes back to what opened it.
  function end(q) {
    clearTimeout(q.late);
    if (now !== q) return; // a browser can close one that waits, at the second Escape
    now = null;
    if ($("start").open) $("start").close();
  }

  // narrow leaves the branches that a person looks for. One that is hidden is never the
  // one that starts.
  function narrow() {
    var find = $("start-find").value.trim().toLowerCase(), first = null;
    all(".pick").forEach(function (p) {
      var input = p.querySelector("input");
      p.hidden = input.value.toLowerCase().indexOf(find) < 0;
      if (!p.hidden && !first) first = input;
    });
    var at = chosen();
    if (first && (!at || at.closest(".pick").hidden)) first.checked = true;
    if (!first && at) at.checked = false;
    if (first) chosen().closest(".pick").scrollIntoView({ block: "nearest" });
    $("start-none").hidden = !!first;
    paint();
  }

  // modeOf is how a branch will run: as a person chose, when its plan can do that, or as
  // the repository does.
  function modeOf(d) { return now.mode && d.modes.split(" ").indexOf(now.mode) >= 0 ? now.mode : d.mode; }

  // sleepOf says if a branch will sleep when it is idle: as a person chose, as its
  // environment does by now, or as the last time.
  function sleepOf(d) {
    if (now.sleep !== undefined) return now.sleep;
    return d.sleep === undefined ? dash().recall("stackfork:start-sleep") === "1" : d.sleep !== "0";
  }

  // paint says what the choice means: its address, what it creates, and the button.
  function paint() {
    var at = chosen(), go = $("start-do");
    if (!$("start-find")) return; // nothing to choose
    var d = at ? at.dataset : { address: "", where: "", modes: "", mode: "" }, wakes = !!d.project, mode = modeOf(d), hybrid = mode === "hybrid";
    $("start-address").textContent = d.address;
    $("start-status").textContent = wakes ? "" : d.where;
    $("start-word").textContent = at ? d.do + " " + at.value : "Start";
    go.disabled = !at || now.reads || go.hasAttribute("data-off");
    all('input[name="mode"]').forEach(function (i) { i.checked = i.value === mode; i.disabled = wakes; });
    if ($("start-mode")) $("start-mode").hidden = d.modes.indexOf(" ") < 0;
    $("start-idle").textContent = d.sleep > 0 ? d.sleep : "30";
    $("start-sleep").setAttribute("aria-checked", String(!hybrid && sleepOf(d)));
    $("start-sleep").disabled = !at || wakes || hybrid;
    var hint = hybrid ? "Auto sleep needs a branch that runs only in Docker." : "";
    if (mode !== d.mode) hint = "Only this time. The repository uses " + d.mode + " mode." + (hint && " " + hint);
    if (wakes) hint = "";
    $("start-hint").textContent = hint;
    $("start-hint").hidden = !hint;
  }

  // wait is for the time between the click and the row. Nothing can take the start back,
  // so Cancel is off. While it runs a person can close the dialog, and it goes on.
  function wait(q, text) {
    if (now !== q) return;
    q.waits = !q.runs;
    var status = $("start-status");
    status.className = "ask-waits";
    status.innerHTML = '<svg class="g g-busy" aria-hidden="true" focusable="false"><use href="#g-arc"/></svg><span></span>';
    status.lastChild.textContent = text;
    $("start-error").textContent = "";
    all("button, input, select").forEach(function (b) { b.disabled = q.waits || !b.hasAttribute("data-start-cancel"); });
    if (q.runs) $("start-cancel").textContent = "Close";
  }

  function go(q) {
    var at = chosen(), d = at && at.dataset, name = at && at.value;
    if (!at || $("start-do").disabled) return;
    var repo = $("start-repo").value, app = $("start-repo").selectedOptions[0].dataset.name, what = app + " / " + name;
    dash().remember("stackfork:start-repo", repo);
    if (d.project) {
      end(q);
      dash().runAction("up", d.project).then(dash().poll);
      return;
    }
    // Sleep as the switch says: a hybrid start turns off what its environment had.
    var body = { action: "start", repo: repo, branch: d.branch, path: d.path, mode: modeOf(d), sleep: $("start-sleep").getAttribute("aria-checked") === "true" };
    var row = false; // the environment is prepared, and has a row that says the rest
    wait(q, "Starting " + name + "\u2026");
    $("start").focus(); // a button that is off cannot keep it
    dash().postLines(body, function (o) {
      if (o.line !== undefined) {
        dash().log(what + ": " + o.line);
        if (!q.runs) wait(q, /^creating a worktree/.test(o.line) ? d.where.replace(/^Creates/, "Creating") + "\u2026" : /^created /.test(o.line) ? "Starting " + name + "\u2026" : dash().sentence(dash().progressText(o.line)));
      } else if (o.run && typeof o.run === "object") {
        dash().log(what + " is starting");
        q.runs = true;
      } else if (o.step && o.step.state === "running") {
        wait(q, "Preparing " + name + ": step " + o.step.id + "\u2026");
      } else if (o.step && o.step.kind === "prepare" && o.step.state !== "failed") {
        row = true;
        end(q);
        dash().poll();
      } else if (o.ok !== undefined) done(o);
    }).catch(function (e) { done({ ok: false, message: e.message }); });

    function done(o) {
      if (!row && !o.ok) { failed(q, repo, { branch: d.branch, path: d.path, name: name }, what, o.message); return; }
      if (!row) end(q);
      var text = what + (o.ok ? " started" + (o.message || "").replace("started " + app, "") : " failed" + (o.failed_step ? " at step " + o.failed_step : ": " + o.message));
      dash().log(text, o.ok ? "ok" : "failed");
      dash().toast(o.ok ? "ok" : "failed", text);
      dash().poll();
    }
  }

  // failed is for a start that left no row to say why. The dialog is written again, because
  // the branch can have a worktree by now, with the same choices and the reason.
  function failed(q, repo, want, what, message) {
    dash().log(what + ": " + message, "failed");
    if (left(q)) { dash().toast("failed", what + ": " + message); return; }
    q.waits = q.runs = false;
    load(q, "repo=" + encodeURIComponent(repo), function () {
      var same = pick(want);
      $("start-error").textContent = dash().sentence(message) + (same ? "" : (/[.!?]$/.test(message) ? " " : ". ") + want.name + " is not in this list any more: look at its row in Environments.");
      (same ? $("start-do") : $("start-find") || $("start-cancel")).focus();
    });
  }

  function wire() {
    var box = $("start");
    document.addEventListener("click", function (e) {
      var from = e.target.closest("[data-start-branch]");
      if (from) open(from, from.dataset.startBranch, from.dataset.branch && from.dataset);
    });
    box.addEventListener("submit", function (e) { e.preventDefault(); if (now) go(now); });
    box.addEventListener("click", function (e) {
      if (!now || now.waits) return;
      if (e.target.closest("[data-start-cancel]") || e.target.closest("[data-setup]")) { end(now); return; } // the set up has a dialog of its own
      if (!e.target.closest("#start-sleep")) return;
      now.sleep = $("start-sleep").getAttribute("aria-checked") !== "true";
      dash().remember("stackfork:start-sleep", now.sleep ? "1" : null);
      paint();
    });
    box.addEventListener("input", function (e) { if (e.target.id === "start-find") narrow(); });
    box.addEventListener("change", function (e) {
      if (e.target.id === "start-repo") {
        dash().remember("stackfork:start-repo", e.target.value);
        now.mode = now.sleep = undefined;
        load(now, "repo=" + encodeURIComponent(e.target.value), function () { $("start-repo").focus(); });
        paint();
      } else if (e.target.type === "radio") {
        if (e.target.name === "mode") now.mode = e.target.value;
        paint();
      }
    });
    box.addEventListener("keydown", function (e) {
      if (e.target.id !== "start-find") return;
      if (e.key === "ArrowDown" && chosen()) { e.preventDefault(); chosen().focus(); }
      if (e.key === "Escape" && e.target.value) { e.preventDefault(); e.target.value = ""; narrow(); } // the next one closes
    });
    box.addEventListener("cancel", function (e) { if (now && now.waits) e.preventDefault(); });
    box.addEventListener("close", function () {
      if (box.open) return; // it is about the one before
      if (now && now.shown) { clearTimeout(now.late); now = null; } // Escape
      dash().focusBack(opener);
      box.innerHTML = "";
    });
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();

  window.sfStart = { open: open }; // for the address #start-a-branch (app.js)
  if (typeof window.__sfStartExport === "function") window.__sfStartExport({ wire: wire });
})();
