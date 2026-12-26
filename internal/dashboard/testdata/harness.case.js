// The assertions of the page cases (appjs_harness.js): what only looks alike is another
// value, and what a script made in its own realm is the same.
const vm = require("vm");
module.exports = function (ex, t) {
  const { assert } = t;
  const differ = (a, b) => assert.throws(() => assert.deepEqual(a, b), assert.AssertionError, JSON.stringify([a, b]));
  for (const [a, b] of [[1, true], [0, false], ["", false], [0, ""], ["1", 1], [null, undefined]]) {
    assert.throws(() => assert.equal(a, b), assert.AssertionError, JSON.stringify([a, b]));
    assert.notEqual(a, b);
    for (const wrap of [(x) => x, (x) => [x], (x) => ({ x }), (x) => [{ x: [x] }]]) differ(wrap(a), wrap(b));
  }
  for (const [a, b] of [[[{ a: 1 }], [null]], [[], Array(1)], [[1], { 0: 1 }], [{ a: 1 }, {}], [{ a: 1 }, { b: 1 }], [{ a: undefined }, { b: undefined }], [[1, 2], [2, 1]], [{}, null]]) {
    differ(a, b);
    differ(b, a);
  }
  assert.deepEqual(vm.runInNewContext('({ list: [1, { a: "b" }, null, NaN], none: undefined })'), { list: [1, { a: "b" }, null, NaN], none: undefined });
};
