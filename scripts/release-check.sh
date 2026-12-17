#!/usr/bin/env bash
# Check a protected release tag against the exact commit under test.
set -euo pipefail
tag=${1:?expected a release tag}
sha=${2:?expected the tested commit}
[[ "$tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || {
  echo "Use a stable tag such as v1.2.3" >&2
  exit 1
}
[[ "$sha" =~ ^[0-9a-f]{40}$ ]]
test "$(git rev-parse HEAD)" = "$sha"
test "$(git rev-parse "refs/tags/$tag^{commit}")" = "$sha"
test "$(git cat-file -t "refs/tags/$tag")" = tag
test "$(git rev-parse refs/remotes/origin/main)" = "$sha"
test "$(git describe --tags --exact-match HEAD)" = "$tag"
git diff --exit-code --quiet HEAD
test "$(git tag --points-at HEAD --list 'v[0-9]*')" = "$tag"
