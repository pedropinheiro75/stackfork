// Settings: a change is saved at once, and the server writes what is set now (settings.go).
// app.js asks for it after every poll while it shows.
(function () {
  "use strict";
  var asked = 0, painted = 0; // the requests, and the one on the page
  var wants = {}; // what a person chose last in a list, by its operation, while that is on its way
  var FOLDERS = ["add-root", "remove-root", "add-exclude", "remove-exclude", "set-max-depth"]; // other folders, other repositories

  function dash() { return window.sfDash; }

  function refresh() {
    var mine = ++asked;
    return fetch("/fragments/settings", { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("status " + r.status); return r.text(); })
      .then(function (html) {
        if (mine < painted) return;
        painted = mine;
        dash().writeParts(html);
        Object.keys(wants).forEach(function (op) { listOf(op).value = wants[op]; });
      })
      .catch(function () { /* the last page stays, and the banner says when it is old */ });
  }

  // send saves one change. When the server refuses it, the row of the control says why.
  function send(error, op, value) {
    error.textContent = "";
    return dash().post("/api/config", { op: op, value: value })
      .then(function (r) { return r.json().then(function (b) { return { saved: r.ok, says: b.message || "refused" }; }); })
      .catch(function () { return { says: "The dashboard does not answer, and nothing was saved" }; })
      .then(function (a) {
        if (a.saved) dash().log("settings: " + a.says, "ok"); else error.textContent = dash().sentence(a.says);
        return !!a.saved;
      });
  }
  // during keeps the control busy, and then writes what is set now. A poll can write the
  // control again meanwhile, so what is around it is looked up first.
  function during(control, op, what) {
    var part = control.closest("[id^=settings-]"), error = control.closest(".set").querySelector(".form-error");
    dash().setBusy(control, true);
    return what(error).then(function (saved) {
      dash().setBusy(control, false);
      if (part) dash().forgetPart(part.id);
      if (saved && FOLDERS.indexOf(op) >= 0) window.sfRepositories.refresh();
      return refresh();
    });
  }
  function save(control, op, value, then) {
    if (control.getAttribute("aria-busy") === "true") return null;
    return during(control, op, function (error) { return send(error, op, value).then(function (saved) { if (then) then(saved); return saved; }); });
  }

  // addFirst adds the first folder, from Environments or from Repositories. No poll writes the
  // form while it is sent (writePart). The list of the repositories waits for the scan, so the
  // poll after it brings the next step.
  function addFirst(form) {
    var button = form.querySelector("button"), field = form.elements.value;
    if (form.dataset.sent) return null;
    form.dataset.sent = "1";
    dash().setBusy(button, true);
    return send(form.nextElementSibling, "add-root", field.value).then(function (saved) {
      if (saved) {
        return window.sfRepositories.refresh().then(function () {
          form.reset(); // nothing in it is worth to keep
          delete form.dataset.sent;
          dash().forgetPart(form.closest("#tree-list, #repos-list").id);
          return dash().poll();
        }).then(function () { dash().setBusy(button, false); }); // it is still there when the dashboard went away
      }
      delete form.dataset.sent;
      dash().setBusy(button, false);
      var at = document.activeElement;
      if (form.contains(at) || at === document.body) field.focus(); // or a person is elsewhere by now
    });
  }

  // listOf is the list on the page: a poll can write it again while a choice is on its way.
  function listOf(op) { return document.getElementById("view-settings").querySelector('select[data-config-op="' + op + '"]'); }

  // choose saves what a person chose in a list. A choice that comes while another one is on
  // its way waits for it, so the last one stays. After a refusal the list has what is set.
  function choose(list) {
    var op = list.dataset.configOp, on = op in wants, any = false;
    wants[op] = list.value;
    if (on) return null;
    return during(list, op, function next(error) {
      var value = wants[op];
      return send(error, op, value).then(function (saved) {
        var now = listOf(op), options = Array.prototype.slice.call(now.options), more = wants[op] !== value;
        if (saved) { any = true; options.forEach(function (o) { o.defaultSelected = o.value === value; }); }
        var set = options.filter(function (o) { return o.defaultSelected; })[0];
        now.value = more || !set ? wants[op] : set.value; // a list can lose a value that was only in the file
        if (more) return next(error);
        delete wants[op];
        return any;
      });
    });
  }

  function wire() {
    var page = document.getElementById("view-settings");
    document.addEventListener("submit", function (e) {
      if (!e.target.matches("[data-first-folder]")) return;
      e.preventDefault();
      addFirst(e.target);
    });
    page.addEventListener("click", function (e) {
      var b;
      if ((b = e.target.closest("button[data-config-op]"))) save(b, b.dataset.configOp, b.dataset.value);
      else if ((b = e.target.closest("[data-resume]"))) save(b, "set-resume-on-start", b.dataset.resume, function () { dash().poll(); }); // the engine card shows it too
    });
    page.addEventListener("change", function (e) {
      if (e.target.name === "theme") window.setTheme(e.target.value);
      else if (e.target.matches("select[data-config-op]")) choose(e.target);
    });
    page.addEventListener("submit", function (e) {
      var form = e.target.closest("form[data-config-op]"), field = form && form.elements.value, sent = field && field.value;
      if (!form) return;
      e.preventDefault();
      // a person can be at the next one, or in another field, by the time that this is saved
      save(form.querySelector("button"), form.dataset.configOp, sent, function (saved) {
        var at = document.activeElement;
        if (saved && field.value === sent) field.value = "";
        if (form.contains(at) || at === document.body) field.focus();
      });
    });
  }

  window.sfSettings = { refresh: refresh };
  if (typeof window.__sfSettingsExport === "function") window.__sfSettingsExport({ refresh: refresh, wire: wire });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();
})();
