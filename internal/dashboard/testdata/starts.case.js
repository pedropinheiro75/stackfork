// Starts in flight: each one removes only its own progress text when it ends,
// and a branch's Retry stays disabled while its Start runs, whatever re-renders.
module.exports = function (ex, t) {
  const { el, doc, assert } = t;
  const removed = [];
  function pair(key) {
    const progress = el({ classList: { contains: (c) => c === "row-progress" }, remove() { removed.push(key); } });
    return { progress, btn: el({ dataset: { key }, previousElementSibling: progress, closest: () => null }) };
  }
  const a = pair("/r/a"), b = pair("/r/b");
  doc.querySelectorAll = (sel) => (sel === "#repos-list [data-key]" ? [a.btn, b.btn] : []);
  ex.reposState.starts["/r/a"] = { inMenu: false, repo: "/r/a", text: "x" };
  ex.reposState.starts["/r/b"] = { inMenu: false, repo: "/r/b", text: "y" };
  assert.equal(ex.finishStart("/r/a"), a.btn);
  assert.deepEqual(removed, ["/r/a"], "the finished Start removes its own text only");
  assert.ok(ex.reposState.starts["/r/b"], "the other Start is still in flight");
  ex.finishStart("/r/b");
  assert.deepEqual(removed, ["/r/a", "/r/b"]);

  // the Retry of a branch is in Environments and is replaced by every render
  const retry = () => el({ dataset: { key: "sf-a/run/retry" }, disabled: false, textContent: "Retry", previousElementSibling: null, closest: () => null, insertAdjacentElement() {} });
  doc.createElement = () => el({ classList: { contains: () => true } });
  let again = retry();
  doc.querySelectorAll = (sel) => (sel === "#view-environments [data-key]" ? [again] : []);
  ex.reposState.starts["sf-a/run/retry"] = { inMenu: false, repo: "/r/a", text: "starting" };
  ex.paintStarts();
  assert.equal(again.disabled, true);
  again = retry(); // a poll renders the row again
  ex.paintStarts();
  assert.equal(again.disabled, true, "the new Retry is disabled while its Start runs");

  // the row's Start becomes View run while the run is in progress: it says so again when the Start ends
  let row = el({ dataset: { key: "/r/a/start" }, disabled: false, textContent: "View run", previousElementSibling: null, closest: () => null, insertAdjacentElement() {} });
  doc.querySelectorAll = (sel) => (sel === "#repos-list [data-key]" ? [row] : []);
  ex.reposState.starts["/r/a/start"] = { inMenu: false, repo: "/r/a", text: "starting" };
  ex.paintStarts();
  ex.paintStarts();
  assert.equal(row.textContent, "Starting…");
  assert.equal(row.dataset.was, "View run");
};
