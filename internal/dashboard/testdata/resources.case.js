// Runs static/project-resources.js against testdata/resources.fixture.json in a Node vm.
// usage: node resources.case.js <project-resources.js> <fixture.json>
const fs = require("fs"), vm = require("vm"), assert = require("assert");
const [, , js, fixture] = process.argv;
const ctx = { console, Date, Math, Object, Array, WeakMap, Number, String };
ctx.window = ctx; vm.createContext(ctx);
vm.runInContext(fs.readFileSync(js, "utf8"), ctx);
const api = ctx.sfProjectResources;
assert.ok(api && typeof api.render === "function", "window.sfProjectResources.render missing");
const base = JSON.parse(fs.readFileSync(fixture, "utf8"));
const NOW = 1700000004;
const clone = () => JSON.parse(JSON.stringify(base));

function fakeEl() {
  return { innerHTML: "", addEventListener() {}, querySelector() { return null; }, querySelectorAll() { return []; }, contains() { return false; }, classList: { add() {} }, ownerDocument: { activeElement: null } };
}
function draw(res, opts) { const el = fakeEl(); api.render(el, res, Object.assign({ range: "15m", now: NOW, name: "acme-web" }, opts)); return el.innerHTML; }
function card(html, id) { const i = html.indexOf('data-chart="' + id + '"'); assert.ok(i > 0, "chart " + id + " missing"); return html.slice(i, html.indexOf("</svg>", i)); }
const count = (s, re) => (s.match(re) || []).length;

// series paths: one line per run of samples; a stopped period splits a checkout's line
let html = draw(clone());
const cpu = card(html, "cpu"), mem = card(html, "mem");
assert.strictEqual(count(cpu, /class="rs-line rs-s\d"/g), 3, "cpu: main 1 run + feature 2 runs");
assert.strictEqual(count(mem, /class="rs-line rs-s\d"/g), 3, "memory by checkout: lines");
assert.strictEqual(count(mem, /class="rs-area rs-s\d"/g), 3, "memory by checkout: areas");

// the gap breaks the path and never drops to zero
const featureCpu = [...cpu.matchAll(/<path class="rs-line rs-s2" d="([^"]+)"/g)].map((m) => m[1]);
assert.strictEqual(featureCpu.length, 2, "feature cpu is two paths");
const baseline = 8 + (180 - 8 - 22); // T + plot height at the default 560 px width
for (const d of featureCpu) for (const p of d.slice(1).split("L")) assert.ok(parseFloat(p.split(" ")[1]) < baseline - 1, "a point sits on the baseline (zero) in " + p);
const x = (d, last) => parseFloat((last ? d.split("L").pop() : d.slice(1).split("L")[0]).split(" ")[0]);
assert.ok(x(featureCpu[1], false) - x(featureCpu[0], true) > 30, "gap is wider than one sample step");

// kind toggle: stacked by kind, utility has no service so it stays out
html = draw(clone(), { kindToggle: "kind" });
assert.strictEqual(count(card(html, "mem"), /class="rs-line rs-s\d"/g), 3, "kind view: one run each (a gap needs every member stopped)");
assert.ok(html.includes("host app") && html.includes("Stacked by service kind") && !html.includes(">utility<"));
html = draw(clone(), { kindToggle: false });
assert.ok(!html.includes('name="rs-by"'), "toggle hidden");

// attention at 86 %, failed at 96 %
html = draw(clone());
assert.ok(/data-tone="attention"/.test(html) && !/data-tone="failed"/.test(html), "86 % is attention");
assert.ok(html.includes("callout-attention") && html.includes("app on main uses 86 % of its memory limit"), "attention callout");
assert.ok(html.includes("rs-tone-attention"));
const hot = clone(); hot.services[0].mem_bytes = Math.round(hot.services[0].mem_limit_bytes * 0.96);
html = draw(hot);
assert.ok(/data-tone="failed"/.test(html) && html.includes("callout-failed"), "96 % is failed");
const cool = clone(); cool.services[0].mem_bytes = Math.round(cool.services[0].mem_limit_bytes * 0.5);
html = draw(cool);
assert.ok(!html.includes("callout-attention") && !html.includes("callout-failed") && !html.includes("data-tone="), "50 % is fine");

