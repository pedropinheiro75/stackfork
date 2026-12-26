// A Check or Set value in flight keeps its busy state on the new button after
// every render of the page of a repository.
module.exports = function (ex, t) {
  const { el, doc, assert, ctx } = t;
  const btn = (key, text, cls) => el({ dataset: { key }, disabled: false, textContent: text, classList: { contains: (c) => (cls || []).includes(c) } });

  let check = btn("/r/a/secrets/check", "Check");
  let setv = btn("/r/a/secret/NPM_TOKEN/menu/set", "Set value…", ["menu-item"]);
  doc.querySelectorAll = (sel) => (sel === "#rp-config [data-key]" ? [check, setv] : []);
  ex.state.secrets["/r/a/secrets/check"] = "Checking…";
  ex.state.secrets["/r/a/secret/NPM_TOKEN/menu/set"] = "Set value…";
  ex.paintSecrets();
  assert.equal(check.attrs["aria-disabled"], "true");
  assert.equal(check.textContent, "Checking…");
  assert.equal(setv.attrs["aria-disabled"], "true");
  assert.equal(setv.textContent, "Set value…", "a menu item keeps its label");

  check = btn("/r/a/secrets/check", "Check"); // a poll renders the section again
  setv = btn("/r/a/secret/NPM_TOKEN/menu/set", "Set value…", ["menu-item"]);
  ex.paintSecrets();
  assert.equal(check.attrs["aria-disabled"], "true", "the new Check button is still busy");
  assert.equal(check.textContent, "Checking…");
  assert.equal(setv.attrs["aria-disabled"], "true");

  delete ex.state.secrets["/r/a/secrets/check"];
  check = btn("/r/a/secrets/check", "Check");
  ex.paintSecrets();
  assert.equal(check.attrs["aria-disabled"], undefined, "a finished Check leaves the button alone");

  // --- Set value: macOS asks for it, one time however often somebody clicks, and at the end
  // the page and the settings are read again
  const said = [], posts = [], reads = [];
  let answer = { ok: true, message: "stored" };
  doc.getElementById = (id) => (id === "status-text" ? { set textContent(v) { said.push(v); } } : id === "status-when" ? {} : id === "activity-log" ? { firstChild: null, children: [], insertBefore() {} } : /^toast-/.test(id) ? { appendChild() {} } : null);
  doc.createElement = () => ({ setAttribute() {}, querySelector: (sel) => (sel === ".toast-text" ? { set textContent(v) { said.push("toast " + v); } } : { addEventListener() {} }) });
  ctx.fetch = (url, opts) => {
    if (!opts || opts.method !== "POST") { reads.push(url); return new Promise(() => {}); }
    posts.push(url + " " + opts.body);
    return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(answer) });
  };
  ctx.window.sfRepository = { refresh: () => reads.push("the page") };
  ex.state.view = "project";
  setv.dataset.repo = "/r/a";
  setv.dataset.name = "NPM_TOKEN";
  delete ex.state.secrets[setv.dataset.key];
  setv.attrs = {};
  const next = () => new Promise((r) => setImmediate(() => setImmediate(r))), set = ctx.window.sfDash.setSecretValue;
  set(setv);
  set(setv);
  assert.deepEqual([posts.splice(0), said.splice(0), setv.attrs["aria-disabled"]], [['/api/secrets/set {"repo":"/r/a","name":"NPM_TOKEN"}'], ["secrets: waiting for the dialog for NPM_TOKEN on this Mac"], "true"]);
  return next().then(next).then(() => {
    assert.deepEqual([said.splice(0), reads.splice(0), setv.attrs["aria-disabled"], Object.keys(ex.state.secrets)], [["secrets: NPM_TOKEN: stored", "toast NPM_TOKEN: stored"], ["the page", "/fragments/settings"], undefined, []]);

    // Check reads each reference once
    answer = { secrets: [{ status: "resolves" }, { status: "missing" }] };
    check.dataset.repo = "/r/a";
    const read = ctx.window.sfDash.checkSecrets;
    read(check);
    read(check);
    assert.deepEqual([posts.splice(0), check.textContent], [['/api/secrets/check {"repo":"/r/a"}'], "Checking…"]);
    return next().then(next);
  }).then(() => assert.deepEqual([said.pop(), check.textContent, reads.splice(0)], ["toast a: 1 of 2 secrets need attention", "Check", ["the page"]]));
};
