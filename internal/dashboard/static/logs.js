// The logs of a branch, on its page (tab Logs): #environment/PROJECT/logs and
// /logs/SERVICE. branch.js calls open() and close(), and poll() after every poll.
// One stream has the lines of every container and local app (GET /api/logs). This
// file keeps the newest ones in order and shows the ones that a person asks for.
(function () {
  "use strict";
  var KEEP = 2000, FIRST = 500;       // lines on the page, and lines of each service at first
  var MARKS = 4000, LINE_MARKS = 100; // what Find marks at most, on the page and in one line
  var SILENT = 5000;                  // a new stream that says nothing for so long has nothing to say
  var view = null;                    // the logs on the page, see open()
  var find = "", finder = null, level = "all";

  function $(id) { return document.getElementById(id); }
  function dash() { return window.sfDash; }

  // --- one line -------------------------------------------------------------------

  // clean takes away the colours of a terminal, and leaves the last state of a line
  // that an app wrote over and over, such as a progress bar.
  function clean(text) {
    text = text.replace(/\u001b(?:\[[0-?]*[ -\/]*[@-~]|\][^\u0007\u001b]*(?:\u0007|\u001b\\)?|[@-_])/g, "").replace(/\r+$/, "");
    return text.slice(text.lastIndexOf("\r") + 1).replace(/[\u0000-\u0008\u000b-\u001f\u007f]/g, "");
  }

  // levelOf finds the lines to look at. A log has no level of its own, so this reads
  // the text: a level in a field, a level as a word of its own, an answer 5xx, and
  // the lines of a stack under an error (before is the level of the line above).
  var FIELD = /(?:^|[\s{,])["']?(?:level|lvl|severity)["']?\s*[:=]\s*["']?([a-z0-9]+)/i;
  var ERROR_FIELD = /^(?:error|err|fatal|panic|critical|crit|emerg|alert|50|60)$/i, WARN_FIELD = /^(?:warn|warning|40)$/i;
  var ERROR = [/(?:^|[^\w-])(?:ERROR|FATAL|PANIC|CRITICAL|SEVERE|ERR!)(?![\w-])/, /(?:^|[\s\[(])(?:error|fatal|panic|critical|(?:uncaught|unhandled)[\w ]*)(?=[:\]])/i, /(?:^|[\s.])[A-Z]\w*(?:Error|Exception)(?=:|$)/,
    /^Traceback \(most recent/, /^\S+: .*\bnot found$/, /^exit status [1-9]/];
  var WARN = [/(?:^|[^\w-])(?:WARN|WARNING)(?![\w-])/, /(?:^|[\s\[(])(?:warn|warning|deprecat\w+)(?=[:\]])/i];
  var STACK = /^\s+(?:at |File "|\.{3} |from |\^|~|\d+ \|)|^(?:Caused by|Traceback|During handling)\b/;
  function levelOf(text, before) {
    text = text.slice(0, 2000); // a line can be a whole file
    var field = FIELD.exec(text), head = text.slice(0, 160);
    function has(re) { return re.test(head); }
    if (field) return ERROR_FIELD.test(field[1]) ? "error" : WARN_FIELD.test(field[1]) ? "warn" : "";
    if (before === "error" && STACK.test(text)) return "error";
    if (ERROR.some(has) || /\b(?:GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS)\b.*\s5\d\d(?=\s|$)/.test(text)) return "error";
    return WARN.some(has) ? "warn" : "";
  }

  // write puts the log of a step in its box (branch.js): the same colours, without a
  // time and a service. A log that grew gets its new lines only, so what a person
  // selected stays.
  function write(box, text) {
    var was = box.log || "", more = was && text.indexOf(was) === 0 && was.slice(-1) === "\n", before = more ? box.level : "", all = document.createDocumentFragment();
    if (!more) box.textContent = "";
    (more ? text.slice(was.length) : text).split("\n").forEach(function (l, i) {
      var line = span("", clean(l));
      before = l ? levelOf(line.textContent, before) : before;
      if (l && before) line.dataset.level = before;
      all.append(i ? "\n" : "", line);
    });
    box.append(all);
    box.log = text;
    box.level = before;
  }

  function two(n) { return (n < 10 ? "0" : "") + n; }
  function when(time) { return new Date(time.slice(0, 23) + "Z"); } // not every browser reads nine digits
  function clock(time) { var d = when(time); return two(d.getHours()) + ":" + two(d.getMinutes()) + ":" + two(d.getSeconds()); }
  function nameOf(service) { return service.replace(/^host:/, ""); }

  function shows(line) {
    return (!view.service || line.service === view.service || !line.service) &&
      (level === "all" || line.level === "error" || level === "warn" && line.level === "warn") &&
      (!find || finds(line.text, 0) !== null);
  }

  // search and finds look for the words of Find, in small letters and in capitals.
  function search(text) {
    find = text.trim();
    finder = find ? new RegExp(find.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "gi") : null;
  }
  function finds(text, from) { finder.lastIndex = from; return finder.exec(text); }

  function span(cls, text) { var s = document.createElement("span"); s.className = cls; s.textContent = text; return s; }

  function rowOf(line) {
    var el = document.createElement("div"), at = span("ln-at", line.time && !line.before ? clock(line.time) : "");
    el.className = "ln";
    if (line.level) el.dataset.level = line.level;
    if (at.textContent) at.title = when(line.time).toLocaleString();
    // the spaces keep the words apart for a person who selects and copies
    [at, " ", span("ln-from", nameOf(line.service)), " ", line.box = span("ln-text", line.text)].forEach(function (part) { el.append(part); });
    line.el = el;
    mark(line);
    return el;
  }

  // mark shows or hides a line, and marks what the search found in it. One letter can
  // be there a million times: after a limit the line shows without more marks.
  function mark(line) {
    var on = shows(line), key = on ? find : "";
    line.el.hidden = !on;
    if (line.marked === key || !line.marked && !key) return;
    view.marks -= line.marks || 0;
    line.marks = 0;
    line.marked = key;
    line.box.textContent = key ? "" : line.text;
    if (!key) return;
    var from = 0, at;
    while (line.marks < LINE_MARKS && view.marks < MARKS && (at = finds(line.text, from))) {
      var m = document.createElement("mark");
      m.textContent = at[0];
      line.box.append(line.text.slice(from, at.index), m);
      from = at.index + at[0].length;
      line.marks++;
      view.marks++;
    }
    line.box.append(line.text.slice(from));
  }

  // --- the lines on the page ------------------------------------------------------

  // place is where a line goes: after everything that is not newer. The containers
  // send their last lines at the same time, one after the other.
  function place(lines, time) {
    var i = lines.length;
    while (i > 0 && lines[i - 1].time > time) i--;
    return i;
  }

  // newest puts lines in order and leaves the last n.
  function newest(lines, n) {
    return lines.sort(function (a, b) { return a.time < b.time ? -1 : a.time > b.time ? 1 : 0; }).slice(-n);
  }

  // came is for one line of a stream, in the order of its service.
  function came(stream, l) {
    l.text = clean(l.text);
    l.service = l.service || "";
    if (!l.time) { l.time = stream.last; l.before = true; } // what docker says by itself goes under what is there
    if (l.time > stream.last) stream.last = l.time;
    l.level = stream.above[l.service] = levelOf(l.text, stream.above[l.service]);
    stream.queue.push(l);
    if (stream.queue.length > 2 * KEEP) stream.queue = newest(stream.queue, KEEP);
  }

  function remove(lines) {
    lines.forEach(function (l) { l.el.remove(); view.marks -= l.marks || 0; });
  }

  // take puts what came on the page, once for each picture that the browser draws.
  function take(stream) {
    var v = view, box = $("log-box"), lines = newest(stream.queue, KEEP);
    stream.drawing = false;
    stream.queue = [];
    scrolled();
    var top = follow() ? null : firstInView(box), rest = top && top.el.offsetTop - box.scrollTop, end = document.createDocumentFragment();
    if (stream.fresh) { // the first lines of a new stream have the ones of the old one too
      stream.fresh = false;
      remove(v.lines);
      v.lines = [];
    }
    // the oldest ones have no place, on the page or among the new ones
    var over = v.lines.length + lines.length - KEEP, old = 0, late = 0;
    while (old + late < over) if (old < v.lines.length && (late === lines.length || v.lines[old].time <= lines[late].time)) old++; else late++;
    remove(v.lines.splice(0, old));
    lines.slice(late).forEach(function (l) {
      var i = place(v.lines, l.time), next = v.lines[i], el = rowOf(l);
      v.lines.splice(i, 0, l);
      if (next) next.el.before(el); else end.append(el);
      if (!follow() && !el.hidden) v.unseen++;
    });
    box.append(end);
    if (top && !top.el.isConnected) top = v.lines.filter(function (l) { return l.service === top.service && l.text === top.text && (l.time === top.time || l.before); })[0];
    moves(function () {
      if (follow()) box.scrollTop = box.scrollHeight;
      else if (top) box.scrollTop = top.el.offsetTop - rest; // a reader stays at their line, also in a new stream
    });
    paintCounts();
  }

  function firstInView(box) {
    for (var i = 0; i < view.lines.length; i++) {
      var l = view.lines[i];
      if (!l.el.hidden && l.el.offsetTop + l.el.offsetHeight > box.scrollTop) return l;
    }
    return null;
  }

  // The browser tells of a scroll also when the page did it. Only a person's own can
  // turn Follow on or off, and that is one to another place than the page chose last.
  var ours = -1;
  function moves(change) {
    change();
    ours = $("log-box").scrollTop;
  }
  function scrolled() {
    var box = $("log-box");
    if (!view || !view.lines.length || box.scrollTop === ours) return;
    ours = -1;
    setFollow(box.scrollHeight - box.scrollTop - box.clientHeight < 24);
  }

  // filter shows the lines that a person asks for now. The newest ones get their marks
  // first.
  function filter() {
    if (!view) return;
    var box = $("log-box");
    moves(function () {
      for (var i = view.lines.length - 1; i >= 0; i--) mark(view.lines[i]);
      box.dataset.one = view.service ? "1" : "0";
      if (follow()) box.scrollTop = box.scrollHeight;
    });
    paintPills();
    paintCounts();
  }

  function count(n, word) { return n.toLocaleString("en-US") + " " + word + (n === 1 ? "" : "s"); }

  function paintCounts() {
    var by = {}, on = 0, quiet = view.quiet;
    view.lines.forEach(function (l) { by[l.service] = (by[l.service] || 0) + 1; if (!l.el.hidden) on++; });
    Array.prototype.forEach.call(document.querySelectorAll("#branch-logs [data-log-of]"), function (p) {
      var n = p.dataset.logOf ? by[p.dataset.logOf] || 0 : view.lines.length;
      p.querySelector(".pill-n").textContent = view.lines.length ? n.toLocaleString("en-US") : "";
    });
    var narrowed = on !== view.lines.length;
    var none = on ? "" : view.lines.length ? "No line matches." : view.state === "opening" ? "Reading\u2026" : view.state === "lost" ? "" : "No output yet.";
    $("log-none").textContent = none;
    $("log-none").hidden = !none;
    var state = view.state === "lost" ? ["off", "Not connected"] : quiet ? ["off", "Nothing runs"] : follow() ? ["ok", "Following"] : ["off", "Paused"];
    $("log-dot").className.baseVal = "g g-" + state[0];
    $("log-word").textContent = state[1];
    $("log-count").textContent = (view.state === "lost" ? view.why + " It is tried again every few seconds. " : "") +
      (view.unseen && !follow() ? count(view.unseen, "new line") + ". " : "") +
      (!view.lines.length ? "" : (narrowed ? on.toLocaleString("en-US") + " of " : "") + count(view.lines.length, "line") + (view.lines.length === KEEP ? ", the newest ones" : "") + ". Secrets stay masked.");
  }

  // written is for the part with a pill for each service (branch.html.tmpl).
  function paintPills() {
    var pills = Array.prototype.slice.call(document.querySelectorAll("#branch-logs [data-log-of]"));
    pills.forEach(function (p) {
      if (p.dataset.logOf === view.service) p.setAttribute("aria-current", "true"); else p.removeAttribute("aria-current");
    });
    // a local app that was added has a file of its own to read
    var names = pills.map(function (p) { return p.dataset.logOf; }).join(" ");
    if (view.names !== undefined && names && view.names !== names && view.state === "open") start();
    if (names) view.names = names;
  }
  function written() { if (view) { paintPills(); paintCounts(); } }

  // --- Follow ---------------------------------------------------------------------

  // Follow is the place at the end: a person who scrolls up leaves it, and one who
  // comes back to the end follows again.
  function follow() { return $("log-follow").getAttribute("aria-checked") === "true"; }
  function toEnd() { $("log-box").scrollTop = $("log-box").scrollHeight; }
  function setFollow(on) {
    if (on === follow()) return;
    $("log-follow").setAttribute("aria-checked", String(on));
    view.unseen = 0;
    if (on) moves(toEnd);
    paintCounts();
  }

  // --- the stream -----------------------------------------------------------------

  // start opens a new stream in place of the one before. What was still on its way to
  // the page goes: the new one brings it again.
  function start() {
    var v = view, stream = { ctl: new AbortController(), queue: [], above: {}, last: "", fresh: true };
    stop();
    v.stream = stream;
    v.state = "opening";
    function mine() { return v === view && v.stream === stream && !stream.ctl.signal.aborted; }
    function draw() { if (mine()) take(stream); }
    var tail = Math.min(KEEP, Math.max(FIRST, v.lines.length)); // what a person had stays
    fetch("/api/logs?follow=1&tail=" + tail + "&project=" + encodeURIComponent(v.project), { credentials: "same-origin", signal: stream.ctl.signal })
      .then(function (res) {
        if (!mine()) return;
        if (res.status === 409 && res.headers.get("X-Stackfork-Needs") === "secret-check") return res.text().then(function (html) { if (mine()) lock(html); });
        if (!res.ok) return res.text().then(function (why) { throw new Error(why.trim() || "status " + res.status); });
        unlock();
        v.state = "open";
        v.since = Date.now();
        stream.silent = setTimeout(function () { if (stream.fresh) draw(); }, SILENT); // the old lines are of nothing that is there
        paintCounts();
        return pump(res.body.getReader());
      })
      .catch(function (err) { if (mine()) lost(err.message); });

    function pump(reader) {
      var words = new TextDecoder(), rest = "";
      function more() {
        return reader.read().then(function (got) {
          if (!mine()) return;
          if (got.done) {
            // the dashboard ends a stream when the branch starts with other secrets
            if (Date.now() - v.since > 2000) start(); else lost("The dashboard closed them.");
            return;
          }
          var parts = (rest + words.decode(got.value, { stream: true })).split("\n");
          rest = parts.pop();
          parts.forEach(function (p) { if (p) came(stream, JSON.parse(p)); });
          if (stream.queue.length && !stream.drawing) { stream.drawing = true; requestAnimationFrame(draw); }
          return more();
        });
      }
      return more();
    }
  }

  function stop() {
    if (!view.stream) return;
    view.stream.ctl.abort();
    clearTimeout(view.stream.silent);
  }

  function lost(why) {
    unlock();
    view.state = "lost";
    view.why = "The logs stopped: " + why.replace(/\.?$/, ".");
    paintCounts();
  }

  // lock shows the card that the server sends while it cannot mask a secret. What was on
  // the page goes: nobody knows if it still may show.
  function lock(html) {
    var gate = $("log-gate");
    view.state = "locked";
    remove(view.lines);
    view.lines = [];
    $("log-page").hidden = true;
    gate.innerHTML = html;
    gate.hidden = false;
    if (!view.checked) return;
    view.checked = false;
    $("log-gate-note").textContent = ("The check ran, and a value is still missing. " + $("log-gate-note").textContent).trim();
    gate.querySelector("[data-log-check]").focus();
  }
  function unlock() {
    if ($("log-gate").hidden) return;
    $("log-gate").hidden = true;
    $("log-page").hidden = false;
    if (view.checked) $("log-box").focus();
    view.checked = false;
  }

  function check(btn) {
    var v = view;
    if (btn.getAttribute("aria-disabled") === "true") return;
    btn.setAttribute("aria-disabled", "true");
    $("log-gate-note").textContent = "Checking\u2026";
    dash().log("secrets: checking for the logs of " + v.project);
    dash().postSecretCheck(btn.dataset.repo).then(function (res) {
      if (v !== view || v.state !== "locked") return;
      if (res.ok) { v.checked = true; start(); return; } // the card stays until the logs are there
      btn.removeAttribute("aria-disabled");
      $("log-gate-note").textContent = "The check did not run: " + res.message + ". Run stackfork secret check in a terminal.";
    });
  }

  // --- for branch.js ---------------------------------------------------------------

  function seen() { return document.visibilityState === "visible"; }

  function open(project, service) {
    if (view && view.project === project) { view.service = service; filter(); return; }
    close();
    view = { project: project, service: service, lines: [], marks: 0, unseen: 0, state: "away" };
    search("");
    level = "all";
    $("log-find").value = "";
    $("log-level").value = level;
    $("log-follow").setAttribute("aria-checked", "true");
    $("log-box").dataset.one = service ? "1" : "0";
    $("log-gate").hidden = true;
    $("log-page").hidden = false;
    if (seen()) start();
    paintCounts();
  }

  function close() {
    if (!view) return;
    stop();
    remove(view.lines);
    view = null;
  }

  // poll tries again when the stream ended, and hears if anything runs.
  function poll(quiet) {
    if (!view) return;
    view.quiet = quiet;
    if (follow()) moves(toEnd); // the tab may show only now
    if (view.state === "lost" && seen()) start(); else paintCounts();
  }

  function wire() {
    var box = $("log-box");
    if (window.ResizeObserver) new ResizeObserver(function () { if (view && follow()) moves(toEnd); }).observe(box);
    $("log-find").addEventListener("input", function (e) { search(e.target.value); filter(); });
    $("log-level").addEventListener("change", function (e) { level = e.target.value; filter(); });
    $("log-follow").addEventListener("click", function () { if (view) setFollow(!follow()); });
    box.addEventListener("scroll", scrolled);
    $("log-copy").addEventListener("click", function (e) {
      if (!view) return;
      var lines = view.lines.filter(function (l) { return !l.el.hidden; });
      dash().copyText(lines.map(function (l) { return [l.before ? "" : l.time, nameOf(l.service), l.text].filter(Boolean).join(" "); }).join("\n"), "Copy " + count(lines.length, "line") + " of the logs", e.currentTarget);
    });
    $("log-gate").addEventListener("click", function (e) { var b = e.target.closest("[data-log-check]"); if (b) check(b); });
    // the dashboard has a place for ten streams: a page that nobody sees gives its own back
    document.addEventListener("visibilitychange", function () {
      if (!view) return;
      if (seen()) { if (view.state === "away") start(); return; }
      if (view.state === "open" || view.state === "opening") { stop(); view.state = "away"; }
    });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", wire);
  else wire();

  window.sfLogs = { open: open, close: close, poll: poll, written: written, write: write };
  if (typeof window.__sfLogsExport === "function") {
    window.__sfLogsExport({ clean: clean, levelOf: levelOf, open: open, close: close, poll: poll, written: written, write: write, wire: wire });
  }
})();
