// Runs static/project-resources.js against testdata/resources.fixture.json in a Node vm.
// usage: node resources.case.js <project-resources.js> <fixture.json>
const fs = require("fs"), vm = require("vm"), assert = require("assert");
const [, , js, fixture] = process.argv;
const NOW = 1700000004;
let clock = NOW, watch = null; // the time, and what the page does when the width changes
const ctx = { console, Date: { now: () => clock * 1000, parse: Date.parse }, Math, Object, Array, WeakMap, Number, String, requestAnimationFrame: (f) => f(), ResizeObserver: class { constructor(f) { watch = f; } observe() {} } };
ctx.window = ctx; vm.createContext(ctx);
vm.runInContext(fs.readFileSync(js, "utf8"), ctx);
const api = ctx.sfProjectResources;
assert.ok(api && typeof api.render === "function", "window.sfProjectResources.render missing");
const base = JSON.parse(fs.readFileSync(fixture, "utf8"));
const clone = () => JSON.parse(JSON.stringify(base));

function fakeEl() {
  return { innerHTML: "", addEventListener() {}, querySelector() { return null; }, querySelectorAll() { return []; }, contains() { return false; }, classList: { add() {} }, ownerDocument: { activeElement: null } };
}
function draw(res, opts) { const el = fakeEl(); api.render(el, res, Object.assign({ range: "15m" }, opts)); return el.innerHTML; }
function card(html, id) { const i = html.indexOf('data-chart="' + id + '"'); assert.ok(i > 0, "chart " + id + " missing"); return html.slice(i, html.indexOf("</svg>", i)); }
const count = (s, re) => (s.match(re) || []).length;
const plain = (h) => h.replace(/<svg[\s\S]*?<\/svg>/g, "").replace(/<[^>]*>/g, "|").replace(/\|+/g, "|").replace(/\u00a0/g, " ").replace(/^\||\|$/g, "");
const part = (html, from, to) => { const i = html.indexOf(from); assert.ok(i >= 0, "no " + from); return html.slice(i, html.indexOf(to, i)); };
const sentence = (html) => plain(part(html, '<p class="rs-sentence">', "</p>")).replace(/\|/g, "");
const legends = (html) => html.split('<ul class="rs-legend"').slice(1).map((l) => plain(l.slice(l.indexOf("<li>"), l.indexOf("</ul>"))));

