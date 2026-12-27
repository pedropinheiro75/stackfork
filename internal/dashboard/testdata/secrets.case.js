// Secrets: what is on its way stays on its button over a poll, the dialog that adds one, the
// value that a dialog of the system asks for, and the question before Unmap. A value never
// comes here, and what a person writes as a reference goes as it is, for the server to refuse.
module.exports = function (ex, t) {
  const { doc, assert, ctx } = t;
  const next = () => new Promise((r) => setImmediate(() => setImmediate(r))), after = () => next().then(next).then(next), take = (l) => l.splice(0);
  const posts = [], said = [], back = [];
  let answers = [], polls = 0;
  const dash = ctx.window.sfDash = {
    post: (url, body) => { posts.push(url + " " + JSON.stringify(body)); return new Promise((ok, no) => answers.push({ ok: (b, status) => ok({ ok: !status, status: status || 200, json: () => (b === "not json" ? Promise.reject(new Error("x")) : Promise.resolve(b)) }), no: () => no(new Error("no answer")) })); },
    poll: () => { polls++; return Promise.resolve(); }, log: (m, tone) => said.push((tone ? tone + " " : "") + m), toast: (tone, m) => said.push("toast " + tone + " " + m),
    working: (b, word) => { b.word = word; }, setBusy: (b, on) => { b.attrs["aria-busy"] = on ? "true" : null; }, sentence: (s) => s.charAt(0).toUpperCase() + s.slice(1), openerOf: (b) => ({ of: b }), focusBack: (o) => back.push(o.of) };
  const el = (more) => Object.assign({ attrs: {}, dataset: {}, listeners: {}, hidden: false, textContent: "", focused: 0, getAttribute(k) { return this.attrs[k] || null; }, focus() { doc.activeElement = this; }, addEventListener(type, f) { this.listeners[type] = f; } }, more);
  const dialog = () => el({ open: false, showModal() { this.open = true; }, close() { this.open = false; this.listeners.close(); } });
  const page = {};
  ["sd-title", "sd-text", "sd-error", "sd-status", "sd-cancel", "sd-do", "sd-fields", "sd-value", "sd-where", "sd-folder-field", "sd-folder-h", "sd-ref-hint", "sd-repo", "ud-title", "ud-name", "ud-ref", "ud-where", "ud-error", "ud-cancel", "ud-do"].forEach((id) => { page[id] = el(); });
  const fields = { name: el({ name: "name", value: "" }), reference: el({ name: "reference", value: "" }), folder: el({ name: "folder", value: "" }), store: el({ name: "store", value: "" }), scope: el({ name: "scope", value: "" }) };
  page["sd-ref"] = fields.reference;
  page["sd-form"] = el({ elements: fields, reset() { Object.values(fields).forEach((f) => { f.value = ""; }); fields.store.value = "new"; } });
  page["secret-dialog"] = dialog();
  page["unmap-dialog"] = dialog();
  doc.getElementById = (id) => page[id];
  let rows = [];
  doc.querySelectorAll = (sel) => { assert.equal(sel, ":is([data-secrets-check], [data-secret-set])[data-key]"); return rows; };
  ex.wire();
  const click = (sel, target) => ex.onClick({ target: { closest: (s) => (s === sel ? target || {} : null) } });
  const type = (name, value) => { fields[name].value = value; page["sd-form"].listeners.change({ target: fields[name] }); };
  const button = (key, data) => el({ dataset: Object.assign({ key }, data) });

  // --- Check, of a repository
  const check = button("rp//r/acme/secret/check", { repo: "/r/acme" }), other = button("settings/secrets/check");
  rows = [check, other];
  click("[data-secrets-check]", check);
  click("[data-secrets-check]", check);
  assert.deepEqual([take(posts), take(said), check.word, other.word], [['/api/secrets/check {"repo":"/r/acme"}'], ["secrets: checking acme"], "Checking\u2026", ""], "one time");
  const written = button("rp//r/acme/secret/check", { repo: "/r/acme" });
  rows = [written];
  ex.paint();
  assert.equal(written.word, "Checking\u2026", "a poll wrote the button again");
  answers.shift().ok({ secrets: [{ status: "resolves" }, { status: "missing" }, { status: "shell only" }] });
  return after().then(() => {
    assert.deepEqual([take(said), written.word, polls], [["attention secrets: acme: 1 of 2 secrets need attention. 1 is only in your shell, and not checked", "toast attention acme: 1 of 2 secrets need attention. 1 is only in your shell, and not checked"], "", 1]);
    const says = [];
    const shell = { status: "shell only" };
    const each = [[{ secrets: [shell] }], [{ secrets: [shell, shell] }], [{ secrets: [shell, { status: "resolves" }, shell] }], [{ secrets: [] }], [{ secrets: [{ status: "resolves" }] }], [{ secrets: [{ status: "locked" }] }], [{ secrets: [{ status: "resolves" }, { status: "resolves" }] }], [{ message: "a check is already running for this repo" }, 409], ["not json", 500], [{}, 500]];
    return each.reduce((p, [body, status]) => p.then(() => { click("[data-secrets-check]", check); answers.shift().ok(body, status); return after(); }).then(() => says.push(take(said).pop())), Promise.resolve()).then(() => {
      assert.deepEqual(says.splice(0, 4), ["toast ok acme: the secret is only in your shell, and not checked", "toast ok acme: all 2 secrets are only in your shell, and not checked", "toast ok acme: the secret resolves. 2 are only in your shell, and not checked", "toast ok acme: there is nothing to check"]);
      assert.deepEqual(says, ["toast ok acme: the secret resolves", "toast attention acme: 1 of 1 secret needs attention", "toast ok acme: all 2 secrets resolve", "toast failed acme: a check is already running for this repo", "toast failed acme: status 500", "toast failed acme: refused"]);
      take(posts);
      // and of the machine
      click("[data-secrets-check]", other);
      assert.deepEqual([take(posts), take(said)], [['/api/secrets/check {"all":true}'], ["secrets: checking all of them"]]);
      answers.shift().ok({ secrets: [{ status: "resolves" }, { status: "resolves" }] });
      return after();
    }).then(() => {
      assert.equal(take(said).pop(), "toast ok All 2 secrets resolve");
      click("[data-secrets-check]", other);
      [said, posts].forEach(take);
      answers.shift().no();
      return after();
    });
  }).then(() => {
    assert.deepEqual(take(said), ["failed secrets: The dashboard does not answer", "toast failed The dashboard does not answer"]);
    polls = 0;

    // --- the value of a row: the page only learns if it was stored
    const set = button("settings/secret//r/NPM_TOKEN/menu/set", { repo: "/r", name: "NPM_TOKEN" });
    rows = [set];
    click("[data-secret-set]", set);
    click("[data-secret-set]", set);
    assert.deepEqual([take(posts), take(said), set.word], [['/api/secrets/set {"repo":"/r","name":"NPM_TOKEN"}'], ["secrets: waiting for the dialog for NPM_TOKEN on this machine"], "Set value\u2026"]);
    answers.shift().ok({ ok: true, message: "stored keychain:acme" });
    return after().then(() => {
      assert.deepEqual([take(said), set.word, polls], [["ok secrets: NPM_TOKEN: stored keychain:acme", "toast ok NPM_TOKEN: stored keychain:acme"], "", 1]);
      click("[data-secret-set]", set);
      answers.shift().ok({ message: "nothing stored: cancelled" });
      return after();
    }).then(() => assert.deepEqual(take(said).pop(), "toast failed NPM_TOKEN: nothing stored: cancelled"));
  }).then(() => {
    take(posts);

    // --- Add a secret to a repository. A new item of the keychain has no field: the server
    // names it
    const opener = button("rp//r/Acme Web/secret/add", { repo: "/r/Acme Web", name: "Acme Web", folder: "~/r" });
    click("[data-secret-add]", opener);
    const shows = () => [page["secret-dialog"].open, page["sd-title"].textContent, page["sd-where"].hidden, page["sd-repo"].textContent, fields.scope.value, page["sd-folder-field"].hidden, fields.folder.required, fields.folder.value, doc.activeElement === fields.name, page["sd-status"].textContent, page["sd-cancel"].textContent, page["sd-do"].textContent, page["sd-value"].hidden, page["sd-fields"].hidden, /^stackfork reads it/.test(page["sd-text"].textContent)];
    assert.deepEqual(shows(), [true, "Add a secret", false, "Acme Web", "repo", true, false, "~/r", true, "Counts only for this machine", "Cancel", "Add secret", true, false, true]);
    const ref = () => [fields.reference.hidden, fields.reference.required, /^A new item/.test(page["sd-ref-hint"].textContent)];
    assert.deepEqual(ref(), [true, false, true]);
    type("store", "ref");
    assert.deepEqual([ref(), fields.reference.value], [[false, true, false], ""], "an empty field: nothing that a pasted value could hide behind");
    type("scope", "folder");
    assert.deepEqual([page["sd-folder-field"].hidden, page["sd-folder-h"].textContent, fields.folder.required], [false, "Folder", true]);
    type("scope", "repo");
    assert.deepEqual([page["sd-folder-field"].hidden, fields.folder.required], [true, false]);

    // the server refuses, then it takes it
    fields.name.value = " SENTRY_KEY ";
    fields.reference.value = " ghp_aValue ";
    polls = 0;
    page["sd-form"].listeners.submit({ preventDefault() {} });
    page["sd-form"].listeners.submit({ preventDefault() {} });
    assert.deepEqual(take(posts), ['/api/secrets/map {"scope":"repo","path":"/r/Acme Web","name":"SENTRY_KEY","reference":"ghp_aValue"}']);
    answers.shift().ok({ message: "secret SENTRY_KEY: not a reference" }, 400);
    return after().then(() => {
      assert.deepEqual([page["sd-error"].textContent, page["secret-dialog"].open, page["sd-do"].attrs["aria-busy"], polls, take(said)], ["Secret SENTRY_KEY: not a reference", true, null, 0, []]);
      fields.reference.value = "op://Dev/Sentry/token";
      ex.submit();
      assert.equal(page["sd-error"].textContent, "");
      answers.shift().ok({ ok: true, path: "/r/Acme Web", name: "SENTRY_KEY", reference: "op://Dev/Sentry/token" });
      return after();
    }).then(() => {
      assert.deepEqual([page["secret-dialog"].open, take(back), polls, take(said)], [false, [opener], 1, ["ok secrets: Added SENTRY_KEY", "toast ok Added SENTRY_KEY"]]);
      take(posts);
      // the next visit begins without a reference
      click("[data-secret-add]", opener);
      assert.deepEqual([ref(), fields.reference.value, fields.name.value], [[true, false, true], "", ""]);
      fields.name.value = "SENTRY_KEY";
      fields.reference.value = "a value that nobody sees any more";
      ex.submit();
      assert.deepEqual(take(posts), ['/api/secrets/map {"scope":"repo","path":"/r/Acme Web","name":"SENTRY_KEY","new_item":true}']);
      answers.shift().no();
      return after();
    }).then(() => {
      assert.equal(page["sd-error"].textContent, "The dashboard does not answer");
      click("[data-sd-cancel]");
      [posts, said, back].forEach(take);
    });
  }).then(() => {

    // --- from Settings, for a folder, and new in the keychain: then it asks for the value
    const opener = button("settings/secrets/add");
    click("[data-secret-add]", opener);
    assert.deepEqual([page["sd-where"].hidden, page["sd-folder-field"].hidden, page["sd-folder-h"].textContent, fields.scope.value, fields.folder.value, page["sd-repo"].textContent], [true, false, "Use it in every repository of the folder", "folder", "", ""]);
    fields.name.value = "SMTP_PASSWORD";
    fields.folder.value = " ~/clients ";
    ex.submit();
    assert.deepEqual(take(posts), ['/api/secrets/map {"scope":"folder","path":"~/clients","name":"SMTP_PASSWORD","new_item":true}']);
    answers.shift().ok({ ok: true, path: "/home/clients", name: "SMTP_PASSWORD", reference: "keychain:clients-smtp-password-1a2b3c", missing: true, can_set: true });
    return after().then(() => {
      assert.deepEqual([page["secret-dialog"].open, page["sd-title"].textContent, page["sd-text"].textContent, page["sd-fields"].hidden, page["sd-value"].hidden, page["sd-cancel"].textContent, page["sd-do"].textContent, page["sd-status"].textContent, doc.activeElement === page["sd-do"], /item clients-smtp-password-1a2b3c has no value/.test(page["sd-value"].textContent), back.length], [true, "Set the value of SMTP_PASSWORD?", "", true, false, "Not now", "Set value\u2026", "", true, true, 0]);
      take(said);
      polls = 0;
      ex.submit();
      ex.submit();
      assert.deepEqual([take(posts), page["sd-status"].textContent], [['/api/secrets/set {"repo":"/home/clients","name":"SMTP_PASSWORD"}'], "Waiting for the dialog\u2026"]);
      answers.shift().ok({ message: "nothing stored: cancelled" });
      return after();
    }).then(() => {
      assert.deepEqual([page["sd-error"].textContent, page["sd-status"].textContent, page["secret-dialog"].open], ["Nothing stored: cancelled", "", true]);
      ex.submit();
      answers.shift().ok({ ok: true, message: "stored" });
      return after();
    }).then(() => {
      assert.deepEqual([page["secret-dialog"].open, take(back), polls], [false, [opener], 1]);
      // the next time it begins with the fields again. An item with a value, or a system
      // without a dialog, has no second step
      click("[data-secret-add]", opener);
      assert.deepEqual([page["sd-fields"].hidden, page["sd-value"].hidden, page["sd-value"].textContent, page["sd-title"].textContent, page["sd-do"].textContent, page["sd-status"].textContent], [false, true, "", "Add a secret", "Add secret", "Counts only for this machine"]);
      ex.submit();
      answers.shift().ok({ ok: true, name: "X", reference: "keychain:x", missing: true });
      return after();
    }).then(() => {
      assert.equal(page["secret-dialog"].open, false);
      click("[data-secret-add]", opener);
      ex.submit();
      answers.shift().ok({ ok: true, name: "X", reference: "keychain:x", can_set: true });
      return after();
    }).then(() => {
      assert.equal(page["secret-dialog"].open, false);
      take(back);
      page["sd-error"].textContent = "from the last time";
      click("[data-secret-add]", opener);
      assert.equal(page["sd-error"].textContent, "");
      click("[data-sd-cancel]");
      assert.deepEqual([page["secret-dialog"].open, take(back)], [false, [opener]]);
    });
  }).then(() => {
    take(posts);
    take(said);

    // --- a name that the repository needs and nobody mapped: only Add secret is left to do
    const map = button("rp//r/acme/secret/NPM_TOKEN/map", { repo: "/r/acme", name: "acme", folder: "~/r", secret: "NPM_TOKEN" });
    click("[data-secret-add]", map);
    assert.deepEqual([fields.name.value, fields.store.value, doc.activeElement === page["sd-do"]], ["NPM_TOKEN", "new", true]);
    click("[data-sd-cancel]");
    take(back);

    // --- a person who does not wait: an answer for the dialog from before says it in a toast,
    // and leaves the one of now alone
    const from = button("settings/secrets/add");
    click("[data-secret-add]", from);
    fields.name.value = "ONE";
    ex.submit();
    click("[data-sd-cancel]");
    click("[data-secret-add]", from);
    fields.name.value = "TWO";
    ex.submit();
    assert.equal(posts.length, 2, "its button is free again");
    take(said);
    polls = 0;
    answers.shift().ok({ ok: true, path: "/r", name: "ONE", reference: "keychain:r-one", missing: true, can_set: true });
    return after().then(() => {
      assert.deepEqual([page["sd-title"].textContent, page["secret-dialog"].open, page["sd-do"].attrs["aria-busy"], polls, take(said).pop()], ["Add a secret", true, "true", 1, "toast ok Added ONE"]);
      click("[data-sd-cancel]");
      answers.shift().ok({ message: "no" }, 400);
      return after();
    }).then(() => {
      assert.deepEqual([page["sd-error"].textContent, polls, take(said).pop()], ["", 1, "toast failed TWO: no"], "also when the dialog stays closed");
      click("[data-secret-add]", from);
      fields.name.value = "THREE";
      ex.submit();
      answers.shift().ok({ ok: true, path: "/r", name: "THREE", reference: "keychain:r-three", missing: true, can_set: true });
      return after();
    }).then(() => {
      ex.submit(); // the dialog of the system is open, and this one goes
      click("[data-sd-cancel]");
      click("[data-secret-add]", from);
      assert.equal(page["sd-status"].textContent, "Counts only for this machine");
      polls = 0;
      answers.shift().ok({ ok: true, message: "stored" });
      return after();
    }).then(() => {
      assert.deepEqual([page["secret-dialog"].open, page["sd-status"].textContent, polls], [true, "Counts only for this machine", 1]);
      click("[data-sd-cancel]");
      [posts, said, back].forEach(take);
    });
  }).then(() => {

    // --- Unmap
    const opener = button("settings/secret//r/NPM_TOKEN/menu/unmap", { path: "/r", name: "NPM_TOKEN", ref: "keychain:acme-npm", where: "acme" });
    click("[data-secret-unmap]", opener);
    assert.deepEqual([page["unmap-dialog"].open, page["ud-title"].textContent, page["ud-name"].textContent, page["ud-ref"].textContent, page["ud-where"].textContent, doc.activeElement === page["ud-cancel"]], [true, "Unmap NPM_TOKEN?", "NPM_TOKEN", "keychain:acme-npm", "acme", true]);
    click("[data-ud-cancel]");
    assert.deepEqual([page["unmap-dialog"].open, take(back), posts], [false, [opener], []]);
    click("[data-secret-unmap]", opener);
    polls = 0;
    click("#ud-do");
    click("#ud-do");
    assert.deepEqual(take(posts), ['/api/secrets/unmap {"path":"/r","name":"NPM_TOKEN","reference":"keychain:acme-npm"}'], "the one that a person saw");
    answers.shift().ok({ message: "secret NPM_TOKEN is not mapped" }, 404);
    return after().then(() => {
      assert.deepEqual([page["ud-error"].textContent, page["unmap-dialog"].open, polls, said], ["Secret NPM_TOKEN is not mapped", true, 0, []]);
      ex.unmap();
      answers.shift().ok({ ok: true });
      return after();
    }).then(() => {
      assert.deepEqual([page["unmap-dialog"].open, take(back), polls, take(said)], [false, [opener], 1, ["ok secrets: Unmapped NPM_TOKEN", "toast ok Unmapped NPM_TOKEN"]]);
      click("[data-secret-unmap]", opener);
      assert.equal(page["ud-error"].textContent, "");
      click("something else");
      assert.equal(page["unmap-dialog"].open, true);

      // and one that does not wait
      take(back);
      const other = button("settings/secret//r/KEY/menu/unmap", { path: "/r", name: "KEY", ref: "env:KEY", where: "r" });
      ex.unmap();
      click("[data-ud-cancel]");
      click("[data-secret-unmap]", other);
      ex.unmap();
      polls = 0;
      answers.shift().ok({ ok: true });
      return after();
    }).then(() => {
      assert.deepEqual([page["unmap-dialog"].open, page["ud-name"].textContent, page["ud-do"].attrs["aria-busy"], polls, take(said).pop()], [true, "KEY", "true", 1, "toast ok Unmapped NPM_TOKEN"]);
      click("[data-ud-cancel]");
      answers.shift().no();
      return after();
    }).then(() => assert.deepEqual([page["ud-error"].textContent, page["unmap-dialog"].open, take(said).pop()], ["", false, "toast failed KEY: the dashboard does not answer"]));
  }).then(() => assert.ok(dash && answers.length === 0));
};
