// What the branches use: window.sfProjectResources.
//
//   render(el, res, {range, onRange(range)})    the Resources tab of a repository
//   render(el, res, {range, project, unknown})  the three cards on the page of one branch
//   use(res, project, service)                  what one service uses now, for its row
//
// res is the answer of /api/project/resources (docs/design/project-page/api.md), and null before
// there is one. A branch has the colour that it has in the tree (fork-N). The charts are SVG, and
// a width goes through data-w: the page allows no style in the markup.
(function () {
  "use strict";
  var NB = "\u00a0", MB = 1048576, GB = 1073741824;
  var RANGES = { "15m": { span: 900, label: "15 min" }, "1h": { span: 3600, label: "1 h" }, "6h": { span: 21600, label: "6 h" } };
  var NONE = { interval_s: 10, branches: [], series: [], services: [], disk: [], images: [], totals: {}, machine: {} };
  var HEAVY = 5, LINES = 6;

  function esc(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }
  function fmtBytes(b) {
    var mb = Math.round(b / MB);
    return mb < 1024 ? mb + NB + "MB" : (b / GB).toFixed(1) + NB + "GB";
  }
  function fmtPct(v) { return v.toFixed(1) + NB + "%"; }
  function dur(s) {
    var min = Math.round(s / 60), h = Math.floor(min / 60);
    if (s < 59.5) return Math.round(s) + " s";
    return !h ? min + " min" : h + " h" + (min % 60 ? " " + min % 60 + " min" : "");
  }
  function ago(s) { return s < 30 ? "now" : dur(s) + " ago"; }
  function plural(n, one, many) { return n + " " + (n === 1 ? one : many); }
  function icon(name) { return '<svg class="i" aria-hidden="true" focusable="false"><use href="#i-' + name + '"/></svg>'; }

  // ---------- model ----------
  // onGrid gives the value at each time of the grid: a sample, or a place on the line between two
  // samples. A stopped time has no samples. It stays null, never zero.
  function onGrid(pts, metric, grid, thr) {
    var j = 0;
    return grid.map(function (t) {
      while (j + 1 < pts.length && pts[j + 1][0] <= t) j++;
      var a = pts[j], b = pts[j + 1];
      if (!a || a[0] > t) return null;
      if (a[0] === t) return a[metric];
      return b && b[0] - a[0] <= thr ? a[metric] + (b[metric] - a[metric]) * (t - a[0]) / (b[0] - a[0]) : null;
    });
  }
  function sum(lists, n) {
    var out = [];
    for (var i = 0; i < n; i++) {
      out.push(lists.reduce(function (all, l) { return l[i] == null ? all : (all || 0) + l[i]; }, null));
    }
    return out;
  }
  // buildModel puts every sample on one time line, a group for each branch. The trunk is the
  // first one, then the others by name. A colour is there once (lanes.go has four besides the
  // trunk): the ones that run or sleep have theirs first, and the rest is one group, in grey.
  function buildModel(res, opts) {
    var span = RANGES[opts.range].span, thr = Math.max(90, 3 * res.interval_s), end = Date.now() / 1000, first = end, times = {};
    res.series.forEach(function (s) { if (s.points.length) first = Math.min(first, s.points[0][0]); });
    // a short history has the whole width, and the first samples do not
    var start = Math.min(Math.max(end - span, first), end - 6 * res.interval_s);
    var items = res.series.map(function (s) {
      var pts = s.points.filter(function (p) { return p[0] >= start; });
      pts.forEach(function (p) { times[p[0]] = 1; });
      return { s: s, pts: pts };
    });
    var grid = Object.keys(times).map(Number).sort(function (a, b) { return a - b; }), n = grid.length;
    items.forEach(function (it) { it.cpu = onGrid(it.pts, 1, grid, thr); it.mem = onGrid(it.pts, 2, grid, thr); });

    var branches = res.branches.map(function (b) {
      var own = res.services.filter(function (s) { return s.project === b.project; }), mine = items.filter(function (it) { return it.s.project === b.project; });
      return { project: b.project, label: b.branch, lane: b.lane, asleep: b.state === "sleeping", tiles: b.tiles, items: mine,
        on: own.some(function (s) { return s.state !== "stopped"; }),
        // a service can have samples from before it slept, and no reading since it woke
        gap: own.some(function (s) { return s.sample_missing; }),
        seen: mine.some(function (it) { return it.pts.length > 0; }) };
    }).sort(function (a, b) { return !b.lane - !a.lane || (a.label < b.label ? -1 : 1); });
    var drawn = branches.filter(function (b) { return b.on || b.seen; }), used = {}, idle = function (b) { return b.on || b.asleep ? 0 : 1; };
    var rest = drawn.slice().sort(function (a, b) { return idle(a) - idle(b); }).filter(function (b) {
      var again = used[b.lane];
      used[b.lane] = true;
      return again;
    });
    var groups = drawn.filter(function (b) { return rest.indexOf(b) < 0; }).map(function (b) { return { label: b.label, cls: opts.project ? "" : " fork-" + b.lane, of: [b], asleep: b.asleep, one: true }; });
    if (rest.length) groups.push({ label: rest.length === 1 ? rest[0].label : rest.length + " others", cls: " fork-off", of: rest, asleep: rest.every(function (b) { return b.asleep; }) });
    var by = function (metric) {
      return groups.map(function (g) {
        var lists = [];
        g.of.forEach(function (b) { b.items.forEach(function (it) { lists.push(it[metric]); }); });
        return { label: g.label, cls: g.cls, asleep: g.asleep, one: g.one, on: g.of.some(function (b) { return b.on; }), gap: g.of.some(function (b) { return b.gap; }), values: sum(lists, n) };
      });
    };
    return { start: start, end: end, grid: grid, n: n, thr: thr, short: n > 0 && start > end - span + thr, items: items, branches: branches, cpu: by("cpu"), mem: by("mem") };
  }
  // currentOf is the last value of a group, if it is from now.
  function currentOf(m, g) {
    for (var i = m.n - 1; i >= 0 && m.grid[i] >= m.end - m.thr; i--) if (g.values[i] != null) return g.values[i];
    return null;
  }
  function nearestIdx(m, t) {
    var best = 0;
    m.grid.forEach(function (g, i) { if (Math.abs(g - t) < Math.abs(m.grid[best] - t)) best = i; });
    return best;
  }

  // ---------- charts ----------
  // marksOf finds when a branch began or ended, newest first. Time without any sample says
  // nothing about that: the dashboard was closed.
  function marksOf(m, groups) {
    var out = [];
    groups.forEach(function (g) {
      if (!g.one) return;
      var own = [];
      for (var k = 1; k < m.n; k++) {
        var on = g.values[k] != null;
        if (on === (g.values[k - 1] != null) || m.grid[k] - m.grid[k - 1] > m.thr) continue;
        own.push({ k: on ? k : k - 1, text: g.label + (on ? " started" : " stopped") });
      }
      if (own.length && g.asleep && g.values[m.n - 1] == null) own[own.length - 1].text = g.label + " fell asleep";
      out = out.concat(own);
    });
    return out.sort(function (a, b) { return b.k - a.k; }).slice(0, LINES);
  }
  // A chart has three grid lines: zero, half and the top. After the last step the half doubles.
  var HALVES = { mem: [16 * MB], cpu: [5, 10, 25, 50] };
  function halfOf(max, steps) {
    var half = steps[0];
    for (var i = 1; half * 2 < max; i++) half = steps[i] || half * 2;
    return half;
  }
  var L = 46, R = 8, B = 22;
  function chartSvg(m, groups, id, W, marks) {
    var stacked = id === "mem", T = marks.length ? 22 : 8, H = (W < 360 ? 142 : 172) + T, pw = W - L - R, ph = H - T - B, maxV = 0;
    var tops = m.grid.map(function () { return 0; });
    var layers = groups.map(function (g) {
      var lo = tops, hi = g.values.map(function (v, k) { return v == null ? null : stacked ? lo[k] + v : v; });
      tops = tops.map(function (v, k) { return hi[k] == null ? v : hi[k]; });
      maxV = Math.max.apply(null, tops.concat(maxV));
      return { g: g, lo: lo, hi: hi };
    });
    var half = halfOf(maxV, HALVES[id]), span = m.end - m.start;
    var axis = function (v) { return !stacked ? v + NB + "%" : v ? fmtBytes(v).replace(".0", "") : "0"; };
    var X = function (k) { return L + (m.grid[k] - m.start) / span * pw; };
    var Y = function (v) { return T + ph - v / (half * 2) * ph; };
    var svg = '<svg class="rs-svg" width="' + W + '" height="' + H + '" viewBox="0 0 ' + W + " " + H + '" aria-hidden="true" focusable="false">';
    [0, half, half * 2].forEach(function (v) {
      svg += '<line class="rs-grid" x1="' + L + '" x2="' + (L + pw) + '" y1="' + Y(v).toFixed(1) + '" y2="' + Y(v).toFixed(1) + '"/>' +
        '<text class="rs-axis" x="' + (L - 6) + '" y="' + (Y(v) + 4).toFixed(1) + '" text-anchor="end">' + axis(v) + "</text>";
    });
    ["start", "middle", "end"].forEach(function (anchor, k) {
      svg += '<text class="rs-axis" x="' + (L + k / 2 * pw).toFixed(1) + '" y="' + (H - 6) + '" text-anchor="' + anchor + '">' + ago(span * (1 - k / 2)) + "</text>";
    });
    layers.forEach(function (l) {
      var runs = [], cur = null;
      l.hi.forEach(function (val, k) {
        if (val == null) { cur = null; return; }
        if (!cur || m.grid[k] - m.grid[k - 1] > m.thr) { cur = []; runs.push(cur); } // nothing at all ran in between
        cur.push(k);
      });
      var at = function (list) { return function (k) { return X(k).toFixed(1) + " " + Y(list[k]).toFixed(1); }; };
      var dot = function (k) { return '<circle class="rs-dot' + l.g.cls + '" cx="' + X(k).toFixed(1) + '" cy="' + Y(l.hi[k]).toFixed(1) + '" r="4"/>'; };
      runs.forEach(function (r) {
        if (r.length === 1) { svg += dot(r[0]); return; } // a path of one sample shows nothing
        var top = r.map(at(l.hi)).join("L"), last = r[r.length - 1];
        if (stacked) svg += '<path class="rs-area' + l.g.cls + '" d="M' + top + "L" + r.slice().reverse().map(at(l.lo)).join("L") + 'Z"/>';
        svg += '<path class="rs-line' + l.g.cls + '" d="M' + top + '"/>' + (!stacked && last === m.n - 1 ? dot(last) : "");
      });
    });
    // a word that has no room stays out, and its line stays
    var taken = [];
    marks.forEach(function (k) {
      var x = X(k.k), w = k.text.length * 6 + 6, left = x > L + pw / 2, a = left ? x - w : x, b = left ? x : x + w;
      var room = a >= 0 && b <= W && !taken.some(function (t) { return a < t[1] && b > t[0]; });
      svg += '<line class="rs-mark" x1="' + x.toFixed(1) + '" x2="' + x.toFixed(1) + '" y1="' + (room ? 4 : T) + '" y2="' + (T + ph) + '"/>';
      if (!room) return;
      taken.push([a, b]);
      svg += '<text class="rs-axis" x="' + (left ? x - 6 : x + 6).toFixed(1) + '" y="13" text-anchor="' + (left ? "end" : "start") + '">' + esc(k.text) + "</text>";
    });
    svg += '<line class="rs-cross" x1="0" x2="0" y1="' + T + '" y2="' + (T + ph) + '" hidden="hidden"/></svg>';
    return { svg: svg, W: W, X: X, timeAt: function (x) { return m.start + (x - L) / pw * span; } };
  }
  function draw(st, id) {
    var c = st.charts[id] = chartSvg(st.m, st.m[id], id, st.widths[id] || 560, marksOf(st.m, st.m[id]));
    return c.svg;
  }

  function legend(m, groups, kind, fmt) {
    return '<ul class="rs-legend" aria-label="Legend">' + groups.map(function (g) {
      var cur = currentOf(m, g);
      return '<li><span class="rs-key rs-key-' + kind + g.cls + '" aria-hidden="true"></span><span class="rs-legend-name mono">' + esc(g.label) +
        '</span><span class="rs-legend-val">' + (!g.on ? g.asleep ? "asleep" : "stopped" : g.gap || cur == null ? "\u2014" : fmt(cur)) + "</span></li>";
    }).join("") + "</ul>";
  }
  function whyEmpty(st) {
    if (st.opts.unknown) return "No measures while its state is unknown.";
    if (st.res === NONE) return ""; // the answer is on its way
    return st.m.branches.some(function (b) { return b.on; }) ? "Collecting samples\u2026 (first point in 10 s)" : "Nothing runs, so there is nothing to measure.";
  }
  // Two pages can be there at the same time, so each one has its own ids.
  function pre(st) { return st.opts.project ? "rs-one-" : "rs-"; }
  function chartBox(st, id, title) {
    if (!st.m.n) return '<p class="rs-empty" role="status">' + whyEmpty(st) + "</p>";
    return '<div class="rs-chart" data-chart="' + id + '" data-fk="chart:' + id + '" tabindex="0" role="group" aria-roledescription="chart" aria-describedby="' + pre(st) + "live-" + id + '" aria-label="' +
      title + " over the last " + dur(st.m.end - st.m.start) + '. Use the arrow keys to read values.">' + draw(st, id) + '<div class="rs-tip" hidden="hidden"></div></div>' +
      '<p class="sr-only" id="' + pre(st) + "live-" + id + '" data-live="' + id + '" aria-live="polite"></p>';
  }
  function card(st, id, title, note, body) {
    return '<figure class="rs-card' + (st.opts.project ? " rs-one" : "") + '" aria-labelledby="' + pre(st) + id + '"><div class="rs-card-head"><h2 class="rs-title" id="' + pre(st) + id + '">' + title + '</h2><span class="rs-sub">' + note + "</span></div>" + body + "</figure>";
  }

  // dataTable has the same values at twelve times. Where nobody measured there is no value.
  function dataTable(m, open) {
    var span = m.end - m.start, rows = "";
    var each = function (f) { return m.mem.map(function (g) { return f(g, "memory", fmtBytes); }).concat(m.cpu.map(function (g) { return f(g, "CPU", fmtPct); })).join(""); };
    for (var k = 1; k <= 12; k++) {
      var t = m.start + span * k / 12, i = nearestIdx(m, t), known = Math.abs(m.grid[i] - t) <= m.thr / 2;
      rows += '<tr><th scope="row">' + ago(m.end - t) + "</th>" + each(function (g, what, fmt) { return "<td>" + (!known ? "\u2014" : g.values[i] == null ? "stopped" : fmt(g.values[i])) + "</td>"; }) + "</tr>";
    }
    return '<details class="rs-details"' + (open ? " open" : "") + '><summary data-fk="table">The values as a table</summary>' +
      '<div class="rs-table-scroll" tabindex="0" role="region" aria-label="The values of the charts"><table class="rs-table"><caption class="sr-only">Memory and CPU at twelve points of the last ' + dur(span) + '</caption><thead><tr><th scope="col">Time</th>' +
      each(function (g, what) { return '<th scope="col">' + esc(g.label) + " " + what + "</th>"; }) + "</tr></thead><tbody>" + rows + "</tbody></table></div></details>";
  }

  // ---------- disk ----------
  // noSizes says why there is no size to show, or "". While Docker is idle nobody asks it for
  // sizes. The first count of a dashboard takes seconds, and it can fail.
  function noSizes(res) {
    if (res.totals.disk_bytes) return "";
    return res.disk_deferred ? "No sizes while Docker is idle." : res.disk_pending ? "Measuring\u2026" : res.disk_failed ? "Docker gave no sizes. The next try is in a minute." : "";
  }
  // imageShare is what one branch uses of the images: an image that others use too counts in
  // equal parts.
  function imageShare(res, project) {
    return res.images.reduce(function (share, im) {
      var users = {};
      res.services.forEach(function (s) { if (s.image === im.name) users[s.project] = 1; });
      return users[project] ? share + im.bytes / Object.keys(users).length : share;
    }, 0);
  }
  // bar is a value as a length, with its number right after it.
  function bar(parts, max, text) {
    return '<span class="rs-track">' + parts.map(function (p) { return p[0] > 0 ? '<span class="rs-bar' + p[1] + '" data-w="' + (p[0] / max * 100).toFixed(2) + '"></span>' : ""; }).join("") + '<span class="rs-val">' + text + "</span></span>";
  }
  // A stopped branch is grey here too, as in the tree.
  function colour(b) { return " fork-" + (b.on || b.asleep || !b.lane ? b.lane : "off"); }
  function branchLink(b) { return '<a class="rs-of mono" href="#environment/' + encodeURIComponent(b.project) + '" data-fk="of:' + esc(b.project) + '" title="' + esc(b.label) + '">' + esc(b.label) + "</a>"; }
  function diskCard(st) {
    var res = st.res, volumes = {}, max = 0;
    if (noSizes(res)) return card(st, "disk", "Disk", "", '<p class="rs-empty">' + noSizes(res) + "</p>");
    res.disk.forEach(function (d) { volumes[d.project] = d.volumes_bytes; });
    var rows = st.m.branches.filter(function (b) { return b.project in volumes; }).map(function (b) {
      var row = { b: b, vol: volumes[b.project], img: imageShare(res, b.project) };
      max = Math.max(max, row.vol + row.img);
      return row;
    });
    return card(st, "disk", "Disk", (res.disk_deferred ? "the last sizes, " : "") + "volumes in the colour of the branch, its share of images in grey", !rows.length ? '<p class="rs-empty">No branch has a volume here.</p>' :
      '<ul class="rs-rows rs-disk">' + rows.map(function (r) {
        var says = fmtBytes(r.vol) + " in volumes, " + fmtBytes(r.img) + " of images";
        return '<li title="' + says + '">' + branchLink(r.b) + bar([[r.vol, colour(r.b)], [r.img, " rs-share"]], max, fmtBytes(r.vol + r.img) + '<span class="sr-only">: ' + says + "</span>") + "</li>";
      }).join("") + "</ul>");
  }

  // ---------- services ----------
  function measured(s) { return s.state !== "stopped" && !s.sample_missing; }
  function itemOf(m, s) { return m.items.filter(function (it) { return it.s.project === s.project && it.s.service === s.service && it.s.where === s.where; })[0]; }
  function heavyCard(st) {
    var on = st.res.services.filter(measured).sort(function (a, b) { return b.mem_bytes - a.mem_bytes; }).slice(0, HEAVY);
    var rows = on.map(function (s) {
      var b = st.m.branches.filter(function (x) { return x.project === s.project; })[0], kind = s.where === "host" ? "host" : esc(b.tiles[s.service] || "service");
      return '<li><span class="tile" data-kind="' + kind + '" aria-hidden="true">' + (kind === "host" ? icon("laptop") : '<span class="service-logo" data-kind="' + kind + '"></span>') + '</span><span class="rs-service" title="' + esc(s.service) + '">' + esc(s.service) + "</span>" +
        branchLink(b) + bar([[s.mem_bytes, colour(b)]], on[0].mem_bytes, fmtBytes(s.mem_bytes)) + "</li>";
    });
    return card(st, "heavy", "Heaviest services", "memory, now", rows.length ? '<ol class="rs-rows rs-heavy">' + rows.join("") + "</ol>" :
      '<p class="rs-empty">' + (st.m.branches.some(function (b) { return b.gap; }) ? "Collecting samples\u2026" : "Nothing runs.") + "</p>");
  }
  // full says which services are near the limit of their memory. Docker reports the memory of the
  // machine for a container without one.
  function full(res, m) {
    return res.services.filter(measured).map(function (s) {
      var lim = s.mem_limit_bytes, all = res.machine.memory_bytes, r = !lim || all && lim >= all ? 0 : s.mem_bytes / lim, name = esc(s.service), was = itemOf(m, s).pts[0];
      if (r < 0.85) return "";
      return '<div class="notice notice-' + (r < 0.95 ? "attention" : "failed") + '">' + icon(r < 0.95 ? "warning" : "alert") + '<div class="notice-text"><span class="notice-title">' + name + " of " + esc(s.checkout) + " uses " + Math.round(r * 100) + NB + '% of its memory limit</span><span class="notice-detail">' +
        fmtBytes(s.mem_bytes) + " of " + fmtBytes(lim) + "." + (was && was[2] < s.mem_bytes * 0.9 ? " It had " + fmtBytes(was[2]) + " " + ago(m.end - was[0]) + "." : "") +
        " Above the limit Docker stops the container. Raise <code>mem_limit</code> in the Compose file, or restart " + name + ".</span></div></div>";
    }).join("");
  }
  function stale(res) {
    return res.stats_error ? '<div class="notice notice-attention">' + icon("warning") + '<div class="notice-text"><span class="notice-title">Docker gives no new measures</span><span class="notice-detail">' + esc(res.stats_error) + ". The last values stay.</span></div></div>" : "";
  }

  // ---------- the tab of a repository ----------
  // sentence is the whole page in one line. A branch that runs in part uses memory too, so it
  // does not say "running", which is a state.
  function sentence(res, m) {
    var t = res.totals, held = res.disk.length, b = function (x) { return "<strong>" + x + "</strong>"; };
    var on = m.branches.filter(function (x) { return x.on; }).length, disk = !held || noSizes(res) ? "" : " " + plural(held, "branch holds ", "branches hold ") + b(fmtBytes(t.disk_bytes)) + " of disk.";
    if (!on) return "Nothing runs." + disk;
    if (m.branches.some(function (x) { return x.gap; })) return "Not every service has a reading yet." + disk;
    return plural(on, "branch uses ", "branches use ") + b(fmtBytes(t.mem_bytes)) + " of memory and " + (t.cpu_pct >= 100 ? b((t.cpu_pct / 100).toFixed(1) + NB + "cores") : b(fmtPct(t.cpu_pct)) + " of one core") + "." + disk;
  }
  function repositoryHtml(st) {
    var res = st.res, m = st.m = buildModel(res, st.opts);
    var range = '<fieldset class="segmented rs-range"><legend class="sr-only">Time range</legend>' + Object.keys(RANGES).map(function (r) {
      return '<label><input type="radio" name="rs-range" value="' + r + '" data-fk="range:' + r + '"' + (r === st.opts.range ? " checked" : "") + "><span>" + RANGES[r].label + "</span></label>";
    }).join("") + "</fieldset>";
    var sampled = !res.sampled_at ? "Collecting samples\u2026" : "Sampled " + dur(m.end - Date.parse(res.sampled_at) / 1000) + " ago" + (m.short ? ", with " + dur(m.end - m.start) + " of history" : "");
    var chart = function (id, title, note, kind, fmt) { return card(st, id, title, note, (m.n ? legend(m, m[id], kind, fmt) : "") + chartBox(st, id, title)); };
    return '<div class="rs-top"><p class="rs-sentence">' + sentence(res, m) + '</p><span class="rs-sub" title="Every ' + res.interval_s + ' s while a page looks, every 60 s otherwise. The history is in memory for 6 h, and begins with the dashboard.">' + sampled + "</span>" + range + "</div>" +
      stale(res) + full(res, m) + '<div class="rs-charts">' + chart("mem", "Memory", "stacked by branch", "area", fmtBytes) + chart("cpu", "CPU", "per branch, % of one core", "line", fmtPct) + diskCard(st) + heavyCard(st) + "</div>" +
      (m.n ? dataTable(m, st.tableOpen) : "");
  }

  // ---------- the page of one branch ----------
  function onlyOf(res, project) {
    var one = Object.assign({}, res);
    ["branches", "series", "services", "disk"].forEach(function (k) { one[k] = res[k].filter(function (x) { return x.project === project; }); });
    return one;
  }
  // trend compares the first reading of the hour with now.
  function trend(m, now) {
    var values = m.mem[0].values, first = 0;
    while (first < m.n && values[first] == null) first++;
    var time = m.end - m.grid[first], d = now - values[first];
    if (!(time >= 60)) return ""; // and no reading at all
    return Math.abs(d) < Math.max(8 * MB, now * 0.03) ? "steady for " + dur(time) : (d > 0 ? "up " : "down ") + fmtBytes(Math.abs(d)) + " in " + dur(time);
  }
  function branchHtml(st) {
    var res = onlyOf(st.res, st.opts.project), m = st.m = buildModel(res, st.opts), on = res.services.filter(measured), sizes = st.res !== NONE && !noSizes(res);
    // One that stopped or has no reading is not in the sum, also when the chart has its last samples.
    var now = function (field, fmt) { return '<p class="rs-now">' + (on.length ? fmt(on.reduce(function (all, s) { return all + s[field]; }, 0)) : "\u2014") + "</p>"; };
    var absent = res.services.filter(function (s) { return s.sample_missing; }).map(function (s) { return s.service; });
    var note = !on.length ? "" : !absent.length ? trend(m, on.reduce(function (all, s) { return all + s.mem_bytes; }, 0)) : "without " + esc(absent.length > 2 ? absent.length + " services" : absent.join(" and "));
    var vol = res.disk.length ? res.disk[0].volumes_bytes : 0, img = imageShare(st.res, st.opts.project);
    var part = function (cls, name, bytes) { return '<li><span class="rs-key rs-key-area' + cls + '" aria-hidden="true"></span><span class="rs-legend-name">' + name + '</span><span class="rs-legend-val">' + fmtBytes(bytes) + "</span></li>"; };
    return '<div class="rs-three">' +
      card(st, "mem", "Memory", note, now("mem_bytes", fmtBytes) + chartBox(st, "mem", "Memory")) +
      card(st, "cpu", "CPU", "of one core", now("cpu_pct", fmtPct) + chartBox(st, "cpu", "CPU")) +
      card(st, "disk", "Disk", "volumes and its share of images", '<p class="rs-now">' + (sizes ? fmtBytes(vol + img) : "\u2014") + "</p>" + (!sizes ? '<p class="rs-empty">' + (st.res === NONE ? "" : noSizes(res)) + "</p>" :
        '<div class="rs-split" role="img" aria-label="' + fmtBytes(vol) + " in volumes, " + fmtBytes(img) + ' of images">' +
        (vol ? '<span class="rs-split-vol" data-w="' + (vol / (vol + img) * 100).toFixed(1) + '"></span>' : "") + (img ? '<span class="rs-split-img"></span>' : "") + "</div>" +
        '<ul class="rs-legend">' + part("", "Volumes", vol) + part(" rs-share", "Images", img) + "</ul>")) + "</div>" + stale(res);
  }

  // ---------- the row of one service ----------
  function sparkline(m, pts) {
    var max = Math.max.apply(null, pts.map(function (p) { return p[2]; }).concat(64 * MB)), d = "", x, y;
    pts.forEach(function (p, i) {
      x = (1 + (p[0] - m.start) / (m.end - m.start) * 68).toFixed(1); y = (18 - p[2] / max * 16).toFixed(1);
      d += (i && p[0] - pts[i - 1][0] <= m.thr ? "L" : "M") + x + " " + y;
    });
    return '<svg class="rs-spark" width="72" height="20" viewBox="0 0 72 20" aria-hidden="true" focusable="false"><path class="rs-spark-line" d="' + d + '"/>' +
      (d ? '<circle class="rs-spark-dot" cx="' + x + '" cy="' + y + '" r="2.5"/>' : "") + "</svg>";
  }
  // use is what one service of an environment uses now: the cells of its row.
  function use(res, project, service) {
    var host = /^host:/.test(service), name = service.replace(/^host:/, "");
    var s = res.services.filter(function (x) { return x.project === project && x.service === name && (x.where === "host") === host && measured(x); })[0];
    if (!s) return { cpu: "\u2014", mem: "\u2014", spark: "" };
    var m = buildModel(onlyOf(res, project), { range: res.range });
    return { cpu: fmtPct(s.cpu_pct), mem: fmtBytes(s.mem_bytes), spark: sparkline(m, itemOf(m, s).pts) };
  }

  // ---------- reading the values ----------
  // The line belongs to the person, not to one drawing: st.hover keeps it as a time, and it is
  // drawn again after every answer and at every width.
  function chartEl(el, id) { return el.querySelector('[data-chart="' + id + '"]'); }
  function showAt(el, st, id, i, announce) {
    var box = chartEl(el, id), m = st.m;
    if (!box) return;
    i = Math.max(0, Math.min(m.n - 1, i));
    var x = st.charts[id].X(i), cross = box.querySelector(".rs-cross"), tip = box.querySelector(".rs-tip"), stacked = id === "mem", when = ago(m.end - m.grid[i]), total = 0, says = [];
    var add = function (to, tag, cls, text) { var e = el.ownerDocument.createElement(tag); e.className = cls; e.textContent = text; to.appendChild(e); return e; };
    tip.textContent = "";
    add(tip, "p", "rs-tip-time", when);
    m[id].forEach(function (g) {
      var v = g.values[i], text = v == null ? "stopped" : stacked ? fmtBytes(v) : fmtPct(v), row = add(tip, "p", "rs-tip-row", "");
      add(row, "span", "rs-key rs-key-line" + g.cls, "");
      add(row, "strong", "", text);
      add(row, "span", "", g.label);
      total += v || 0;
      says.push(g.label + " " + text);
    });
    if (stacked && says.length > 1) {
      var last = add(tip, "p", "rs-tip-row rs-tip-total", "");
      add(last, "strong", "", fmtBytes(total));
      add(last, "span", "", "total");
    }
    cross.setAttribute("x1", x);
    cross.setAttribute("x2", x);
    cross.removeAttribute("hidden");
    tip.removeAttribute("hidden");
    tip.style.left = Math.max(0, x + 212 > st.charts[id].W ? x - 212 : x + 12) + "px";
    st.hover = { id: id, t: m.grid[i] };
    if (announce) el.querySelector('[data-live="' + id + '"]').textContent = when + ": " + says.join(", ");
  }
  function hide(el, st) {
    el.querySelectorAll(".rs-cross, .rs-tip").forEach(function (part) { part.setAttribute("hidden", "hidden"); });
    st.hover = null;
  }
  // fit draws a chart again when its card has another width.
  function fit(el, st) {
    ["mem", "cpu"].forEach(function (id) {
      var box = chartEl(el, id), w = box ? box.clientWidth : 0;
      if (w < 120 || w === st.widths[id]) return;
      st.widths[id] = w;
      box.querySelector("svg").outerHTML = draw(st, id);
    });
    if (st.hover) showAt(el, st, st.hover.id, nearestIdx(st.m, st.hover.t), false);
  }
  function bind(el, st) {
    var boxOf = function (e) { return e.target.closest("[data-chart]"); };
    // where the line is, and at the end while there is none
    var here = function (id) { return st.hover && st.hover.id === id ? nearestIdx(st.m, st.hover.t) : st.m.n - 1; };
    el.addEventListener("pointermove", function (e) {
      var b = boxOf(e);
      if (!b) return;
      var id = b.getAttribute("data-chart"), i = nearestIdx(st.m, st.charts[id].timeAt(e.clientX - b.getBoundingClientRect().left));
      hide(el, st);
      showAt(el, st, id, i, false);
    });
    el.addEventListener("pointerout", function (e) {
      var b = boxOf(e);
      if (b && !b.contains(e.relatedTarget) && el.ownerDocument.activeElement !== b) hide(el, st);
    });
    el.addEventListener("focusin", function (e) {
      var b = boxOf(e);
      if (b && !st.rendering) showAt(el, st, b.getAttribute("data-chart"), here(b.getAttribute("data-chart")), true);
    });
    el.addEventListener("focusout", function (e) { if (boxOf(e) && !st.rendering) hide(el, st); });
    el.addEventListener("keydown", function (e) {
      var b = boxOf(e);
      if (!b) return;
      if (e.key === "Escape") { hide(el, st); return; }
      var id = b.getAttribute("data-chart"), i = here(id), jump = Math.max(1, Math.round(st.m.n / 12));
      var to = { ArrowLeft: i - 1, ArrowRight: i + 1, PageUp: i - jump, PageDown: i + jump, Home: 0, End: st.m.n - 1 }[e.key];
      if (to == null) return;
      e.preventDefault();
      showAt(el, st, id, to, true);
    });
    el.addEventListener("change", function (e) { if (e.target.name === "rs-range") st.opts.onRange(e.target.value); });
    el.addEventListener("toggle", function (e) { st.tableOpen = e.target.open; }, true);
    // a new height in the call itself would start the observer again
    new ResizeObserver(function () { requestAnimationFrame(function () { fit(el, st); }); }).observe(el);
  }

  var states = new WeakMap();
  function render(el, res, opts) {
    var st = states.get(el), at = el.ownerDocument.activeElement, fk = at && el.contains(at) ? at.getAttribute("data-fk") : null;
    if (!st) {
      st = { hover: null, widths: {}, charts: {} };
      states.set(el, st);
      el.classList.add("rs-root");
      bind(el, st);
    }
    st.res = res || NONE;
    st.opts = opts;
    st.rendering = true;
    el.innerHTML = opts.project ? branchHtml(st) : repositoryHtml(st);
    el.querySelectorAll("[data-w]").forEach(function (e) { e.style.width = e.getAttribute("data-w") + "%"; });
    fit(el, st);
    var again = fk && el.querySelector('[data-fk="' + fk + '"]');
    if (again) again.focus({ preventScroll: true });
    st.rendering = false;
  }

  window.sfProjectResources = { render: render, use: use };
})();
