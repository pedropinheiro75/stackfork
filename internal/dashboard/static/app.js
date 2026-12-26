// stackfork dashboard client (design.md D3/D3a). Plain JS, no framework. The
// server renders the lists; this script asks for them every 3 s while the tab
// is visible, puts in place what changed, and keeps what a person set: the
// filter, the open rows, the focus. Every POST carries the per-process token
// from the page's own <meta> tag (design.md D4/D5).

(function () {
  "use strict";

  var token = document.querySelector('meta[name="stackfork-token"]').content;

  // What this browser remembers. localStorage can throw (private mode, blocked
  // site data): the choice then lasts for this page only.
  function recall(key) { try { return localStorage.getItem(key); } catch (e) { return null; } }
  function remember(key, value) {
    try { if (value === null) localStorage.removeItem(key); else localStorage.setItem(key, value); } catch (e) { /* this page only */ }
  }

  // icon is one symbol of the sheet in the page. dot.go's icon must match.
  function icon(name) { return '<svg class="i" aria-hidden="true" focusable="false"><use href="#i-' + name + '"/></svg>'; }

  // setTheme applies "light" | "dark" | "system" and remembers it. "system"
  // removes the pin, so prefers-color-scheme decides.
  var THEME_KEY = "stackfork-theme";
  var THEME_NEXT = { system: "light", light: "dark", dark: "system" };
  var THEME_ICON = { system: "laptop", light: "sun", dark: "moon" };
  function setTheme(theme) {
    if (theme !== "light" && theme !== "dark") theme = "system";
    if (theme === "system") document.documentElement.removeAttribute("data-theme");
    else document.documentElement.dataset.theme = theme;
    remember(THEME_KEY, theme === "system" ? null : theme);
    var btn = document.getElementById("theme-toggle");
    if (!btn) return;
    btn.dataset.themeMode = theme;
    btn.innerHTML = icon(THEME_ICON[theme]);
    btn.title = "Theme: " + theme + ". Switch to " + THEME_NEXT[theme];
    btn.setAttribute("aria-label", btn.title);
  }
  window.setTheme = setTheme;
  (function initTheme() {
    setTheme(recall(THEME_KEY) || "system");
    var btn = document.getElementById("theme-toggle");
    if (btn) btn.addEventListener("click", function () { setTheme(THEME_NEXT[btn.dataset.themeMode] || "light"); });
  })();

  // post sends a token-bearing POST. The token changes when the dashboard
  // restarts, so on a 403 it reads the current one from the page and
  // retries once: an open tab keeps working across restarts.
  function post(url, body) {
    function send() {
      return fetch(url, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json", "X-Stackfork-Token": token },
        body: JSON.stringify(body),
      });
    }
    return send().then(function (r) {
      if (r.status !== 403) return r;
      return fetch("/", { credentials: "same-origin" })
        .then(function (p) { return p.text(); })
        .then(function (html) {
          var m = html.match(/name="stackfork-token" content="([0-9a-f]+)"/);
          if (!m || m[1] === token) return r;
          token = m[1];
          return send();
        });
    });
  }

  // inventory is the last answer of /api/instances; find and filter narrow the
  // tree; misses counts the polls in a row without an answer.
  var state = { inventory: null, find: "", filter: "all", sort: "rank", misses: 0 };
  var openServices = {}; // services whose details are open, by data-key

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }

  // --- Activity: what happened since the page opened --------------------------
  // The status bar shows the newest line, the panel all of them. It lives in the
  // page: the dashboard keeps no record of it.
  var MAX_LINES = 500;
  var lastLine = { at: Date.now(), text: "" };

  function log(text, tone) {
    var list = document.getElementById("activity-log");
    if (!list) return;
    var li = document.createElement("li"), at = new Date();
    li.innerHTML = '<time></time><svg class="g g-' + (tone || "off") + '" aria-hidden="true" focusable="false"><use href="#g-' + ({ failed: "slash", attention: "half" }[tone] || "dot") + '"/></svg><span></span>';
    li.querySelector("time").textContent = at.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
    li.querySelector("span").textContent = text;
    list.insertBefore(li, list.firstChild);
    while (list.children.length > MAX_LINES) list.lastChild.remove();
    lastLine = { at: at.getTime(), text: text };
    paintLastLine();
  }
  function paintLastLine() {
    var text = document.getElementById("status-text");
    if (!text) return;
    text.textContent = lastLine.text.split("\n")[0];
    document.getElementById("status-when").textContent = agoText(new Date(lastLine.at).toISOString());
  }

  // ActionToast: success goes to the polite status region and dismisses
  // itself; an error goes to the alert region and stays until dismissed.
  // At most three are stacked. The text is also logged by the callers.
  var TOAST_MS = 5000;
  function toast(tone, text) {
    var err = tone === "failed";
    var region = document.getElementById(err ? "toast-alert" : "toast-status");
    if (!region) return;
    var el = document.createElement("div");
    el.className = "toast toast-" + tone;
    el.innerHTML = icon({ failed: "alert", attention: "warning" }[tone] || "done") + '<span class="toast-text"></span>' +
      '<button type="button" class="icon-btn toast-close" aria-label="Dismiss">' + icon("close") + "</button>";
    el.querySelector(".toast-text").textContent = text;
    var timer = null;
    function dismiss() { clearTimeout(timer); el.remove(); }
    el.querySelector(".toast-close").addEventListener("click", dismiss);
    region.appendChild(el);
    var all = document.querySelectorAll("#toasts .toast");
    for (var i = 0; i < all.length - 3; i++) all[i].remove();
    if (!err) timer = setTimeout(dismiss, TOAST_MS);
  }

  var GLYPH = { ok: "●", partial: "◐", attention: "▲", failed: "⊘", busy: "◔", off: "○" };

  function chipHtml(c) {
    return '<span class="chip chip-' + c.cls + '"' + (c.title ? ' title="' + escapeHtml(c.title) + '"' : "") +
      '><span class="chip-glyph" aria-hidden="true">' + c.glyph + "</span>" + escapeHtml(c.label) + "</span>";
  }

  function plural(n, one) { return n + " " + one + (n === 1 ? "" : "s"); }

  // agoText must match repos.go's ago.
  function agoText(iso) {
    var d = Date.now() - Date.parse(iso);
    var h = d / 3600000;
    if (isNaN(d)) return "\u2014";
    if (d < 60000) return "just now";
    if (d < 3600000) return Math.floor(d / 60000) + " min ago";
    if (h < 24) return Math.floor(h) + " h ago";
    if (h < 7 * 24) return Math.floor(h / 24) + " d ago";
    if (h < 60 * 24) return Math.floor(h / (24 * 7)) + " w ago";
    if (h < 365 * 24) return Math.floor(h / (24 * 30)) + " mo ago";
    return Math.floor(h / (24 * 365)) + " y ago";
  }

  // A reset is a streamed repo action like a Start (runRepoAction).
  function isStreamAction(a) { return a === "start" || a === "reset"; }

  // displayName must match dot.go's displayName: the slug without its hash.
  function displayName(project) {
    return project.replace(/^(sf|idv)-/, "").replace(/-[0-9a-f]{12}$/, "") || project;
  }
  // appName must match dashboard.go's appName: the main checkout folder,
  // else the project's display name.
  function appName(inst) { return inst.app || displayName(inst.project); }

  function instanceOf(project) {
    return ((state.inventory || {}).instances || []).filter(function (i) { return i.project === project; })[0];
  }
  // branchName is how a message names a branch: "acme-web / fix/login".
  function branchName(project) {
    var inst = instanceOf(project);
    return inst ? appName(inst) + " / " + inst.branch : displayName(project);
  }

  function keyedIn(scope, key) {
    var els = document.querySelectorAll(scope + " [data-key]");
    for (var i = 0; i < els.length; i++) if (els[i].dataset.key === key) return els[i];
    return null;
  }
  function keyed(key) { return keyedIn("#view-environments", key); }

  // --- The tree, and the parts of the shell that follow it ----------------------
  // GET /fragments/environments sends every part with the id of its element.
  // parts holds what each one has: a poll that brings the same changes nothing.
  // One that differs writes, and puts the focus, the open menu and the scroll
  // position back, because the elements are replaced wholesale.
  var parts = {};

  function writePart(id, html) {
    var el = document.getElementById(id);
    if (!el || parts[id] === html) return false;
    parts[id] = html;
    var active = document.activeElement;
    var focusKey = active && el.contains(active) && active.dataset ? active.dataset.key : "";
    var menu = el.querySelector('[aria-haspopup="menu"][aria-expanded="true"]');
    var menuKey = menu ? menu.dataset.key : "";
    var content = document.getElementById("content"), top = content ? content.scrollTop : 0;
    el.innerHTML = html;
    if (id === "tree-list") paintTree();
    if (id === "tree-pills") paintPills();
    if (id === "engine-body") paintPending();
    if (menuKey) {
      var trigger = keyedIn("#" + id, menuKey);
      if (trigger) openMenu(trigger, false);
    }
    if (focusKey) {
      // last, the filter that hides the row, or the popover that the button was in
      var home = id === "engine-body" ? document.getElementById("engine-pop") : document.querySelector('.pill[aria-pressed="true"]');
      var again = [keyedIn("#" + id, focusKey), besideKey(id, focusKey), home].filter(seen)[0];
      if (again && again !== document.activeElement) again.focus({ preventScroll: true });
    }
    if (content && content.scrollTop !== top) content.scrollTop = top;
    return true;
  }

  // seen says that an element can take the focus: a filter can hide the row that
  // it is in.
  function seen(el) { return !!el && !el.disabled && el.getClientRects().length > 0; }

  // besideKey takes the place of a button that its own action took away: after
  // Stop the row has no Stop. It is the other one of the pair, or the first
  // action of the same row.
  function besideKey(id, key) {
    var cut = key.lastIndexOf("/") + 1, row = key.slice(0, cut), pair = { start: "stop", stop: "start" }[key.slice(cut)];
    var other = pair && keyedIn("#" + id, row + pair);
    if (seen(other)) return other;
    return Array.prototype.filter.call(document.querySelectorAll("#" + id + " :is(.twig-actions, .svc-actions) > [data-key]"), function (el) {
      return el.dataset.key.indexOf(row) === 0 && seen(el);
    })[0] || null;
  }

  // asked numbers the requests and painted is the one on the page: an answer that
  // comes after a newer one is dropped.
  var asked = 0, painted = 0;

  function loadTree(mine) {
    mine = mine || ++asked;
    return fetch("/fragments/environments", { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("status " + r.status); return r.text(); })
      .then(function (html) {
        if (mine < painted) return;
        painted = mine;
        var sent = document.createElement("template");
        sent.innerHTML = html;
        Array.prototype.forEach.call(sent.content.children, function (part) { writePart(part.dataset.part, part.innerHTML); });
        if (!wanted || mine < wanted.from) return;
        var project = wanted.project;
        wanted = null;
        showBranch(project, true);
      });
  }

  // paintTree puts back what the server does not know: the open rows, the order,
  // a run that a person dismissed and an action that is on its way.
  function paintTree() {
    var list = document.getElementById("tree-list");
    list.querySelectorAll(".twig").forEach(function (t) {
      setTwigOpen(t, recall("stackfork:open:" + t.dataset.project) === "1");
      t.querySelectorAll("[data-notice-run]").forEach(function (n) {
        if (dismissedRuns()[t.dataset.project] === Number(n.dataset.noticeRun)) n.remove();
      });
    });
    list.querySelectorAll("[data-toggle-service]").forEach(function (b) { setServiceOpen(b, !!openServices[b.dataset.key]); });
    list.querySelectorAll(".tree").forEach(function (t) { setFoldOpen(t, recall("stackfork:fold:" + t.dataset.repo) === "1"); });
    sortTree();
    narrowTree();
    paintStarts(); // a Retry of a Start in flight stays disabled
    Object.keys(inFlight).forEach(function (k) { var el = keyed(k); if (el) markRunning(el); });
    paintPending();
    paintLive();
  }

  function paintPills() {
    var pills = document.querySelectorAll("#tree-pills .pill"), known = false;
    pills.forEach(function (p) { known = known || p.dataset.filter === state.filter; });
    if (!known && pills.length) state.filter = "all"; // its last branch left that state
    pills.forEach(function (p) { p.setAttribute("aria-pressed", String(p.dataset.filter === state.filter)); });
  }

  function setTwigOpen(twig, open) {
    twig.dataset.open = open ? "1" : "0";
    twig.querySelectorAll("[data-toggle-twig]").forEach(function (b) { b.setAttribute("aria-expanded", String(open)); });
  }
  function setServiceOpen(btn, open) {
    btn.setAttribute("aria-expanded", String(open));
    btn.closest(".svc").querySelector(".svc-more").hidden = !open;
  }
  function setFoldOpen(tree, open) {
    var fold = tree.querySelector(".fold");
    if (!fold) return;
    fold.dataset.open = open ? "1" : "0";
    var row = fold.querySelector("[data-toggle-fold]"), word = row.querySelector(".fold-word");
    row.setAttribute("aria-expanded", String(open));
    word.textContent = open ? "Hide" : "Show";
  }

  // sortTree orders the repositories. The server sends them with what runs first.
  function sortTree() {
    var list = document.getElementById("tree-list");
    var trees = Array.prototype.slice.call(list.querySelectorAll(".tree"));
    var want = trees.slice().sort(function (a, b) {
      if (state.sort === "name") return a.dataset.app.toLowerCase() < b.dataset.app.toLowerCase() ? -1 : 1;
      if (state.sort === "used" && a.dataset.used !== b.dataset.used) return b.dataset.used - a.dataset.used;
      return a.dataset.rank - b.dataset.rank;
    });
    if (want.some(function (t, i) { return t !== trees[i]; })) want.forEach(function (t) { list.appendChild(t); });
    document.querySelectorAll("[data-tree-sort]").forEach(function (b) { b.setAttribute("aria-checked", String(b.dataset.treeSort === state.sort)); });
  }

  // twigShown says whether a row passes the filter and the search. The name of
  // the repository is part of what the search looks in.
  function twigShown(d, filter, find) {
    if (find && d.search.indexOf(find) < 0) return false;
    return filter === "all" || (filter === "problems" ? d.problem === "1" : d.filterKey === filter);
  }

  // narrowTree hides what the filter and the search leave out, and ends the
  // trunk of each repository at the last row that shows.
  function narrowTree() {
    var list = document.getElementById("tree-list"), find = state.find.trim().toLowerCase();
    var narrowed = !!find || state.filter !== "all", any = false;
    list.dataset.narrowed = narrowed ? "1" : "0";
    var trees = list.querySelectorAll(".tree");
    trees.forEach(function (tree) {
      var fold = tree.querySelector(".fold"), folded = !!fold && !narrowed && fold.dataset.open !== "1";
      var last = null, shown = false;
      tree.querySelectorAll(".twig").forEach(function (t) {
        t.hidden = !twigShown(t.dataset, state.filter, find);
        delete t.dataset.last;
        if (t.hidden) return;
        shown = true;
        if (!folded || !t.closest(".fold-body")) last = t;
      });
      if (last && !folded) last.dataset.last = "1";
      tree.hidden = !shown;
      any = any || shown;
    });
    document.getElementById("tree-none").hidden = any || !trees.length;
  }

  var proxyHintDismissed = "";

  // render shows what is wrong with the whole page. One poll without an answer is
  // a restart or a slow moment. After the second the page says that what it shows
  // is old (design.md D6).
  function render() {
    var stale = state.misses > 1, inv = state.inventory;
    document.getElementById("stale-banner").hidden = !stale;
    document.getElementById("view-environments").classList.toggle("stale", stale);
    if (!inv) return;
    document.getElementById("docker-banner").hidden = inv.docker.reachable || !!inv.docker.deferred;
    document.getElementById("proxy-banner").hidden = !inv.proxy.hint || proxyHintDismissed === inv.proxy.hint;
  }

  // The dashboard was replaced by another version while the page was open: its
  // rows need the styles and the script that come with them.
  function updated(version) {
    var el = document.getElementById("version");
    return !!el && !!version && el.textContent !== version && !document.querySelector("dialog[open]");
  }

  function poll() {
    // an answer older than the page says nothing about it, and neither does a miss
    var mine = ++asked;
    return fetch("/api/instances", { credentials: "same-origin" })
      .then(function (r) {
        if (!r.ok) throw new Error("status " + r.status);
        return r.json();
      })
      .then(function (inv) {
        if (mine < painted) return;
        if (updated(inv.version)) { location.reload(); return; }
        state.inventory = inv;
        noteLiveRuns(inv.instances || [], toast);
        return loadTree(mine);
      })
      .then(function () { if (mine >= painted) state.misses = 0; }, function () { if (mine > painted) state.misses++; }) // the last known data stays
      .then(render);
  }

  // Dismiss hides the notice of a failed run for good in this browser. A newer
  // run has another id and shows again.
  function dismissedRuns() {
    try { return JSON.parse(recall("sf-dismissed-runs") || "{}"); } catch (e) { return {}; }
  }
  function dismissRun(project, id) {
    var d = dismissedRuns();
    d[project] = id;
    remember("sf-dismissed-runs", JSON.stringify(d));
  }

  // A live run starts without a click, so the page learns of it from the poll.
  // A run that succeeded says nothing; one that failed toasts once, when the
  // poll first sees it end (add-live-mode D14). The runs already there when
  // the page opens only show on their rows.
  var liveSeen = null;

  function noteLiveRuns(insts, notify) {
    var first = liveSeen === null;
    if (first) liveSeen = {};
    insts.forEach(function (inst) {
      var lr = inst.last_run;
      if (!lr || lr.trigger !== "live" || lr.outcome === "running") return;
      var seen = liveSeen[inst.project];
      liveSeen[inst.project] = lr.id;
      if (first || seen === lr.id) return;
      if (lr.outcome === "failed" || lr.outcome === "interrupted") {
        var what = lr.failed_step ? lr.failed_step + " " + (lr.outcome === "failed" ? "failed" : "interrupted") : "run " + lr.id + " " + lr.outcome;
        notify("failed", appName(inst) + " live mode paused: " + what);
      }
    });
  }

  // Actions on their way, by what they do to what. The row of a branch and its
  // menu, or a notice and the engine, can offer the same one: all of them are busy
  // and take no second click until the answer, however often the tree is written
  // meanwhile. They are not disabled: that would take the focus away.
  var pending = {};

  function setBusy(btn, busy) {
    ["aria-busy", "aria-disabled"].forEach(function (a) { if (busy) btn.setAttribute(a, "true"); else btn.removeAttribute(a); });
  }
  function isBusy(btn) { return btn.disabled || btn.getAttribute("aria-busy") === "true"; }
  function operation(d) { return [d.action, d.project || "", d.service || ""].join(" "); }

  function paintPending() {
    document.querySelectorAll("#view-environments [data-action], .banners [data-action], #engine-pop [data-action]").forEach(function (b) {
      var busy = !!pending[operation(b.dataset)];
      if (busy !== (b.getAttribute("aria-busy") === "true")) setBusy(b, busy);
    });
  }

  // clickAction runs the action of a button and asks for the new state at once.
  function clickAction(btn) {
    var d = btn.dataset, what = operation(d);
    if (btn.disabled || pending[what]) return;
    pending[what] = true;
    paintPending();
    return runAction(d.action, d.project || "", d.service).then(function () {
      delete pending[what];
      paintPending();
      return poll();
    });
  }

  // DONE says that an action worked. An answer with more to tell goes as it is.
  var DONE = { up: "started", down: "stopped", restart: "restarted", "service-start": "started", "service-stop": "stopped", "host-remove": "removed" };

  function runAction(action, project, service) {
    var what = project ? branchName(project) + (service ? " " + service.replace(/^host:/, "") : "") : "";
    function tell(ok, text) { log(text, ok ? "ok" : "failed"); toast(ok ? "ok" : "failed", text); }
    return post("/api/actions", { action: action, project: project, service: service || "" })
      .then(function (r) { return r.json().then(function (body) { return { ok: r.ok, body: body }; }); })
      .then(function (result) {
        var ok = result.ok && result.body.ok !== false, msg = result.body.message || "";
        if (ok && DONE[action] && (!msg || / complete$/.test(msg))) tell(true, what + " " + DONE[action]);
        else tell(ok, (what ? what + ": " : "") + (msg || action + (ok ? " done" : " failed")));
      })
      .catch(function (err) { tell(false, (what ? what + ": " : "") + err.message); });
  }

  // fetchCopyValue is D3b's one exception: a placeholder-bearing pill's
  // real value, resolved server-side and never logged or rendered - only
  // ever handed straight to the clipboard.
  function fetchCopyValue(kind, project, service) {
    return post("/api/copy", { project: project, service: service || "", kind: kind }).then(function (r) {
      if (!r.ok) throw new Error("copy failed");
      return r.json().then(function (body) { return body.value; });
    });
  }

  // LogDrawer: a right-side, non-modal dialog. Focus moves in on open and
  // returns to the opener on close; Escape closes it. The opener is found
  // again by data-key because a poll can replace the button meanwhile.
  var drawerOpener = null;

  function openerOf(el) {
    el = el || document.activeElement;
    return el && el !== document.body ? { node: el, key: el.dataset.key || "" } : null;
  }

  function focusBack(o) {
    if (!o) return;
    var el = o.node.isConnected ? o.node : o.key && (keyed(o.key) || keyedIn("#view-repos", o.key));
    // an item inside a closed menu cannot take focus: use the menu's button
    if ((!el || !el.offsetParent) && o.key) {
      var menuKey = o.key.replace(/\/menu\/[^/]+$/, "/menu");
      el = keyed(menuKey) || keyedIn("#view-repos", menuKey) || el;
    }
    if (el) el.focus();
  }

  function openDrawer(title, project, bodyText, opener) {
    var panel = document.getElementById("logs-panel");
    if (panel.hidden) drawerOpener = openerOf(opener);
    document.getElementById("logs-title").textContent = title;
    document.getElementById("logs-body").textContent = bodyText;
    document.getElementById("logs-run").hidden = true;
    setLogGate(null);
    stopRunFollow();
    panel.hidden = false;
    // after the click finishes: a closing menu would otherwise take focus back
    setTimeout(function () { if (!panel.hidden) panel.focus(); }, 0);
  }

  function closeDrawer() {
    var panel = document.getElementById("logs-panel");
    if (panel.hidden) return false;
    panel.hidden = true;
    stopRunFollow();
    focusBack(drawerOpener);
    drawerOpener = null;
    return true;
  }

  // The log view refuses to show a log it cannot redact without a prompt
  // (design D11): the server answers 409 with this header, and the drawer
  // offers Check secrets to view logs, which runs the check on the click.
  function needsSecretCheck(r) {
    return r.status === 409 && r.headers.get("X-Stackfork-Needs") === "secret-check";
  }

  function setLogGate(gate) {
    var el = document.getElementById("logs-gate");
    el.hidden = !gate;
    document.getElementById("logs-body").hidden = !!gate;
    if (gate) {
      document.getElementById("logs-gate-note").textContent = gate.note || "";
      var b = document.getElementById("logs-gate-check");
      b.disabled = false;
      b.textContent = "Check secrets to view logs";
    }
    logGate = gate || null;
  }
  var logGate = null;

  function showLogs(project, service, opener, afterCheck) {
    openDrawer(branchName(project) + (service ? " / " + service.replace(/^host:/, "") : ""), project, "Reading\u2026", opener);
    var body = document.getElementById("logs-body");
    var url = "/api/logs?project=" + encodeURIComponent(project) + "&tail=200";
    if (service) url += "&service=" + encodeURIComponent(service);
    fetch(url, { credentials: "same-origin" })
      .then(function (r) {
        if (needsSecretCheck(r)) {
          // still gated after a check: a reference did not resolve, so its value cannot be masked.
          // The body is the gate sentence, then one line per reason.
          return r.text().then(function (text) {
            var detail = text.split("\n").slice(1).join(" ").trim();
            var note = detail;
            if (!note && afterCheck) note = "The check ran, but a 1Password reference did not resolve (locked or missing). Unlock 1Password, then check again.";
            setLogGate({ project: project, service: service, opener: opener, note: note });
            return null;
          });
        }
        setLogGate(null);
        return r.text().then(function (text) { body.textContent = text || "(no output)"; });
      })
      .catch(function (err) { body.textContent = "error: " + err.message; });
  }

  function checkForLogs() {
    var g = logGate;
    if (!g) return;
    var inst = instanceOf(g.project);
    var b = document.getElementById("logs-gate-check");
    b.disabled = true;
    b.textContent = "Checking\u2026";
    log("secrets: checking for the logs of " + g.project);
    postSecretCheck(inst ? inst.repo || inst.root : "").then(function (res) {
      if (logGate !== g) return; // the drawer moved on
      if (!res.ok) {
        g.note = "The check did not run: " + res.message + " Run stackfork secret check in a terminal instead.";
        setLogGate(g);
        return;
      }
      setLogGate(null);
      showLogs(g.project, g.service, g.opener, true);
    });
  }

  // Run log source of the LogDrawer (design.md D14): the title reads
  // project / run N / step, the step buttons list the run's steps with their
  // chips, and Follow keeps the log at its end while the run is running.
  // Without a step the failed one opens, else the last step that has a log.
  var runLog = null; // {project, runId, step, run, timer}

  function stopRunFollow() {
    if (runLog && runLog.timer) clearTimeout(runLog.timer);
    runLog = null;
  }

  function pickStep(run, step) {
    if (step) return step;
    var withLog = (run.steps || []).filter(function (s) { return s.log; });
    var failed = withLog.filter(function (s) { return s.state === "failed"; })[0];
    return (failed || withLog[withLog.length - 1] || (run.steps || [])[0] || {}).id || "";
  }

  function stepsHtml(run, current) {
    return (run.steps || []).map(function (s) {
      var c = runChip(s.state === "failed" && s.reason === "interrupted" ? "interrupted" : s.state, s.reason);
      return '<button type="button" class="btn btn-ghost logs-step" data-step="' + escapeHtml(s.id) + '" data-key="logs/step/' + escapeHtml(s.id) +
        '" aria-pressed="' + (s.id === current) + '">' + chipHtml(c) + '<span class="mono">' + escapeHtml(s.id) + "</span></button>";
    }).join("");
  }

  function openRunLog(project, runId, step, opener) {
    openDrawer(branchName(project) + " / run " + runId + (step ? " / " + step : ""), project, "Reading\u2026", opener);
    var st = runLog = { project: project, runId: runId, step: step || "", run: null, timer: null };
    document.getElementById("logs-run").hidden = false;
    document.getElementById("logs-steps").innerHTML = "";
    loadRunLog(st);
  }

  function loadRunLog(st) {
    var mine = st.seq = (st.seq || 0) + 1; // a newer load (step click) retires this one
    var body = document.getElementById("logs-body");
    var q = "project=" + encodeURIComponent(st.project) + "&id=" + st.runId;
    fetch("/api/runs?" + q, { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("run " + st.runId + " is gone"); return r.json(); })
      .then(function (run) {
        if (runLog !== st || mine !== st.seq) return;
        st.run = run;
        st.step = pickStep(run, st.step);
        document.getElementById("logs-title").textContent = branchName(st.project) + " / run " + st.runId + (st.step ? " / " + st.step : "");
        var steps = document.getElementById("logs-steps");
        var html = stepsHtml(run, st.step);
        if (steps.dataset.html !== html) {
          var hadFocus = steps.contains(document.activeElement) ? document.activeElement.dataset.key : "";
          steps.dataset.html = html;
          steps.innerHTML = html;
          if (hadFocus) { var again = keyedIn("#logs-steps", hadFocus); if (again) again.focus({ preventScroll: true }); }
        }
        var running = run.outcome === "running";
        var follow = document.getElementById("logs-follow");
        document.getElementById("logs-follow-label").hidden = !running;
        var cur = (run.steps || []).filter(function (s) { return s.id === st.step; })[0];
        if (!cur || !cur.log) {
          body.textContent = !cur ? "(this run has no steps)" : cur.state === "skipped" ? "(skipped" + (cur.reason ? ": " + cur.reason : "") + ")" : cur.state === "pending" ? "(not started)" : "(no output)";
          return;
        }
        return fetch("/api/runs/log?" + q + "&step=" + encodeURIComponent(st.step), { credentials: "same-origin" })
          .then(function (r) { if (!r.ok) throw new Error("no log for " + st.step); return r.text(); })
          .then(function (text) {
            if (runLog !== st || mine !== st.seq) return;
            text = text || "(no output)";
            if (body.textContent !== text) {
              body.textContent = text;
              if (running && follow.checked) body.scrollTop = body.scrollHeight;
            }
          });
      })
      .catch(function (err) { if (runLog === st && mine === st.seq) body.textContent = "error: " + err.message; })
      .then(function () {
        if (runLog !== st || mine !== st.seq) return;
        if (st.run && st.run.outcome === "running") st.timer = setTimeout(function () { loadRunLog(st); }, 1500);
      });
  }

  function wireControls() {
    var $ = function (id) { return document.getElementById(id); };
    $("filter").addEventListener("input", function (e) { state.find = e.target.value; narrowTree(); });
    $("filter").addEventListener("keydown", function (e) {
      if (e.key !== "Escape" || !e.target.value) return;
      e.preventDefault(); // the first Escape clears, the next one closes what is open
      e.target.value = state.find = "";
      narrowTree();
    });
    $("tree-pills").addEventListener("click", function (e) {
      var pill = e.target.closest(".pill");
      if (!pill) return;
      state.filter = pill.dataset.filter;
      paintPills();
      narrowTree();
    });
    $("tree-clear").addEventListener("click", function () {
      state.filter = "all";
      $("filter").value = state.find = "";
      paintPills();
      narrowTree();
      $("filter").focus();
    });
    document.addEventListener("click", function (e) {
      var sort = e.target.closest("[data-tree-sort]");
      if (sort) { state.sort = sort.dataset.treeSort; remember("stackfork:sort", state.sort); sortTree(); return; }
      var to = e.target.closest("[data-goto]");
      if (to) { closeEngine(false); setView(to.dataset.goto); return; }
      var retry = e.target.closest("[data-docker-retry]");
      if (retry && !isBusy(retry)) {
        setBusy(retry, true);
        poll().then(function () { setBusy(retry, false); });
        return;
      }
      var act = e.target.closest(".banners [data-action], #engine-pop [data-action]");
      if (act) { clickAction(act); return; }
      var resume = e.target.closest("[data-resume]");
      if (resume && !isBusy(resume)) {
        setBusy(resume, true);
        post("/api/config", { op: "set-resume-on-start", value: resume.dataset.resume })
          .then(function (r) { return r.json().then(function (b) { return { ok: r.ok, body: b }; }); })
          .then(function (res) {
            log("resume after a restart: " + (res.ok ? resume.dataset.resume : res.body.message || "refused"), res.ok ? "ok" : "failed");
            if (!res.ok) toast("failed", res.body.message || "refused");
          })
          .catch(function (err) { toast("failed", err.message); })
          .then(function () { setBusy(resume, false); return loadTree(); })
          .catch(function () { /* the next poll shows it */ });
      }
    });
    $("proxy-banner-dismiss").addEventListener("click", function () {
      proxyHintDismissed = (state.inventory && state.inventory.proxy.hint) || "";
      $("proxy-banner").hidden = true;
    });
  }

  // --- Shell: the sidebar, the engine card, Activity, back and forward --------------

  // The sidebar shows its names on a wide page. A person can ask for the other form.
  function sideNamed() {
    var side = document.documentElement.dataset.side;
    return side ? side === "names" : !window.matchMedia("(max-width: 1240px)").matches;
  }
  function paintSide() { document.getElementById("side-toggle").setAttribute("aria-expanded", String(sideNamed())); }

  function openEngine() {
    var card = document.getElementById("engine-card"), pop = document.getElementById("engine-pop");
    pop.hidden = false;
    card.setAttribute("aria-expanded", "true");
    pop.focus();
  }
  function closeEngine(returnFocus) {
    var card = document.getElementById("engine-card"), pop = document.getElementById("engine-pop");
    if (pop.hidden) return false;
    pop.hidden = true;
    card.setAttribute("aria-expanded", "false");
    if (returnFocus) card.focus();
    return true;
  }

  function showActivity(open, returnFocus) {
    var panel = document.getElementById("activity");
    if (panel.hidden === !open) return false;
    panel.hidden = !open;
    ["activity-toggle", "status-last"].forEach(function (id) { document.getElementById(id).setAttribute("aria-expanded", String(open)); });
    if (open) panel.focus();
    else if (returnFocus) document.getElementById("activity-toggle").focus();
    return true;
  }

  function wireShell() {
    var $ = function (id) { return document.getElementById(id); };
    paintSide();
    window.addEventListener("resize", paintSide);
    $("side-toggle").addEventListener("click", function () {
      var side = sideNamed() ? "icons" : "names";
      document.documentElement.dataset.side = side;
      remember("stackfork-side", side);
      paintSide();
    });
    $("nav-back").addEventListener("click", function () { history.back(); });
    $("nav-forward").addEventListener("click", function () { history.forward(); });
    $("engine-card").addEventListener("click", function () { if (!closeEngine(true)) openEngine(); });
    ["activity-toggle", "status-last"].forEach(function (id) {
      $(id).addEventListener("click", function () { showActivity($("activity").hidden, false); });
    });
    $("activity-close").addEventListener("click", function () { showActivity(false, true); });
    $("activity-copy").addEventListener("click", function (e) {
      var text = Array.prototype.map.call($("activity-log").children, function (li) { return li.textContent; }).join("\n");
      copyText(text, "activity", e.currentTarget);
    });
    document.addEventListener("click", function (e) {
      if (!e.target.closest(".engine")) closeEngine(false);
    });
    document.addEventListener("keydown", function (e) {
      if (e.key !== "Escape" || e.defaultPrevented || document.querySelector("dialog[open]")) return;
      if (closeEngine(true) || (document.getElementById("logs-panel").hidden && showActivity(false, true))) e.preventDefault();
    });
    setInterval(paintLastLine, 30000);
  }

  // Disk lists the prune commands with their dry-run counts.
  var cleanupLabels = [
    ["stopped", "Stopped", "Nothing runs in them"],
    ["orphaned", "Branch or checkout is gone", "Left behind by a removed worktree"],
    ["all", "Everything", "Running environments included"]
  ];

  function loadCleanup() {
    var list = document.getElementById("cleanup-list");
    fetch("/api/cleanup", { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("unavailable"); return r.json(); })
      .then(function (data) {
        list.innerHTML = cleanupLabels.map(function (l) {
          var g = data[l[0]], cmd = escapeHtml(g.command), key = "cleanup/" + l[0];
          return '<tr class="prune-row"><td class="prune-target"><span class="prune-name">' + l[1] + '</span><span class="muted">' + l[2] + "</span></td>" +
            '<td class="num prune-count" data-label="Environments">' + g.count + "</td>" +
            '<td class="prune-cmd"><span class="command-row"><code class="mono cmd-text" title="' + cmd + '">' + cmd + "</code>" +
            '<button type="button" class="btn btn-ghost copyable" data-key="' + key + '/copy" data-copy="' + cmd + '" aria-label="Copy ' + cmd + '">Copy</button></span></td>' +
            '<td class="prune-act"><button type="button" class="btn" data-key="' + key + '/run" data-run="' + cmd + '" title="Shows what would go, and asks">Preview</button></td></tr>';
        }).join("");
      })
      .catch(function () { list.innerHTML = '<tr><td colspan="4">Docker is unreachable; run <code>stackfork prune</code> in a terminal.</td></tr>'; });
  }

  // Docker disk: the banner shows from 85% used; the Disk view always
  // shows the gauge. Measured server-side at most every 5 minutes.
  function loadDisk() {
    fetch("/api/disk", { credentials: "same-origin" })
      .then(function (r) { return r.json(); })
      .then(function (d) {
        var banner = document.getElementById("disk-banner");
        banner.hidden = !d.full;
        // attention from 85 %, failed only from 95 %
        banner.className = "notice " + (d.percent >= 95 ? "notice-failed" : "notice-attention");
        document.getElementById("disk-text").textContent = d.percent ? "Docker's disk is " + d.percent + " % full" : "";
        var text = (d.text || "").replace(/^Docker disk:\s*/, "");
        document.getElementById("cleanup-disk").textContent = text || "Not measured yet";
        var meter = document.getElementById("disk-meter");
        var pct = d.percent || 0;
        meter.setAttribute("aria-valuenow", String(pct));
        meter.setAttribute("aria-valuetext", text || "not measured yet");
        meter.dataset.tone = pct >= 95 ? "failed" : pct >= 85 ? "attention" : "ok";
        meter.firstElementChild.style.width = pct + "%";
        var count = document.getElementById("count-disk");
        count.textContent = d.percent ? d.percent + " %" : "";
        count.dataset.tone = d.full ? "attention" : "";
      })
      .catch(function () { /* keep the last state */ });
  }

  function freeSpace(btn) {
    var buttons = document.querySelectorAll(".free-space-btn");
    buttons.forEach(function (b) { b.disabled = true; });
    btn.textContent = "Freeing\u2026";
    runAction("free-space", "").then(function () {
      buttons.forEach(function (b) { b.disabled = false; b.textContent = "Free space"; });
      loadDisk();
    });
  }

  function wireCleanup() {
    document.addEventListener("click", function (e) {
      var btn = e.target.closest(".free-space-btn");
      if (btn && !btn.disabled) freeSpace(btn);
    });
    var panel = document.getElementById("view-disk");
    panel.addEventListener("click", function (e) {
      var copy = e.target.closest(".copyable");
      if (copy) copyText(copy.dataset.copy, copy.textContent.trim(), copy);
    });
  }

  function wireActions() {
    document.getElementById("view-environments").addEventListener("click", function (e) {
      function on(sel) { return e.target.closest(sel); }
      var el;
      if ((el = on("[data-toggle-twig]"))) {
        var twig = el.closest(".twig"), open = twig.dataset.open !== "1";
        setTwigOpen(twig, open);
        remember("stackfork:open:" + twig.dataset.project, open ? "1" : null);
        return;
      }
      if ((el = on("[data-toggle-fold]"))) {
        var tree = el.closest(".tree"), unfold = el.closest(".fold").dataset.open !== "1";
        setFoldOpen(tree, unfold);
        remember("stackfork:fold:" + tree.dataset.repo, unfold ? "1" : null);
        narrowTree();
        return;
      }
      if ((el = on("[data-toggle-service]"))) {
        openServices[el.dataset.key] = el.getAttribute("aria-expanded") !== "true";
        setServiceOpen(el, openServices[el.dataset.key]);
        return;
      }
      if ((el = on("[data-project-action]"))) { showInRepos(el.dataset.repo, el.dataset.projectAction === "start"); return; }
      if ((el = on("[data-dismiss-run]"))) { dismissRun(el.dataset.project, Number(el.dataset.dismissRun)); el.closest(".notice").remove(); return; }
      if ((el = on("[data-run-log]"))) { openRunLog(el.dataset.project, Number(el.dataset.runId), el.dataset.step, el); return; }
      if ((el = on("button[data-repo-action]"))) { if (!el.disabled) runRepoAction(el); return; }
      if ((el = on("button[data-action]"))) { clickAction(el); return; }
      if ((el = on(".logs-button"))) { showLogs(el.dataset.project, el.dataset.service, el); return; }
      if ((el = on("[data-copy]"))) copyFrom(el);
    });
  }

  // copyFrom copies what a control carries. Anything with the placeholder goes
  // through /api/copy for the real value (design.md D3b), which is never logged
  // or shown, only written to the clipboard.
  function copyFrom(el) {
    var d = el.dataset, label = el.getAttribute("aria-label") || (el.querySelector(".menu-label") || el).textContent.trim();
    if (!d.copyKind || d.copy.indexOf("<password>") === -1) { copyText(d.copy, label, el); return; }
    fetchCopyValue(d.copyKind, d.copyProject, d.copyService)
      .then(function (value) { copyText(value, label, el); })
      .catch(function (err) { log("copy failed: " + err.message, "failed"); toast("failed", "The value could not be copied."); });
  }

  // --- OverflowMenu (DESIGN.md Components) ------------------------------
  // Any button[aria-haspopup="menu"] opens the role="menu" that follows it
  // (or the one named by aria-controls). Wired once, on document, so every row
  // has it however often its HTML is replaced.

  function menuOf(trigger) {
    var id = trigger.getAttribute("aria-controls");
    return (id && document.getElementById(id)) || trigger.nextElementSibling;
  }

  function menuItems(menu) {
    return Array.prototype.filter.call(menu.querySelectorAll('[role^="menuitem"]'), function (el) {
      return !el.disabled && el.getClientRects().length > 0; // an item for a phone is display:none on a wide page
    });
  }

  function openMenu(trigger, focusFirst) {
    closeMenus(false, trigger);
    var menu = menuOf(trigger);
    if (!menu) return;
    menu.hidden = false;
    trigger.setAttribute("aria-expanded", "true");
    placeMenu(trigger, menu);
    if (focusFirst !== false) {
      var first = menuItems(menu)[0];
      if (first) first.focus({ preventScroll: true });
    }
  }

  // placeMenu puts an open menu under its button, or above it when there is more
  // room, and always inside the window. A longer one scrolls.
  function placeMenu(trigger, menu) {
    var t = trigger.getBoundingClientRect(), gap = 4, edge = 12;
    menu.style.maxHeight = "";
    var w = menu.offsetWidth, h = menu.scrollHeight + 2;
    var below = window.innerHeight - t.bottom - gap - edge, above = t.top - gap - edge;
    var up = h > below && above > below;
    var left = menu.classList.contains("menu-left") ? t.left : t.right - w;
    menu.classList.toggle("menu-up", up);
    menu.style.maxHeight = Math.max(120, up ? above : below) + "px";
    menu.style.left = Math.max(edge, Math.min(left, window.innerWidth - w - edge)) + "px";
    menu.style.top = up ? "auto" : t.bottom + gap + "px";
    menu.style.bottom = up ? window.innerHeight - t.top + gap + "px" : "auto";
  }

  function closeMenus(returnFocus, except) {
    document.querySelectorAll('[aria-haspopup="menu"][aria-expanded="true"]').forEach(function (t) {
      if (t === except) return;
      var m = menuOf(t);
      if (m) m.hidden = true;
      t.setAttribute("aria-expanded", "false");
      if (returnFocus) t.focus();
    });
  }

  function wireMenus() {
    document.addEventListener("click", function (e) {
      var trigger = e.target.closest('[aria-haspopup="menu"]');
      if (trigger) {
        if (trigger.getAttribute("aria-expanded") === "true") closeMenus(true);
        else openMenu(trigger);
        return;
      }
      var item = e.target.closest('[role="menu"] [role^="menuitem"]');
      // A copy item stays open so its "Copied" feedback can be read.
      if (item) { if (!item.hasAttribute("data-copy")) closeMenus(true); return; }
      if (!e.target.closest('[role="menu"]')) closeMenus(false);
    });
    document.addEventListener("keydown", function (e) {
      var open = document.querySelector('[aria-haspopup="menu"][aria-expanded="true"]');
      var onTrigger = e.target.closest && e.target.closest('[aria-haspopup="menu"]');
      if (!open) {
        if (onTrigger && e.key === "ArrowDown") { e.preventDefault(); openMenu(onTrigger); }
        return;
      }
      if (e.key === "Escape") { e.preventDefault(); closeMenus(true); return; }
      if (e.key === "Tab") { closeMenus(false); return; }
      var items = menuItems(menuOf(open));
      var i = items.indexOf(document.activeElement);
      var to = { ArrowDown: i + 1, ArrowUp: i < 0 ? items.length - 1 : i - 1, Home: 0, End: items.length - 1 }[e.key];
      if (to === undefined || !items.length) return;
      e.preventDefault();
      items[(to + items.length) % items.length].focus();
    });
    // a fixed menu does not follow its button
    document.addEventListener("scroll", function (e) { if (e.target.id === "content" || e.target === document) closeMenus(false); }, true);
    window.addEventListener("resize", function () { closeMenus(false); });
  }

  function wireLogsPanel() {
    document.getElementById("logs-close").addEventListener("click", closeDrawer);
    document.getElementById("logs-gate-check").addEventListener("click", checkForLogs);
    document.getElementById("logs-steps").addEventListener("click", function (e) {
      var b = e.target.closest(".logs-step");
      if (!b || !runLog) return;
      if (runLog.timer) clearTimeout(runLog.timer);
      runLog.step = b.dataset.step;
      loadRunLog(runLog);
    });
    document.addEventListener("keydown", function (e) {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      if (document.querySelector('[aria-haspopup="menu"][aria-expanded="true"]') || document.querySelector("dialog[open]")) return;
      if (closeDrawer()) e.preventDefault();
    });
  }

  // --- Repos tab and Settings (add-repo-browser) ---------------------------
  // The tab's HTML is rendered by the server (html/template escapes every
  // repo and branch name); this code only swaps it in, filters it, and posts
  // the actions. Branch and path values travel in data-* attributes.

  var reposState = { tab: "environments", filter: "", readyOnly: false, autoShownSettings: false, errors: {}, open: {}, sort: "activity", group: false,
    runs: {}, starts: {}, secrets: {} };

  // copyText writes to the clipboard and says so on the clicked element
  // itself (a button shows "Copied", anything else flashes), since the
  // activity log is not visible on every tab.
  function copyText(text, label, el) {
    var done = function (ok) {
      log(ok ? label.replace(/^Copy /, "Copied ") : "copy failed: " + label, ok ? "ok" : "failed");
      if (!el) return;
      var word = el.classList.contains("menu-item") && el.querySelector(".menu-label");
      if (word) {
        if (!el.dataset.label) el.dataset.label = word.textContent;
        word.textContent = ok ? "Copied \u2713" : "Copy failed";
        clearTimeout(el._copyTimer);
        el._copyTimer = setTimeout(function () { word.textContent = el.dataset.label; }, 1500);
      } else if (el.tagName === "BUTTON" && !el.classList.contains("copyable") && !el.querySelector(".i")) {
        if (!el.dataset.label) el.dataset.label = el.textContent;
        el.textContent = ok ? (el.id === "learn-copy" ? "Copied \u2713 paste it into your agent" : "Copied \u2713") : "Copy failed";
        clearTimeout(el._copyTimer);
        el._copyTimer = setTimeout(function () { el.textContent = el.dataset.label; }, 2500);
      } else {
        el.classList.add(ok ? "just-copied" : "copy-failed");
        setTimeout(function () { el.classList.remove("just-copied", "copy-failed"); }, 1200);
      }
    };
    // Fallbacks when the async clipboard is refused (no permission, not
    // focused): the legacy copy command, then a dialog with the text selected.
    var fallback = function () {
      var ta = document.createElement("textarea");
      ta.value = text; ta.setAttribute("readonly", ""); ta.style.position = "fixed"; ta.style.opacity = "0";
      document.body.appendChild(ta); ta.select();
      var ok = false;
      try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
      document.body.removeChild(ta);
      if (!ok) window.prompt("Copy this (Cmd+C), then paste it into your agent:", text);
      done(ok);
    };
    if (!navigator.clipboard) { fallback(); return; }
    navigator.clipboard.writeText(text).then(function () { done(true); }, fallback);
  }

  // Views, switched by the sidebar and mirrored in the URL hash (#repos, ...).
  var views = ["environments", "repos", "disk", "settings", "project"];
  var viewTitles = { environments: "Environments", repos: "Repositories", disk: "Disk", settings: "Settings", project: "Repositories" };
  var oldViews = { instances: "environments", cleanup: "disk" }; // links from before the views had these names

  // #project/NAME?... is the Project page (project.js reads the rest of the hash).
  function viewFromHash() {
    var h = location.hash.replace(/^#/, "");
    if (/^project\/./.test(h)) return "project";
    h = oldViews[h] || h;
    return views.indexOf(h) >= 0 ? h : "environments";
  }

  // followHash shows what the address names. #environment/PROJECT is a link to one
  // branch in the list, which the menu of the Mac opens. It keeps its place in the
  // history.
  function followHash(first) {
    var link = /^#environment\/(.+)$/.exec(location.hash);
    setView(viewFromHash(), first === true);
    if (!link) return;
    try { showBranch(decodeURIComponent(link[1])); } catch (e) { /* the address is not a name */ }
  }

  // setView shows a view. Each one is a step in the history, so Back and Forward
  // walk through them; the first one of the page is not.
  function setView(view, first) {
    if (views.indexOf(view) < 0) view = "environments";
    reposState.tab = view;
    wanted = null;
    closeMenus(false);
    if (view !== "project" && (viewFromHash() !== view || !location.hash)) {
      try { history[first ? "replaceState" : "pushState"](null, "", "#" + view); } catch (e) { /* ignore */ }
    }
    document.querySelectorAll(".side-item").forEach(function (b) {
      var on = b.dataset.view === (view === "project" ? "repos" : view); // the page is a child of Repositories
      if (on) b.setAttribute("aria-current", "page"); else b.removeAttribute("aria-current");
      b.tabIndex = on ? 0 : -1;
    });
    views.forEach(function (v) { document.getElementById("view-" + v).hidden = v !== view; });
    document.querySelectorAll(".page-tools").forEach(function (t) { t.hidden = t.dataset.for !== view; });
    document.getElementById("view-title").textContent = viewTitles[view];
    document.getElementById("topbar-title").textContent = viewTitles[view];
    document.getElementById("content").scrollTop = 0;
    if (window.navigation) { // not every browser says if there is a way back
      document.getElementById("nav-back").disabled = !window.navigation.canGoBack;
      document.getElementById("nav-forward").disabled = !window.navigation.canGoForward;
    }
    if (view === "repos") loadRepos();
    if (view === "disk") { loadCleanup(); loadDisk(); }
    if (view === "settings") loadSettings();
    if (window.sfProject) { if (view === "project") window.sfProject.enter(); else window.sfProject.leave(); }
  }

  function applyRepoFilters() {
    var needle = reposState.filter.toLowerCase();
    document.querySelectorAll("#repos-list .repo").forEach(function (el) {
      var hide = (needle && el.dataset.search.indexOf(needle) === -1) || (reposState.readyOnly && el.dataset.ready !== "1");
      el.hidden = !!hide;
    });
    document.querySelectorAll("#repos-list .repo-group-title").forEach(function (g) {
      var n = g.nextElementSibling, any = false;
      while (n && n.classList.contains("repo")) { if (!n.hidden) any = true; n = n.nextElementSibling; }
      g.hidden = !any;
    });
  }

  // Sort menu: Activity (the server's order: running first, then recent),
  // Name or Folder, optionally grouped by folder. Done on the rows already
  // in the page; the server's data-rank is the Activity order.
  function applyRepoView() {
    var rows = document.getElementById("repo-rows");
    if (!rows) return;
    rows.querySelectorAll(".repo-group-title").forEach(function (g) { g.remove(); });
    var items = Array.prototype.slice.call(rows.querySelectorAll(".repo"));
    var by = reposState.sort, group = reposState.group || by === "folder";
    function str(a, b) { return a < b ? -1 : a > b ? 1 : 0; }
    var want = items.slice().sort(function (x, y) {
      var c = 0;
      if (group) c = str(x.dataset.folder.toLowerCase(), y.dataset.folder.toLowerCase());
      if (!c && by === "activity") c = x.dataset.rank - y.dataset.rank;
      if (!c) c = str(x.dataset.name.toLowerCase(), y.dataset.name.toLowerCase()) || x.dataset.rank - y.dataset.rank;
      return c;
    });
    var same = want.every(function (el, i) { return el === items[i]; });
    if (!same) want.forEach(function (el) { rows.appendChild(el); });
    if (reposState.group) {
      var last = null;
      want.forEach(function (el) {
        if (el.dataset.folder === last) return;
        last = el.dataset.folder;
        var h = document.createElement("h3");
        h.className = "repo-group-title micro";
        h.textContent = last || "Scan root";
        rows.insertBefore(h, el);
      });
    }
  }

  // The project menu's way into Repos: switch view, find the repo row once
  // the fragment is there (it loads asynchronously) and open its panel.
  function showInRepos(path, start) {
    setView("repos");
    var tries = 0;
    (function find() {
      var row = keyedIn("#repos-list", path);
      if (row) {
        if (start) {
          setRepoOpen(row, true);
          var first = row.querySelector('.repo-panel [data-repo-action="start"]');
          if (first) { first.scrollIntoView({ block: "nearest" }); first.focus({ preventScroll: true }); return; }
        }
        row.scrollIntoView({ block: "center" });
        var t = row.querySelector(".repo-toggle");
        if (t) t.focus({ preventScroll: true });
        return;
      }
      if (++tries < 15) setTimeout(find, 200);
      else toast("failed", "This repository is not in the list. Check the scan folders in Settings.");
    })();
  }

  // wanted is a branch that the list did not have when a link asked for it: the
  // page still loads, or the branch is new. The request numbered from can bring
  // it. An older answer, still on its way, says nothing about it.
  var wanted = null;

  // showBranch opens Environments at one branch, whatever hides it there.
  function showBranch(project, again) {
    setView("environments");
    var twig = Array.prototype.filter.call(document.querySelectorAll("#tree-list .twig"), function (t) { return t.dataset.project === project; })[0];
    if (!twig && again) toast("failed", "This branch is not in the list any more.");
    else if (!twig) { wanted = { project: project, from: asked + 1 }; poll(); }
    if (!twig) return;
    if (twig.hidden) document.getElementById("tree-clear").click();
    if (twig.closest(".fold-body")) { setFoldOpen(twig.closest(".tree"), true); remember("stackfork:fold:" + twig.closest(".tree").dataset.repo, "1"); narrowTree(); }
    setTwigOpen(twig, true);
    remember("stackfork:open:" + project, "1");
    twig.scrollIntoView({ block: "center" });
    var name = twig.querySelector("[data-toggle-twig]");
    if (name) name.focus({ preventScroll: true });
  }

  function setRepoOpen(repo, open) {
    repo.dataset.open = open ? "1" : "0";
    repo.querySelector(".repo-panel").hidden = !open;
    repo.querySelector(".repo-toggle").setAttribute("aria-expanded", String(open));
    if (open) reposState.open[repo.dataset.key] = true; else delete reposState.open[repo.dataset.key];
  }

  // lastRepos is the fragment last written. A poll that brings the same HTML
  // changes nothing; one that differs remembers the focused element, the
  // open menu and the scroll position, writes, and puts them back.
  var lastRepos = null;

  function loadRepos() {
    return fetch("/fragments/repos", { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("status " + r.status); return r.text(); })
      .then(function (html) {
        var list = document.getElementById("repos-list");
        var meta = document.getElementById("repos-meta");
        if (html !== lastRepos) {
          lastRepos = html;
          var active = document.activeElement;
          var focusKey = active && active.closest && active.closest("#repos-list") && active.dataset ? active.dataset.key : "";
          var menu = document.querySelector('#repos-list [aria-haspopup="menu"][aria-expanded="true"]');
          var menuKey = menu ? menu.dataset.key : "";
          var content = document.getElementById("content"), top = content ? content.scrollTop : 0;
          list.innerHTML = html;
          list.querySelectorAll(".repo").forEach(function (d) { if (reposState.open[d.dataset.key]) setRepoOpen(d, true); });
          applyRepoView();
          applyRepoFilters();
          paintRuns(); // the live run and the Starts in flight survive every render
          paintStarts();
          paintSecrets();
          paintLive();
          if (menuKey) { var tr = keyedIn("#repos-list", menuKey); if (tr) openMenu(tr, false); }
          if (focusKey) {
            var again = keyedIn("#repos-list", focusKey);
            if (again && again !== document.activeElement) again.focus({ preventScroll: true });
          }
          if (content && content.scrollTop !== top) content.scrollTop = top;
          meta = document.getElementById("repos-meta");
        }
        renderRepoErrors(); // errors change without the fragment changing (failed/dismissed action)
        document.getElementById("count-repos").textContent = list.querySelectorAll(".repo").length || "";
        var scanning = meta && meta.dataset.scanning === "true";
        var n = meta ? Number(meta.dataset.count) : 0;
        document.getElementById("scan-state").textContent = scanning ? "Scanning folders…" : "";
        if (meta && meta.dataset.configured === "false" && !reposState.autoShownSettings) {
          reposState.autoShownSettings = true;
          setView("settings");
        }
      })
      .catch(function () { /* keep what is shown */ });
  }

  function loadSettings(keepFocus) {
    fetch("/fragments/settings", { credentials: "same-origin" })
      .then(function (r) { return r.text(); })
      .then(function (html) {
        var body = document.getElementById("settings-body");
        var hadFocus = body.contains(document.activeElement);
        body.innerHTML = html;
        // the form was replaced: put focus on the field to add the next folder
        if (hadFocus && !keepFocus) { var f = body.querySelector('form[data-config-op="add-root"] input'); if (f) f.focus(); }
      });
  }

  function postConfig(op, value) {
    var err = document.getElementById("settings-error");
    err.textContent = "";
    return post("/api/config", { op: op, value: value })
      .then(function (r) { return r.json().then(function (b) { return { ok: r.ok, body: b }; }); })
      .then(function (res) {
        if (!res.ok) { err.textContent = res.body.message || "refused"; return; }
        log("settings: " + res.body.message);
        loadSettings();
        setTimeout(loadRepos, 600);
      })
      .catch(function (e) { err.textContent = e.message; });
  }

  // --- Secrets table (design D14) ---------------------------------------------
  // Names, references and statuses only: the server never sends a value and
  // the page has no field for one. Set value... opens a native dialog on this
  // Mac; the page only learns whether it stored. reposState.secrets holds the
  // Check and Set value calls in flight by the button's data-key, and
  // paintSecrets puts their busy state back on the new button after a render.

  function postSecretCheck(repo) {
    return post("/api/secrets/check", { repo: repo })
      .then(function (r) { return r.json().then(function (b) { return { ok: r.ok, body: b }; }, function () { return { ok: r.ok, body: {} }; }); })
      .then(function (res) {
        if (!res.ok) return { ok: false, message: (res.body && res.body.message) || "refused" };
        return { ok: true, rows: res.body.secrets || [] };
      })
      .catch(function (e) { return { ok: false, message: e.message }; });
  }

  function paintSecrets() {
    Object.keys(reposState.secrets).forEach(function (key) {
      var b = keyedIn("#repos-list", key);
      if (!b) return;
      b.setAttribute("aria-disabled", "true"); // not disabled: a disabled button loses the focus a render would restore
      var want = reposState.secrets[key];
      if (!b.classList.contains("menu-item") && b.textContent !== want) b.textContent = want;
    });
  }

  function finishSecretCall(key, label) {
    delete reposState.secrets[key];
    var b = keyedIn("#repos-list", key);
    if (b) { b.removeAttribute("aria-disabled"); if (!b.classList.contains("menu-item")) b.textContent = label; }
    lastRepos = null;
    loadRepos();
  }

  function checkSecrets(btn) {
    var key = btn.dataset.key, repo = btn.dataset.repo, name = repo.split("/").pop();
    if (reposState.secrets[key]) return;
    reposState.secrets[key] = "Checking\u2026";
    paintSecrets();
    log("secrets: checking " + name);
    postSecretCheck(repo).then(function (res) {
      if (!res.ok) { log("secrets: " + name + ": " + res.message, "failed"); toast("failed", name + ": " + res.message); }
      else {
        var bad = res.rows.filter(function (r) { return r.status !== "resolves" && r.status !== "shell only"; }).length;
        var msg = bad ? name + ": " + bad + " of " + plural(res.rows.length, "secret") + " need attention" : name + ": " + (res.rows.length === 1 ? "the secret resolves" : "all " + res.rows.length + " secrets resolve");
        log("secrets: " + msg, bad ? "attention" : "ok");
        toast(bad ? "attention" : "ok", msg);
      }
      finishSecretCall(key, "Check");
    });
  }

  function setSecretValue(btn) {
    var key = btn.dataset.key, name = btn.dataset.name, repo = btn.dataset.repo;
    if (reposState.secrets[key]) return;
    reposState.secrets[key] = "Set value\u2026";
    btn.setAttribute("aria-disabled", "true");
    paintSecrets();
    log("secrets: waiting for the dialog for " + name + " on this Mac");
    post("/api/secrets/set", { repo: repo, name: name })
      .then(function (r) { return r.json().then(function (b) { return b; }, function () { return { message: "status " + r.status }; }); })
      .then(function (b) {
        log("secrets: " + name + ": " + b.message, b.ok ? "ok" : "failed");
        toast(b.ok ? "ok" : "failed", name + ": " + b.message);
      })
      .catch(function (e) { log("secrets: " + name + ": " + e.message, "failed"); toast("failed", name + ": " + e.message); })
      .then(function () { finishSecretCall(key, "Set value\u2026"); loadSettings(true); });
  }


  // --- Add secret and Unmap dialogs ---------------------------------------------
  // The page sends a name, a reference and a scope, never a value. The server
  // applies the rules (name, reference, folder) and a refusal shows inline. A
  // keychain: item with no value offers Set value..., the same native dialog
  // as a row's.
  var sd = { opener: null, repo: "", path: "", name: "" };

  function parentDir(p) { return p.replace(/[\\/][^\\/]*$/, "") || p; }

  function sdScope() { return document.getElementById("sd-form").elements.scope.value; }

  function sdShowFolder() { document.getElementById("sd-folder-field").hidden = sdScope() !== "folder"; }

  function openAddSecret(btn) {
    var repo = btn.dataset.repo || "", $ = function (id) { return document.getElementById(id); };
    sd.opener = openerOf(btn);
    sd.repo = repo;
    $("sd-form").reset();
    $("sd-error").textContent = "";
    $("sd-fields").hidden = false;
    $("sd-next").hidden = true;
    $("sd-set").hidden = true;
    $("sd-save").hidden = false;
    $("sd-save").disabled = false;
    $("sd-cancel").textContent = "Cancel";
    $("sd-repo-opt").hidden = !repo;
    $("sd-repo-label").textContent = repo ? "This repository (" + btn.dataset.name + ")" : "This repository";
    $("sd-form").elements.scope.value = repo ? "repo" : "folder";
    $("sd-folder").value = repo ? parentDir(repo) : "";
    sdShowFolder();
    $("secret-dialog").showModal();
    $("sd-name").focus();
  }

  function sdRefresh(msg) {
    toast("ok", msg);
    log("secrets: " + msg, "ok");
    lastRepos = null;
    loadRepos();
    loadSettings(true);
  }

  function saveSecret() {
    var $ = function (id) { return document.getElementById(id); };
    var f = $("sd-form").elements, err = $("sd-error"), save = $("sd-save"), scope = sdScope();
    var body = { scope: scope, path: scope === "repo" ? sd.repo : f.folder.value.trim(), name: f.name.value.trim(), reference: f.reference.value.trim() };
    err.textContent = "";
    save.disabled = true;
    post("/api/secrets/map", body)
      .then(function (r) { return r.json().then(function (b) { return { ok: r.ok, body: b }; }, function () { return { ok: false, body: { message: "status " + r.status } }; }); })
      .then(function (res) {
        if (!res.ok) { err.textContent = res.body.message || "refused"; save.disabled = false; return; }
        sd.path = res.body.path; sd.name = res.body.name;
        sdRefresh("mapped " + sd.name);
        if (res.body.missing && res.body.can_set) {
          $("sd-fields").hidden = true;
          save.hidden = true;
          $("sd-set").hidden = false;
          $("sd-set").disabled = false;
          $("sd-next").hidden = false;
          $("sd-next-text").textContent = body.reference.replace(/^keychain:/, "") + " has no value in the keychain yet. Set it now? A dialog on this Mac asks for it; the value does not pass through this page.";
          $("sd-cancel").textContent = "Not now";
          $("sd-set").focus();
        } else $("secret-dialog").close();
      })
      .catch(function (e) { err.textContent = e.message; save.disabled = false; });
  }

  function setNewSecretValue() {
    var set = document.getElementById("sd-set"), text = document.getElementById("sd-next-text");
    set.disabled = true;
    text.textContent = "Waiting for the dialog on this Mac…";
    post("/api/secrets/set", { repo: sd.path, name: sd.name })
      .then(function (r) { return r.json().then(function (b) { return b; }, function () { return { message: "status " + r.status }; }); })
      .then(function (b) {
        log("secrets: " + sd.name + ": " + b.message, b.ok ? "ok" : "failed");
        toast(b.ok ? "ok" : "failed", sd.name + ": " + b.message);
        if (b.ok) { document.getElementById("secret-dialog").close(); lastRepos = null; loadRepos(); loadSettings(true); }
        else { text.textContent = b.message; set.disabled = false; }
      })
      .catch(function (e) { text.textContent = e.message; set.disabled = false; });
  }

  var ud = { opener: null, path: "", name: "" };

  function openUnmap(btn) {
    ud.opener = openerOf(btn); ud.path = btn.dataset.path; ud.name = btn.dataset.name;
    document.getElementById("ud-title").textContent = "Unmap " + ud.name + "?";
    document.getElementById("ud-text").textContent = "Removes the mapping of " + ud.name + " for " + btn.dataset.scope + " from this machine. The value stays in the keychain or 1Password.";
    document.getElementById("ud-confirm").disabled = false;
    document.getElementById("unmap-dialog").showModal();
    document.getElementById("ud-cancel").focus();
  }

  function wireSecretDialogs() {
    var dlg = document.getElementById("secret-dialog"), und = document.getElementById("unmap-dialog");
    document.addEventListener("click", function (e) {
      var add = e.target.closest("[data-secret-add]");
      if (add) { openAddSecret(add); return; }
      var un = e.target.closest("[data-secret-unmap]");
      if (un) { openUnmap(un); return; }
      var set = e.target.closest("#view-settings [data-secret-set]");
      if (set) setSecretValue(set);
    });
    document.getElementById("sd-close").addEventListener("click", function () { dlg.close(); });
    document.getElementById("sd-cancel").addEventListener("click", function () { dlg.close(); });
    document.getElementById("sd-set").addEventListener("click", setNewSecretValue);
    document.getElementById("sd-form").addEventListener("submit", function (e) { e.preventDefault(); saveSecret(); });
    document.getElementById("sd-form").addEventListener("change", function (e) { if (e.target.name === "scope") sdShowFolder(); });
    dlg.addEventListener("close", function () { focusBack(sd.opener); sd.opener = null; });
    document.getElementById("ud-cancel").addEventListener("click", function () { und.close(); });
    und.addEventListener("close", function () { focusBack(ud.opener); ud.opener = null; });
    document.getElementById("ud-confirm").addEventListener("click", function () {
      this.disabled = true;
      post("/api/secrets/unmap", { path: ud.path, name: ud.name })
        .then(function (r) { return r.json().then(function (b) { return { ok: r.ok, body: b }; }, function () { return { ok: false, body: { message: "status " + r.status } }; }); })
        .then(function (res) {
          log("secrets: " + (res.body.message || "refused"), res.ok ? "ok" : "failed");
          toast(res.ok ? "ok" : "failed", res.body.message || "refused");
          und.close();
          lastRepos = null; loadRepos(); loadSettings(true);
        })
        .catch(function (e) { toast("failed", e.message); und.close(); });
    });
  }

  // --- Environment panel (add-env-overrides D7) ----------------------------
  // A dialog per service, outside the tree, so a poll's re-render cannot
  // wipe an edit in progress. GET /api/env never carries a masked value.

  var FLAG_NAME = /^(ENABLE_|FEATURE_|VITE_ENABLE_)|_ENABLED$/;
  // mirrors redact.SecretLikeName; names of the instance's vault secrets are
  // refused by the server.
  var SECRET_NAME = /^(TOKEN|SECRET|PASSWORD)$|_(TOKEN|SECRET|PASSWORD|PASSWD|KEY|CREDENTIALS)$/i;

  // A name like ENABLE_* with a boolean-looking value, or any true/false value.
  function isFlagLike(name, value) {
    if (value === null || value === undefined) return false;
    if (value === "true" || value === "false") return true;
    return FLAG_NAME.test(name) && (value === "" || value === "1" || value === "0");
  }

  // The toggle writes the vocabulary the app already uses (true/false, 1/0).
  function flagNext(v) { return v === "true" ? "false" : v === "false" ? "true" : v === "1" ? "0" : v === "0" ? "1" : "true"; }

  function envRowsOf(svc) {
    return (svc.vars || []).map(function (v) {
      return { name: v.name, value: v.value, masked: !!v.masked, origin: v.origin, has_default: !!v.has_default, def: v.default === undefined ? null : v.default,
        orig: { origin: v.origin, value: v.value }, gone: false, reset: false };
    });
  }

  var MASK = '<span class="env-masked mono" title="Hidden: this page never receives the value">••••</span>';

  // A value as text: bullets for a hidden one (the page never has it), (empty), or the escaped value with its full text in a tooltip.
  function envShown(v, hidden) {
    if (hidden) return MASK;
    if (v === "") return '<span class="muted">(empty)</span>';
    return '<span class="mono" title="' + escapeHtml(v) + '">' + escapeHtml(v) + "</span>";
  }

  function envProjectHtml(r) {
    if (!r.has_default) return '<span class="muted">not in project</span>';
    return envShown(r.def, r.def === null);
  }

  // Only the rows whose value is an override are editable; the rest are read-only context.
  function envRowHtml(r, i, svc) {
    if (r.gone) return "";
    var n = escapeHtml(r.name);
    if (r.origin !== "override") {
      return '<li class="env-row env-row-ro" data-i="' + i + '" data-origin="' + escapeHtml(r.origin) + '"><span class="env-name mono">' + n + "</span>" +
        '<span class="env-proj">' + envShown(r.value, r.masked) + '</span><span class="env-from muted">' + escapeHtml(r.origin) + "</span></li>";
    }
    var control, note = "";
    if (r.reset) {
      control = '<s class="env-struck">' + envShown(r.value, r.masked) + "</s>";
      note = '<span class="env-note env-pending-note">' + (r.has_default ? "will reset on save" : "will be removed on save") + "</span>";
    } else if (r.masked) {
      control = MASK;
    } else if (isFlagLike(r.name, r.value)) {
      var on = r.value === "true" || r.value === "1";
      control = '<input type="checkbox" role="switch" class="env-switch" data-env-toggle="' + i + '" aria-label="' + n + '"' + (on ? " checked" : "") + '><span class="env-bool mono" aria-hidden="true">' + (on ? "true" : "false") + "</span>";
    } else {
      control = '<textarea class="env-value mono" rows="1" data-env-value="' + i + '" title="' + escapeHtml(r.value) + '" aria-label="Value of ' + n + '" spellcheck="false" autocapitalize="off" autocomplete="off" wrap="soft">' + escapeHtml(r.value) + "</textarea>";
    }
    if (!note && svc.build && /^VITE_/.test(r.name)) note = '<span class="env-note">applies at next build</span>';
    var label = r.reset ? "Keep the override of " + n : r.has_default ? "Reset " + n + " to the project value" : "Remove " + n;
    var btn = '<button type="button" class="btn btn-ghost env-reset" data-env-undo="' + i + '" aria-label="' + label + '" title="' + label + '">' + (r.reset ? "Undo" : "&#8634;") + "</button>";
    return '<li class="env-row' + (r.reset ? " env-pending" : "") + '" data-i="' + i + '" data-origin="override"><span class="env-name mono">' + n + "</span>" +
      '<span class="env-proj">' + envProjectHtml(r) + '</span><span class="env-control">' + control + "</span>" + btn + note + "</li>";
  }

  function envEdit(rows, i, value) {
    var r = rows[i];
    r.value = value;
    r.origin = r.orig && value === r.orig.value ? r.orig.origin : "override";
  }

  // Reset is pending until Save and can be undone; a row added in this session is just dropped.
  function envToggleReset(rows, i) {
    var r = rows[i];
    if (!r.orig || r.orig.origin !== "override") { r.gone = true; return; }
    r.reset = !r.reset;
  }

  // envAdd returns "" or what is wrong with the name. An existing name edits its row.
  function envAdd(rows, name, value) {
    name = (name || "").trim();
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) return "Use letters, digits and underscores in the name; it cannot start with a digit.";
    if (SECRET_NAME.test(name)) return name + " looks like a secret. Map it under Settings → Secrets and let the service read the reference.";
    if (/[\n\0]/.test(value)) return "A value cannot contain a newline.";
    if (value === "" && FLAG_NAME.test(name)) value = "true";
    var at = rows.findIndex(function (r) { return r.name === name; });
    if (at >= 0 && rows[at].masked) return name + " holds a hidden value; reset it before setting a new one.";
    if (at >= 0) { rows[at].gone = false; rows[at].reset = false; envEdit(rows, at, value); return ""; }
    rows.push({ name: name, value: value, masked: false, origin: "override", has_default: false, def: null, orig: null, gone: false, reset: false });
    return "";
  }

  // What Save sends: only the names whose override changed.
  function envChanges(rows) {
    var set = {}, unset = [];
    rows.forEach(function (r) {
      var was = r.orig && r.orig.origin === "override";
      if (was && (r.gone || r.reset || r.origin !== "override")) unset.push(r.name);
      else if (!r.gone && !r.reset && r.origin === "override" && (!was || r.value !== r.orig.value)) set[r.name] = r.value;
    });
    return { set: set, unset: unset };
  }

  var envSt = null;

  // Save stays disabled with "No changes" beside it; nothing is sent before Save.
  function envPaintSave() {
    var c = envChanges(envSt.rows), n = Object.keys(c.set).length + c.unset.length;
    document.getElementById("env-save").disabled = !n;
    document.getElementById("env-helper").textContent = n ? plural(n, "change") + " pending" : "No changes";
  }

  function envHeadHtml() {
    return '<li class="env-row env-head" aria-hidden="true"><span>Variable</span><span>Project value</span><span>Your value</span><span></span></li>';
  }

  // The overridden rows first, then a disclosure with every other variable, read-only.
  function envRowsHtml(rows, svc, open) {
    var top = [], rest = [];
    rows.forEach(function (r, i) {
      var h = envRowHtml(r, i, svc);
      if (h) (r.origin === "override" ? top : rest).push(h);
    });
    var out = top.length ? envHeadHtml() + top.join("") : '<li class="muted env-empty">No overrides yet. Add one below.</li>';
    if (rest.length) {
      out += '<li class="env-all"><details' + (open ? " open" : "") + "><summary>" + (top.length ? "Show " + rest.length + " other variable" + (rest.length === 1 ? "" : "s") : "Show all " + rest.length + " variables") +
        '</summary><ul class="env-rows env-rows-ro">' + rest.join("") + "</ul></details></li>";
    }
    return out;
  }

  function envFit(el) { el.style.height = "auto"; el.style.height = el.scrollHeight + "px"; }

  function envPaint(keepFocus) {
    var list = document.getElementById("env-rows"), svc = envSt.svc;
    list.innerHTML = envRowsHtml(envSt.rows, svc, envSt.allOpen);
    document.getElementById("env-names").innerHTML = envSt.rows.filter(function (r) { return !r.masked; }).map(function (r) { return '<option value="' + escapeHtml(r.name) + '">'; }).join("");
    Array.prototype.forEach.call(list.querySelectorAll(".env-value"), envFit);
    envPaintSave();
    if (keepFocus) {
      var again = list.querySelector('[data-env-undo="' + keepFocus + '"], [data-env-toggle="' + keepFocus + '"], [data-env-value="' + keepFocus + '"]');
      if (again) again.focus();
    }
  }

  // The overrides of every service, from GET /api/env (a masked value is null there and shows as bullets).
  function envOverridesHtml(services, project) {
    var p = escapeHtml(project);
    return (services || []).map(function (svc) {
      var ov = (svc.vars || []).filter(function (v) { return v.origin === "override"; });
      if (!ov.length) return "";
      var n = escapeHtml(svc.name);
      return '<section class="env-ov-svc"><div class="env-ov-head"><h3 class="mono">' + n + '</h3>' +
        '<button type="button" class="btn btn-ghost" data-env-open data-project="' + p + '" data-service="' + n + '" data-key="' + p + '/envchip">Edit&hellip;</button></div><ul class="env-ov-rows">' +
        ov.map(function (v) {
          var val = v.masked || v.value === null || v.value === undefined
            ? '<span class="env-masked mono" title="Hidden: this page never receives the value">••••</span>'
            : '<span class="env-ov-val mono">' + (v.value === "" ? '<span class="muted">(empty)</span>' : escapeHtml(v.value)) + "</span>";
          return '<li class="env-ov-row"><span class="env-name mono">' + escapeHtml(v.name) + "</span>" + val + "</li>";
        }).join("") + "</ul></section>";
    }).join("") || '<p class="muted env-empty">No overrides are set.</p>';
  }

  var envList = { opener: null };

  function openEnvList(btn) {
    var $ = function (id) { return document.getElementById(id); };
    var project = btn.dataset.project, dlg = $("envlist-dialog");
    envList = { opener: openerOf(btn) };
    $("el-body").innerHTML = '<p class="muted env-empty" role="status">loading…</p>';
    $("el-error").textContent = "";
    dlg.showModal();
    fetch("/api/env?project=" + encodeURIComponent(project), { credentials: "same-origin" })
      .then(function (r) { return r.ok ? r.json() : r.text().then(function (t) { throw new Error(t.trim() || "status " + r.status); }); })
      .then(function (body) { if (dlg.open) $("el-body").innerHTML = envOverridesHtml(body.services, project); })
      .catch(function (e) { $("el-body").innerHTML = ""; $("el-error").textContent = e.message; });
  }

  function envShowError(msg) { document.getElementById("env-error").textContent = msg || ""; }

  function openEnv(btn) {
    var $ = function (id) { return document.getElementById(id); };
    var project = btn.dataset.project, service = btn.dataset.service, name = service.replace(/^host:/, "");
    envSt = { project: project, service: name, opener: btn, svc: { name: name, vars: [] }, rows: [], allOpen: false };
    $("env-title").textContent = "Variables · " + name;
    $("env-lede").textContent = "What you change here replaces the project's values for " + name + " in this branch.";
    $("env-rows").innerHTML = '<li class="muted env-empty" role="status">loading…</li>';
    $("env-save").disabled = true;
    $("env-save").textContent = "Save and restart " + name;
    $("env-helper").textContent = "No changes";
    $("env-add-form").hidden = true;
    $("env-new-name").value = ""; $("env-new-value").value = "";
    envShowError("");
    $("env-dialog").showModal();
    fetch("/api/env?project=" + encodeURIComponent(project), { credentials: "same-origin" })
      .then(function (r) { return r.ok ? r.json() : r.text().then(function (t) { throw new Error(t.trim() || "status " + r.status); }); })
      .then(function (body) {
        if (!envSt || envSt.project !== project || envSt.service !== name) return;
        envSt.svc = (body.services || []).filter(function (s) { return s.name === name; })[0] || { name: name, vars: [] };
        envSt.rows = envRowsOf(envSt.svc);
        var host = envSt.svc.kind === "host";
        $("env-lede").textContent = "What you change here replaces the project's values for " + name + " in this branch. Saving " + (host ? "restarts " + name + "." : "recreates its container.");
        $("env-add-form").hidden = false;
        envPaint();
      })
      .catch(function (e) { $("env-rows").innerHTML = ""; envShowError(e.message); });
  }

  function envDone(res, what, opener) {
    var b = res.body, msg = what + ": " + (b.message || (res.ok ? "ok" : "failed"));
    log(msg, res.ok && b.ok !== false ? "ok" : "failed");
    toast(res.ok && b.ok !== false ? "ok" : "failed", msg);
    poll();
    if (b.run) openRunLog(b.project, b.run, "", opener);
  }

  function envPost(body, what, dlg, errEl, btn, opener) {
    var project = body.project;
    btn.disabled = true;
    errEl.textContent = "";
    post("/api/env", body)
      .then(function (r) { return r.json().then(function (b) { return { ok: r.ok, status: r.status, body: b }; }, function () { return { ok: false, status: r.status, body: { message: "status " + r.status } }; }); })
      .then(function (res) {
        if (!res.ok) { errEl.textContent = res.body.message || "refused"; btn.disabled = false; return; }
        dlg.close();
        res.body.project = project;
        envDone(res, what, opener);
      })
      .catch(function (e) { errEl.textContent = e.message; btn.disabled = false; });
  }

  var envReset = { project: "", opener: null };

  function wireEnv() {
    var $ = function (id) { return document.getElementById(id); };
    var dlg = $("env-dialog"), rdlg = $("envreset-dialog");
    document.addEventListener("click", function (e) {
      var open = e.target.closest("[data-env-open]");
      if (open) { if (open.closest("#envlist-dialog")) $("envlist-dialog").close(); openEnv(open); return; }
      var lst = e.target.closest("[data-env-list]");
      if (lst) { openEnvList(lst); return; }
      var rs = e.target.closest("[data-env-reset]");
      if (rs) {
        envReset = { project: rs.dataset.project, opener: rs };
        var n = Number(rs.dataset.count);
        $("er-text").textContent = "Removes " + plural(n, "change") + " from this branch. Every service that has one goes back to the project's values and starts again, one step per service in a single run.";
        $("er-error").textContent = "";
        $("er-confirm").disabled = false;
        rdlg.showModal();
        $("er-cancel").focus();
      }
    });
    var ldlg = $("envlist-dialog");
    $("el-close").addEventListener("click", function () { ldlg.close(); });
    $("el-done").addEventListener("click", function () { ldlg.close(); });
    // the list closes before the service's Environment dialog opens: that one restores focus then
    ldlg.addEventListener("close", function () { $("el-body").innerHTML = ""; if (!envSt) focusBack(envList.opener); envList.opener = null; });
    $("env-close").addEventListener("click", function () { dlg.close(); });
    $("env-cancel").addEventListener("click", function () { dlg.close(); });
    dlg.addEventListener("close", function () { if (envSt) focusBack(openerOf(envSt.opener)); envSt = null; });
    $("env-rows").addEventListener("change", function (e) {
      var tgt = e.target;
      if (tgt.dataset.envToggle !== undefined) {
        var i = Number(tgt.dataset.envToggle);
        envEdit(envSt.rows, i, flagNext(envSt.rows[i].value));
        envPaint(String(i));
      } else if (tgt.dataset.envValue !== undefined) {
        envEdit(envSt.rows, Number(tgt.dataset.envValue), tgt.value);
        envPaintSave(); // the row stays where it is, so focus is not lost
      }
    });
    $("env-rows").addEventListener("input", function (e) { if (e.target.dataset.envValue !== undefined) envFit(e.target); });
    // a value has no newline: Enter in the field does nothing instead of saving
    $("env-rows").addEventListener("keydown", function (e) { if (e.key === "Enter" && e.target.dataset.envValue !== undefined) e.preventDefault(); });
    $("env-rows").addEventListener("toggle", function (e) { if (envSt && e.target.tagName === "DETAILS") envSt.allOpen = e.target.open; }, true);
    $("env-rows").addEventListener("click", function (e) {
      var rm = e.target.closest("[data-env-undo]");
      if (!rm) return;
      var i = Number(rm.dataset.envUndo);
      envToggleReset(envSt.rows, i);
      envPaint(envSt.rows[i].gone ? "" : String(i));
    });
    function add() {
      var err = envAdd(envSt.rows, $("env-new-name").value, $("env-new-value").value);
      envShowError(err);
      if (err) return;
      $("env-new-name").value = ""; $("env-new-value").value = "";
      envPaint();
      $("env-new-name").focus();
    }
    $("env-add").addEventListener("click", add);
    $("env-add-form").addEventListener("keydown", function (e) { if (e.key === "Enter") { e.preventDefault(); add(); } });
    $("env-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var c = envChanges(envSt.rows);
      if (!Object.keys(c.set).length && !c.unset.length) return;
      envPost({ project: envSt.project, service: envSt.service, set: c.set, unset: c.unset }, envSt.project + " env " + envSt.service, dlg, $("env-error"), $("env-save"), envSt.opener);
    });
    $("er-cancel").addEventListener("click", function () { rdlg.close(); });
    rdlg.addEventListener("close", function () { focusBack(openerOf(envReset.opener)); envReset.opener = null; });
    $("er-confirm").addEventListener("click", function () {
      envPost({ project: envReset.project, reset: true }, envReset.project + " reset env overrides", rdlg, $("er-error"), this, envReset.opener);
    });
  }

  function shq(v) { return "'" + String(v).replace(/'/g, "'\\''") + "'"; }

  // --- the live run in the plan list (design.md D13) -------------------------
  // reposState.runs[repoPath] holds the step states of the Start streaming
  // from this page. paintRuns writes them onto the plan rows by data-step, in
  // place (class and text of the chip), so a fragment render or a poll never
  // erases them, never replaces a focused element and never moves focus.

  var RUN_CHIP = {
    running: ["busy", GLYPH.busy, "Running"], succeeded: ["ok", GLYPH.ok, "Succeeded"], failed: ["failed", GLYPH.failed, "Failed"],
    skipped: ["off", GLYPH.off, "Skipped"], pending: ["off", GLYPH.off, "Pending"], interrupted: ["attention", GLYPH.attention, "Interrupted"],
  };

  function runChip(st, reason) {
    var c = RUN_CHIP[st] || RUN_CHIP.pending;
    return { cls: c[0], glyph: c[1], label: c[2], title: st === "skipped" && reason ? reason : "" };
  }

  // fmtDur must match dashboard/runcard.go durText: 320 ms, 41 s, 1 m 5 s (the CLI formats durations on its own).
  function fmtDur(ms) {
    if (ms < 1000) return Math.round(ms) + " ms";
    var s = Math.round(ms / 1000);
    if (s < 60) return s + " s";
    var m = Math.floor(s / 60);
    return m + " m " + (s % 60) + " s";
  }

  function paintChip(chipEl, c) {
    chipEl.className = "chip chip-" + c.cls;
    if (c.title) chipEl.title = c.title; else chipEl.removeAttribute("title");
    var g = chipEl.querySelector(".chip-glyph");
    if (g.textContent !== c.glyph) g.textContent = c.glyph;
    var t = g.nextSibling;
    if (t && t.nodeType === 3) { if (t.nodeValue !== c.label) t.nodeValue = c.label; }
    else chipEl.appendChild(document.createTextNode(c.label));
  }

  function paintRuns() {
    Object.keys(reposState.runs).forEach(function (repo) {
      var run = reposState.runs[repo];
      var el = keyedIn("#repos-list", repo);
      if (!el) return;
      var shown = {};
      el.querySelectorAll(".plan-row[data-step]").forEach(function (row) {
        var st = run.steps[row.dataset.step];
        if (!st) return;
        shown[row.dataset.step] = true;
        var c = runChip(st.state, st.reason);
        var chipEl = row.querySelector(".plan-state .chip");
        var sig = st.state + "|" + (st.reason || "");
        if (chipEl && row.dataset.runSig !== sig) { paintChip(chipEl, c); row.dataset.runSig = sig; }
        var dur = row.querySelector(".plan-dur");
        if (dur) {
          var txt = st.ms !== undefined ? fmtDur(st.ms) : "";
          if (dur.textContent !== txt) dur.textContent = txt;
          dur.hidden = !txt;
        }
      });
      // the current line goes under the running step's row, else under the list
      var live = shown[run.lineStep] ? run.lineStep : "";
      el.querySelectorAll("[data-live-for]").forEach(function (l) {
        var want = l.dataset.liveFor === live && run.steps[run.lineStep] && run.steps[run.lineStep].state === "running" ? run.line : "";
        if (l.textContent !== want) l.textContent = want;
      });
      run.rowShown = !!shown[run.lineStep];
    });
  }

  // onStreamObject applies one NDJSON object of a Start to reposState.runs.
  function onStreamObject(repo, o) {
    var run = reposState.runs[repo];
    if (o.run && typeof o.run === "object") {
      run = reposState.runs[repo] = { id: o.run.id, project: o.run.project, steps: {}, line: "", lineStep: "" };
      (o.run.steps || []).forEach(function (s) { run.steps[s.id] = { state: s.state }; });
    } else if (o.step && typeof o.step === "object" && run) {
      var st = run.steps[o.step.id] || (run.steps[o.step.id] = {});
      st.state = o.step.state;
      if (o.step.reason) st.reason = o.step.reason; else delete st.reason;
      if (st.state === "running") { st.t0 = Date.now(); delete st.ms; }
      else if (st.state === "succeeded" || st.state === "failed") st.ms = st.t0 ? Date.now() - st.t0 : 0;
      if (st.state !== "running" && run.lineStep === o.step.id) { run.line = ""; run.lineStep = ""; }
    } else if (o.line !== undefined && run) {
      if (o.step) { run.lineStep = o.step; run.line = progressText(o.line); }
    }
    paintRuns();
  }

  // Starts in flight, by the Start button's data-key: a render replaces the
  // button and the floating progress text, so paintStarts puts them back.
  // startEl finds a Start's button: in the Repos list, or the Retry of a branch.
  function startEl(key) { return keyedIn("#repos-list", key) || keyedIn("#view-environments", key); }

  // finishStart forgets one Start and removes only its own progress text; the
  // others in flight keep theirs. It returns the Start's current button.
  function finishStart(key) {
    var s = reposState.starts[key];
    if (!s) return null;
    delete reposState.starts[key];
    var b = startEl(key);
    var anchor = b && (s.inMenu ? b.closest(".menu-anchor") : b);
    var p = anchor && anchor.previousElementSibling;
    if (p && p.classList.contains("row-progress")) p.remove();
    return b;
  }

  function paintStarts() {
    Object.keys(reposState.starts).forEach(function (key) {
      var b = startEl(key);
      if (!b) return;
      var s = reposState.starts[key];
      b.disabled = true;
      var busyText = s.reset ? "Resetting\u2026" : "Starting\u2026";
      if (!s.inMenu && b.textContent !== busyText) { b.dataset.was = b.textContent; b.textContent = busyText; }
      var anchor = s.inMenu ? b.closest(".menu-anchor") : b;
      var p = anchor.previousElementSibling;
      if (!p || !p.classList.contains("row-progress")) {
        p = document.createElement("span");
        p.className = "row-progress";
        p.setAttribute("aria-live", "polite");
        anchor.insertAdjacentElement("beforebegin", p);
      }
      var run = reposState.runs[s.repo];
      // with a plan row showing the line, the floating text stays out
      var hide = !!(run && run.rowShown && run.lineStep);
      p.hidden = hide;
      if (p.textContent !== s.text) p.textContent = s.text;
    });
  }

  // A failed start / worktree-add stays on its repo row (not only in the
  // activity log) with the exact CLI command to retry it; it survives the
  // list refresh until dismissed or the action succeeds.
  function renderRepoErrors() {
    var list = document.getElementById("repos-list");
    list.querySelectorAll(".repo-error").forEach(function (e) { e.remove(); });
    list.querySelectorAll(".repo").forEach(function (d) {
      var err = reposState.errors[d.dataset.key];
      if (!err) return;
      var box = document.createElement("div");
      box.className = "repo-error callout callout-failed";
      box.setAttribute("role", "alert");
      box.dataset.repo = d.dataset.key;
      var glyph = document.createElement("span");
      glyph.className = "callout-glyph";
      glyph.setAttribute("aria-hidden", "true");
      glyph.textContent = "⊘";
      var body = document.createElement("div");
      body.className = "callout-body";
      var head = document.createElement("p");
      head.className = "callout-title";
      head.textContent = err.title || err.label + " failed";
      var detail = document.createElement("p");
      detail.className = "callout-detail";
      detail.textContent = err.label;
      var msg = document.createElement("pre");
      msg.className = "repo-error-msg mono-log";
      msg.tabIndex = 0;
      msg.setAttribute("aria-label", "Error output");
      msg.dataset.key = d.dataset.key + "/error/log";
      msg.textContent = err.message;
      var retry = document.createElement("div");
      retry.className = "command-row";
      retry.appendChild(document.createTextNode("Retry in a terminal: "));
      var code = document.createElement("code");
      code.className = "copyable mono";
      code.dataset.copy = err.command;
      code.title = "click to copy";
      code.textContent = err.command;
      retry.appendChild(code);
      body.appendChild(head); body.appendChild(detail); body.appendChild(msg); body.appendChild(retry);
      var actions = document.createElement("div");
      actions.className = "callout-actions";
      if (err.log) {
        var view = document.createElement("button");
        view.type = "button";
        view.className = "btn";
        view.dataset.runLog = "";
        view.dataset.project = err.log.project;
        view.dataset.runId = err.log.id;
        view.dataset.step = err.log.step;
        view.dataset.key = d.dataset.key + "/error/viewlog";
        view.textContent = "View log";
        actions.appendChild(view);
      }
      var dismiss = document.createElement("button");
      dismiss.type = "button";
      dismiss.className = "btn btn-ghost";
      dismiss.dataset.dismissRepo = d.dataset.key;
      dismiss.dataset.key = d.dataset.key + "/error/dismiss";
      dismiss.textContent = "Dismiss";
      actions.appendChild(dismiss);
      box.appendChild(glyph); box.appendChild(body); box.appendChild(actions);
      d.querySelector("[data-repo-errors]").appendChild(box);
      setRepoOpen(d, true);
    });
  }

  function retryCommand(d, created) {
    if (d.repoAction === "fetch") return "git -C " + shq(d.repo) + " fetch --prune";
    if (d.repoAction === "reset") return "stackfork --root " + shq(d.path) + " reset" + (d.fromMain ? " --from-main" : "");
    if (d.repoAction === "start" && d.path) return "stackfork start-env " + shq(d.path);
    if (created) return "stackfork start-env " + shq(created);
    return "stackfork worktree add " + shq(d.repo) + " " + shq(d.branch) + (d.repoAction === "start" ? " && stackfork start-env " + shq(d.repo + "/.worktrees/" + d.branch.replace(/\//g, "-")) : "");
  }

  // runRepoAction posts start / fetch / worktree-add. A start answers with
  // newline-delimited JSON so progress lines reach the activity log live.
  // progressText turns a compose line ("Container sf-x-1-web-1 Waiting")
  // into "waiting for web to be healthy"; other lines pass through.
  function progressText(line) {
    var m = line.match(/^\s*Container\s+\S+-([A-Za-z0-9_.]+)-\d+\s+(\w+)/);
    if (!m) return line.trim();
    var verbs = { Waiting: "waiting for " + m[1] + " to be healthy", Healthy: m[1] + " is healthy", Starting: "starting " + m[1],
      Started: m[1] + " started", Created: m[1] + " created", Creating: "creating " + m[1], Running: m[1] + " running" };
    return verbs[m[2]] || m[1] + " " + m[2].toLowerCase();
  }

  function runRepoAction(btn) {
    var d = btn.dataset;
    if (d.confirm && !window.confirm(d.confirm)) return;
    var body = { action: d.repoAction, repo: d.repo, path: d.path || "", branch: d.branch || "" };
    if (d.fromMain) body.from_main = true;
    var name = d.repo.split("/").pop();
    var what = d.branch || (d.path && d.path !== d.repo ? d.path.split("/").pop() : "");
    var label = name + (what ? ":" + what : "") + " " + d.repoAction;
    var created = "";
    var runRef = null; // the run this Start recorded, for the callout's View log
    function fail(msg) {
      reposState.errors[d.repo] = { label: label, title: ({ start: "Start", reset: "Reset", "worktree-add": "Create worktree", fetch: "Fetch" }[d.repoAction] || "Action") + " failed", message: msg, command: retryCommand(d, created),
        log: runRef && runRef.step ? runRef : null };
    }
    // A menu item keeps its label (it is hidden once the menu closes); the
    // progress text goes next to the row's overflow button instead.
    var inMenu = btn.classList.contains("menu-item");
    var anchor = inMenu ? btn.closest(".menu-anchor") : btn;
    btn.disabled = true;
    var btnText = btn.textContent;
    if (!inMenu) btn.textContent = d.repoAction === "start" ? "Starting\u2026" : d.repoAction === "reset" ? "Resetting\u2026" : btnText + "\u2026";
    // The latest progress line shows next to the button: a start can take
    // minutes (installs, health checks) and the log is at the page bottom.
    // With a live plan row it moves under that row (paintRuns).
    var progress = document.createElement("span");
    progress.className = "row-progress";
    progress.setAttribute("aria-live", "polite");
    progress.textContent = d.repoAction === "reset" ? "resetting\u2026" : "starting\u2026";
    anchor.insertAdjacentElement("beforebegin", progress);
    var startKey = btn.dataset.key || "";
    if (startKey) reposState.starts[startKey] = { inMenu: inMenu, repo: d.repo, text: progress.textContent, reset: d.repoAction === "reset" };
    reposState.busy = (reposState.busy || 0) + 1;
    delete reposState.errors[d.repo];
    if (isStreamAction(d.repoAction) && reposState.runs[d.repo]) { // a new Start replaces the previous run's states
      delete reposState.runs[d.repo];
      lastRepos = null;
      loadRepos();
    }
    log(label + ": started");
    return post("/api/actions", body)
      .then(function (r) {
        if ((r.headers.get("Content-Type") || "").indexOf("ndjson") === -1) {
          return r.json().then(function (b) {
            log(label + ": " + (b.message || (r.ok ? "ok" : "failed")), r.ok && b.ok !== false ? "ok" : "failed");
            if (!r.ok || b.ok === false) { fail(b.message || "refused (status " + r.status + ")"); toast("failed", label + ": " + (b.message || "refused")); }
            else toast("ok", label + ": " + (b.message || "ok"));
          });
        }
        var reader = r.body.getReader();
        var dec = new TextDecoder();
        var buf = "";
        function handle(line) {
          if (!line.trim()) return;
          var o = JSON.parse(line);
          if (o.line !== undefined) {
            log(label + ": " + o.line);
            progress.textContent = progressText(o.line);
            if (reposState.starts[startKey]) reposState.starts[startKey].text = progress.textContent;
            if (o.line.indexOf("created ") === 0) created = o.line.slice(8).split(" (copied")[0];
            onStreamObject(d.repo, o);
            paintStarts();
          } else if (o.ok === undefined) { // run and step objects (design.md D12)
            if (o.run && typeof o.run === "object") runRef = { project: o.run.project, id: o.run.id, step: "" };
            onStreamObject(d.repo, o);
            paintStarts();
          } else {
            log(label + ": " + (o.ok ? "done - " : "failed - ") + o.message, o.ok ? "ok" : "failed");
            if (runRef && o.failed_step) runRef.step = o.failed_step;
            if (!o.ok) fail(o.message);
            // the callout and the step log hold the detail; the toast names the step
            toast(o.ok ? "ok" : "failed", o.ok || !o.failed_step ? label + ": " + o.message : label + " failed at step " + o.failed_step);
          }
        }
        function pump() {
          return reader.read().then(function (res) {
            if (res.done) { handle(buf); return; }
            buf += dec.decode(res.value, { stream: true });
            var i;
            while ((i = buf.indexOf("\n")) >= 0) { handle(buf.slice(0, i)); buf = buf.slice(i + 1); }
            return pump();
          });
        }
        return pump();
      })
      .catch(function (e) { log(label + ": " + e.message, "failed"); fail(e.message); toast("failed", label + ": " + e.message); })
      .then(function () {
        var live = startKey && finishStart(startKey);
        [btn, live].forEach(function (b) {
          if (!b) return;
          b.disabled = false;
          if (!inMenu) b.textContent = b.dataset.was || btnText; // a render may have made it another button
        });
        progress.remove();
        reposState.busy--;
        loadRepos();
        poll();
      });
  }

  function wireRepos() {
    var side = document.getElementById("side");
    side.addEventListener("click", function (e) {
      var b = e.target.closest(".side-item");
      if (b) setView(b.dataset.view);
    });
    // Arrow keys move between items; Enter/Space select (native button click).
    side.addEventListener("keydown", function (e) {
      var step = { ArrowDown: 1, ArrowRight: 1, ArrowUp: -1, ArrowLeft: -1 }[e.key];
      if (!step) return;
      var items = Array.prototype.slice.call(side.querySelectorAll(".side-item"));
      var i = items.indexOf(document.activeElement);
      if (i < 0) return;
      e.preventDefault();
      items[(i + step + items.length) % items.length].focus();
    });
    window.addEventListener("hashchange", function () { followHash(); });
    document.getElementById("repo-filter").addEventListener("input", function (e) {
      reposState.filter = e.target.value; applyRepoFilters();
    });
    document.getElementById("ready-only").addEventListener("change", function (e) {
      reposState.readyOnly = e.target.checked; applyRepoFilters();
    });
    function rescan() { postConfig("rescan", "").then(function () { setTimeout(loadRepos, 800); }); }
    document.getElementById("rescan").addEventListener("click", rescan);
    document.getElementById("repos-list").addEventListener("click", function (e) {
      var inst = e.target.closest(".instance-link");
      if (inst) {
        e.preventDefault();
        showBranch(inst.dataset.project);
        return;
      }
      var tog = e.target.closest("[data-toggle-repo]");
      if (tog) {
        var repo = tog.closest(".repo");
        var open = tog.hasAttribute("data-open-only") ? true : repo.dataset.open !== "1";
        setRepoOpen(repo, open);
        if (open && tog.hasAttribute("data-open-only")) {
          var first = repo.querySelector('.repo-panel [data-repo-action="start"]');
          if (first) { first.scrollIntoView({ block: "nearest" }); first.focus({ preventScroll: true }); }
        }
        return;
      }
      if (e.target.closest("[data-rescan]")) { rescan(); return; }
      var row = e.target.closest(".repo-row");
      if (row && !e.target.closest("button, a, .menu-anchor, .copyable")) { var rt = row.querySelector(".repo-toggle"); if (rt) rt.click(); return; }
      var rl = e.target.closest("[data-run-log]");
      if (rl) { openRunLog(rl.dataset.project, Number(rl.dataset.runId), rl.dataset.step, rl); return; }
      var dis = e.target.closest("[data-dismiss-repo]");
      if (dis) { delete reposState.errors[dis.dataset.dismissRepo]; renderRepoErrors(); return; }
      var chk = e.target.closest("[data-secrets-check]");
      if (chk) { checkSecrets(chk); return; }
      var setv = e.target.closest("[data-secret-set]");
      if (setv) { setSecretValue(setv); return; }
      var act = e.target.closest("[data-repo-action]");
      if (act) { runRepoAction(act); return; }
      var up = e.target.closest("button[data-action]"); // a branch's own action, as in Environments
      if (up) { up.disabled = true; runAction(up.dataset.action, up.dataset.project).then(function () { up.disabled = false; loadRepos(); poll(); }); return; }
      var copy = e.target.closest(".copyable, .menu-item[data-copy]");
      if (copy) {
        e.preventDefault();
        var lbl = copy.querySelector(".menu-label");
        copyText(copy.dataset.copy, copy.dataset.label || (lbl || copy).textContent.trim(), copy);
      }
    });
    document.getElementById("repos-list").addEventListener("change", function (e) {
      var sel = e.target.closest("select[data-mode-for]");
      if (!sel) return;
      post("/api/config", { op: "set-mode", value: sel.dataset.modeFor + "=" + sel.value })
        .then(function (r) { return r.json().then(function (b) { return { ok: r.ok, body: b }; }); })
        .then(function (res) {
          if (!res.ok) toast("failed", "mode: " + (res.body.message || "refused"));
          else log("mode: " + sel.value);
          loadRepos();
        })
        .catch(function (err) { toast("failed", "mode: " + err.message); loadRepos(); });
    });
    document.querySelectorAll('input[name="repo-sort"]').forEach(function (r) {
      r.addEventListener("change", function () { reposState.sort = r.value; applyRepoView(); applyRepoFilters(); });
    });
    document.getElementById("repo-group").addEventListener("change", function (e) {
      reposState.group = e.target.checked; applyRepoView(); applyRepoFilters();
    });
    var panel = document.getElementById("view-settings");
    panel.addEventListener("click", function (e) {
      var rm = e.target.closest("button[data-config-op]");
      if (rm) { postConfig(rm.dataset.configOp, rm.dataset.value); return; }
      var copy = e.target.closest(".copyable");
      if (copy) copyText(copy.dataset.copy, copy.textContent.trim(), copy);
    });
    panel.addEventListener("submit", function (e) {
      e.preventDefault();
      var form = e.target.closest("form[data-config-op]");
      if (form) postConfig(form.dataset.configOp, form.elements.value.value);
    });
    followHash(true);
    loadRepos(); // fills the count in the sidebar even when another view is open
    setInterval(function () {
      if (document.visibilityState === "visible" && reposState.tab === "repos") loadRepos();
    }, 3000);
  }

  // A button with data-run posts its command to /api/run. The server checks it
  // against its allowlist, and a native dialog asks before anything that deletes
  // data. inFlight has the commands still running, by the button's data-key. A
  // poll can replace the button, so paintTree puts this state on the new one: a
  // second click cannot start the same command twice.
  var inFlight = {};

  function markRunning(btn) {
    btn.disabled = true;
    if (!btn.classList.contains("menu-item")) btn.textContent = "Running\u2026";
  }

  function runCommand(btn) {
    var key = btn.dataset.key || "";
    if (key && inFlight[key]) return;
    var row = btn.closest("[data-project]");
    var project = row ? row.dataset.project : "";
    var cmd = btn.dataset.run;
    var label = btn.innerHTML; // with its icon
    if (key) inFlight[key] = { label: label };
    markRunning(btn);
    log("run: " + cmd);
    post("/api/run", { command: cmd, project: project })
      .then(function (r) { return r.text().then(function (t) { try { return JSON.parse(t); } catch (e) { return { message: t }; } }); })
      .then(function (res) {
        var msg = res.message || "";
        if (msg.indexOf("\n") >= 0) {
          openDrawer(cmd, project, msg, btn);
          log("run: " + (res.ok ? "done" : "failed") + " (output in the logs panel)", res.ok ? "ok" : "failed");
          toast(res.ok ? "ok" : "failed", cmd + ": " + (res.ok ? "done, output in the logs panel" : "failed, output in the logs panel"));
        } else {
          log("run: " + msg, res.ok === false ? "failed" : "ok");
          toast(res.ok === false ? "failed" : "ok", cmd + ": " + (msg || (res.ok === false ? "failed" : "done")));
        }
      })
      .catch(function (err) { log("run: " + err.message, "failed"); toast("failed", cmd + ": " + err.message); })
      .then(function () {
        if (key) delete inFlight[key];
        // the button may have been replaced by a re-render: find the live one
        var live = key ? keyed(key) : btn;
        [btn, live].forEach(function (el) {
          if (!el) return;
          el.disabled = false;
          if (!el.classList.contains("menu-item")) el.innerHTML = label;
        });
        poll();
        if (typeof loadRepos === "function" && reposState.tab === "repos") loadRepos();
      });
  }

  // --- Live mode (add-live-mode D14, D20, D21) -------------------------------
  // Every [data-live-op] button posts /api/live: the Live switch, Resume, the
  // cleanup callouts' Clean up and Keep. The server opens the native dialogs;
  // a refusal or a missing dialog comes back as a message (and, for turning
  // live mode on, the command to run in a terminal). liveBusy holds the calls
  // in flight by the button's data-key: a render replaces the button, and a
  // second click must not post the same call twice.
  var liveBusy = {};

  function paintLive() {
    Object.keys(liveBusy).forEach(function (key) {
      var b = keyedIn("#repos-list", key) || keyedIn("#view-environments", key);
      if (b) b.disabled = true;
    });
  }

  function afterLive() {
    lastRepos = null; // a cancelled dialog leaves the control as the server has it
    poll();
    loadRepos();
  }

  function finishLive(res, repo, label) {
    var msg = res.message || (res.ok ? "done" : "refused");
    log("live: " + msg, res.ok || /^cancelled/.test(msg) ? "ok" : "failed");
    if (res.ok || /^cancelled/.test(msg)) toast("ok", msg);
    else {
      toast("failed", msg.split("\n")[0]);
      if (res.command && repo) {
        reposState.errors[repo] = { title: label + " not done", label: "", message: msg, command: res.command };
        renderRepoErrors();
      }
    }
  }

  function liveOp(btn) {
    var d = btn.dataset, key = d.key || "";
    if (btn.disabled || (key && liveBusy[key])) return;
    if (key) liveBusy[key] = true;
    btn.disabled = true;
    var body = { repo: d.repo, op: d.liveOp };
    if (d.path) body.path = d.path;
    return post("/api/live", body)
      .then(function (r) { return r.text().then(function (t) { try { return JSON.parse(t); } catch (e) { return { message: t }; } }); })
      .then(function (res) { finishLive(res, d.repo, d.liveOp === "on" ? "Turning live mode on" : d.liveOp === "off" ? "Turning live mode off" : d.liveOp === "resume" ? "Resume" : d.liveOp === "keep" ? "Keep" : "Clean up"); })
      .catch(function (err) { log("live: " + err.message, "failed"); toast("failed", err.message); })
      .then(function () {
        if (key) delete liveBusy[key];
        btn.disabled = false;
        afterLive();
      });
  }

  // The cleanup selector: off, suggest or auto, the grace period and whether
  // the local branch goes too. Choosing auto or branch deletion asks first.
  function postCleanup(ctl) {
    var box = ctl.closest(".live-cleanup");
    var sel = box.querySelector("select[data-cleanup-for]");
    var grace = box.querySelector("input[data-cleanup-grace]");
    var del = box.querySelector("input[data-cleanup-delete]");
    var body = { repo: sel.dataset.cleanupFor, op: "cleanup", mode: sel.value };
    if (grace && grace.value) body.grace_hours = Number(grace.value);
    if (del) body.delete_branch = del.checked;
    return post("/api/live", body)
      .then(function (r) { return r.text().then(function (t) { try { return JSON.parse(t); } catch (e) { return { message: t }; } }); })
      .then(function (res) { finishLive(res, body.repo, "Cleanup setting"); })
      .catch(function (err) { toast("failed", "cleanup: " + err.message); })
      .then(afterLive);
  }

  function wireLive() {
    document.addEventListener("click", function (e) {
      var b = e.target.closest("[data-live-op]");
      if (b) liveOp(b);
    });
    document.getElementById("repos-list").addEventListener("change", function (e) {
      var ctl = e.target.closest("select[data-cleanup-for], input[data-cleanup-grace], input[data-cleanup-delete]");
      if (ctl) postCleanup(ctl);
    });
  }

  // Learn modal: pick an installed agent the folder allows (config
  // agentRules), then Start setup: stackfork opens it in a terminal with
  // the prompt. A disabled agent keeps its reason on screen.
  var learn = { repo: "", opener: null };

  function openLearn(btn) {
    var modal = document.getElementById("learn-modal");
    var agents = document.getElementById("learn-agents");
    var status = document.getElementById("learn-status");
    var start = document.getElementById("learn-start");
    learn.repo = btn.dataset.repo;
    learn.opener = openerOf(btn);
    document.getElementById("learn-title").textContent = "Set up " + btn.dataset.name + " with your agent";
    document.getElementById("learn-prompt").textContent = btn.dataset.prompt || btn.dataset.copy;
    agents.textContent = "Looking for agents\u2026";
    status.textContent = "";
    start.disabled = true;
    modal.showModal();
    fetch("/api/agents?repo=" + encodeURIComponent(btn.dataset.repo), { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("status " + r.status); return r.json(); })
      .then(function (d) {
        agents.innerHTML = d.agents.map(function (a) {
          var usable = a.available && d.canOpen;
          var sub = a.available ? (d.canOpen ? "Opens in " + ({ warp: "Warp", iterm: "iTerm", terminal: "Terminal" }[d.terminal] || d.terminal) : "Copy the prompt instead") : a.reason;
          return '<label class="agent-opt"><input type="radio" name="learn-agent" value="' + escapeHtml(a.id) + '"' + (usable ? "" : " disabled") + ">" +
            '<span class="agent-text"><span class="agent-name">' + escapeHtml(a.name) + '</span><span class="agent-sub">' + escapeHtml(sub) + "</span></span></label>";
        }).join("");
        var first = agents.querySelector("input:not(:disabled)");
        if (first) {
          first.checked = true;
          start.disabled = false;
          if (document.activeElement === document.getElementById("learn-close")) first.focus();
        }
      })
      .catch(function (e) { agents.textContent = "Could not list agents: " + e.message; });
  }

  function wireLearn() {
    var modal = document.getElementById("learn-modal");
    var status = document.getElementById("learn-status");
    var start = document.getElementById("learn-start");
    document.getElementById("learn-close").addEventListener("click", function () { modal.close(); });
    document.getElementById("learn-cancel").addEventListener("click", function () { modal.close(); });
    modal.addEventListener("close", function () { focusBack(learn.opener); learn.opener = null; });
    start.addEventListener("click", function () {
      var pick = document.querySelector('#learn-agents input[name="learn-agent"]:checked');
      if (!pick) return;
      status.textContent = "Opening\u2026";
      start.disabled = true;
      post("/api/learn", { repo: learn.repo, agent: pick.value })
        .then(function (r) { return r.json(); })
        .then(function (res) {
          status.textContent = res.message;
          log("learn: " + res.message, res.ok ? "ok" : "failed");
          if (res.ok) setTimeout(function () { if (modal.open) modal.close(); }, 1200);
          else start.disabled = false;
        })
        .catch(function (e) { status.textContent = e.message; start.disabled = false; });
    });
  }

  function wireRun() {
    document.addEventListener("click", function (e) {
      var lb = e.target.closest(".learn-btn");
      if (lb) openLearn(lb);
    });
    wireLearn();
    document.getElementById("learn-copy").addEventListener("click", function (e) {
      copyText(document.getElementById("learn-prompt").textContent, "learn prompt", e.target);
    });
    document.addEventListener("click", function (e) {
      var btn = e.target.closest("[data-run]");
      if (btn && !btn.disabled) runCommand(btn);
    });
  }

  function start() {
    state.sort = recall("stackfork:sort") || "rank";
    // what the first page has: a poll that brings the same writes nothing
    ["tree-pills", "tree-list", "engine-face", "engine-body", "status-engine", "count-environments"].forEach(function (id) {
      parts[id] = document.getElementById(id).innerHTML;
    });
    paintPills();
    paintTree();
    log("Dashboard opened");
    wireRun();
    wireControls();
    wireActions();
    wireMenus();
    wireCleanup();
    wireLogsPanel();
    wireShell();
    wireRepos();
    wireSecretDialogs();
    wireEnv();
    wireLive();
    loadDisk();
    poll();
    setInterval(function () {
      if (document.visibilityState === "visible") poll();
    }, 3000);
    setInterval(function () {
      if (document.visibilityState === "visible") loadDisk();
    }, 60000);
  }

  // The Project page (project.js) reuses these helpers instead of posting on its own.
  window.sfDash = { post: post, toast: toast, log: log, copyText: copyText, runRepoAction: runRepoAction, runAction: runAction, showLogs: showLogs, openRunLog: openRunLog,
    openLearn: openLearn, checkSecrets: checkSecrets, postCleanup: postCleanup };

  // The script tests load this file in Node and ask for the functions they
  // exercise; a browser never defines __sfExport.
  if (typeof window.__sfExport === "function") {
    window.__sfExport({ state: state, reposState: reposState, paintRuns: paintRuns, onStreamObject: onStreamObject, fmtDur: fmtDur, pickStep: pickStep, stepsHtml: stepsHtml,
      paintStarts: paintStarts, noteLiveRuns: noteLiveRuns, liveOp: liveOp, loadRepos: loadRepos, finishStart: finishStart, paintSecrets: paintSecrets, needsSecretCheck: needsSecretCheck,
      isStreamAction: isStreamAction, retryCommand: retryCommand, isFlagLike: isFlagLike, flagNext: flagNext, envRowsOf: envRowsOf, envRowHtml: envRowHtml, envOverridesHtml: envOverridesHtml, envEdit: envEdit,
      envToggleReset: envToggleReset, envRowsHtml: envRowsHtml, envAdd: envAdd, envChanges: envChanges, twigShown: twigShown, narrowTree: narrowTree, sortTree: sortTree, writePart: writePart, clickAction: clickAction, poll: poll, followHash: followHash });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start);
  } else {
    start();
  }
})();