// table view
html = draw(clone());
assert.ok(html.includes("Show chart data as a table"));
const tbody = html.slice(html.indexOf("<tbody>"), html.indexOf("</tbody>"));
assert.strictEqual(count(tbody, /<tr>/g), 12, "twelve rows");
assert.ok(tbody.includes("stopped"), "the stopped period reads stopped");
assert.ok(tbody.includes("now"), "last row is now");

// units: non-breaking space before every unit, MB under 1 GB, GB with one decimal
assert.ok(html.includes("1.7 GB"), "GB one decimal");
assert.ok(/\d MB/.test(html) && /\d %/.test(html));
const text = html.replace(/<[^>]*>/g, "");
assert.ok(!/\d (MB|GB)\b/.test(text), "plain space before a unit: " + (text.match(/.{10}\d (MB|GB)\b.{5}/) || [""])[0]);
const sentence = text.match(/acme-web uses.*?memory/)[0];
assert.strictEqual(sentence, "acme-web uses " + (base.totals.cpu_pct / 100).toFixed(1) + "\u00a0cores of 10, " + api._fmt.bytes(base.totals.mem_bytes) + " of 32\u00a0GB memory");
assert.strictEqual(api._fmt.bytes(512 * 1048576), "512 MB");
assert.strictEqual(api._fmt.bytes(1073741824 * 3.55), "3.5 GB".replace("3.5", (3.55).toFixed(1)));
assert.strictEqual(api._fmt.pct(6.25), "6.3 %".replace("6.3", (6.25).toFixed(1)));

