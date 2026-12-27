// Loads a script of static/ (app.js, ask.js, branch.js, disk.js, logs.js, processes.js, repositories.js, repository.js, secrets.js, settings.js, start.js, variables.js) in a Node vm with a stub document,
// then runs a case file with the functions that the script exports.
const fs = require("fs"), vm = require("vm"), assert = require("assert");

// equal and deepEqual of node find too much the same: "" and false, 1 and true, or an
// object and null in a list. deepStrictEqual finds too little: the arrays and objects of
// a script are of another realm. This one minds only the values.
assert.equal = assert.strictEqual;
assert.notEqual = assert.notStrictEqual;
function same(a, b) {
  if (Object.is(a, b)) return true;
  if (!a || !b || typeof a !== "object" || typeof b !== "object" || a.length !== b.length) return false; // a list has a length
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length && keys.every((k) => Object.prototype.hasOwnProperty.call(b, k) && same(a[k], b[k]));
}
assert.deepEqual = (actual, expected, message) => {
  if (!same(actual, expected)) throw new assert.AssertionError({ message, actual, expected, operator: "deepStrictEqual" });
};

let ex = null;
const doc = {
  querySelector: () => ({ content: "tok" }), getElementById: () => null,
  querySelectorAll: () => [], documentElement: { dataset: {}, removeAttribute() {} },
  readyState: "loading", addEventListener() {}, activeElement: null,
};
const ctx = {
  window: { __sfExport: (e) => { ex = e; }, __sfBranchExport: (e) => { ex = e; }, __sfLogsExport: (e) => { ex = e; }, __sfVarsExport: (e) => { ex = e; }, __sfAskExport: (e) => { ex = e; }, __sfProcsExport: (e) => { ex = e; }, __sfStartExport: (e) => { ex = e; }, __sfSetupExport: (e) => { ex = e; }, __sfPaletteExport: (e) => { ex = e; }, __sfRepositoryExport: (e) => { ex = e; }, __sfRepositoriesExport: (e) => { ex = e; }, __sfSettingsExport: (e) => { ex = e; }, __sfSecretsExport: (e) => { ex = e; }, __sfDiskExport: (e) => { ex = e; }, addEventListener() {} }, document: doc, console,
  setInterval() {}, clearInterval() {}, setTimeout() {}, clearTimeout() {}, fetch() { return Promise.reject(new Error("no network")); },
  TextEncoder, location: { hash: "" }, navigator: {},
};
vm.createContext(ctx);
vm.runInContext(fs.readFileSync(process.argv[2], "utf8"), ctx);
assert.ok(ex, process.argv[2] + " did not export");

// el builds a fake element; q maps a selector to what querySelector(All) returns.
function el(props, q) {
  const e = Object.assign({
    dataset: {}, className: "", title: "", hidden: false, textContent: "", attrs: {}, q: q || {},
    setAttribute(k, v) { this.attrs[k] = v; },
    getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; },
    removeAttribute(k) { delete this.attrs[k]; if (k === "title") this.title = ""; },
    querySelector(sel) { return (this.q[sel] || [])[0] || null; },
    querySelectorAll(sel) { return this.q[sel] || []; },
  }, props);
  return e;
}
// a case may return a promise (the ones that drive fetch)
Promise.resolve(require(process.argv[3])(ex, { el, doc, assert, ctx })).then(() => console.log("ok"), (e) => { console.error(e); process.exit(1); });