// a line for each run of samples, in the colour of its branch. A stopped time splits it.
let el, html = draw(clone());
const cpu = card(html, "cpu"), mem = card(html, "mem");
assert.deepStrictEqual([cpu, mem].map((c) => [...c.matchAll(/class="rs-line( fork-\d)"/g)].map((m) => m[1]).join("")), [" fork-0 fork-2 fork-2", " fork-0 fork-2 fork-2"], "main is the first one, wherever the server has it");
assert.strictEqual(count(mem, /class="rs-area fork-\d"/g), 3);
assert.strictEqual(count(cpu, /class="rs-area/g), 0);
assert.strictEqual(count(cpu, /class="rs-dot fork-\d"/g), 2, "a dot where each one is now");

// the gap breaks the path and never drops to zero
const featureCpu = [...cpu.matchAll(/<path class="rs-line fork-2" d="([^"]+)"/g)].map((m) => m[1]);
const baseline = 22 + 150; // the words of the marks, and the height of the drawing
for (const d of featureCpu) for (const p of d.slice(1).split("L")) assert.ok(parseFloat(p.split(" ")[1]) < baseline - 1, "a point sits on the baseline (zero) in " + p);
const x = (d, last) => parseFloat((last ? d.split("L").pop() : d.slice(1).split("L")[0]).split(" ")[0]);
assert.ok(x(featureCpu[1], false) - x(featureCpu[0], true) > 30, "gap is wider than one sample step");

// where a branch began or ended there is a line, with the words when they have room
const marks = (c) => [...c.matchAll(/<line class="rs-mark" x1="([\d.]+)"[^>]*y1="(\d+)"[^>]*\/>(?:<text class="rs-axis" x="([\d.]+)" y="13" text-anchor="(\w+)">([^<]*)<)?/g)].map((m) => [m[2], m[4], m[5]]);
assert.deepStrictEqual(marks(cpu), [["4", "start", "feature/invoices started"], ["22", undefined, undefined]], "the newest one has its words, and the other one is too near");
const late = clone(); late.series.slice(3).forEach((s) => { s.points = s.points.slice(-20); });
assert.deepStrictEqual(marks(card(draw(late), "cpu")), [["4", "end", "feature/invoices started"]], "words at the right end go to the left");
const nap = clone(), early = nap.series[3].points[35][0];
nap.series.slice(3).forEach((s) => { s.points = s.points.filter((p) => p[0] <= early); });
nap.services.slice(3).forEach((s) => { s.state = "stopped"; });
nap.branches[0].state = "sleeping";
html = draw(nap);
assert.deepStrictEqual(marks(card(html, "mem")), [["4", "start", "feature/invoices fell asleep"]]);
assert.deepStrictEqual(legends(html).map((l) => l.split("|").slice(-2).join(" ")), ["feature/invoices asleep", "feature/invoices asleep"]);
nap.branches[0].state = "stopped";
html = draw(nap);
assert.deepStrictEqual([marks(card(html, "mem"))[0][2], legends(html)[0].split("|").pop()], ["feature/invoices stopped", "stopped"]);
const closed = clone(); // the dashboard was closed: nobody has a sample
closed.series.forEach((s) => { s.points = s.points.filter((p) => p[0] < NOW - 600 || p[0] > NOW - 300); });
assert.strictEqual(marks(card(draw(closed), "cpu")).length, 2, "time without a sample says nothing about a branch");
assert.strictEqual(count(card(draw(closed), "cpu"), /class="rs-line/g), 5, "and no line goes over it");

// near the limit of its memory: attention at 86 %, failed at 96 %
html = draw(clone());
assert.ok(html.includes('<div class="notice notice-attention">') && plain(html).includes("app of main uses 86 % of its memory limit|1.7 GB of 2.0 GB. It had 1.3 GB 15 min ago. Above the limit Docker stops the container. Raise |mem_limit| in the Compose file, or restart app."), plain(html));
const hot = clone(); hot.services[0].mem_bytes = Math.round(hot.services[0].mem_limit_bytes * 0.96);
assert.ok(draw(hot).includes('<div class="notice notice-failed">'), "96 % is failed");
const cool = clone(); cool.services[0].mem_bytes = Math.round(cool.services[0].mem_limit_bytes * 0.5);
assert.ok(!draw(cool).includes('class="notice'), "50 % is fine");
const none = (res) => { res.services.forEach((s) => { s.mem_limit_bytes = res.machine.memory_bytes; }); return res; };
assert.ok(!draw(none(clone())).includes('class="notice'), "the memory of the whole machine is no limit");

// the values as a table
const tbody = part(html, "<tbody>", "</tbody>");
assert.strictEqual(count(tbody, /<tr>/g), 12, "twelve rows");
assert.ok(tbody.includes("stopped"), "the stopped period reads stopped");
assert.ok(tbody.includes("now"), "last row is now");
assert.strictEqual(plain(part(html, "<thead>", "</thead>")), "Time|main memory|feature/invoices memory|main CPU|feature/invoices CPU");

// units: non-breaking space before every unit, MB under 1 GB, GB with one decimal
const text = html.replace(/<[^>]*>/g, "");
assert.ok(!/\d (MB|GB)\b/.test(text), "plain space before a unit: " + (text.match(/.{10}\d (MB|GB)\b.{5}/) || [""])[0]);

// one sentence says it all
assert.strictEqual(sentence(html), "2 branches use 3.7 GB of memory and 53.9 % of one core. 2 branches hold 2.8 GB of disk.");
const busy = clone(); busy.totals.cpu_pct = 153.9; busy.services.slice(3).forEach((s) => { s.state = "stopped"; }); busy.disk.pop();
assert.strictEqual(sentence(draw(busy)), "1 branch uses 3.7 GB of memory and 1.5 cores. 1 branch holds 2.8 GB of disk.");
assert.deepStrictEqual(legends(html), ["main|2.4 GB|feature/invoices|1.3 GB", "main|34.6 %|feature/invoices|19.3 %"]);

// the disk of every branch, and what is heavy now
const rows = (html, cls) => part(html, '<' + cls, "</" + cls.slice(0, 2) + ">").split("<li").slice(1).map((l) => plain("<li" + l) + ";" + [...l.matchAll(/class="rs-bar( [\w-]+)" data-w="([\d.]+)"/g)].map((m) => m[1] + " " + Math.round(m[2])).join(""));
assert.deepStrictEqual(rows(html, 'ul class="rs-rows rs-disk"'), ["main|1.5 GB|: 815 MB in volumes, 725 MB of images; fork-0 53 rs-share 47", "feature/invoices|1.3 GB|: 600 MB in volumes, 725 MB of images; fork-2 39 rs-share 47"]);
assert.deepStrictEqual(rows(html, 'ol class="rs-rows rs-heavy"'), ["app|main|1.7 GB; fork-0 100", "app|feature/invoices|911 MB; fork-2 52", "db|main|422 MB; fork-0 24", "db|feature/invoices|380 MB; fork-2 22", "api|main|281 MB; fork-0 16"]);
assert.ok(html.includes('<span class="tile" data-kind="postgres" aria-hidden="true"><span class="service-logo" data-kind="postgres"></span></span><span class="rs-service" title="db">db</span><a class="rs-of mono" href="#environment/sf-main"'), "its tile, and a way to its branch");
assert.ok(/data-kind="host" aria-hidden="true"><svg[^>]*><use href="#i-laptop"\/><\/svg><\/span><span class="rs-service" title="api">/.test(html), "an app of this machine");

// a service that runs can have samples from before, and no reading since it woke
const waking = clone();
Object.assign(waking.services[0], { sample_missing: true, cpu_pct: 0, mem_bytes: 0, mem_limit_bytes: 0 });
html = draw(waking);
assert.strictEqual(sentence(html), "Not every service has a reading yet. 2 branches hold 2.8 GB of disk.");
assert.deepStrictEqual(legends(html), ["main|\u2014|feature/invoices|1.3 GB", "main|\u2014|feature/invoices|19.3 %"], "a part is not the whole");
assert.strictEqual(rows(html, 'ol class="rs-rows rs-heavy"').length, 4);
assert.ok(!html.includes('class="notice'), "no alert from a reading that is not there");
assert.strictEqual(card(html, "cpu"), cpu, "its samples stay");
delete waking.services[0].sample_missing;
assert.ok(sentence(draw(waking)).includes(" use "), "a measured zero is a reading");

// many branches: four besides the trunk have a colour of their own, the ones that run first
const many = clone();
["b1", "b2", "b3", "b4", "b5"].forEach((name, i) => {
  many.branches.push({ project: "sf-" + name, branch: name, lane: i % 4 + 1, state: i ? "running" : "stopped", tiles: {} });
  many.series.push({ project: "sf-" + name, checkout: name, service: "app", where: "docker", points: base.series[3].points.map((p) => [p[0], 1, 1048576 * 10]) });
  many.services.push({ project: "sf-" + name, checkout: name, service: "app", where: "docker", state: i ? "running" : "stopped", cpu_pct: 1, mem_bytes: 1048576 * 10 });
});
assert.deepStrictEqual(legends(draw(many))[0].split("|").filter((w, i) => i % 2 === 0), ["main", "b2", "b3", "b4", "b5", "2 others"]);
assert.ok(card(draw(many), "mem").includes('class="rs-line fork-off"'), "the others are grey");
many.branches.pop(); many.series.pop(); many.services.pop();
assert.ok(legends(draw(many))[0].includes("|b1|"), "one alone keeps its name");
const lone = clone(); lone.branches.push({ project: "sf-old", branch: "old", lane: 3, state: "stopped", tiles: {} }); lone.series.push({ project: "sf-old", service: "app", where: "docker", points: [] }); lone.disk.push({ project: "sf-old", volumes_bytes: 1048576 * 90 });
html = draw(lone);
assert.ok(!legends(html)[0].includes("old") && rows(html, 'ul class="rs-rows rs-disk"')[2].endsWith("; fork-off 6"), "a stopped one has its disk, in grey, and no line");

// hostile names never become markup
const bad = clone(), evil = '<img src=x onerror=alert(1)>', evilCo = '"><script>alert(2)</script>';
[].concat(bad.series, bad.services).forEach((s) => { if (s.service === "db") s.service = evil; if (s.project === "sf-invoices") s.checkout = evilCo; if (s.image) s.image = "<b>" + s.image; });
bad.branches[0].branch = evilCo; bad.branches[0].tiles = { app: evilCo }; bad.stats_error = "<i>x</i>";
bad.services[3].mem_limit_bytes = bad.services[3].mem_bytes;
html = draw(bad);
assert.ok(!html.includes("<img") && !html.includes("<script") && !html.includes("<i>x") && !html.includes("<b>acme"), "unescaped markup");
assert.ok(html.includes("&lt;img src=x onerror=alert(1)&gt;") && html.includes("&lt;script&gt;"));
assert.ok(!/<[^>]* on\w+=/.test(html.replace(/="[^"]*"/g, "")), "event handler attribute");

// no samples yet: the charts say so, and the disk is there
const fresh = clone(); fresh.series.forEach((s) => { s.points = []; }); fresh.services.forEach((s) => { s.state = "starting"; });
html = draw(fresh);
assert.strictEqual(count(html, /Collecting samples\u2026 \(first point in 10 s\)/g), 2, "in both time charts");
assert.ok(html.includes("rs-disk") && !html.includes("The values as a table") && !html.includes("rs-legend"));
assert.ok(!html.includes("<path"), "no paths without samples");

// nothing runs
const off = clone(); off.series.forEach((s) => { s.points = []; }); off.services.forEach((s) => { s.state = "stopped"; });
html = draw(off);
assert.strictEqual(sentence(html), "Nothing runs. 2 branches hold 2.8 GB of disk.");
assert.strictEqual(count(html, /Nothing runs, so there is nothing to measure\./g), 2);
assert.ok(plain(html).includes("Heaviest services|memory, now|Nothing runs."));
off.services[0].state = "starting"; off.services[0].sample_missing = true;
assert.ok(plain(draw(off)).includes("Heaviest services|memory, now|Collecting samples\u2026"));
off.services[0].state = "stopped"; off.services[0].sample_missing = false;

// a dashboard that just began has no size of a disk while Docker is idle
off.disk_deferred = true;
assert.ok(draw(off).includes("the last sizes, volumes in the colour"), "sizes from before");
off.totals.volumes_bytes = off.totals.images_bytes = off.totals.disk_bytes = 0;
off.disk.forEach((d) => { d.volumes_bytes = 0; });
off.images = [];
html = draw(off);
assert.strictEqual(sentence(html), "Nothing runs.");
assert.ok(plain(html).includes("Disk|No sizes while Docker is idle.") && !/\b0 MB/.test(plain(html)), "nobody knows is not zero");
off.disk_deferred = false; off.disk_pending = true; // and with Docker it waits for the first count
html = draw(off);
assert.ok(sentence(html) === "Nothing runs." && plain(html).includes("Disk|Measuring\u2026") && !/\b0 MB/.test(plain(html)));
off.disk_pending = false; off.disk_failed = true;
html = draw(off);
assert.ok(sentence(html) === "Nothing runs." && plain(html).includes("Disk|Docker gave no sizes. The next try is in a minute.") && !/\b0 MB/.test(plain(html)));
const bare = clone(); bare.disk = [];
assert.ok(plain(draw(bare)).includes("No branch has a volume here.") && !sentence(draw(bare)).includes("hold"));

// when it was sampled, and how much history there is
html = draw(clone());
assert.ok(plain(html).includes("|Sampled 4 s ago|"), plain(html));
assert.ok(plain(draw(clone(), { range: "6h" })).includes("|Sampled 4 s ago, with 20 min of history|"));
const err = clone(); err.stats_error = "docker stats timed out";
assert.ok(plain(draw(err)).includes("Docker gives no new measures|docker stats timed out. The last values stay."), "stats_error");

// one branch: three cards with its own services, and its part of the images
const figures = (page) => page.split("<figure").slice(1).map((f) => f.replace(/<svg[\s\S]*?<\/svg>/g, "").replace(/<[^>]*>/g, "|").replace(/\|+/g, "|").split("|").filter((w) => w && !/^ class=/.test(w)).slice(0, 3).map((w) => w.replace(/\u00a0/g, " ")).join("; "));
const mine = { project: "sf-invoices" };
html = draw(clone(), mine);
assert.deepStrictEqual(figures(html), ["Memory; steady for 15 min; 1.3 GB", "CPU; of one core; 19.3 %", "Disk; volumes and its share of images; 1.3 GB"]);
assert.ok(html.includes(">600\u00a0MB</span>") && html.includes(">725\u00a0MB</span>"), "its volumes, and half of the images that main uses too");
assert.strictEqual(count(card(html, "mem"), /class="rs-line"/g), 2, "no other branch has a line here, and the time that it was stopped is a gap");
assert.ok(card(html, "mem").includes(">2\u00a0GB<"), "the scale fits the branch");
assert.ok(!html.includes("fork-") && !html.includes("rs-mark"), "the page has its colour, and says when it began");
assert.ok(card(html, "mem").includes('width="560" height="180"'), "and no place for the words");
assert.deepStrictEqual([count(html, /<figure class="rs-card rs-one"/g), count(draw(clone()), /<figure class="rs-card"/g)], [3, 4]);
// the chart keeps the last samples of a service that stopped or restarts, and the sum does not
const partial = clone();
Object.assign(partial.services[4], { sample_missing: true, state: "restarting" });
assert.deepStrictEqual(figures(draw(partial, mine)).slice(0, 2), ["Memory; without db; 911 MB", "CPU; of one core; 16.2 %"], "the sum says what it leaves out");
Object.assign(partial.services[4], { sample_missing: false, state: "stopped" });
assert.deepStrictEqual(figures(draw(partial, mine)).slice(0, 2), ["Memory; down 372 MB in 15 min; 911 MB", "CPU; of one core; 16.2 %"], "a service that stopped uses nothing");
partial.services.slice(3).forEach((s) => { s.sample_missing = true; s.state = "starting"; });
assert.strictEqual(figures(draw(partial, mine))[0].replace(/; .*$/, ""), "Memory");
assert.ok(/rs-now">—</.test(draw(partial, mine)), "no reading at all is not zero");
partial.series.slice(3).forEach((s) => { s.points = []; });
assert.ok(draw(partial, mine).includes("Collecting samples…"));
// two worktrees at one commit have one name: each has its own numbers
const twins = clone();
twins.services.concat(twins.series, twins.disk).forEach((x) => { x.checkout = "detached-1a2b3c4"; });
assert.deepStrictEqual(figures(draw(twins, mine)), figures(draw(clone(), mine)));
assert.strictEqual(draw(twins, mine).includes("725\u00a0MB</span>"), true, "and its own part of the images");
// a scale that ends where the list of steps ends, and goes on
const huge = clone();
huge.series[4].points = huge.series[4].points.map((p) => [p[0], 4000, 96 * 1073741824]);
const paths = draw(huge, mine).match(/ d="M[^"]+"/g).join(" ");
assert.ok(!/ -\d/.test(paths), "a point above the chart");
const tops = (id) => [...card(draw(huge, mine), id).matchAll(/text-anchor="end">([^<]*)</g)].map((m) => m[1].replace("\u00a0", " ")).slice(0, 3);
assert.deepStrictEqual([tops("mem"), tops("cpu")], [["0", "64 GB", "128 GB"], ["0 %", "3200 %", "6400 %"]]);
const idle = clone(); idle.services.slice(3).forEach((s) => { s.state = "stopped"; }); idle.series = idle.series.slice(0, 3);
assert.ok(draw(idle, mine).includes("Nothing runs, so there is nothing to measure."), "another branch that runs does not count");
assert.ok(draw(idle, Object.assign({ unknown: true }, mine)).includes("No measures while its state is unknown."), "Docker does not answer: it may run");
assert.ok(!/ style=/.test(html) && !draw(bad, { project: "sf-invoices" }).includes("<script"), "no style attribute and no markup from a name");

// what one service uses now, for its row
const cells = (u) => [u.cpu, u.mem].join("; ").replace(/\u00a0/g, " ") + (u.spark ? " line" : "");
assert.strictEqual(cells(api.use(clone(), "sf-main", "db")), "5.1 %; 422 MB line");
assert.strictEqual(cells(api.use(clone(), "sf-main", "host:api")), "7.2 %; 281 MB line");
assert.strictEqual(cells(api.use(clone(), "sf-main", "api")), "—; —", "a container and a local app can have the same name");
assert.strictEqual(cells(api.use(partial, "sf-invoices", "db")), "—; —");
assert.strictEqual(cells(api.use(idle, "sf-invoices", "db")), "—; —");
assert.strictEqual(cells(api.use(twins, "sf-invoices", "db")), "3.1 %; 380 MB line");
// the Project page and the page of a branch are in one document
const ids = (page) => [...page.matchAll(/ id="([^"]*)"/g)].map((m) => m[1]);
assert.deepStrictEqual(ids(draw(clone())).filter((i) => ids(html).concat(ids(draw(clone(), mine))).includes(i)), []);
for (const page of [draw(clone()), draw(clone(), mine)]) for (const m of page.matchAll(/ aria-(?:labelledby|describedby)="([^"]*)"/g)) assert.ok(ids(page).includes(m[1]), "no element is " + m[1]);

// --- a small one, where every number can be checked by hand: 15 minutes with four samples. Of
// 512 MB 100 are at 142.7, and x stands on main
const MB = 1048576, T0 = 1700000000, points = (list) => list.map(([t, c, m]) => [T0 - t, c, m * MB]);
const tiny = () => ({ range: "15m", interval_s: 100, machine: { cores: 4, memory_bytes: 8192 * MB }, totals: { cpu_pct: 40, mem_bytes: 400 * MB, disk_bytes: 0 }, disk: [], images: [],
  branches: [{ project: "p1", branch: "main", lane: 0, state: "running", tiles: {} }, { project: "p2", branch: "x", lane: 3, state: "stopped", tiles: {} }],
  series: [{ project: "p1", service: "app", where: "docker", points: points([[900, 10, 100], [600, 20, 200], [300, 30, 300], [0, 40, 400]]) }, { project: "p2", service: "app", where: "docker", points: points([[600, 5, 50], [300, 8, 100]]) }],
  services: [{ project: "p1", checkout: "main", service: "app", where: "docker", state: "running", cpu_pct: 40, mem_bytes: 400 * MB }, { project: "p2", checkout: "x", service: "app", where: "docker", state: "stopped" }] });
clock = T0;
html = draw(tiny());
const svg = (id) => { const i = html.indexOf('data-chart="' + id + '"'); return html.slice(html.indexOf("<svg", i), html.indexOf("</svg>", i)); };
assert.strictEqual(svg("mem"), [
  '<svg class="rs-svg" width="560" height="194" viewBox="0 0 560 194" aria-hidden="true" focusable="false">',
  '<line class="rs-grid" x1="46" x2="552" y1="172.0" y2="172.0"/>',
  '<text class="rs-axis" x="40" y="176.0" text-anchor="end">0</text>',
  '<line class="rs-grid" x1="46" x2="552" y1="97.0" y2="97.0"/>',
  '<text class="rs-axis" x="40" y="101.0" text-anchor="end">256\xa0MB</text>',
  '<line class="rs-grid" x1="46" x2="552" y1="22.0" y2="22.0"/>',
  '<text class="rs-axis" x="40" y="26.0" text-anchor="end">512\xa0MB</text>',
  '<text class="rs-axis" x="46.0" y="188" text-anchor="start">15 min ago</text>',
  '<text class="rs-axis" x="299.0" y="188" text-anchor="middle">8 min ago</text>',
  '<text class="rs-axis" x="552.0" y="188" text-anchor="end">now</text>',
  '<path class="rs-area fork-0" d="M46.0 142.7L214.7 113.4L383.3 84.1L552.0 54.8L552.0 172.0L383.3 172.0L214.7 172.0L46.0 172.0Z"/>',
  '<path class="rs-line fork-0" d="M46.0 142.7L214.7 113.4L383.3 84.1L552.0 54.8"/>',
  '<path class="rs-area fork-3" d="M214.7 98.8L383.3 54.8L383.3 84.1L214.7 113.4Z"/>',
  '<path class="rs-line fork-3" d="M214.7 98.8L383.3 54.8"/>',
  '<line class="rs-mark" x1="383.3" x2="383.3" y1="4" y2="172"/>',
  '<text class="rs-axis" x="377.3" y="13" text-anchor="end">x stopped</text>',
  '<line class="rs-mark" x1="214.7" x2="214.7" y1="4" y2="172"/>',
  '<text class="rs-axis" x="220.7" y="13" text-anchor="start">x started</text>',
  '<line class="rs-cross" x1="0" x2="0" y1="22" y2="172" hidden="hidden"/>',
].join(""));
assert.strictEqual(svg("cpu"), [
  '<svg class="rs-svg" width="560" height="194" viewBox="0 0 560 194" aria-hidden="true" focusable="false">',
  '<line class="rs-grid" x1="46" x2="552" y1="172.0" y2="172.0"/>',
  '<text class="rs-axis" x="40" y="176.0" text-anchor="end">0\xa0%</text>',
  '<line class="rs-grid" x1="46" x2="552" y1="97.0" y2="97.0"/>',
  '<text class="rs-axis" x="40" y="101.0" text-anchor="end">25\xa0%</text>',
  '<line class="rs-grid" x1="46" x2="552" y1="22.0" y2="22.0"/>',
  '<text class="rs-axis" x="40" y="26.0" text-anchor="end">50\xa0%</text>',
  '<text class="rs-axis" x="46.0" y="188" text-anchor="start">15 min ago</text>',
  '<text class="rs-axis" x="299.0" y="188" text-anchor="middle">8 min ago</text>',
  '<text class="rs-axis" x="552.0" y="188" text-anchor="end">now</text>',
  '<path class="rs-line fork-0" d="M46.0 142.0L214.7 112.0L383.3 82.0L552.0 52.0"/>',
  '<circle class="rs-dot fork-0" cx="552.0" cy="52.0" r="4"/>',
  '<path class="rs-line fork-3" d="M214.7 157.0L383.3 148.0"/>',
  '<line class="rs-mark" x1="383.3" x2="383.3" y1="4" y2="172"/>',
  '<text class="rs-axis" x="377.3" y="13" text-anchor="end">x stopped</text>',
  '<line class="rs-mark" x1="214.7" x2="214.7" y1="4" y2="172"/>',
  '<text class="rs-axis" x="220.7" y="13" text-anchor="start">x started</text>',
  '<line class="rs-cross" x1="0" x2="0" y1="22" y2="172" hidden="hidden"/>',
].join(""));
// a second service in one branch: between two samples near enough it counts in part, and too far
// from them not at all
const odd = tiny();
odd.series.push({ project: "p1", service: "db", where: "docker", points: points([[900, 10, 0], [450, 10, 90], [300, 10, 0]]) });
html = draw(odd);
assert.ok(svg("cpu").includes('<path class="rs-line fork-0" d="M46.0 112.0L214.7 112.0L299.0 67.0L383.3 52.0L552.0 52.0"/>'), svg("cpu")); // 10 + 10, 20, 25 + 10, 30 + 10 and 40 of 50 %
assert.ok(svg("mem").includes('<path class="rs-line fork-0" d="M46.0 142.7L214.7 113.4L299.0 72.4L383.3 84.1L552.0 54.8"/>'), svg("mem")); // 100, 200, 250 + 90, 300 and 400 of 512 MB

// the same values at twelve times. Where nobody measured there is none, and that is not "stopped"
const table = (res, opts) => { const h = draw(res, opts); return h.slice(h.indexOf("<tbody>")).split("<tr>").slice(1).map((r) => plain(r).split("|").join(" ")); };
assert.deepStrictEqual(table(tiny()), ["14 min ago 100 MB stopped 10.0 % stopped", "13 min ago 100 MB stopped 10.0 % stopped", "11 min ago 200 MB 50 MB 20.0 % 5.0 %", "10 min ago 200 MB 50 MB 20.0 % 5.0 %", "9 min ago 200 MB 50 MB 20.0 % 5.0 %", "8 min ago 200 MB 50 MB 20.0 % 5.0 %",
  "6 min ago 300 MB 100 MB 30.0 % 8.0 %", "5 min ago 300 MB 100 MB 30.0 % 8.0 %", "4 min ago 300 MB 100 MB 30.0 % 8.0 %", "3 min ago 300 MB 100 MB 30.0 % 8.0 %", "1 min ago 400 MB stopped 40.0 % stopped", "now 400 MB stopped 40.0 % stopped"]);
const away = tiny(); away.series.pop(); away.branches.pop(); away.services.pop(); away.series[0].points.splice(2, 1);
assert.deepStrictEqual(marks(card(draw(away), "cpu")), []);
assert.deepStrictEqual(table(away).slice(5, 10), ["8 min ago 200 MB 20.0 %", "6 min ago \u2014 \u2014", "5 min ago \u2014 \u2014", "4 min ago \u2014 \u2014", "3 min ago 400 MB 40.0 %"]);
const unseen = tiny(); unseen.series[0].points.splice(2, 1); unseen.series[1].points = points([[900, 5, 50], [600, 5, 50]]);
assert.deepStrictEqual(marks(card(draw(unseen), "cpu")), [], "it stopped while nobody measured");
const asleep = tiny(); asleep.branches[1].state = "sleeping"; asleep.series[1].points = points([[300, 5, 50], [0, 5, 50]]);
assert.deepStrictEqual(marks(card(draw(asleep), "cpu")).map((m) => m[2]), ["x started"], "it has samples up to now: it fell asleep after them");
// a branch above one that stopped stands on what is under it
const three = tiny(); three.branches.push({ project: "p3", branch: "z", lane: 4, state: "running", tiles: {} }); three.services.push({ project: "p3", service: "app", where: "docker", state: "running", cpu_pct: 1, mem_bytes: 50 * MB });
three.series.push({ project: "p3", service: "app", where: "docker", points: points([[900, 1, 50], [600, 1, 50], [300, 1, 50], [0, 1, 50]]) });
html = draw(three);
assert.ok(svg("mem").includes('<path class="rs-area fork-4" d="M46.0 128.1L214.7 84.1L383.3 40.2L552.0 40.2L552.0 54.8L383.3 54.8L214.7 98.8L46.0 142.7Z"/>'), svg("mem"));
// the first samples have ten minutes of place here, not the whole width
const young = tiny(); young.series[1].points = []; young.series[0].points = points([[100, 1, 1], [0, 1, 1]]);
html = draw(young);
const words = (id) => [...svg(id).matchAll(/text-anchor="\w+">([^<]*)</g)].map((m) => m[1].replace(/\u00a0/g, " ")).join(", ");
assert.deepStrictEqual([words("mem"), words("cpu")], ["0, 16 MB, 32 MB, 10 min ago, 5 min ago, now", "0 %, 5 %, 10 %, 10 min ago, 5 min ago, now"]);
// more branches than colours: the trunk has its own also when it stopped, then the ones that run
// or sleep. The others are one line, that never began
const colours = (res) => { // as lanes.go gives them: the ones that run or sleep first
  const idle = (b) => (b.state === "sleeping" || res.services.some((s) => s.project === b.project && s.state === "running") ? 0 : 1);
  res.branches.filter((b) => b.branch !== "main").sort((a, b) => idle(a) - idle(b) || (a.branch < b.branch ? -1 : 1)).forEach((b, i) => { b.lane = i % 4 + 1; });
};
const crowd = (running, without) => {
  const res = tiny(); res.services[0].state = "stopped";
  if (without) { res.branches.pop(); res.services.pop(); res.series.pop(); }
  ["a", "b", "c", "d", "e"].forEach((name, i) => {
    res.branches.push({ project: name, branch: name, lane: 0, state: name === "e" ? "sleeping" : "stopped", tiles: {} });
    res.services.push({ project: name, service: "app", where: "docker", state: i < running ? "running" : "stopped", cpu_pct: 1, mem_bytes: MB });
    res.series.push({ project: name, service: "app", where: "docker", points: points(i < running ? [[900, 1, 1], [600, 1, 1], [300, 1, 1], [0, 1, 1]] : i === 3 ? [[600, 1, 1]] : [[900, 1, 1], [600, 1, 1]]) });
  });
  colours(res);
  html = draw(res);
  return [legends(html)[0].split("|").filter((w, i) => i % 2 === 0).join(" "), legends(html)[0].split("|").pop(), marks(card(html, "cpu")).map((m) => m[2]).join(", ")];
};
assert.deepStrictEqual([crowd(3), crowd(4), crowd(4, true)], [["main a b c e 2 others", "stopped", "e fell asleep"], ["main a b c d 2 others", "stopped", ""], ["main a b c d e", "asleep", ""]]);
// five branches and no trunk: there are four colours, so the fifth one is grey
const noTrunk = tiny(); noTrunk.branches = []; noTrunk.series = []; noTrunk.services = [];
["a", "b", "c", "d", "e"].forEach((name) => {
  noTrunk.branches.push({ project: name, branch: name, lane: 0, state: "running", tiles: {} });
  noTrunk.services.push({ project: name, service: "app", where: "docker", state: "running", cpu_pct: 1, mem_bytes: MB });
  noTrunk.series.push({ project: name, service: "app", where: "docker", points: points([[100, 1, 1], [0, 1, 1]]) });
});
colours(noTrunk);
html = draw(noTrunk);
assert.deepStrictEqual([...svg("cpu").matchAll(/class="rs-line (fork-\w+)"/g)].map((m) => m[1]), ["fork-1", "fork-2", "fork-3", "fork-4", "fork-off"]);
// one that sleeps keeps its colour before one that stopped
const pair = tiny(); pair.branches[1] = { project: "p2", branch: "a", lane: 1, state: "stopped", tiles: {} };
pair.branches.push({ project: "p5", branch: "b", lane: 1, state: "sleeping", tiles: {} }); pair.services.push({ project: "p5", service: "app", where: "docker", state: "stopped" }); pair.series.push({ project: "p5", service: "app", where: "docker", points: points([[900, 1, 1], [600, 1, 1]]) });
html = draw(pair);
assert.deepStrictEqual([...svg("cpu").matchAll(/class="rs-line (fork-\w+)"/g)].map((m) => m[1]).concat(legends(html)[0]), ["fork-0", "fork-1", "fork-off", "main|400 MB|b|asleep|a|stopped"]);
// a branch that stopped or fell asleep a moment ago has its line up to there, and no value for now
const justNow = tiny(); justNow.services[0].state = "stopped"; justNow.branches[0].state = "sleeping";
html = draw(justNow);
assert.deepStrictEqual([legends(html), /class="rs-line fork-0"/.test(svg("mem"))], [["main|asleep|x|stopped", "main|asleep|x|stopped"], true]);
// hours, and a history that is shorter than the range
const long = tiny(); long.series[0].points = Array.from({ length: 217 }, (_, i) => [T0 - 21600 + i * 100, 1, MB]);
html = draw(long, { range: "6h" });
assert.deepStrictEqual([...svg("cpu").matchAll(/text-anchor="\w+">([^<]* ago|now)</g)].map((m) => m[1]), ["6 h ago", "3 h ago", "now"]);
assert.deepStrictEqual(table(long, { range: "6h" }).map((r) => r.split(" 1 MB")[0]), ["5 h 30 min ago", "5 h ago", "4 h 30 min ago", "4 h ago", "3 h 30 min ago", "3 h ago", "2 h 30 min ago", "2 h ago", "1 h 30 min ago", "1 h ago", "30 min ago", "now"]);
assert.ok(plain(html).includes("over the last") === false && html.includes('aria-label="CPU over the last 6 h. Use the arrow keys to read values."') && plain(html).includes("twelve points of the last 6 h|"));
const when = (seconds, more) => { const res = Object.assign(tiny(), { sampled_at: new Date((T0 - seconds) * 1000).toISOString() }, more); return plain(part(draw(res, { range: "1h" }), '<span class="rs-sub" title="Every', "</span>")); };
assert.deepStrictEqual([0, 59, 60, 3599, 7190].map((s) => when(s)), ["0 s", "59 s", "1 min", "1 h", "2 h"].map((t) => "Sampled " + t + " ago, with 15 min of history"));
assert.strictEqual(when(4, { series: tiny().series.map((x) => Object.assign(x, { points: [] })) }), "Sampled 4 s ago", "no sample is no history");
assert.strictEqual(plain(part(draw(tiny()), '<span class="rs-sub" title="Every', "</span>")), "Collecting samples\u2026");
assert.strictEqual(part(html, '<fieldset class="segmented', "</fieldset>").replace(/^.*?<\/legend>/, ""), ["15m", "1h", "6h"].map((r) => '<label><input type="radio" name="rs-range" value="' + r + '" data-fk="range:' + r + '"' + (r === "6h" ? " checked" : "") + "><span>" + { "15m": "15 min", "1h": "1 h", "6h": "6 h" }[r] + "</span></label>").join(""));
// a reading is from now, or it is not there: Docker gave no new one for ten minutes
clock = T0 + 600;
assert.deepStrictEqual(legends(draw(tiny(), { range: "1h" })), ["main|\u2014|x|stopped", "main|\u2014|x|stopped"]);
clock = T0;
// the disk: an image counts for the branches that use it, in equal parts
const held = tiny();
held.disk = [{ project: "p1", volumes_bytes: 30 * MB }, { project: "p2", volumes_bytes: 0 }];
held.images = [{ name: "shared", bytes: 100 * MB }, { name: "own", bytes: 50 * MB }, { name: "nobody", bytes: 900 * MB }];
held.services[0].image = held.services[1].image = "shared";
held.services.push({ project: "p1", service: "db", where: "docker", image: "own", state: "stopped" }, { project: "p1", service: "db2", where: "docker", image: "own", state: "stopped" });
held.branches.push({ project: "p3", branch: "no services", lane: 1, state: "stopped", tiles: {} });
assert.deepStrictEqual(rows(draw(held), 'ul class="rs-rows rs-disk"'), ["main|130 MB|: 30 MB in volumes, 100 MB of images; fork-0 23 rs-share 77", "x|50 MB|: 0 MB in volumes, 50 MB of images; rs-share 38"]);
assert.ok(draw(held).includes('<span class="rs-sub">volumes in the colour of the branch, its share of images in grey</span>'));
held.branches[1].state = "sleeping"; held.disk[1].volumes_bytes = 80 * MB; held.branches[0].state = "stopped"; held.services[0].state = "stopped";
assert.deepStrictEqual(rows(draw(held), 'ul class="rs-rows rs-disk"').map((r) => r.split("; ")[1]), ["fork-0 23 rs-share 77", "fork-3 62 rs-share 38"], "asleep it has its colour, and so has the trunk");
const split = (res, project) => part(draw(res, { project }), '<div class="rs-split"', "</div>");
assert.strictEqual(split(held, "p1"), '<div class="rs-split" role="img" aria-label="30\u00a0MB in volumes, 100\u00a0MB of images"><span class="rs-split-vol" data-w="23.1"></span><span class="rs-split-img"></span>');
held.disk[0].volumes_bytes = 0; held.images = [];
assert.strictEqual(split(held, "p1"), '<div class="rs-split" role="img" aria-label="0\u00a0MB in volumes, 0\u00a0MB of images">');
assert.ok(split(held, "p3").includes("0\u00a0MB in volumes"));
// before there is an answer nothing is known, and that is not zero
const before = (opts) => figures(draw(null, Object.assign({ project: "p1" }, opts)));
assert.deepStrictEqual(before(), ["Memory; \u2014", "CPU; of one core; \u2014", "Disk; volumes and its share of images; \u2014"]);
assert.ok(!/No sizes|Nothing|Collecting/.test(draw(null, { project: "p1" })) && draw(null, { project: "p1", unknown: true }).includes("No measures while its state is unknown."));
held.disk_deferred = true;
assert.ok(draw(Object.assign({}, held, { totals: { disk_bytes: 0 } }), { project: "p1" }).includes("No sizes while Docker is idle."));
held.disk_deferred = false; held.disk_pending = true;
html = draw(held, { project: "p1" });
assert.ok(figures(html)[2].endsWith("; \u2014") && html.includes('<p class="rs-empty">Measuring\u2026</p>') && !html.includes("rs-split"), "0 MB is a size");
held.disk_pending = false;
// how the memory of a branch went, from its first sample to now
const went = (list, now) => { const res = tiny(); res.series[0].points = points(list); res.services[0].mem_bytes = now * MB; return figures(draw(res, { project: "p1", range: "1h" }))[0].split("; ")[1]; };
assert.deepStrictEqual([went([[900, 1, 100], [0, 1, 400]], 400), went([[900, 1, 400], [0, 1, 100]], 100), went([[900, 1, 100], [0, 1, 107]], 107), went([[900, 1, 1000], [0, 1, 1020]], 1020), went([[900, 1, 1000], [0, 1, 1040]], 1040)],
  ["up 300 MB in 15 min", "down 300 MB in 15 min", "steady for 15 min", "steady for 15 min", "up 40 MB in 15 min"], "less than 8 MB or 3 % is nothing");
assert.deepStrictEqual([went([[60, 1, 100], [0, 1, 400]], 400), went([[59, 1, 100], [0, 1, 400]], 400)], ["up 300 MB in 1 min", "400 MB"], "a minute says something");
const later = tiny(); later.series.push({ project: "p1", service: "db", where: "docker", points: points([[900, 1, 0]]) }); later.series[0].points.shift(); later.series[2].points = [];
assert.strictEqual(figures(draw(later, { project: "p1" }))[0].split("; ")[1], "up 200 MB in 10 min", "from its first sample");
const some = (n) => { const res = tiny(); for (let i = 0; i < n; i++) res.services.push({ project: "p1", service: "s" + i, where: "docker", state: "starting", sample_missing: true }); return figures(draw(res, { project: "p1" }))[0].split("; ")[1]; };
assert.deepStrictEqual([some(1), some(2), some(3)], ["without s0", "without s0 and s1", "without 3 services"]);
// near a limit: the picture says how near
const near = (used, machine) => { const res = tiny(); res.machine.memory_bytes = (machine || 8192) * MB; Object.assign(res.services[0], { mem_bytes: used * MB, mem_limit_bytes: 1000 * MB }); const h = draw(res); return h.includes('class="notice') ? /class="notice notice-(\w+)">.*?#i-(\w+)"/.exec(h).slice(1).join(" ") + ": " + plain(part(h, '<span class="notice-detail">', " Above")) : ""; };
assert.deepStrictEqual([near(849), near(950, 1000), near(850), near(949), near(950)], ["", "", "attention warning: 850 MB of 1000 MB. It had 100 MB 15 min ago.", "attention warning: 949 MB of 1000 MB. It had 100 MB 15 min ago.", "failed alert: 950 MB of 1000 MB. It had 100 MB 15 min ago."]);
const flat = tiny(); Object.assign(flat.services[0], { mem_bytes: 900 * MB, mem_limit_bytes: 1000 * MB }); flat.series[0].points[0][2] = 850 * MB;
assert.ok(!plain(draw(flat)).includes("It had"), "it always had that much");
// the row of one service: its memory of the range, at least 64 MB high
const row = (res, project, service) => api.use(res, project, service).spark;
const open = '<svg class="rs-spark" width="72" height="20" viewBox="0 0 72 20" aria-hidden="true" focusable="false"><path class="rs-spark-line" d="';
assert.strictEqual(row(tiny(), "p1", "app"), open + 'M1.0 14.0L23.7 10.0L46.3 6.0L69.0 2.0"/><circle class="rs-spark-dot" cx="69.0" cy="2.0" r="2.5"/></svg>');
const small = tiny(); small.series[0].points = points([[900, 1, 16], [500, 1, 16], [400, 1, 32]]);
small.series.unshift({ project: "p1", service: "app", where: "host", points: points([[900, 1, 640], [0, 1, 640]]) }, { project: "p1", service: "db", where: "docker", points: [] });
small.services.push({ project: "p1", service: "db", where: "docker", state: "running", cpu_pct: 0, mem_bytes: 0 });
assert.strictEqual(row(small, "p1", "app"), open + 'M1.0 14.0M31.2 14.0L38.8 10.0"/><circle class="rs-spark-dot" cx="38.8" cy="10.0" r="2.5"/></svg>', "its own samples, and no line over a time that it was stopped");
assert.strictEqual(row(small, "p1", "db"), open + '"/></svg>');
// words of two marks at the right end, and a group has none
const ends = tiny(); ends.series[1].points = points([[100, 5, 50], [0, 5, 50]]); ends.services[1].state = "running";
ends.branches.push({ project: "p4", branch: "y", lane: 4, state: "running", tiles: {} }); ends.services.push({ project: "p4", service: "app", where: "docker", state: "running", cpu_pct: 1, mem_bytes: MB });
ends.series.push({ project: "p4", service: "app", where: "docker", points: points([[200, 5, 50], [100, 5, 50], [0, 5, 50]]) });
assert.deepStrictEqual(marks(card(draw(ends), "cpu")), [["4", "end", "x started"], ["22", undefined, undefined]]);

// --- a person reads the values: with the keyboard, with the pointer, and over a poll
const { matches, parse } = require("./fakes.js");
function pageEl(widths) {
  const on = {}, doc = { activeElement: null, createElement: (tag) => parse("<" + tag + ">", doc, () => {})[0] }, el = { nodes: [], html: "", ownerDocument: doc, classList: { add(c) { el.names.push(c); } }, names: [], addEventListener(t, f, capture) { on[t] = f; assert.strictEqual(!!capture, t === "toggle", "a toggle does not bubble"); }, contains: (n) => el.nodes.includes(n),
    get innerHTML() { return el.html; }, set innerHTML(v) {
      el.html = v;
      el.nodes = parse(v, doc, (n) => on.focusin({ target: n }));
      el.nodes.forEach((box, i) => {
        if (!box.dataset.chart) return;
        const end = el.nodes.findIndex((n, k) => k > i && n.dataset.live), mine = el.nodes.slice(i, end);
        Object.assign(box, { clientWidth: (widths || {})[box.dataset.chart] || 560, contains: (n) => mine.includes(n), getBoundingClientRect: () => ({ left: 100 }), querySelector: (sel) => mine.find((n) => matches(n, sel)) || null });
        mine.forEach((n) => { n.closest = (sel) => (sel === "[data-chart]" ? box : null); });
        Object.defineProperty(box.querySelector("svg"), "outerHTML", { set: (h) => el.drawn.push(h) });
      });
    },
    querySelector: (sel) => el.nodes.find((n) => matches(n, sel)) || null, querySelectorAll: (sel) => el.nodes.filter((n) => matches(n, sel)) };
  el.drawn = [];
  el.fire = (type, props) => on[type](props);
  el.chart = (id) => el.querySelector('[data-chart="' + id + '"]');
  el.key = (key) => { let held = false; on.keydown({ key, target: doc.activeElement, preventDefault() { held = true; } }); return held; };
  // tip is what stands beside the line, "" while nobody reads
  el.tip = (id) => { const box = el.chart(id), tip = box.querySelector(".rs-tip"), cross = box.querySelector(".rs-cross"); if ("hidden" in tip.attrs !== "hidden" in cross.attrs) return "one without the other"; return "hidden" in tip.attrs ? "" : tip.children.map((r) => (r.children.length ? r.children.map((c) => (c.className.startsWith("rs-key") ? c.className.replace("rs-key rs-key-line ", "") : c.textContent)).join(" ") : r.textContent)).join("; ").replace(/\u00a0/g, " ") + " @" + Math.round(cross.attrs.x1) + (cross.attrs.x1 === cross.attrs.x2 ? "" : "?") + " " + Math.round(parseFloat(tip.style.left)) + "px"; };
  return el;
}
el = pageEl();
const asked = [], shown = (more, res) => api.render(el, res || tiny(), Object.assign({ range: "15m", onRange: (r) => asked.push(r) }, more));
shown();
assert.strictEqual(el.tip("mem") + el.tip("cpu") + el.names, "rs-root");
assert.strictEqual(el.drawn.splice(0).length, 2, "the first time nobody knows the width");
el.chart("mem").focus();
assert.strictEqual(el.tip("mem"), "now; fork-0 400 MB main; fork-3 stopped x; 400 MB total @552 340px", "at the end first. It has no room on the right");
const live = (id) => el.querySelector('[data-live="' + id + '"]').textContent.replace(/\u00a0/g, " ");
assert.strictEqual(live("mem"), "now: main 400 MB, x stopped");
const reads = (id, keys) => keys.map((k) => [el.key(k), el.tip(id).split("; ").slice(0, 3).join("; ")].join(" "));
assert.deepStrictEqual(reads("mem", ["ArrowLeft", "PageUp", "Home", "ArrowLeft", "ArrowRight", "PageDown", "End", "ArrowRight", "x"]), ["true 5 min ago; fork-0 300 MB main; fork-3 100 MB x", "true 10 min ago; fork-0 200 MB main; fork-3 50 MB x", "true 15 min ago; fork-0 100 MB main; fork-3 stopped x", "true 15 min ago; fork-0 100 MB main; fork-3 stopped x",
  "true 10 min ago; fork-0 200 MB main; fork-3 50 MB x", "true 5 min ago; fork-0 300 MB main; fork-3 100 MB x", "true now; fork-0 400 MB main; fork-3 stopped x", "true now; fork-0 400 MB main; fork-3 stopped x", "false now; fork-0 400 MB main; fork-3 stopped x"]);
el.key("Home");
assert.strictEqual(el.tip("mem").split("@")[1], "46 58px", "and at the beginning it is on the right");
el.key("ArrowRight");
assert.strictEqual(live("mem"), "10 min ago: main 200 MB, x 50 MB");
clock = T0 + 5;
shown(); // a poll, five seconds later
assert.deepStrictEqual([el.tip("mem").split(" @")[0], el.ownerDocument.activeElement === el.chart("mem")], ["10 min ago; fork-0 200 MB main; fork-3 50 MB x; 250 MB total", true], "the line stays at its time, and the chart has the focus");
assert.strictEqual(live("mem"), "", "nobody hears it again at every poll");
assert.strictEqual(el.chart("mem").how.preventScroll, true);
assert.deepStrictEqual([el.key("Escape"), el.tip("mem")], [false, ""]);
el.key("ArrowLeft");
assert.strictEqual(el.tip("mem").split(";")[0], "5 min ago", "it begins at the end again");
el.fire("focusout", { target: el.chart("mem") });
assert.strictEqual(el.tip("mem"), "");
// the pointer: the nearest sample, one chart at a time
clock = T0;
shown();
el.ownerDocument.activeElement = null;
const over = (id, x) => el.fire("pointermove", { target: el.chart(id).querySelector("svg"), clientX: 100 + x });
over("cpu", 230);
assert.strictEqual(el.tip("cpu") + live("cpu"), "10 min ago; fork-0 20.0 % main; fork-3 5.0 % x @215 227px", "a line for each branch has no total");
over("mem", 300);
assert.deepStrictEqual([el.tip("cpu"), el.tip("mem").split(";")[0]], ["", "5 min ago"]);
el.fire("pointerout", { target: el.chart("mem"), relatedTarget: el.chart("mem").querySelector("svg") });
assert.notStrictEqual(el.tip("mem"), "", "it is still over the chart");
el.fire("focusout", { target: el.querySelector("summary") });
assert.notStrictEqual(el.tip("mem"), "", "the focus of something else has no say");
el.fire("pointerout", { target: el.chart("mem"), relatedTarget: null });
assert.strictEqual(el.tip("mem"), "");
el.chart("cpu").focus();
el.key("Home");
el.fire("pointerout", { target: el.chart("cpu"), relatedTarget: null });
assert.ok(el.tip("cpu").startsWith("15 min ago"), "who reads with the keyboard keeps the line");
for (const type of ["pointermove", "pointerout", "focusin", "focusout", "keydown"]) el.fire(type, { target: el.querySelector("summary") || { closest: () => null }, key: "Home" });
// another width, the lengths, the range and the table
assert.deepStrictEqual(el.drawn, [], "it was drawn for this width");
el = pageEl({ mem: 300, cpu: 700 });
shown();
assert.deepStrictEqual(el.drawn.map((d) => /width="(\d+)" height="(\d+)"/.exec(d).slice(1).join(" ")), ["300 164", "700 194"], "a narrow one is lower");
shown();
watch();
assert.strictEqual(el.drawn.length, 2, "and it is drawn once for a width");
el.chart("mem").clientWidth = 500;
el.chart("cpu").clientWidth = 60; // not on the page yet
watch();
assert.deepStrictEqual(el.drawn.slice(2).map((d) => /width="(\d+)"/.exec(d)[1]), ["500"]);
assert.deepStrictEqual(el.nodes.filter((n) => n.dataset.w).map((n) => [n.dataset.w, n.style.width].join(" ")), ["100.00 100.00%"]);
el.fire("change", { target: { type: "radio", name: "rs-range", value: "6h" } });
el.fire("change", { target: { type: "radio", name: "other", value: "1h" } });
el.fire("change", { target: { type: "text" } });
assert.deepStrictEqual(asked, ["6h"]);
assert.ok(!/<details[^>]* open/.test(el.html));
el.fire("toggle", { target: { open: true } });
shown();
assert.ok(/<details[^>]* open/.test(el.html), "the table stays open");
// nothing to read yet
shown({ project: "p1" });
over("mem", 200);
assert.strictEqual(el.tip("mem").split(" @")[0], "5 min ago; rs-key rs-key-line 300 MB main", "one branch needs no total");
const elsewhere = el.ownerDocument.activeElement = { getAttribute: () => "table" };
shown();
assert.strictEqual(el.ownerDocument.activeElement, elsewhere, "the focus of another part of the page stays there");
over("mem", 200); // 300 wide here
const bareEl = pageEl(), noPoints = tiny(); noPoints.series.forEach((x) => { x.points = []; });
shown({}, noPoints);
shown();
assert.strictEqual(el.tip("mem").split(";")[0], "5 min ago", "it is there again with the samples");
api.render(bareEl, noPoints, { range: "15m" });
bareEl.fire("focusin", { target: { closest: () => null } });
assert.strictEqual(bareEl.chart("mem"), null);

// no inline style attribute may reach the markup (CSP)
assert.ok(!/ style=/.test(draw(clone())), "inline style in markup");
console.log("ok");