// A running service can have history but no reading since wake.
const waking = clone();
Object.assign(waking.services[0], { sample_missing: true, cpu_pct: 0, mem_bytes: 0, mem_limit_bytes: 0 });
waking.totals.cpu_pct -= base.services[0].cpu_pct;
waking.totals.mem_bytes -= base.services[0].mem_bytes;
html = draw(waking);
const usageRows = (page) => page.split('<div class="rs-row').slice(1).map((row) =>
  [...row.matchAll(/class="mono rs-val[^"]*">([^<]*)</g)].map((match) => match[1]));
const usage = usageRows(html);
assert.deepStrictEqual(usage[1], ["—", "—"], "running without a sample");
assert.deepStrictEqual(usage[0], ["—", "—"], "partial checkout");
assert.deepStrictEqual(usage[usage.length - 1], ["—", "—"], "partial project");
assert.deepStrictEqual(usage[2], ["5.1 %", "422 MB"], "available peer");
assert.deepStrictEqual(usage[4], usageRows(draw(base))[4], "complete checkout");
assert.ok(html.includes("CPU and memory totals") && !html.includes("acme-web uses"), "partial summary");
assert.ok(html.includes("2.8 GB</strong> of disk"), "partial summary keeps disk usage");
assert.ok(!html.includes(">0.0 % RAM") && !html.includes("callout-attention"), "no placeholder share or alert");
assert.strictEqual(count(html, /class="rs-legend-val">—/g), 2, "incomplete checkout legends");
assert.strictEqual(count(draw(waking, { kindToggle: "kind" }), /class="rs-legend-val">—/g), 2, "incomplete kind and CPU legends");
assert.strictEqual(card(html, "cpu"), cpu, "prior series stays visible");
delete waking.services[0].sample_missing;
html = draw(waking);
assert.deepStrictEqual(usageRows(html)[1], ["0.0 %", "0 MB"], "measured zero");
assert.ok(html.includes("acme-web uses"), "complete summary");

// hostile names never become markup
const bad = clone(), evil = '<img src=x onerror=alert(1)>', evilCo = '"><script>alert(2)</script>';
bad.series.forEach((s) => { if (s.service === "db") s.service = evil; if (s.checkout === "feature/invoices") s.checkout = evilCo; });
bad.services.forEach((s) => { if (s.service === "db") s.service = evil; if (s.checkout === "feature/invoices") s.checkout = evilCo; s.image = s.image && "<b>" + s.image; });
bad.disk[1].checkout = evilCo;
html = draw(bad, { name: "<i>x</i>" });
assert.ok(!html.includes("<img") && !html.includes("<script") && !html.includes("<i>x") && !html.includes("<b>acme"), "unescaped markup");
assert.ok(html.includes("&lt;img src=x onerror=alert(1)&gt;") && html.includes("&lt;script&gt;"));
assert.ok(!/ on\w+=/.test(html.replace(/&[a-z]+;/g, "")) || !/<[^>]* on\w+=/.test(html), "event handler attribute");

// empty state: no samples yet. Charts say so, the disk chart still shows.
const none = clone(); none.series.forEach((s) => { s.points = []; }); none.services.forEach((s) => { s.state = "starting"; });
html = draw(none);
assert.strictEqual(count(html, /Collecting samples… \(first point in 10 s\)/g), 2, "empty state in both time charts");
assert.ok(html.includes("rs-disk-row") && !html.includes("Show chart data as a table"));
assert.ok(!html.includes("<path"), "no paths without samples");

none.services.forEach((s) => { s.sample_missing = true; });
assert.ok(usageRows(draw(none)).every((row) => row.join("") === "——"), "before the first sample");

// nothing runs
const off = clone(); off.series.forEach((s) => { s.points = []; }); off.services.forEach((s) => { s.state = "stopped"; });
assert.ok(draw(off).includes("Nothing runs. Volumes keep 1.4 GB."), "stopped summary");

// A newly started dashboard has no disk measurement while Docker is idle.
off.disk_deferred = true;
html = draw(off);
assert.ok(html.includes("Last recorded sizes") && html.includes("1.4 GB"), "cached disk usage");
off.totals.volumes_bytes = off.totals.images_bytes = off.totals.disk_bytes = 0;
off.disk.forEach((d) => { d.volumes_bytes = 0; });
off.images = [];
html = draw(off);
assert.ok(html.includes("Disk measurements are paused") && !html.includes("Volumes keep"), "deferred disk summary");
assert.ok(!html.includes("rs-disk-row") && !html.includes("Images are counted"), "no empty disk chart");
assert.ok(!/data-label="Disk"><span class="mono">0 MB/.test(html), "unknown disk usage shown as zero");

// a limit equal to the machine total is no limit; stats_error shows a stale state; sampled_at drives the age
html = draw(clone());
assert.ok(!/422\u00a0MB \//.test(html.replace(/<[^>]+>/g, "")) && html.includes("% RAM"), "VM-total limit is no limit");
assert.ok(html.includes("Sampled 4 s ago"), "sampled_at");
const err = clone(); err.stats_error = "docker stats timed out";
html = draw(err);
assert.ok(html.includes("Stats unavailable: docker stats timed out") && html.includes("rs-stale-on"), "stats_error");

// one branch: three cards with its own services, and its part of the images
const figures = (page) => page.split("<figure").slice(1).map((f) => f.replace(/<svg[\s\S]*?<\/svg>/g, "").replace(/<[^>]*>/g, "|").replace(/\|+/g, "|").split("|").filter((w) => w && !/^ class=/.test(w)).slice(0, 3).map((w) => w.replace(/\u00a0/g, " ")).join("; "));
const mine = { project: "sf-invoices", kindToggle: false };
html = draw(clone(), mine);
assert.deepStrictEqual(figures(html), ["Memory; steady for 15 min; 1.3 GB", "CPU; of one core; 19.3 %", "Disk; volumes and its share of images; 1.3 GB"]);
assert.ok(html.includes(">600\u00a0MB</span>") && html.includes(">725\u00a0MB</span>"), "its volumes, and half of the images that main uses too");
assert.strictEqual(count(card(html, "mem"), /class="rs-line rs-s\d"/g), 2, "no other branch has a line here, and the time that it was stopped is a gap");
assert.ok(card(html, "mem").includes(">2\u00a0GB<") || card(html, "mem").includes(">2.0\u00a0GB<"), "the scale fits the branch");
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
assert.deepStrictEqual([tops("mem"), tops("cpu")], [["0 MB", "64.0 GB", "128.0 GB"], ["0 %", "3200 %", "6400 %"]]);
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

// no inline style attribute may reach the markup (CSP)
assert.ok(!/ style=/.test(draw(clone())), "inline style in markup");
console.log("ok");
