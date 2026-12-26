// Reset environment is a streamed repo action like Start, and its retry command
// is the CLI's.
module.exports = function (ex, t) {
  const { assert } = t;
  assert.equal(ex.isStreamAction("start"), true);
  assert.equal(ex.isStreamAction("reset"), true);
  assert.equal(ex.isStreamAction("fetch"), false);
  assert.equal(ex.retryCommand({ repoAction: "reset", repo: "/src/a", path: "/src/a/.worktrees/x" }), "stackfork --root '/src/a/.worktrees/x' reset");
  assert.equal(ex.retryCommand({ repoAction: "reset", fromMain: "1", repo: "/src/a", path: "/src/a/.worktrees/x" }), "stackfork --root '/src/a/.worktrees/x' reset --from-main");
};
