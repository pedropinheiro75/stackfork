// Starts in flight: each button of one says so, with its line beside it, also a button that a
// poll wrote again and one in a view that nobody looks at. When it ends they have their words
// back.
module.exports = function (ex, t) {
  const { doc, assert } = t;
  let page = [];
  const make = (key, words, menu) => {
    const b = { dataset: { key, repoAction: "start" }, attrs: {}, disabled: false, innerHTML: words, previousElementSibling: null, classList: { contains: (c) => c === "menu-item" && !!menu }, closest: () => menu || null,
      getAttribute(k) { return this.attrs[k] || null; }, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; }, set textContent(v) { this.innerHTML = v; },
      insertAdjacentElement(_where, p) { this.previousElementSibling = p; p.remove = () => { this.previousElementSibling = null; }; } };
    return b;
  };
  doc.createElement = () => ({ setAttribute() {}, textContent: "", hidden: false, classList: { contains: (c) => c === "row-progress" } });
  doc.querySelectorAll = (sel) => (sel === "[data-repo-action]" ? page : sel === ".row-progress" ? page.map((b) => (b.closest() || b).previousElementSibling).filter(Boolean) : []);
  const looks = () => { ex.paintStarts(); return page.map((b) => { const p = (b.closest() || b).previousElementSibling; return [b.innerHTML, b.attrs["aria-busy"] || "", p ? p.textContent + (p.hidden ? " (hidden)" : "") : ""].join(" | "); }); };
  const start = (key, text) => { ex.reposState.starts[key] = { repo: "/r", busy: "Starting\u2026", text }; };

  const menu = { previousElementSibling: null, insertAdjacentElement(_where, p) { this.previousElementSibling = p; p.remove = () => { this.previousElementSibling = null; }; } };
  page = [make("a", "<svg></svg>Start"), make("b", "Retry"), make("b", "Retry"), make("c", "Reset", menu), make("d", "Start")];
  assert.deepEqual(looks(), ["<svg></svg>Start |  | ", "Retry |  | ", "Retry |  | ", "Reset |  | ", "Start |  | "]);
  start("a", "installing");
  start("b", "healthy");
  start("c", "resetting");
  assert.deepEqual(looks(), ["Starting\u2026 | true | installing", "Starting\u2026 | true | healthy", "Starting\u2026 | true | healthy", "Reset | true | resetting", "Start |  | "], "in two views, and beside the menu of an item");
  assert.ok(page.every((b) => !b.disabled), "a disabled button would lose the focus");

  page[0] = make("a", "<svg></svg>Start"); // a poll
  ex.reposState.starts.b.text = "migrating";
  assert.deepEqual(looks().slice(0, 3), ["Starting\u2026 | true | installing", "Starting\u2026 | true | migrating", "Starting\u2026 | true | migrating"]);

  delete ex.reposState.starts.a;
  delete ex.reposState.starts.c;
  assert.deepEqual(looks(), ["<svg></svg>Start |  | ", "Starting\u2026 | true | migrating", "Starting\u2026 | true | migrating", "Reset |  | ", "Start |  | "], "the others go on");

  // the row of the step in the plan has the line already
  ex.reposState.runs["/r"] = { steps: {}, rowShown: true, lineStep: "up" };
  assert.equal(looks()[1], "Starting\u2026 | true | migrating (hidden)");
  delete ex.reposState.runs["/r"];
  delete ex.reposState.starts.b;
  assert.deepEqual(looks().map((l) => l.split(" | ")[1]), ["", "", "", "", ""]);
};
