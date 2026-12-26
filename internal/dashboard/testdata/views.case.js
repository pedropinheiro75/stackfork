// The views and their addresses: each link shows one view, marks its place in the
// sidebar, and tells the pages with a script of their own when a person comes and
// goes.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const page = {}, calls = [], made = [];
  const el = (id) => page[id] || (page[id] = { id, dataset: {}, classList: { toggle() {}, contains: () => false }, querySelectorAll: () => [], querySelector: () => null });
  const items = ["environments", "repos", "disk", "settings"].map((view) => ({ dataset: { view }, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; } }));
  doc.getElementById = el;
  doc.querySelectorAll = (sel) => (sel === ".side-item" ? items : []);
  ctx.history = { pushState: (_s, _t, url) => made.push("push " + url), replaceState: (_s, _t, url) => made.push("replace " + url) };
  ctx.fetch = () => new Promise(() => {});
  const mine = (name) => ({ enter: () => calls.push("enter " + name), leave: () => calls.push("leave " + name) });
  ctx.window.sfProject = mine("project");
  ctx.window.sfBranch = mine("environment");
  // go follows an address and says what shows, what is marked and who was told
  const go = (hash, first) => {
    calls.length = made.length = 0;
    ctx.location.hash = hash;
    ex.setView(ex.viewFromHash(), first);
    const shows = Object.keys(page).filter((id) => id.startsWith("view-") && page[id].hidden === false).map((id) => id.slice(5));
    assert.equal(el("content").dataset.view, shows.join(), "the styles follow the view");
    return [shows.join(), items.filter((i) => i.attrs["aria-current"]).map((i) => i.dataset.view).join(), calls.join(", "), made.join()].join(" | ");
  };
  assert.equal(go("", true), "environments | environments | leave project, leave environment | replace #environments");
  assert.equal(go("#environment/sf-a/runs/4"), "environment | environments | leave project, enter environment | ", "a page keeps its address");
  assert.equal(el("page-head").hidden, true, "it has a head of its own");
  assert.equal(go("#project/acme-web?mode=hybrid"), "project | repos | leave environment, enter project | ", "who leaves goes first: both write the title");
  assert.equal(el("page-head").hidden, false);
  assert.equal(go("#instances"), "environments | environments | leave project, leave environment | ", "a link from before the views had these names");
  assert.equal(go("#nothing-like-it"), "environments | environments | leave project, leave environment | ");
  assert.equal(go("#settings"), "settings | settings | leave project, leave environment | ");
};
