// The drawing of a start (static/project-workflow.js) against workflow.fixture.json, on a page of
// fakes: what the script writes becomes controls that take the focus and the events. Prints
// "ok" when every check passes.
const fs = require("fs"), vm = require("vm"), assert = require("assert"), path = require("path");
// The clock stands still: a second that passes between two drawings writes the panel again.
const NOW = Date.parse("2026-01-03T12:00:00Z");
const win = { sfDash: { fmtDur: (ms) => ms + " ms", agoText: (at) => "ago " + Math.round((NOW - Date.parse(at)) / 1000) } }, doc = { activeElement: null };
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "../static/project-workflow.js"), "utf8"), { window: win, document: doc, Date });
const wf = win.sfProjectWorkflow;
const fx = JSON.parse(fs.readFileSync(path.join(__dirname, "workflow.fixture.json"), "utf8"));
const clone = (more) => Object.assign(JSON.parse(JSON.stringify(fx)), more);
const same = (a, b, ...why) => assert.deepStrictEqual(JSON.parse(JSON.stringify(a)), b, ...why); // the values come from another realm

const fakes = require("./fakes.js"), stubEl = () => fakes.stubEl(doc);
// draw renders a project and remembers what the page heard
function draw(project, opts, el) {
  el = el || stubEl();
  el.told = el.told || [];
  wf.render(el, project, Object.assign({ mode: "container", checkout: "", node: null, project: "sf-x", onSelect: (id) => el.told.push("step " + id), onMode: (m) => el.told.push("mode " + m) }, opts));
  return el;
}
const canvas = (el) => el.regions.canvas.innerHTML, panel = (el) => el.regions.panel.innerHTML;
const liveIds = (html) => [...html.matchAll(/<button[^>]*data-node="([^"]*)"[^>]*>/g)].filter((m) => !m[0].includes('tabindex="-1"')).map((m) => m[1]);
const count = (s, re) => (s.match(re) || []).length;
const words = (html) => html.replace(/<svg[\s\S]*?<\/svg>/g, "").replace(/<[^>]*>/g, "|").replace(/\|+/g, "|").replace(/\u00a0/g, " ").replace(/^\||\|$/g, "");
// the drawing as one line: | is a way that the run took, and : one that it did not. The bars of
// a split are the ways into its branches and out of them.
const way = (html) => [...html.matchAll(/class="pw-edge[^"]*" data-reached="(\d)"|data-node="([^"]*)"|class="pw-decision">([^<]*)<|pw-ready" data-on="(\d)"|(pw-start)"|(pw-skip-note)"/g)]
  .map((m) => (m[1] ? (m[1] === "1" ? "|" : ":") : m[2] || m[3] || (m[4] ? (m[4] === "1" ? "READY" : "ready") : m[5] ? "Start" : "skip"))).join(" ");
const bars = (html) => [...html.matchAll(/class="pw-branch([^"]*)"(?: data-on="(\d)")? data-in="(\d)"(?: data-out="(\d)")?/g)].map((m) => (m[1].trim().replace("pw-", "").replace("-branch", "").replace("branch-", "") || "steps") + (m[2] || "") + m[3] + (m[4] || "")).join(" ");
const says = (html, id) => words((/<span class="state [\s\S]*/.exec(new RegExp('data-node="' + id + '"[\\s\\S]*?</button>').exec(html)[0]) || [""])[0]);
const rows = (html) => [...html.matchAll(/<dt>([^<]*)<\/dt><dd>([^<]*)<\/dd>/g)].map((m) => m[1] + ": " + m[2].replace(/\u00a0/g, " "));

// --- the plan of a mode, without a run
let el = draw(fx), html = canvas(el);
same(liveIds(html), ["secrets", "prepare", "up", "seed", "migrate"]);
assert.equal(count(html, /class="pw-node"/g), 10, "container 5 + hybrid 5 cards");
assert.equal(count(html, /tabindex="-1" aria-hidden="true"/g), 5, "the cards of the other mode are out of the tab order");
const rest = " : up-deps : New data volume? : seed-host : : skip : : migrate-host : : api : : app : : ready";
assert.equal(way(html), "Start | secrets | prepare | Mode? | up | New data volume? | seed | | skip | | migrate | READY" + rest, "every way of this mode is open");
assert.equal(bars(html), "mode11 steps11 skip11 mode00 steps00 skip00 steps00 steps00");
assert.equal(words(html), "Start|secrets|, stackfork, |resolve secrets|prepare|, stackfork, |prepare --profile dev|Mode?|container|up|, Docker, |compose up|New data volume?|yes|seed|, Docker, service app, |npm run db:seed|no|skip seed|migrate|, Docker, service app, |npm run db:migrate|Ready at nginx:80/|hybrid|" +
  "up-deps|, Docker, |compose up without app, nginx|New data volume?|yes|seed-host|, this machine, |npm run db:seed|Draft|no|skip seed-host|migrate-host|, this machine, |npm run db:migrate &quot;x&quot; &amp;&amp; echo &lt;&quot;&#39;&amp;&gt;|start together|api|, this machine, |npm run api|app|, this machine, |npm run dev -- --port $PORT|Ready");
assert.ok(!html.includes("pw-ran") && !html.includes("pw-key") && !/data-state="[^"]/.test(html), "no branch has its colour on it, and no step a result");
assert.match(html, /<div class="pw-split pw-modes" role="group" aria-label="Mode\?">/);
assert.equal(count(html, /<div class="pw-split pw-bypass" role="group" aria-label="New data volume\?">/g), 2);
assert.match(html, /aria-pressed="true">container<\/button>/);
assert.match(html, /aria-pressed="false">hybrid<\/button>/);
same([el.regions.panel.hidden, el.body.dataset.panel, panel(el), el.regions.drafts.innerHTML], [true, "0", "", ""]);
same(["drafts", "canvas", "panel", "list"].filter((r) => el.skeleton.includes('data-region="' + r + '"')), ["drafts", "canvas", "panel", "list"]);
same([count(html, /<span class="pw-edge" data-reached="\d"><\/span>/g), count(html, /<span class="pw-edge pw-edge-tall" data-reached/g), html.includes('<span class="pw-terminal pw-ready" data-on="1" title="http://acme-web.localhost">Ready at nginx:80/</span>'), html.includes('<span class="pw-terminal pw-ready" data-on="0">Ready</span>')], [9, 6, true, true]);
assert.ok(!/class="state/.test(el.cardHTML("up")) && el.cardHTML("up").includes('title="compose up">compose up</span>'), "a verified step says nothing");
assert.equal(bars(canvas(draw(fx, { mode: "hybrid" }))), "mode00 steps00 skip00 mode11 steps11 skip11 steps11 steps11");
assert.ok(el.regions.list.innerHTML.includes('<li><code class="mono">seed</code>: Docker, service app; npm run db:seed; recorded and verified</li>'), el.regions.list.innerHTML);

// a click on the other mode asks for it, on its button and on its dimmed side; a dimmed card is no control
el.click('[data-fk="m:hybrid"]');
el.click('.pw-mode-branch[data-mode-to="hybrid"]');
el.click(el.card("api"));
el.handlers.focusin({ target: el.card("api") });
same([el.told, el.regions.panel.hidden], [["mode hybrid", "mode hybrid"], true]);
assert.ok(!el.find('.pw-mode-branch[data-mode-to="container"]'), "this mode is there already");

// --- a run of the other mode did not follow this plan
el = draw(fx, { checkout: "login" });
assert.ok(!canvas(el).includes("pw-ran") && !canvas(el).includes('data-state="failed"'));

// --- hybrid with the failed run of a branch
const HY = { mode: "hybrid", checkout: "login", project: "sf login" };
el = draw(fx, HY);
html = canvas(el);
same(liveIds(html), ["secrets", "prepare", "up-deps", "seed-host", "migrate-host", "api", "app"], "the focus goes as the flow does");
const other = " : up : New data volume? : seed : : skip : : migrate : ready";
assert.equal(way(html), "Start | secrets | prepare | Mode?" + other + " | up-deps | New data volume? : seed-host : | skip | | migrate-host : : api : : app : : ready", "nothing after the step that failed was taken");
assert.equal(bars(html), "mode00 steps00 skip00 mode11 steps00 skip11 steps00 steps00");
assert.ok(html.startsWith('<div class="pw-flow pw-ran fork-0"><span class="pw-terminal pw-start"><span class="pw-key" aria-hidden="true"></span>Start, run 38 of fix/login</span>'));
same(["secrets", "prepare", "up-deps", "seed-host", "migrate-host", "api", "up"].map((id) => says(html, id)), ["Succeeded |20 ms", "Skipped", "Succeeded |9 s", "Skipped", "Failed |1.4 s", "Not reached", ""], "one state for each step, and none for the other mode");
same(["prepare", "migrate-host", "api"].map((id) => el.card(id).dataset.state), ["skipped", "failed", "pending"]);
assert.ok(el.cardHTML("api").includes('<span class="state state-off" title="Not reached">Not reached</span>') && el.cardHTML("migrate-host").includes('title="cd . &amp;&amp; npm run db:migrate">'));
assert.ok(el.regions.list.innerHTML.includes("; Succeeded in 9 s</li>"));
assert.match(html, /<span class="state state-off" title="Skipped: already prepared"><svg class="g g-off" aria-hidden="true" focusable="false"><use href="#g-ring"\/>/);
assert.ok(el.regions.drafts.innerHTML.includes("seed-host is a draft"));
assert.ok(words(el.regions.list.innerHTML).includes("migrate-host|: this machine; npm run db:migrate &quot;x&quot; &amp;&amp; echo &lt;&quot;&#39;&amp;&gt;; trusted on this machine; Failed in 1.4 s, exit 1"), words(el.regions.list.innerHTML));
assert.ok(words(el.regions.list.innerHTML).includes("seed-host|: this machine; npm run db:seed; a draft: a start skips it until your agent verifies it; Skipped, setup is a draft"));
const drafts = clone(), app = drafts.workflow.hybrid.nodes.find((n) => n.id === "app"); app.plan_state = "draft"; app.skip_reason = "setup is a draft";
assert.ok(draw(drafts, HY).regions.drafts.innerHTML.includes("seed-host, app are drafts"));
// a start runs the other steps of a plan that nobody verified in this mode
app.skip_reason = "";
el = draw(drafts, { mode: "hybrid", node: "app" });
same([says(canvas(el), "app"), rows(panel(el)).pop(), el.regions.drafts.innerHTML.includes("seed-host is a draft")], ["Not verified", "Trust: not verified in this mode, or changed since then", true]);

// --- how far a run came: a step can have no entry, when the plan got it later or it had nothing to do
const ran = (steps, outcome, set) => { const p = clone(); Object.assign(p.checkouts[0].last_run, { steps, outcome: outcome || "succeeded" }); p.checkouts[0].lane = 3; if (set) set(p); return canvas(draw(p, { checkout: "main" })); };
const ok = { state: "succeeded", ms: 100 };
let got = ran({ prepare: ok, up: ok, migrate: ok });
assert.equal(way(got), "Start | secrets | prepare | Mode? | up | New data volume? : seed : | skip | | migrate | READY" + rest, "it came past secrets, and went around the seed");
same([says(got, "seed"), says(got, "secrets"), bars(got).split(" ").slice(0, 3).join(" ")], ["", "", "mode11 steps00 skip11"], "nobody knows about them");
assert.match(got, /^<div class="pw-flow pw-ran fork-3">/, "the way has the colour of the branch");
assert.equal(way(ran({ prepare: ok, up: ok, seed: ok, migrate: ok })), "Start | secrets | prepare | Mode? | up | New data volume? | seed | : skip : | migrate | READY" + rest);
assert.equal(way(ran({ prepare: ok, up: ok, seed: { state: "failed", ms: 1 }, migrate: { state: "pending" } }, "failed")), "Start | secrets | prepare | Mode? | up | New data volume? | seed : : skip : : migrate : ready" + rest);
got = ran({ prepare: { state: "running", ms: 0 }, up: { state: "pending" } }, "running");
assert.equal(way(got), "Start | secrets | prepare : Mode? : up : New data volume? : seed : : skip : : migrate : ready" + rest);
assert.ok(/data-node="secrets"[^>]*data-state="pending"/.test(ran({}, "interrupted")));
got = ran({ up: ok }, "failed", (q) => { q.workflow.container.nodes.find((n) => n.id === "prepare").plan_state = "draft"; });
assert.equal(says(got, "prepare"), "", "on a run a card says how the step went, and not what the plan is");
assert.equal(way(ran({}, "interrupted")), "Start : secrets : prepare : Mode? : up : New data volume? : seed : : skip : : migrate : ready" + rest);
got = ran({ up: { state: "odd", ms: 1 } }, "failed", (p) => { const n = p.workflow.container.nodes; n.find((x) => x.id === "secrets").skip_reason = "no <secrets>"; n.find((x) => x.id === "new-volume").skip_reason = "it has data"; n.find((x) => x.id === "ready").label = "app:3000"; n.find((x) => x.id === "ready").entry_url = "http://a"; });
same([says(got, "secrets"), says(got, "up")], ["no &lt;secrets&gt;", "Not reached"], "what the plan knows about a step without an entry, and a state that nobody knows");
assert.ok(got.includes('skip seed<span class="pw-dim">, it has data</span>') && got.includes('data-on="0" title="http://a">Ready at app:3000</span>'));

// a decision whose first answer has no steps is drawn as the other: the steps go straight down
const turned = clone(), e = turned.workflow.container.edges, yes = e.findIndex((x) => x.from === "new-volume" && x.label === "yes");
e.push(e.splice(yes, 1)[0]);
assert.ok(e.findIndex((x) => x.from === "new-volume" && x.label === "no") < e.findIndex((x) => x.from === "new-volume" && x.label === "yes"));
assert.equal(canvas(draw(turned)), canvas(draw(fx)));

// --- the panel of a step
el = draw(fx, HY);
el.click(el.card("migrate-host"));
same([el.told, el.regions.panel.hidden, el.body.dataset.panel, el.pressed(), el.at()], [["step migrate-host"], false, "1", "migrate-host", null], "a click with the mouse leaves the focus");
let p = panel(el);
same(rows(p), ["Runs in: this machine", "Took: 1.4 s", "Runs: when the migrations changed", "Trust: trusted on this machine"]);
assert.equal(words(p.slice(p.indexOf('<h4 class="pw-panel-h">Command'), p.indexOf("<details"))).replace(/ago \d+/g, "N d ago"),
  "Command|npm run db:migrate &quot;x&quot; &amp;&amp; echo &lt;&quot;&#39;&amp;&gt;|As stackfork runs it|cd . &amp;&amp; npm run db:migrate|Log|" + words(/<pre class="mono-log pw-panel-log"[\s\S]*?<\/pre>/.exec(p)[0]) + "|Runs of this step|run 38|Failed|1.4 s|N d ago|run 30|Succeeded|2.1 s|N d ago|run 22|Not reached", "one that a run did not reach has no time");
assert.ok(/<pre class="mono-log pw-panel-log" tabindex="0" data-fk="log" aria-label="Log of migrate-host">[^<]*connection refused/.test(p));
assert.ok(p.includes('<a class="btn" data-fk="run" href="#environment/sf%20login/runs/38/migrate-host">Open run 38</a>'), "the page of the run has the rest");
assert.ok(p.includes("stackfork learn record step --id migrate-host --kind exec --once schema --on host --cmd "));
assert.ok(p.includes('data-fk="copy-cmd" data-copy="cd . &amp;&amp; npm run db:migrate"'), "what runs is what a person copies");
el.click(el.card("seed-host"));
same(rows(panel(el)).slice(1), ["Runs: when the data volume is new", "Trust: a draft: a start skips it until your agent verifies it", "Skipped: setup is a draft"]);
assert.ok(!panel(el).includes(">Log<"), "a log only of what failed");
el.click(el.card("api"));
same([rows(panel(el)), /runs\/38">Open run 38/.test(panel(el))], [["Runs in: this machine", "Runs: at every start", "Trust: trusted on this machine"], true], "a step that has no part of the run");
el.click(el.card("up-deps"));
assert.equal(rows(panel(el))[0], "Runs in: Docker");
assert.ok(panel(el).includes('up-deps</h3><span class="state state-ok"><svg') && !panel(el).includes("As stackfork runs it") && !panel(el).includes("Runs of this step"));
el.click(el.card("up-deps"));
assert.equal(el.told.length, 4, "it is open already");
const reason = clone(); reason.checkouts[1].last_run.steps["migrate-host"].log_tail = "";
assert.ok(/pw-panel-log"[^>]*>exit 1</.test(panel(draw(reason, Object.assign({ node: "migrate-host" }, HY)))), "without a log the reason");
const oneOff = clone(), task = oneOff.workflow.container.nodes.find((n) => n.id === "up");
Object.assign(task, { on: "one-off", step_kind: "exec", service: "app", command_raw: "bun install", command: "bun install in app in a one-off container" });
el = draw(oneOff, { node: "up" });
assert.ok(panel(el).includes("--on one-off --service app --cmd &#39;bun install&#39;") && rows(panel(el))[0] === "Runs in: Docker, in a container of its own" && !panel(el).includes("Open run"), "no run, no page of it");
same([el.pressed(), el.told], ["up", []], "the address names the step, and the page knows it");
assert.equal(draw(fx, { node: "api" }).regions.panel.hidden, true, "a step of the other mode");
el = draw(fx, { node: "secrets" });
assert.ok(panel(el).includes('secrets</h3><button') && !el.regions.panel.hidden, "the first step, and no state without a run");
const odd = clone(); Object.assign(odd.checkouts[0].last_run.steps, { up: { state: "odd", ms: 0 } });
Object.assign(odd.workflow.container.nodes.find((n) => n.id === "up"), { command_expanded: "compose up" });
el = draw(odd, { node: "up", checkout: "main" });
assert.ok(panel(el).includes(">Not reached</span>") && !panel(el).includes("As stackfork runs it"), "a state that nobody knows, and the same command twice");
el = draw(clone({ workflow: Object.assign({}, fx.workflow, { container: Object.assign({}, fx.workflow.container, { nodes: fx.workflow.container.nodes.map((n) => (n.id === "up" ? Object.assign({}, n, { plan_state: "untrusted", command: "" }) : n)) }) }) }), { node: "up" });
assert.ok(/state-attention[\s\S]*Not trusted<\/span>/.test(panel(el)) && says(canvas(el), "up") === "Not trusted" && !panel(el).includes(">Command<") && !panel(el).includes("copy-cmd"), "a step without a command");

// --- the time that a step took, and when it ran
const took = (ms) => says(ran({ up: { state: "succeeded", ms } }), "up").split("|")[1];
same([0, 999, 1000, 1500, 10000, 59900, 59950, 72000].map(took), ["0 ms", "999 ms", "1 s", "1.5 s", "10 s", "59.9 s", "59950 ms", "72000 ms"]);
const since = (s) => { const q = clone(); q.workflow.container.nodes.find((n) => n.id === "up").recent_runs = [{ id: 1, state: "succeeded", ms: 5, started_at: new Date(NOW - s * 1000).toISOString() }]; return /pw-dim">([^<]*)<\/span><\/li>/.exec(panel(draw(q, { node: "up" })))[1]; };
same([5, 260000].map(since), ["ago 5", "ago 260000"], "the same words as in the rows");

// --- a poll that brings another time for an earlier run writes the panel only. The focus stays
// where it was in it
el = draw(fx, Object.assign({ node: "migrate-host" }, HY));
el.find('[data-fk="run"]').focus();
const older = clone(); older.workflow.hybrid.nodes.find((n) => n.id === "migrate-host").recent_runs[0].started_at = "2026-01-01T00:00:00Z";
draw(older, Object.assign({ node: "migrate-host" }, HY), el);
same([el.writes.canvas, el.writes.panel, el.at()], [1, 2, "run"]);
draw(older, Object.assign({ node: "migrate-host" }, HY), el);
assert.equal(el.writes.panel, 2, "the same again changes nothing");
// --- lines that go round: each card is there once, and the page does not wait for ever
const round = { name: "round", modes: ["container"], checkouts: [], workflow: { container: { nodes: [{ id: "start", kind: "terminal" }, { id: "up", kind: "step", title: "up", command: "x" }, { id: "ready", kind: "step", title: "ready", command: "y" }],
  edges: [["start", "up"], ["up", "ready"], ["ready", "up"], ["ready", "ready"]].map(([from, to]) => ({ from, to, label: "" })), parallel: [] } } };
same(liveIds(canvas(draw(round))), ["up", "ready"]);
// --- when a step runs
const runs = (more) => { const q = clone(); Object.assign(q.workflow.container.nodes.find((n) => n.id === "up"), more); return rows(panel(draw(q, { node: "up" }))).find((r) => r.startsWith("Runs: ")).slice(6); };
same([{}, { once: "data" }, { once: "schema" }, { once: "deps" }, { once: "deps", where: "host" }].map(runs), ["at every start", "when the data volume is new", "when the migrations changed", "when a lock file changed", "when a lock file changed, or its packages are not there"]);

// a step that nobody recorded says where stackfork found it
const from = (source) => { const q = clone(); q.workflow.container.nodes.find((n) => n.id === "up").source = source; return rows(panel(draw(q, { node: "up" }))).filter((r) => r.startsWith("Comes from")).join(); };
same(["adapter <app>", undefined].map(from), ["Comes from: adapter &lt;app&gt;", ""]);

// --- the keyboard: the arrows open the panel of each card, Enter moves into it and Escape leaves it
el = draw(fx, HY);
el.card("secrets").focus();
same([["ArrowDown", "ArrowRight", "ArrowUp", "ArrowLeft", "ArrowLeft", "End", "ArrowDown", "Home", "x"].map((k) => [el.key(k), el.at(), el.pressed()].join(" ")), el.card("prepare").scrolled], [["true prepare prepare", "true up-deps up-deps", "true prepare prepare", "true secrets secrets", "true secrets secrets", "true app app", "true app app", "true secrets secrets", "false secrets secrets"], 2]);
el.click(el.card("secrets"), 0);
assert.equal(el.at(), "panel-title");
assert.equal(el.key("ArrowDown"), false, "in the panel an arrow scrolls");
same([el.key("Escape"), el.regions.panel.hidden, el.at(), el.told.slice(-1)[0], el.body.dataset.panel, el.key("Escape")], [true, true, "secrets", "step null", "0", false], "the focus is on the card again, and that does not open it");
draw(clone({ checkouts: fx.checkouts.map((c) => Object.assign({}, c, { lane: 2 })) }), HY, el); // a poll draws the cards again
same([el.at(), el.regions.panel.hidden, el.writes.canvas], ["secrets", true, 2], "neither does a poll");
el.card("api").focus();
same([el.regions.panel.hidden, el.told.slice(-1)[0]], [false, "step api"], "a person who moves there does");
el.click('[data-fk="close"]');
same([el.regions.panel.hidden, el.at()], [true, "api"]);

// --- a poll with the same data writes nothing. With other data the panel keeps what a person
// scrolled and opened, and a panel of another step starts anew
const STEP = Object.assign({ node: "migrate-host" }, HY);
el = draw(fx, STEP);
const before = JSON.stringify(el.writes), log = () => el.find(".pw-panel-log");
assert.equal(log().scrollTop, 500, "a log starts at its end");
draw(clone(), STEP, el);
assert.equal(JSON.stringify(el.writes), before);
log().scrollTop = 0;
el.find("details").open = true;
const later = clone(); later.checkouts[1].last_run.steps["migrate-host"].ms = 2500;
draw(later, STEP, el);
same([rows(panel(el))[1], log().scrollTop, el.find("details").open], ["Took: 2.5 s", 0, true]);
draw(later, Object.assign({}, STEP, { node: "api" }), el);
assert.equal(el.find("details").open, undefined);
draw(later, STEP, el);
assert.equal(log().scrollTop, 500);
// another mode brings its side into view, and the same one does not move
const seen = () => el.find('.pw-mode-branch[data-on="1"]').scrolled || 0;
assert.equal(seen(), 0);
draw(fx, {}, el);
assert.equal(seen(), 1);

// --- hostile strings are escaped everywhere
const evil = clone(), up = evil.workflow.container.nodes.find((n) => n.id === "up"), bad = '<img src=x onerror=1>"\'';
Object.assign(up, { title: bad, command: "a'b" + bad, command_expanded: bad, service: bad, skip_reason: bad });
Object.assign(evil.checkouts[0], { branch: bad }); evil.checkouts[0].last_run.steps.up = { state: "failed", ms: 1, reason: bad, log_tail: bad };
evil.workflow.container.nodes.forEach((n) => { if (n.label) n.label = bad; });
el = draw(evil, { node: "up", checkout: "main" });
for (const r of Object.values(el.regions)) assert.ok(!/<img|"'/.test(r.innerHTML), r.innerHTML);
assert.ok(panel(el).includes("&#39;a&#39;\\&#39;&#39;b"), "a quote in --cmd is quoted for the shell, then escaped");
console.log("ok");
