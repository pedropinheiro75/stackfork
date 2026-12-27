// Secrets: names, references and statuses. The server never sends a value and the page has no
// field for one: Set value… opens a dialog of the system, and the page only learns if that
// one stored something. Settings and the tab Configuration of a repository have the rows.
(function () {
  "use strict";
  var busy = {}; // what is on its way, by the data-key of its button: the word on it

  function dash() { return window.sfDash; }
  function $(id) { return document.getElementById(id); }
  function tell(tone, text) { dash().log("secrets: " + text, tone); dash().toast(tone, text); }
  function changed() { return dash().poll(); }

  // send answers {ok, body}, also when the server says no or nobody answers.
  function send(path, body) {
    return dash().post(path, body)
      .then(function (r) { return r.json().then(function (b) { return { ok: r.ok, body: b }; }, function () { return { ok: false, body: { message: "status " + r.status } }; }); })
      .catch(function () { return { ok: false, body: { message: "the dashboard does not answer" } }; });
  }

  // paint puts the words back that a poll wrote over. The button is not disabled: that would
  // lose the focus.
  function paint() {
    document.querySelectorAll(":is([data-secrets-check], [data-secret-set])[data-key]").forEach(function (b) {
      dash().working(b, busy[b.dataset.key] || "");
    });
  }
  function during(btn, word, what) {
    var key = btn.dataset.key;
    if (busy[key]) return null;
    busy[key] = word;
    paint();
    return what().then(function (was) { delete busy[key]; paint(); return changed().then(function () { return was; }); });
  }

  // check reads each reference one time: the ones of a repository, or all of this machine.
  function check(repo) {
    return send("/api/secrets/check", repo ? { repo: repo } : { all: true }).then(function (res) {
      return res.ok ? { ok: true, rows: res.body.secrets || [] } : { ok: false, message: res.body.message || "refused" };
    });
  }
  function onCheck(btn) {
    var repo = btn.dataset.repo || "", name = repo ? repo.split(/[\\/]/).pop() + ": " : "";
    function says(tone, text) { tell(tone, name ? name + text : dash().sentence(text)); }
    return during(btn, "Checking\u2026", function () {
      dash().log("secrets: checking " + (repo ? name.slice(0, -2) : "all of them"));
      return check(repo).then(function (res) {
        if (!res.ok) { says("failed", res.message); return; }
        // stackfork cannot see the ones of a shell from here
        var read = res.rows.filter(function (r) { return r.status !== "shell only"; }), n = read.length, left = res.rows.length - n, bad = read.filter(function (r) { return r.status !== "resolves"; }).length;
        var them = !n ? "" : bad ? bad + " of " + n + (n === 1 ? " secret needs" : " secrets need") + " attention" : n === 1 ? "the secret resolves" : "all " + n + " secrets resolve";
        var shell = !left ? "" : (n ? left : left === 1 ? "the secret" : "all " + left + " secrets") + (left === 1 ? " is" : " are") + " only in your shell, and not checked";
        says(bad ? "attention" : "ok", [them, shell].filter(Boolean).join(". ") || "there is nothing to check");
      });
    });
  }

  function setValue(repo, name) {
    dash().log("secrets: waiting for the dialog for " + name + " on this machine");
    return send("/api/secrets/set", { repo: repo, name: name }).then(function (res) {
      var ok = res.ok && !!res.body.ok;
      tell(ok ? "ok" : "failed", name + ": " + (res.body.message || "refused"));
      return { ok: ok, message: res.body.message || "refused" };
    });
  }

  // --- Add a secret -------------------------------------------------------------
  // The page sends a name, where the value is and where to use it. The server has the rules,
  // and its refusal shows in the foot. A new item of the keychain has no field: the server
  // names it, and its value comes in a second step. A reference has an empty one, and it wants
  // the whole reference: a value that somebody pastes there is none, and the server refuses it.

  // add is one visit of the dialog, and null when nobody is there: an answer that comes later
  // says it in a toast.
  var add = null; // {opener, repo, next}: next is the mapping that wants a value

  function form() { return $("sd-form").elements; }
  function paintAdd() {
    var fresh = form().store.value === "new", inFolder = form().scope.value === "folder";
    $("sd-ref").hidden = fresh;
    $("sd-ref").required = !fresh;
    $("sd-ref-hint").textContent = fresh ? "A new item with the name of the repository and of the secret. You give it its value after that." : "Never the value itself. 1Password copies op://\u2026 as a secret reference, and keychain:ITEM is an item that you have.";
    $("sd-where").hidden = !add.repo; // Settings knows no repository
    $("sd-folder-field").hidden = !inFolder;
    $("sd-folder-h").textContent = add.repo ? "Folder" : "Use it in every repository of the folder";
    form().folder.required = inFolder;
  }
  // step shows the fields, or the question about the value of what was added.
  function step(next) {
    add.next = next;
    $("sd-error").textContent = "";
    $("sd-title").textContent = next ? "Set the value of " + next.name + "?" : "Add a secret";
    $("sd-text").textContent = next ? "" : "stackfork reads it when an environment starts. The value stays in your keychain or in 1Password.";
    $("sd-fields").hidden = !!next;
    $("sd-value").hidden = !next;
    $("sd-value").textContent = next ? "The item " + next.item + " has no value in your keychain yet. A dialog of this machine asks for it. It does not pass through this page." : "";
    $("sd-status").textContent = next ? "" : "Counts only for this machine";
    $("sd-cancel").textContent = next ? "Not now" : "Cancel";
    $("sd-do").textContent = next ? "Set value\u2026" : "Add secret";
  }
  function openAdd(btn) {
    var d = btn.dataset, repo = d.repo || "";
    add = { opener: dash().openerOf(btn), repo: repo, next: null };
    waits($("sd-do"), false);
    $("sd-form").reset();
    $("sd-repo").textContent = d.name || "";
    form().scope.value = repo ? "repo" : "folder";
    form().folder.value = d.folder || "";
    form().name.value = d.secret || ""; // one that the repository needs and nobody mapped
    step(null);
    paintAdd();
    $("secret-dialog").showModal();
    (d.secret ? $("sd-do") : form().name).focus();
  }
  function waits(btn, on) { dash().setBusy(btn, on); }
  // refused says why in the foot of the dialog, or to a person who left it.
  function refused(foot, name, res) {
    var why = res.body.message || "refused";
    if (foot) $(foot).textContent = dash().sentence(why); else tell("failed", name + ": " + why);
  }
  function submit() {
    var btn = $("sd-do"), mine = add, next = add.next, f = form();
    if (btn.getAttribute("aria-busy") === "true") return null;
    waits(btn, true);
    $("sd-error").textContent = "";
    if (next) {
      $("sd-status").textContent = "Waiting for the dialog\u2026";
      return setValue(next.path, next.name).then(function (res) {
        if (mine === add) {
          waits(btn, false);
          $("sd-status").textContent = "";
          if (res.ok) $("secret-dialog").close(); else $("sd-error").textContent = dash().sentence(res.message);
        }
        return res.ok ? changed() : null;
      });
    }
    var body = { scope: f.scope.value, path: f.scope.value === "repo" ? add.repo : f.folder.value.trim(), name: f.name.value.trim() };
    if (f.store.value === "new") body.new_item = true; else body.reference = f.reference.value.trim();
    return send("/api/secrets/map", body).then(function (res) {
      if (mine === add) waits(btn, false);
      if (!res.ok) { refused(mine === add && "sd-error", body.name, res); return null; }
      tell("ok", "Added " + res.body.name);
      if (mine !== add) return changed();
      if (res.body.missing && res.body.can_set) { step({ path: res.body.path, name: res.body.name, item: res.body.reference.replace(/^keychain:/, "") }); btn.focus(); }
      else $("secret-dialog").close();
      return changed();
    });
  }

  // --- Unmap ----------------------------------------------------------------------
  var out = null; // one visit, as above: {opener, path, name, reference}
  function openUnmap(btn) {
    var d = btn.dataset;
    out = { opener: dash().openerOf(btn), path: d.path, name: d.name, reference: d.ref };
    $("ud-title").textContent = "Unmap " + d.name + "?";
    $("ud-name").textContent = d.name;
    $("ud-ref").textContent = d.ref;
    $("ud-where").textContent = d.where;
    $("ud-error").textContent = "";
    waits($("ud-do"), false);
    $("unmap-dialog").showModal();
    $("ud-cancel").focus();
  }
  function unmap() {
    var btn = $("ud-do"), mine = out;
    if (btn.getAttribute("aria-busy") === "true") return null;
    waits(btn, true);
    return send("/api/secrets/unmap", { path: mine.path, name: mine.name, reference: mine.reference }).then(function (res) {
      if (mine === out) waits(btn, false);
      if (!res.ok) { refused(mine === out && "ud-error", mine.name, res); return null; }
      tell("ok", "Unmapped " + mine.name);
      if (mine === out) $("unmap-dialog").close();
      return changed();
    });
  }

  function onClick(e) {
    var el;
    if ((el = e.target.closest("[data-secret-add]"))) { openAdd(el); return; }
    if ((el = e.target.closest("[data-secret-unmap]"))) { openUnmap(el); return; }
    if ((el = e.target.closest("[data-secrets-check]"))) { onCheck(el); return; }
    if ((el = e.target.closest("[data-secret-set]"))) { during(el, "Set value\u2026", function () { return setValue(el.dataset.repo, el.dataset.name); }); return; }
    if (e.target.closest("[data-sd-cancel]")) $("secret-dialog").close();
    else if (e.target.closest("[data-ud-cancel]")) $("unmap-dialog").close();
    else if (e.target.closest("#ud-do")) unmap();
  }
  function wire() {
    document.addEventListener("click", onClick);
    $("sd-form").addEventListener("submit", function (e) { e.preventDefault(); submit(); });
    $("sd-form").addEventListener("change", paintAdd);
    $("secret-dialog").addEventListener("close", function () { var was = add; add = null; dash().focusBack(was.opener); });
    $("unmap-dialog").addEventListener("close", function () { var was = out; out = null; dash().focusBack(was.opener); });
  }

  window.sfSecrets = { paint: paint, check: check };
  if (typeof window.__sfSecretsExport === "function") window.__sfSecretsExport({ paint: paint, onClick: onClick, submit: submit, unmap: unmap, wire: wire });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();
})();
