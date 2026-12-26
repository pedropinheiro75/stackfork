// Fake elements for the tests of the page scripts: parse makes one for each tag of an HTML text,
// with its attributes, and matches says if a simple selector finds it, or one of a list.
function matches(n, sel) {
  if (sel.includes(", ")) return sel.split(", ").some((one) => matches(n, one));
  const m = /^(\w*)(?:\.([\w-]+))?((?:\[[^\]]+\])*)$/.exec(sel);
  return (!m[1] || n.tag === m[1]) && (!m[2] || (" " + (n.attrs.class || "") + " ").includes(" " + m[2] + " ")) &&
    [...m[3].matchAll(/\[([\w-]+)(?:=["']([^"']*)["'])?\]/g)].every(([, k, v]) => (k === "open" ? n.open : k in n.attrs && (v === undefined || n.attrs[k] === v)));
}
// heard is called when an element takes the focus, as the event focusin is.
function parse(html, doc, heard) {
  return [...html.matchAll(/<(\w+)((?:\s+[\w-]+(?:="[^"]*")?)*)\s*\/?>/g)].map(([, tag, list]) => {
    const attrs = {};
    let text = "";
    for (const [, k, v] of list.matchAll(/([\w-]+)(?:="([^"]*)")?/g)) attrs[k] = v === undefined ? "" : v;
    const n = { tag, attrs, scrollTop: 0, scrollHeight: 500, tabIndex: Number(attrs.tabindex || 0), dataset: {}, style: {}, children: [], className: attrs.class || "",
      get textContent() { return text; }, set textContent(v) { text = v; n.children = []; },
      getAttribute: (k) => (k in attrs ? attrs[k] : null), setAttribute(k, v) { attrs[k] = String(v); }, removeAttribute(k) { delete attrs[k]; }, closest: (s) => (matches(n, s) ? n : null),
      appendChild(c) { n.children.push(c); },
      focus(how) { doc.activeElement = n; n.how = how; heard(n); }, scrollIntoView() { n.scrolled = (n.scrolled || 0) + 1; } };
    for (const k of Object.keys(attrs)) if (k.startsWith("data-")) n.dataset[k.slice(5).replace(/-(\w)/g, (_, c) => c.toUpperCase())] = attrs[k];
    return n;
  });
}
// stubEl is the place of a drawing: the script writes its regions, and the test clicks and types
// there. Another text in it takes the regions away.
function stubEl(doc) {
  let regions = {};
  const writes = {}, handlers = {}, body = { dataset: {} };
  const region = (name) => regions[name] || (regions[name] = { hidden: false, scrollTop: 0, scrollLeft: 0, nodes: [], html: "",
    get innerHTML() { return this.html; }, set innerHTML(v) { this.html = v; this.nodes = parse(v, doc, (n) => handlers.focusin({ target: n })); writes[name] = (writes[name] || 0) + 1; },
    querySelector(sel) { return this.nodes.find((n) => matches(n, sel)) || null; } });
  const all = () => Object.values(regions).flatMap((r) => r.nodes);
  const el = { get regions() { return regions; }, writes, handlers, body, get innerHTML() { return el.skeleton || ""; }, set innerHTML(v) { el.skeleton = v; regions = {}; }, contains: (n) => all().includes(n), addEventListener(t, f) { handlers[t] = f; },
    querySelector(sel) { const m = /^\[data-region="(\w+)"\]$/.exec(sel); return !el.skeleton ? null : m ? region(m[1]) : sel === ".pw-body" ? body : null; }, querySelectorAll: (sel) => all().filter((n) => matches(n, sel)) };
  el.find = (sel) => all().find((n) => matches(n, sel));
  el.card = (id) => el.find('[data-node="' + id + '"]');
  el.click = (sel, detail) => handlers.click({ target: typeof sel === "string" ? el.find(sel) : sel, detail: detail === undefined ? 1 : detail });
  el.key = (key) => { let held = true; handlers.keydown({ key, target: doc.activeElement, preventDefault() { held = false; } }); return !held; };
  el.at = () => doc.activeElement && (all().includes(doc.activeElement) ? "" : "lost ") + (doc.activeElement.dataset.node || doc.activeElement.dataset.fk);
  el.cardHTML = (id) => new RegExp('data-node="' + id + '"[\\s\\S]*?</button>').exec(regions.canvas.html)[0];
  el.pressed = () => all().filter((n) => n.attrs["aria-pressed"] === "true" && n.dataset.node).map((n) => n.dataset.node).join();
  return el;
}
module.exports = { matches, parse, stubEl };
