// How a repository starts, as a drawing: window.sfProjectWorkflow.render(el, project, opts).
//
//   render(el, project, {mode, checkout, node, project, onSelect(id|null), onMode(mode)})
//
// Draws project.workflow[mode] (the Graph in docs/design/project-page/api.md) from the first
// step to the entry of the app. The last run of the chosen checkout is on it, with its path
// in the colour of the branch, and a panel says all about one step. A part is written again
// only when it changed, so a poll keeps the focus, the scroll and the panel.
(function () {
  "use strict";

  function esc(s) {
    return String(s == null ? "" : s).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }
  // A state as everywhere else on the page: a shape and a word.
  function state(c, label, title) {
    return '<span class="state state-' + c[0] + '"' + (title ? ' title="' + esc(title) + '"' : "") + ">" + (c[1] ? '<svg class="g g-' + c[0] + '" aria-hidden="true" focusable="false"><use href="#g-' + c[1] + '"/></svg>' : "") + label + "</span>";
  }
  function icon(name) { return '<svg class="i" aria-hidden="true" focusable="false"><use href="#i-' + name + '"/></svg>'; }
  // What the plan says about a step: the class and the shape for the ones to look at, and
  // the words for the panel.
  var PLAN = {
    "at-start": ["", "", "", "stackfork does it before anything else runs"],
    verified: ["", "", "", "recorded and verified"],
    trusted: ["", "", "", "trusted on this machine"],
    untrusted: ["attention", "half", "Not trusted", "not trusted on this machine yet"],
    draft: ["attention", "half", "Draft", "a draft: a start skips it until your agent verifies it"],
    unverified: ["attention", "half", "Not verified", "not verified in this mode, or changed since then"],
    derived: ["", "", "", "read from the files, nobody recorded it"]
  };
  var RUN = {
    succeeded: ["ok", "dot", "Succeeded"], failed: ["failed", "slash", "Failed"], skipped: ["off", "ring", "Skipped"],
    running: ["busy", "arc", "Running"], pending: ["off", "", "Not reached"]
  };
  // Only a guessed seed or migration waits for the agent. The other steps of a plan that is not
  // verified run.
  function planOf(n) { return PLAN[n.plan_state === "draft" && !n.skip_reason ? "unverified" : n.plan_state] || PLAN.derived; }
  var ICON = { stackfork: icon("stack"), docker: icon("box"), host: icon("laptop") };

  function whereOf(n) { return n.where === "host" ? "host" : n.where === "docker" ? "docker" : "stackfork"; }
  function whereText(n) {
    var w = whereOf(n);
    return w === "stackfork" ? "stackfork" : w === "host" ? "this machine" : "Docker" + (n.on === "one-off" ? ", in a container of its own" : n.service ? ", service " + n.service : "");
  }
  // dur has a decimal under a minute: most steps take some seconds.
  function dur(ms) { return ms < 1000 || ms >= 59950 ? window.sfDash.fmtDur(ms) : (ms / 1000).toFixed(1).replace(".0", "") + " s"; }
  function whenText(n) {
    var when = { data: "when the data volume is new", schema: "when the migrations changed", deps: "when a lock file changed" }[n.once] || "at every start";
    return when + (n.once === "deps" && whereOf(n) === "host" ? ", or its packages are not there" : "");
  }
  function shq(s) { return "'" + String(s).replace(/'/g, "'\\''") + "'"; }

  // ---- graph helpers -------------------------------------------------------
  function index(graph) {
    var g = { nodes: {}, out: {}, inn: {}, group: {} }, been = {};
    graph.nodes.forEach(function (n) { g.nodes[n.id] = n; g.out[n.id] = []; });
    graph.edges.forEach(function (e) { g.out[e.from].push(e); g.inn[e.to] = 1; });
    graph.parallel.forEach(function (grp) { grp.forEach(function (id) { g.group[id] = grp; }); });
    // A line back to a step of the same way goes: who follows it never comes to an end.
    function ahead(id) {
      been[id] = "on the way";
      g.out[id] = g.out[id].filter(function (e) {
        if (!been[e.to]) ahead(e.to);
        return been[e.to] !== "on the way";
      });
      been[id] = "done";
    }
    graph.nodes.forEach(function (n) { if (!been[n.id]) ahead(n.id); });
    return g;
  }
  // pathOf lists id and every step that can come after it.
  function pathOf(g, id, list) {
    if (list.indexOf(id) < 0) {
      list.push(id);
      g.out[id].forEach(function (e) { pathOf(g, e.to, list); });
    }
    return list;
  }
  // findJoin is the first step where the branches of a decision meet again.
  function findJoin(g, edges) {
    var ways = edges.map(function (e) { return pathOf(g, e.to, []); });
    return ways[0].filter(function (id) { return ways.every(function (w) { return w.indexOf(id) >= 0; }); })[0] || null;
  }

  // ---- canvas --------------------------------------------------------------
  function edge(reached, label, cls) {
    return '<span class="pw-edge' + (cls ? " " + cls : "") + '" data-reached="' + (reached ? 1 : 0) + '">' +
      (label ? '<span class="pw-edge-label">' + label + "</span>" : "") + "</span>";
  }
  // badge is what a card says on its right: how the step went in the run that shows, or what
  // to look at in the plan. A run can pass a step that it has no entry for: the plan got the
  // step later, or there was nothing to do in it.
  function badge(n, rs, run, passed) {
    if (run && (rs || !passed)) {
      var c = RUN[(rs || {}).state] || RUN.pending, t = rs && rs.state !== "skipped" ? dur(rs.ms) : "";
      return state(c, t && c[1] ? '<span class="sr-only">' + c[2] + " </span>" + esc(t) : c[2], c[2] + (rs && rs.reason ? ": " + rs.reason : ""));
    }
    var p = planOf(n);
    return p[2] && !run ? state(p, p[2], p[3]) : n.skip_reason ? state(["off", ""], esc(n.skip_reason)) : "";
  }

  // canvas builds the flow. ctx: {g, mode, modes, run, ids[]}; returns {html, ids}.
  function canvas(graph, mode, modes, run) {
    var g = index(graph), ids = [];
    function rstate(id) { return run && run.steps[id] || null; }
    function ran(id) { return /^(succeeded|failed|running)$/.test((rstate(id) || {}).state); }
    // The run came to a step when the step has a state, or when the run came to one after it.
    function went(id) {
      var r = rstate(id), after = g.out[id];
      return !run || (r ? r.state !== "pending" : g.nodes[id].kind === "terminal" && !after.length ? run.outcome === "succeeded" : after.some(function (e) { return went(e.to); }));
    }

    // card is one step. One of the other mode is no control: its branch has a button.
    function card(n, live) {
      var rs = live ? rstate(n.id) : null, passed = went(n.id), says = badge(n, rs, live ? run : null, passed);
      if (live) ids.push(n.id);
      return '<button type="button" class="pw-node" data-node="' + esc(n.id) + '" data-where="' + whereOf(n) + '" data-state="' + (rs ? esc(rs.state) : live && !passed ? "pending" : "") + '"' +
        (live ? ' data-fk="n:' + esc(n.id) + '"' : ' tabindex="-1" aria-hidden="true"') + ' aria-pressed="false">' +
        '<span class="pw-node-icon" title="' + esc(whereText(n)) + '">' + ICON[whereOf(n)] + '</span><span class="pw-node-id"><span class="pw-node-title">' + esc(n.title) + '</span><span class="sr-only">, ' + esc(whereText(n)) + ', </span>' +
        '<span class="pw-node-cmd" title="' + esc(n.command_expanded || n.command) + '">' + esc(n.command) + "</span></span>" + says + "</button>";
    }

    // walk writes the chain from id to a stop id. A line is a taken one when the run came to
    // the node at its end.
    function walk(id, stop, active, first) {
      var html = "", cur = id, started = !first;
      function line(to, label) { html += started ? edge(active && went(to), label) : ""; started = true; }
      while (cur && cur !== stop) {
        var n = g.nodes[cur], next = (g.out[cur][0] || {}).to;
        if (n.kind === "terminal") {
          if (!g.inn[n.id]) {
            html += '<span class="pw-terminal pw-start">' + (run ? '<span class="pw-key" aria-hidden="true"></span>Start, run ' + esc(run.id) + " of " + esc(run.of) : "Start") + "</span>";
            started = true; cur = next; continue;
          }
          line(n.id);
          html += '<span class="pw-terminal pw-ready" data-on="' + (active && went(n.id) ? 1 : 0) + '"' + (n.entry_url ? ' title="' + esc(n.entry_url) + '"' : "") + ">Ready" + (n.label ? " at " + esc(n.label) : "") + "</span>";
          break;
        }
        if (n.kind === "decision") {
          line(n.id);
          html += '<span class="pw-decision">' + esc(n.label) + "</span>";
          var edges = g.out[n.id], isMode = edges.every(function (e) { return modes.indexOf(e.label) >= 0; });
          var join = findJoin(g, edges); // none for the modes: each has an end of its own
          var aside = edges.filter(function (e) { return e.to !== join; }); // the branches with steps of their own
          var split = edges.map(function (e) {
            var lbl = e.label, on;
            if (isMode) {
              on = active && lbl === mode;
              return '<div class="pw-branch pw-mode-branch" data-on="' + (on ? 1 : 0) + '" data-in="' + (on && went(e.to) ? 1 : 0) + '" data-mode="' + esc(lbl) + '"' + (on ? "" : ' data-mode-to="' + esc(lbl) + '"') + ">" +
                edge(on && went(e.to), '<button type="button" class="pw-branch-btn" data-fk="m:' + esc(lbl) + '" data-mode-to="' + esc(lbl) + '" aria-pressed="' + (lbl === mode) + '">' + esc(lbl) + "</button>", "pw-edge-tall") + walk(e.to, null, on, true) + "</div>";
            }
            if (e.to === join) { // nothing on it: the run took it when it came to the join without a step of the others
              on = active && went(join) && !(run && aside.some(function (o) { return ran(o.to); }));
              return '<div class="pw-branch pw-branch-skip" data-in="' + (on ? 1 : 0) + '" data-out="' + (on ? 1 : 0) + '">' + edge(on, esc(lbl), "pw-edge-tall") +
                '<span class="pw-skip-note">skip ' + esc(g.nodes[aside[0].to].title) + (n.skip_reason ? '<span class="pw-dim">, ' + esc(n.skip_reason) + "</span>" : "") + "</span>" + edge(on, "", "pw-edge-grow") + "</div>";
            }
            on = active && (!run || ran(e.to));
            var out = on && went(join);
            return '<div class="pw-branch" data-in="' + (on ? 1 : 0) + '" data-out="' + (out ? 1 : 0) + '">' + edge(on, esc(lbl), "pw-edge-tall") + walk(e.to, join, active, true) + edge(out, "", "pw-edge-grow") + "</div>";
          });
          // one branch with steps and one without: the first goes straight down, the other around it
          var bypass = aside.length === 1;
          if (bypass && edges[0].to === join) split.reverse();
          html += '<div class="pw-split' + (isMode ? " pw-modes" : "") + (bypass ? " pw-bypass" : "") + '" role="group" aria-label="' + esc(n.label) + '">' + split.join("") + "</div>";
          cur = join; continue;
        }
        var grp = g.group[n.id];
        if (grp) {
          line(n.id, "start together");
          grp.forEach(function (m) { g.out[m].forEach(function (e) { if (!g.group[e.to]) next = e.to; }); }); // the step after the group
          html += '<div class="pw-split pw-parallel" role="group" aria-label="Host apps that start together">' + grp.map(function (m) {
            var on = active && went(m), out = on && went(next);
            return '<div class="pw-branch" data-in="' + (on ? 1 : 0) + '" data-out="' + (out ? 1 : 0) + '">' + edge(on, "", "pw-edge-short") + card(g.nodes[m], active) + edge(out, "", "pw-edge-grow") + "</div>";
          }).join("") + "</div>";
        } else {
          line(n.id);
          html += card(n, active);
        }
        cur = next;
      }
      return html;
    }

    var out = walk(graph.nodes.filter(function (n) { return !g.inn[n.id]; })[0].id, null, true, true);
    return { html: '<div class="pw-flow' + (run ? " pw-ran fork-" + (run.lane || 0) : "") + '">' + out + "</div>", ids: ids };
  }

  // ---- panel ---------------------------------------------------------------
  function recordCmd(n) {
    var c = "stackfork learn record step --id " + n.id + " --kind " + n.step_kind;
    if (n.once) c += " --once " + n.once;
    if (n.where === "host") c += " --on host";
    if (n.on === "one-off") c += " --on one-off";
    if (n.service) c += " --service " + n.service;
    return c + " --cmd " + shq(n.command_raw || n.command || "");
  }
  function panel(n, rs, run, project) {
    var p = planOf(n), c = rs && (RUN[rs.state] || RUN.pending), log = rs && (rs.log_tail || rs.reason), runs = n.recent_runs || [];
    function row(name, text) { return text ? "<div><dt>" + name + "</dt><dd>" + text + "</dd></div>" : ""; }
    var history = runs.length ? '<h4 class="pw-panel-h">Runs of this step</h4><ol class="pw-panel-runs">' + runs.map(function (r) {
      var rc = RUN[r.state] || RUN.pending;
      return '<li><span class="mono">run ' + esc(r.id) + "</span>" + state(rc, rc[2], r.reason) + "<span>" + (r.ms ? esc(dur(r.ms)) : "") + '</span><span class="pw-dim">' + (r.started_at ? esc(window.sfDash.agoText(r.started_at)) : "") + "</span></li>"; // a run that did not reach it has no time
    }).join("") + "</ol>" : "";
    var rec = recordCmd(n);
    return '<div class="pw-panel-head"><h3 class="pw-panel-title mono" tabindex="-1" data-fk="panel-title">' + esc(n.title) + "</h3>" + (c ? state(c, c[2]) : p[2] ? state(p, p[2]) : "") +
      '<button type="button" class="icon-btn" data-fk="close" data-close-panel aria-label="Close" title="Close">' + icon("close") + "</button></div>" +
      '<dl class="pw-panel-dl">' + row("Runs in", esc(whereText(n))) + row("Took", rs && rs.ms ? esc(dur(rs.ms)) : "") + row("Runs", whenText(n)) + row("Trust", esc(p[3])) + row("Comes from", esc(n.source)) +
      row("Skipped", esc(rs && rs.state === "skipped" && rs.reason || n.skip_reason)) + "</dl>" +
      (n.command ? '<h4 class="pw-panel-h">Command</h4><pre class="mono-log pw-panel-cmd">' + esc(n.command) + "</pre>" : "") +
      (n.command_expanded && n.command_expanded !== n.command ? '<h4 class="pw-panel-h">As stackfork runs it</h4><pre class="mono-log pw-panel-cmd">' + esc(n.command_expanded) + "</pre>" : "") +
      (rs && rs.state === "failed" && log ? '<h4 class="pw-panel-h">Log</h4><pre class="mono-log pw-panel-log" tabindex="0" data-fk="log" aria-label="Log of ' + esc(n.id) + '">' + esc(log) + "</pre>" : "") + history +
      '<details class="pw-panel-change" data-fk="change"><summary>Change this step</summary><p>Your agent records the steps with <code>stackfork learn</code>. You read and trust them.</p><p class="command-row"><code class="mono">' + esc(rec) + '</code><button type="button" class="btn btn-ghost" data-fk="copy" data-copy="' + esc(rec) + '">Copy</button></p></details>' +
      '<div class="pw-panel-foot">' + (run && project ? '<a class="btn" data-fk="run" href="#environment/' + encodeURIComponent(project) + "/runs/" + esc(run.id) + (rs && rs.state !== "pending" ? "/" + encodeURIComponent(n.id) : "") + '">Open run ' + esc(run.id) + "</a>" : "") +
      (n.command ? '<button type="button" class="icon-btn icon-btn-line" data-fk="copy-cmd" data-copy="' + esc(n.command_expanded || n.command) + '" data-icon="1" aria-label="Copy the command" title="Copy the command">' + icon("copy") + "</button>" : "") + "</div>";
  }

  function listHTML(nodes, ids, run) {
    return ids.map(function (id) {
      var n = nodes[id], rs = run && run.steps[id];
      return '<li><code class="mono">' + esc(id) + "</code>: " + esc([whereText(n), n.command, (planOf(n))[3]].filter(Boolean).join("; ")) +
        (rs ? "; " + esc((RUN[rs.state] || RUN.pending)[2] + (rs.ms ? " in " + dur(rs.ms) : "") + (rs.reason ? ", " + rs.reason : "")) : "") + "</li>";
    }).join("");
  }

  function draftsHTML(nodes, ids) {
    var d = ids.filter(function (id) { return planOf(nodes[id]) === PLAN.draft; });
    return !d.length ? "" : '<div class="notice notice-attention">' + icon("warning") + '<div class="notice-text"><span class="notice-title">' +
      esc(d.join(", ")) + (d.length === 1 ? " is a draft" : " are drafts") + '</span><span class="notice-detail">A start skips a draft. Your agent verifies it once, and then it is recorded.</span></div></div>';
  }

  // navTarget is the card that an arrow key goes to, and undefined for another key.
  function navTarget(ids, cur, key) {
    var i = ids.indexOf(cur), k = { ArrowDown: i + 1, ArrowRight: i + 1, ArrowUp: i - 1, ArrowLeft: i - 1, Home: 0, End: ids.length }[key];
    return ids[Math.max(0, Math.min(ids.length - 1, k))];
  }

  // ---- render --------------------------------------------------------------
  var STATE = new WeakMap();
  var SKELETON =
    '<div data-region="drafts"></div><div class="pw-body" data-panel="0">' +
    '<div class="pw-canvas" role="group" aria-label="The steps of a start. The arrow keys move between them." data-region="canvas"></div>' +
    '<aside class="pw-panel" aria-label="About this step" data-region="panel" hidden></aside></div>' +
    '<details class="pw-disclosure"><summary>The steps as a list</summary><ol class="pw-steps-list" data-region="list"></ol></details>';

  function region(el, name) { return el.querySelector('[data-region="' + name + '"]'); }
  function setRegion(st, name, html) {
    if (st.r[name] === html) return false;
    st.r[name] = html;
    region(st.el, name).innerHTML = html;
    return true;
  }
  function focusKey(el) {
    var at = el.contains(document.activeElement) && document.activeElement.closest("[data-fk]");
    return at ? at.dataset.fk : null;
  }
  // focusOn gives the focus back to a control. A person who moves to a card opens its panel,
  // and this is no person.
  function focusOn(st, key) {
    var all = st.el.querySelectorAll("[data-fk]");
    for (var i = 0; i < all.length; i++) {
      if (all[i].dataset.fk !== key || document.activeElement === all[i]) continue;
      st.quiet = true;
      all[i].focus({ preventScroll: true });
      st.quiet = false;
    }
  }

  // currentRun is the last run of the checkout that is chosen, with its branch. One of the
  // other mode did not follow this plan, so it is never on it.
  function currentRun(project, opts, mode) {
    var co = project.checkouts.filter(function (c) { return c.key === opts.checkout; })[0], run = co && co.last_run;
    if (!run || run.mode !== mode) return null;
    var out = { of: co.branch, lane: co.lane };
    Object.keys(run).forEach(function (k) { out[k] = run[k]; });
    return out;
  }

  // paint marks the card that is chosen and writes its panel, and says if that was another
  // one. A log starts at its end, where the failure is. What a person scrolled or opened in
  // the panel stays over a poll.
  function paint(st) {
    var sel = st.sel, p = region(st.el, "panel"), cards = st.el.querySelectorAll(".pw-node");
    for (var i = 0; i < cards.length; i++) cards[i].setAttribute("aria-pressed", String(cards[i].tabIndex !== -1 && cards[i].dataset.node === sel));
    var same = st.shown === sel, log = p.querySelector(".pw-panel-log"), at = same && log ? log.scrollTop : -1, open = same && p.querySelector("details[open]");
    var written = setRegion(st, "panel", sel ? panel(st.nodes[sel], st.run && st.run.steps[sel], st.run, st.opts.project) : "");
    if (written) {
      log = p.querySelector(".pw-panel-log");
      if (log) log.scrollTop = at < 0 ? log.scrollHeight : at;
      if (open) p.querySelector("details").open = true;
    }
    st.shown = sel;
    p.hidden = !sel;
    st.el.querySelector(".pw-body").dataset.panel = sel ? "1" : "0";
    return written;
  }

  function select(st, id) {
    if (id === st.sel) return;
    st.sel = id;
    paint(st);
    st.opts.onSelect(id);
  }

  // cardOf is the card that an event is about. One of the other mode is no control: its branch
  // has a button.
  function cardOf(e) {
    var c = e.target.closest("[data-node]");
    return c && c.tabIndex !== -1 ? c : null;
  }
  function init(el) {
    var st = { el: el, r: {}, sel: null, ids: [] };
    el.innerHTML = SKELETON;
    el.addEventListener("click", function (e) {
      var c;
      if (e.target.closest("[data-close-panel]")) { close(st); return; }
      if ((c = e.target.closest("[data-mode-to]"))) { st.opts.onMode(c.getAttribute("data-mode-to")); return; }
      if (!(c = cardOf(e))) return;
      select(st, c.dataset.node);
      if (e.detail === 0) region(el, "panel").querySelector("[data-fk='panel-title']").focus({ preventScroll: true }); // Enter or Space moves into the panel
    });
    el.addEventListener("focusin", function (e) {
      var c = cardOf(e);
      if (c && !st.quiet) select(st, c.dataset.node);
    });
    el.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && st.sel) { e.preventDefault(); close(st); return; }
      var c = cardOf(e), to = c && navTarget(st.ids, c.dataset.node, e.key);
      if (!to) return;
      e.preventDefault();
      Array.prototype.forEach.call(el.querySelectorAll("[data-fk]"), function (n) {
        if (n.dataset.fk !== "n:" + to) return;
        n.focus();
        n.scrollIntoView({ block: "nearest", inline: "nearest" });
      });
    });
    return st;
  }
  function close(st) {
    var id = st.sel;
    st.sel = null;
    paint(st);
    st.opts.onSelect(null);
    focusOn(st, "n:" + id);
  }

  function render(el, project, opts) {
    var st = STATE.get(el), mode = opts.mode, graph = project.workflow[mode];
    if (!st) { st = init(el); STATE.set(el, st); }
    var fk = focusKey(el);
    var run = currentRun(project, opts, mode), c = canvas(graph, mode, project.modes, run);
    st.opts = opts;
    st.run = run;
    st.ids = c.ids;
    st.nodes = {};
    graph.nodes.forEach(function (n) { st.nodes[n.id] = n; });
    st.sel = c.ids.indexOf(opts.node) >= 0 ? opts.node : null; // the page keeps it in its address
    var changed = setRegion(st, "canvas", c.html);
    setRegion(st, "list", listHTML(st.nodes, c.ids, run));
    setRegion(st, "drafts", draftsHTML(st.nodes, c.ids));
    changed = paint(st) || changed;
    var way = st.mode && st.mode !== mode && region(el, "canvas").querySelector('.pw-mode-branch[data-on="1"]');
    if (way) way.scrollIntoView({ inline: "center", block: "nearest" }); // the other mode was chosen
    if (changed) focusOn(st, fk);
    st.mode = mode;
  }

  window.sfProjectWorkflow = { render: render, _canvas: canvas };
})();
