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

  // view is the one on the page; inventory is the last answer of /api/instances; find and
  // filter narrow the tree; misses counts the polls in a row without an answer. starts and
  // secrets have what is on its way, by the data-key of its button.
  var state = { view: "environments", inventory: null, find: "", filter: "all", sort: "rank", misses: 0, starts: {}, secrets: {} };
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

  function log(text, tone, output) {
    var list = document.getElementById("activity-log");
    if (!list) return;
    var li = document.createElement("li"), at = new Date();
    li.innerHTML = '<time></time><svg class="g g-' + (tone || "off") + '" aria-hidden="true" focusable="false"><use href="#g-' + ({ failed: "slash", attention: "half" }[tone] || "dot") + '"/></svg><span></span>';
    li.querySelector("time").textContent = at.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
    li.querySelector("span").textContent = text;
    if (output) {
      var pre = document.createElement("pre");
      pre.className = "mono-log";
      pre.tabIndex = 0;
      pre.setAttribute("aria-label", "Output");
      pre.textContent = output;
      li.appendChild(pre);
    }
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
  // The views of branches and repositories have the same controls, so what one does shows in
  // all of them. Only one view is on the page: a key names a control of that one, or of the
  // engine over it.
  var BRANCHES = ["environments", "environment", "processes", "repos", "project"];
  var IN_BRANCHES = BRANCHES.map(function (v) { return "#view-" + v; }).join(", ");
  function keyed(key) { return keyedIn("#view-" + state.view, key) || keyedIn("#engine-pop", key); }

  // --- The tree, and the parts of the shell that follow it ----------------------
  // GET /fragments/environments sends every part with the id of its element.
  // parts holds what each one has: a poll that brings the same changes nothing.
  // One that differs writes, and puts the focus, the open menu and the scroll
  // position back, because the elements are replaced wholesale.
  var parts = {};
  // Where the focus goes when what had it is gone, by the first word of a part: the filter
  // that hides the row, the popover that the button was in, or the name of the page.
  var PRESSED = ' .pill[aria-pressed="true"]';
  var HOMES = { tree: "#tree-pills" + PRESSED, proc: "#proc-pills" + PRESSED, repos: "#repos-pills" + PRESSED, engine: "#engine-pop", branch: "#view-environment .bp-name", rp: "#view-project .bp-name" };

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
    if (id.indexOf("branch-") === 0) { paintShared(el); window.sfBranch.written(id); }
    if (id.indexOf("proc-") === 0) { paintPending(); window.sfProcesses.written(); }
    if (id.indexOf("repos-") === 0) { paintShared(el); window.sfRepositories.written(); }
    if (id.indexOf("rp-") === 0) { paintShared(el); paintSecrets(); }
    if (menuKey) {
      var trigger = keyedIn("#" + id, menuKey);
      if (inSight(trigger)) openMenu(trigger, false); // its row can be in a closed group now, or far away
    }
    if (focusKey) {
      // last, the name of the view: its last row went
      var home = document.querySelector(HOMES[id.split("-")[0]] || "#view-title");
      var again = [keyedIn("#" + id, focusKey), besideKey(id, focusKey), home, document.getElementById("view-title")].filter(seen)[0];
      if (again && again !== document.activeElement) again.focus({ preventScroll: true });
    }
    if (content && content.scrollTop !== top) content.scrollTop = top;
    return true;
  }

  // forgetPart makes the next answer write a part again, also when it brings the same: a
  // person changed a control there, and the server can have refused.
  function forgetPart(id) { delete parts[id]; }

  // seen says that an element can take the focus: a filter can hide the row that
  // it is in.
  function seen(el) { return !!el && !el.disabled && el.getClientRects().length > 0; }

  // inSight says that a person can see an element: a row that changed its place can be above
  // or under what the page shows.
  function inSight(el) {
    if (!seen(el)) return false;
    var at = el.getBoundingClientRect(), page = document.getElementById("content").getBoundingClientRect();
    return at.bottom > page.top && at.top < page.bottom;
  }

  // besideKey takes the place of a button that its own action took away: after
  // Stop the row has no Stop. It is the other one of the pair, or the first
  // action of the same row.
  function besideKey(id, key) {
    var cut = key.lastIndexOf("/") + 1, row = key.slice(0, cut), pair = { start: "stop", stop: "start" }[key.slice(cut)];
    var other = pair && keyedIn("#" + id, row + pair);
    if (seen(other)) return other;
    return Array.prototype.filter.call(document.querySelectorAll("#" + id + " :is(.twig-actions, .bp-actions, .svc-actions, .repo-actions) > [data-key]"), function (el) {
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
        writeParts(html);
      });
  }
  function writeParts(html) {
    var sent = document.createElement("template");
    sent.innerHTML = html;
    Array.prototype.forEach.call(sent.content.children, function (part) { writePart(part.dataset.part, part.innerHTML); });
  }

  // paintTree puts back what the server does not know: the open rows and the order.
  function paintTree() {
    var list = document.getElementById("tree-list");
    list.querySelectorAll(".twig").forEach(function (t) { setTwigOpen(t, recall("stackfork:open:" + t.dataset.project) === "1"); });
    list.querySelectorAll(".tree").forEach(function (t) { setFoldOpen(t, recall("stackfork:fold:" + t.dataset.repo) === "1"); });
    sortTree();
    narrowTree();
    paintShared(list);
  }

  // paintShared does the same for what the views of branches share: a run that a person
  // dismissed, the open services and an action on its way.
  function paintShared(el) {
    hideDismissed(el);
    el.querySelectorAll("[data-toggle-service]").forEach(function (b) { setServiceOpen(b, !!openServices[b.dataset.key]); });
    paintStarts(); // a Retry of a Start in flight stays disabled
    paintCommands();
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
    BRANCHES.forEach(function (v) { document.getElementById("view-" + v).classList.toggle("stale", stale); });
    if (!inv) return;
    document.getElementById("docker-banner").hidden = inv.docker.reachable || !!inv.docker.deferred;
    document.getElementById("proxy-banner").hidden = !inv.proxy.hint || proxyHintDismissed === inv.proxy.hint;
  }

  // The dashboard was replaced by another version while the page was open: its
  // rows need the styles and the script that come with them.
  function updated(version) {
    var el = document.getElementById("version");
    return !!el && !!version && el.textContent !== version && !document.querySelector("dialog[open]") && !window.sfVars.dirty();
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
      .then(render)
      .then(refreshPage);
  }

  // refreshPage reads again the page that shows, when it has a script of its own.
  function refreshPage() {
    var page = { environment: window.sfBranch, repos: window.sfRepositories, project: window.sfRepository }[state.view];
    return page ? page.refresh() : null;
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
    hideDismissed(document); // the list and the page of a branch both have the notice
  }
  function hideDismissed(el) {
    el.querySelectorAll("[data-dismiss-run]").forEach(function (b) {
      if (dismissedRuns()[b.dataset.project] === Number(b.dataset.dismissRun)) b.closest(".notice").remove();
    });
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
  // working puts a word on a button while what it does is on its way. Without one it is
  // done, and the button has its own words back, with the icon. An item of a menu keeps them.
  function working(btn, word) {
    if (!!word === (btn.getAttribute("aria-busy") === "true")) return;
    setBusy(btn, !!word);
    if (btn.classList.contains("menu-item")) return;
    if (word) { btn.dataset.was = btn.innerHTML; btn.textContent = word; } else btn.innerHTML = btn.dataset.was;
  }
  function operation(d) { return [d.action, d.project || "", d.service || ""].join(" "); }

  function paintPending() {
    document.querySelectorAll(":is(" + IN_BRANCHES + ", .banners, #engine-pop) [data-action]").forEach(function (b) {
      var busy = !!pending[operation(b.dataset)];
      if (busy !== (b.getAttribute("aria-busy") === "true")) setBusy(b, busy);
    });
  }

  // clickAction runs the action of a button and asks for the new state at once. also is
  // what the question about a stop named, and data-app the run of an app that it removes.
  function clickAction(btn, also) {
    var d = btn.dataset, what = operation(d);
    if (btn.disabled || pending[what]) return;
    pending[what] = true;
    paintPending();
    return runAction(d.action, d.project || "", d.service, also, d.app).then(function () {
      delete pending[what];
      paintPending();
      return poll();
    });
  }

  // DONE says that an action worked. An answer with more to tell goes as it is.
  var DONE = { up: "started", down: "stopped", restart: "restarted", "service-start": "started", "service-stop": "stopped", "host-remove": "removed" };

  function runAction(action, project, service, also, app) {
    var what = project ? branchName(project) + (service ? " " + service.replace(/^host:/, "") : "") : "";
    function tell(ok, text) { log(text, ok ? "ok" : "failed"); toast(ok ? "ok" : "failed", text); }
    return post("/api/actions", { action: action, project: project, service: service || "", also: also, app: app })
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

  // A dialog gives the focus back to what opened it, found again by its data-key: a
  // poll can replace the button meanwhile.
  function openerOf(el) {
    el = el || document.activeElement;
    return el && el !== document.body ? { node: el, key: el.dataset.key || "" } : null;
  }

  // sentence is a message as a person reads it: the words of a tool begin small. A path
  // stays as it is.
  function sentence(text) { return /^[a-z]/.test(text) ? text.charAt(0).toUpperCase() + text.slice(1) : text; }

  function focusBack(o) {
    if (!o) return;
    var el = o.node.isConnected ? o.node : o.key && keyed(o.key);
    // an item inside a closed menu cannot take focus: use the menu's button. What the dialog
    // did can take its button away: then it is the first action of the row
    if ((!el || !el.offsetParent) && o.key) {
      var menuKey = o.key.replace(/\/menu\/[^/]+$/, "/menu");
      el = keyed(menuKey) || el || besideKey("view-" + state.view, o.key);
    }
    if (el) el.focus();
  }

  // runAddress is the page of a run, at one of its steps.
  function runAddress(project, id, step) {
    return "#environment/" + encodeURIComponent(project) + "/runs/" + id + (step ? "/" + encodeURIComponent(step) : "");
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
      if (act) { if (act.dataset.ask && !isBusy(act)) window.sfAsk.open(act); else clickAction(act); return; }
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

  // A click elsewhere closes it. The question before a stop of the proxy is not elsewhere:
  // the switch gets the focus back.
  function leaveEngine(e) { if (!e.target.closest(".engine, dialog")) closeEngine(false); }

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
    document.addEventListener("click", leaveEngine);
    document.addEventListener("keydown", function (e) {
      if (e.key !== "Escape" || e.defaultPrevented || document.querySelector("dialog[open]")) return;
      if (closeEngine(true) || showActivity(false, true)) e.preventDefault();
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
    BRANCHES.forEach(function (v) { document.getElementById("view-" + v).addEventListener("click", onAction); });
    function onAction(e) {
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
      if ((el = on("[data-dismiss-run]"))) { dismissRun(el.dataset.project, Number(el.dataset.dismissRun)); return; }
      if ((el = on("button[data-ask]"))) { if (!isBusy(el)) window.sfAsk.open(el); return; }
      if ((el = on("button[data-repo-action]"))) { if (!isBusy(el)) runRepoAction(el); return; }
      if ((el = on("button[data-action]"))) { clickAction(el); return; }
      if ((el = on("[data-copy]"))) copyFrom(el);
    }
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
    var left = t.right - w;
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

  // --- Views, Settings and what the controls of a repository do ------------------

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
  var views = ["environments", "environment", "processes", "repos", "disk", "settings", "project"];
  var viewTitles = { environments: "Environments", environment: "Environments", processes: "Processes", repos: "Repositories", disk: "Disk", settings: "Settings", project: "Repositories" };
  var oldViews = { instances: "environments", cleanup: "disk" }; // links from before the views had these names

  // #project/NAME?... is the Project page and #environment/PROJECT... the page of a
  // branch (repository.js and branch.js read the rest of the hash).
  function viewFromHash() {
    var h = location.hash.replace(/^#/, "");
    if (/^project\/./.test(h)) return "project";
    if (/^environment\/./.test(h)) return "environment";
    h = oldViews[h] || h;
    return views.indexOf(h) >= 0 ? h : "environments";
  }

  // setView shows a view. Each one is a step in the history, so Back and Forward
  // walk through them; the first one of the page is not.
  function setView(view, first) {
    if (views.indexOf(view) < 0) view = "environments";
    state.view = view;
    closeMenus(false);
    if (view !== "project" && view !== "environment" && (viewFromHash() !== view || !location.hash)) {
      try { history[first ? "replaceState" : "pushState"](null, "", "#" + view); } catch (e) { /* ignore */ }
    }
    document.querySelectorAll(".side-item").forEach(function (b) {
      var on = b.dataset.view === ({ project: "repos", environment: "environments" }[view] || view); // a page belongs to its list
      if (on) b.setAttribute("aria-current", "page"); else b.removeAttribute("aria-current");
      b.tabIndex = on ? 0 : -1;
    });
    views.forEach(function (v) { document.getElementById("view-" + v).hidden = v !== view; });
    document.querySelectorAll(".page-tools").forEach(function (t) { t.hidden = t.dataset.for !== view; });
    document.getElementById("view-title").textContent = viewTitles[view];
    document.getElementById("topbar-title").textContent = viewTitles[view];
    document.getElementById("page-head").hidden = view === "environment" || view === "project"; // they have a head of their own
    var content = document.getElementById("content");
    content.dataset.view = view; // for the styles, see app.css
    content.scrollTop = 0;
    if (window.navigation) { // not every browser says if there is a way back
      document.getElementById("nav-back").disabled = !window.navigation.canGoBack;
      document.getElementById("nav-forward").disabled = !window.navigation.canGoForward;
    }
    if (view === "repos") window.sfRepositories.refresh();
    if (view === "disk") { loadCleanup(); loadDisk(); }
    if (view === "settings") loadSettings();
    var pages = { project: window.sfRepository, environment: window.sfBranch }, at = document.activeElement;
    Object.keys(pages).forEach(function (p) { if (p !== view && pages[p]) pages[p].leave(); });
    if (pages[view]) pages[view].enter();
    else if (!first && (at === document.body || !seen(at))) document.getElementById("view-title").focus({ preventScroll: true }); // what had the focus went away with the last view
  }

  // showAddress shows the view of the address. #start-a-branch is no view: it opens that
  // dialog over Environments. The menu of the Mac goes there. No element has it as its id,
  // so the browser leaves the focus alone.
  function showAddress(first) {
    var asks = location.hash === "#start-a-branch";
    if (asks) try { history.replaceState(null, "", "#environments"); } catch (e) { /* ignore */ }
    setView(viewFromHash(), first);
    if (asks) window.sfStart.open();
  }

  function readSettings() {
    return fetch("/fragments/settings", { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("status " + r.status); return r.text(); });
  }

  function loadSettings(keepFocus) {
    readSettings().then(function (html) {
      var body = document.getElementById("settings-body");
      var hadFocus = body.contains(document.activeElement);
      body.innerHTML = html;
      // the form was replaced: put focus on the field to add the next folder
      if (hadFocus && !keepFocus) { var f = body.querySelector('form[data-config-op="add-root"] input'); if (f) f.focus(); }
      countFolders(500);
    }).catch(function () { /* the last page stays, and the banner says when nobody answers */ });
  }

  // countFolders waits for the scan that has the number of a new folder. A person can be in a
  // field by then, so it writes only the numbers. It asks until each folder has one, also when
  // an answer fails.
  function countFolders(wait) {
    if (!document.querySelector("#settings-body [data-scanning]")) return;
    setTimeout(function () {
      readSettings().then(function (html) {
        var news = document.createElement("template");
        news.innerHTML = html;
        news.content.querySelectorAll(".folder-count").forEach(function (n) {
          var el = keyedIn("#settings-body", n.dataset.key);
          if (el) el.replaceWith(n);
        });
        countFolders(500);
      }).catch(function () { countFolders(3000); });
    }, wait);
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
        window.sfRepositories.refresh(); // other folders, other repositories
      })
      .catch(function (e) { err.textContent = e.message; });
  }

  // --- Secrets table (design D14) ---------------------------------------------
  // Names, references and statuses only: the server never sends a value and
  // the page has no field for one. Set value... opens a native dialog on this
  // Mac; the page only learns whether it stored. state.secrets holds the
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
    Object.keys(state.secrets).forEach(function (key) {
      var b = keyedIn("#rp-config", key);
      if (!b) return;
      b.setAttribute("aria-disabled", "true"); // not disabled: a disabled button loses the focus a render would restore
      var want = state.secrets[key];
      if (!b.classList.contains("menu-item") && b.textContent !== want) b.textContent = want;
    });
  }

  function finishSecretCall(key, label) {
    delete state.secrets[key];
    var b = keyedIn("#rp-config", key);
    if (b) { b.removeAttribute("aria-disabled"); if (!b.classList.contains("menu-item")) b.textContent = label; }
    refreshPage();
  }

  function checkSecrets(btn) {
    var key = btn.dataset.key, repo = btn.dataset.repo, name = repo.split("/").pop();
    if (state.secrets[key]) return;
    state.secrets[key] = "Checking\u2026";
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
    if (state.secrets[key]) return;
    state.secrets[key] = "Set value\u2026";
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
    refreshPage();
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
        if (b.ok) { document.getElementById("secret-dialog").close(); refreshPage(); loadSettings(true); }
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
          refreshPage(); loadSettings(true);
        })
        .catch(function (e) { toast("failed", e.message); und.close(); });
    });
  }

  // fmtDur must match dashboard/runcard.go durText: 320 ms, 41 s, 1 m 5 s (the CLI formats durations on its own).
  function fmtDur(ms) {
    if (ms < 1000) return Math.round(ms) + " ms";
    var s = Math.round(ms / 1000);
    if (s < 60) return s + " s";
    var m = Math.floor(s / 60);
    return m + " m " + (s % 60) + " s";
  }

  // Starts in flight, by the data-key of their button. A poll can write the button again, and
  // the person can be in another view when a start ends. So paintStarts looks at all of them:
  // the ones that work, with the text beside them, and the ones that do not any more.
  function paintStarts() {
    var texts = [];
    document.querySelectorAll("[data-repo-action]").forEach(function (b) {
      var s = state.starts[b.dataset.key];
      working(b, s ? s.busy : "");
      if (!s) return;
      var anchor = b.closest(".menu-anchor") || b, p = anchor.previousElementSibling; // an item is hidden once its menu closes
      if (!p || !p.classList.contains("row-progress")) {
        p = document.createElement("span");
        p.className = "row-progress";
        p.setAttribute("aria-live", "polite");
        anchor.insertAdjacentElement("beforebegin", p);
      }
      if (p.textContent !== s.text) p.textContent = s.text;
      texts.push(p);
    });
    document.querySelectorAll(".row-progress").forEach(function (p) { if (texts.indexOf(p) < 0) p.remove(); });
  }

  // progressText turns a compose line ("Container sf-x-1-web-1 Waiting")
  // into "waiting for web to be healthy"; other lines pass through.
  function progressText(line) {
    var m = line.match(/^\s*Container\s+\S+-([A-Za-z0-9_.]+)-\d+\s+(\w+)/);
    if (!m) return line.trim();
    var verbs = { Waiting: "waiting for " + m[1] + " to be healthy", Healthy: m[1] + " is healthy", Starting: "starting " + m[1],
      Started: m[1] + " started", Created: m[1] + " created", Creating: "creating " + m[1], Running: m[1] + " running" };
    return verbs[m[2]] || m[1] + " " + m[2].toLowerCase();
  }

  // postLines posts an action. A long one answers with an object for each thing that
  // happens (newline-delimited JSON), the last one with ok. The others have only that one.
  // A line before the person agreed is no answer: it only goes to the log.
  function postLines(body, each) {
    return post("/api/actions", body).then(function (r) {
      if ((r.headers.get("Content-Type") || "").indexOf("ndjson") === -1) {
        return r.json().then(function (b) {
          var ok = r.ok && b.ok !== false;
          each({ ok: ok, atOnce: true, message: b.message || (ok ? "ok" : "refused (status " + r.status + ")") });
        });
      }
      var reader = r.body.getReader(), dec = new TextDecoder(), buf = "", ended = false;
      function one(line) {
        if (!line.trim()) return;
        var o = JSON.parse(line);
        ended = o.ok !== undefined;
        each(o);
      }
      function pump() {
        return reader.read().then(function (res) {
          if (res.done) {
            one(buf);
            if (!ended) throw new Error("the dashboard stopped before it was done");
            return;
          }
          buf += dec.decode(res.value, { stream: true });
          var i;
          while ((i = buf.indexOf("\n")) >= 0) { one(buf.slice(0, i)); buf = buf.slice(i + 1); }
          return pump();
        });
      }
      return pump();
    });
  }

  // runRepoAction posts start / fetch / worktree-add / reset. A start and a reset take
  // minutes, and answer with a line for each thing that happens: they go to Activity and
  // beside the button. asked is the dialog that a reset comes from (ask.js): the row says
  // nothing until the person agreed in macOS.
  function runRepoAction(btn, asked) {
    var d = btn.dataset;
    if (d.confirm && !window.confirm(d.confirm)) return;
    var body = { action: d.repoAction, repo: d.repo, path: d.path || "", branch: d.branch || "" };
    if (d.fromMain) body.from_main = true;
    if (d.project) body.project = d.project; // the checkout can be on another branch by now
    var name = d.repo.split("/").pop();
    var what = d.branch || (d.path && d.path !== d.repo ? d.path.split("/").pop() : "");
    var label = (d.project ? branchName(d.project) : name + (what ? ":" + what : "")) + " " + d.repoAction;
    var now = null; // while it is on its way
    var busy = { start: "Starting\u2026", reset: "Resetting\u2026", fetch: "Fetching\u2026", "worktree-add": "Creating\u2026" }[d.repoAction];
    function begin() {
      now = state.starts[d.key] = { text: busy.toLowerCase(), busy: busy };
      log(label + ": started");
      paintStarts();
    }
    if (!asked) begin();
    return postLines(body, function (o) {
      if (o.approved) {
        if (!now) begin();
        if (asked) asked.approved();
        poll(); // the state of the branch says it
      } else if (!now) {
        if (o.ok === undefined) log(label + ": " + o.line); else asked.refused(o); // then nothing happened
      } else if (o.atOnce) {
        log(label + ": " + o.message, o.ok ? "ok" : "failed");
        toast(o.ok ? "ok" : "failed", label + ": " + o.message);
      } else if (o.line !== undefined) {
        log(label + ": " + o.line);
        now.text = progressText(o.line);
        paintStarts();
      } else if (o.ok === undefined) { // the run began, or one of its steps (design.md D12)
        if (o.run) poll(); // now with the steps of the run
      } else {
        log(label + ": " + (o.ok ? "done - " : "failed - ") + o.message, o.ok ? "ok" : "failed");
        // the page of the run has the step and its log; the toast names the step
        toast(o.ok ? "ok" : "failed", o.ok && d.project ? label + " is done" : o.ok || !o.failed_step ? label + ": " + o.message : label + " failed at step " + o.failed_step);
      }
    })
      .catch(function (e) {
        if (!now) { asked.refused({ ok: false, message: e.message }); return; }
        log(label + ": " + e.message, "failed");
        toast("failed", label + ": " + e.message);
      })
      .then(function () {
        if (!now) return;
        delete state.starts[d.key];
        paintStarts();
        return poll();
      });
  }

  // removeBranch removes an environment with its data. While it goes, the server says so
  // in the state of the branch.
  function removeBranch(btn, asked) {
    var project = btn.dataset.project, what = branchName(project), begun = false;
    function tell(ok, text) { log(text, ok ? "ok" : "failed"); toast(ok ? "ok" : "failed", text); }
    return postLines({ action: "remove", project: project }, function (o) {
      if (o.approved) {
        begun = true;
        asked.approved();
        poll();
      } else if (o.line !== undefined) log(what + ": " + o.line);
      else if (!begun) asked.refused(o);
      else if (!o.ok) tell(false, what + " was not removed: " + o.message);
      else {
        tell(true, what + " removed, with its data");
        if (location.hash.indexOf("#environment/" + encodeURIComponent(project)) === 0) location.hash = "#environments"; // its page is gone too
      }
    }).catch(function (e) {
      if (begun) tell(false, what + ": " + e.message); else asked.refused({ ok: false, message: e.message });
    }).then(function () {
      if (begun) return poll();
    });
  }

  function wireViews() {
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
    window.addEventListener("hashchange", function () { showAddress(); });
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
    showAddress(true);
    if (state.view !== "repos") window.sfRepositories.refresh(); // for the count in the sidebar
  }

  // A button with data-run posts its command to /api/run. The server checks it
  // against its allowlist, and a native dialog asks before anything that deletes
  // data. inFlight has the commands still running. Every button with the same one is
  // busy until it ends, also one that a poll writes meanwhile: a second click cannot
  // start it twice.
  var inFlight = {};

  function paintCommands() {
    document.querySelectorAll("[data-run]").forEach(function (b) { working(b, inFlight[b.dataset.run] ? "Running\u2026" : ""); });
  }

  function runCommand(btn) {
    var cmd = btn.dataset.run;
    if (inFlight[cmd]) return;
    var row = btn.closest("[data-project]");
    var project = row ? row.dataset.project : "";
    inFlight[cmd] = true;
    paintCommands();
    log("run: " + cmd);
    post("/api/run", { command: cmd, project: project })
      .then(function (r) { return r.text().then(function (t) { try { return JSON.parse(t); } catch (e) { return { message: t }; } }); })
      .then(function (res) {
        var msg = res.message || "";
        if (msg.indexOf("\n") >= 0) {
          log("run: " + cmd + ": " + (res.ok ? "done" : "failed"), res.ok ? "ok" : "failed", msg);
          toast(res.ok ? "ok" : "failed", cmd + ": " + (res.ok ? "done" : "failed") + ", with its output in Activity");
          showActivity(true);
        } else {
          log("run: " + msg, res.ok === false ? "failed" : "ok");
          toast(res.ok === false ? "failed" : "ok", cmd + ": " + (msg || (res.ok === false ? "failed" : "done")));
        }
      })
      .catch(function (err) { log("run: " + err.message, "failed"); toast("failed", cmd + ": " + err.message); })
      .then(function () {
        delete inFlight[cmd];
        paintCommands();
        poll();
      });
  }

  // --- Live mode (add-live-mode D14, D20, D21) -------------------------------
  // Every [data-live-op] button posts /api/live: a Live switch, Resume, the
  // cleanup callouts' Clean up and Keep. The server opens the native dialogs;
  // a refusal or a missing dialog comes back as a message (and, for turning
  // live mode on, the command to run in a terminal). liveBusy holds the calls in
  // flight by what they are about: a page can have two switches for one
  // repository, and only one of them asks. As for the other actions, a busy
  // button is not disabled: it would lose the focus.
  var liveBusy = {};
  function liveOf(d) { return d.repo + "\n" + (d.path || ""); }

  function paintLive() {
    document.querySelectorAll("[data-live-op]").forEach(function (b) {
      if (liveBusy[liveOf(b.dataset)]) b.setAttribute("aria-disabled", "true"); else b.removeAttribute("aria-disabled");
    });
  }

  function afterLive() {
    forgetPart("rp-config"); // a cancelled dialog leaves the control as the server has it
    poll();
  }

  function finishLive(res) {
    var msg = res.message || (res.ok ? "done" : "refused"), fine = res.ok || /^cancelled/.test(msg);
    log("live: " + msg, fine ? "ok" : "failed", !fine && res.command); // the way without a dialog
    if (fine) toast("ok", msg);
    else {
      msg = msg.split("\n")[0];
      toast("failed", res.command ? msg.replace(/\.$/, "") + ". Activity has the command for a terminal." : msg);
    }
  }

  function liveOp(btn) {
    var d = btn.dataset, of = liveOf(d);
    if (btn.disabled || liveBusy[of]) return;
    liveBusy[of] = true;
    paintLive();
    var body = { repo: d.repo, op: d.liveOp };
    if (d.path) body.path = d.path;
    return post("/api/live", body)
      .then(function (r) { return r.text().then(function (t) { try { return JSON.parse(t); } catch (e) { return { message: t }; } }); })
      .then(finishLive)
      .catch(function (err) { log("live: " + err.message, "failed"); toast("failed", err.message); })
      .then(function () {
        delete liveBusy[of];
        paintLive();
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
      .then(finishLive)
      .catch(function (err) { toast("failed", "cleanup: " + err.message); })
      .then(afterLive);
  }

  function wireLive() {
    document.addEventListener("click", function (e) {
      var b = e.target.closest("[data-live-op]");
      if (b) liveOp(b);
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
      if (btn) runCommand(btn);
    });
  }

  function start() {
    state.sort = recall("stackfork:sort") || "rank";
    // what the first page has: a poll that brings the same writes nothing
    ["tree-pills", "tree-list", "engine-face", "engine-body", "status-engine", "count-environments", "proc-pills", "proc-list", "count-processes"].forEach(function (id) {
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
    wireShell();
    wireViews();
    wireSecretDialogs();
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

  // The pages with a script of their own use these helpers instead of posting themselves.
  window.sfDash = { post: post, toast: toast, log: log, poll: poll, recall: recall, remember: remember, setBusy: setBusy, setView: setView, postLines: postLines, progressText: progressText, sentence: sentence, copyText: copyText, runRepoAction: runRepoAction, removeBranch: removeBranch, runAction: runAction, clickAction: clickAction, branchName: branchName, keyed: keyed, openerOf: openerOf, focusBack: focusBack, postSecretCheck: postSecretCheck, runAddress: runAddress, writePart: writePart, writeParts: writeParts, forgetPart: forgetPart, fmtDur: fmtDur, agoText: agoText,
    checkSecrets: checkSecrets, setSecretValue: setSecretValue, postCleanup: postCleanup };

  // The script tests load this file in Node and ask for the functions they
  // exercise; a browser never defines __sfExport.
  if (typeof window.__sfExport === "function") {
    window.__sfExport({ state: state, fmtDur: fmtDur, paintStarts: paintStarts, noteLiveRuns: noteLiveRuns, liveOp: liveOp, paintSecrets: paintSecrets,
      runRepoAction: runRepoAction, removeBranch: removeBranch, twigShown: twigShown, narrowTree: narrowTree, sortTree: sortTree, writePart: writePart, forgetPart: forgetPart, wireActions: wireActions, clickAction: clickAction, runCommand: runCommand, poll: poll, showAddress: showAddress, setView: setView, loadSettings: loadSettings, leaveEngine: leaveEngine, openerOf: openerOf, focusBack: focusBack });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start);
  } else {
    start();
  }
})();
