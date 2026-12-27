#!/bin/bash
# Takes docs/screenshots/*.png, each one in both themes, from the demo world that runs
# (demo-world.sh build, start, dashboard and newcomer). Needs agent-browser.
#
#   docs/screenshots/shoot.sh               # every picture
#   docs/screenshots/shoot.sh disk search   # only these
#
# The browser has no window on the screen. A picture is a small window, or the page in it
# without the bars around, so its text is large enough to read in the README.
set -euo pipefail

out="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
world="${DEMO_URL:-http://127.0.0.1:8765/}"
newcomer="${DEMO_NEWCOMER_URL:-http://127.0.0.1:8766/}"

b() { agent-browser --session stackfork-pictures "$@" >/dev/null; }

calm() { b eval 'document.activeElement && document.activeElement.blur()'; } # no ring of the keyboard
page() { # address, what must be on it
  b open about:blank
  b open "$1"
  b wait "$2"
  b wait --fn 'document.getElementById("count-disk").textContent.includes("%")' # Docker answered
  calm
}
branch() { # the page of a branch of the demo world, by the first words of its id
  page "${world}#environments" .twig
  b click ".twig-branch a[href^=\"#environment/sf-$1-\"]"
  b wait "#view-environment:not([hidden]) #branch-charts .rs-chart" # with samples
  b wait "#branch-charts .rs-split"                                 # and the size of the disk
}
settle() { b mouse move 0 0; b wait 900; }
wide() { b set viewport 1280 "$1" 1.5; }                # a whole window
small() { b set viewport 800 $((${1:-568} + 72)) 2; }   # the page in it is 736 wide, and this high
over() { b set viewport 736 "${1:-568}" 2; }            # a small window with a dialog
window() { settle; b screenshot "$out/$name-$theme.png"; }
content() { settle; b screenshot "#content" "$out/$name-$theme.png"; }

environments() {
  wide 640; page "${world}#environments" .twig
  b wait --fn '!document.getElementById("tree-list").innerText.includes("\u2014")' # the memory of each branch
  window
}
branch_page() { wide 860; branch feature-invoices; window; }
hybrid_app() { small 860; branch acme-api; content; }
resources() { small; page "${world}#project/acme-web/resources" .rs-chart; content; }
startup() { small 860; page "${world}#project/acme-api/startup" .pw-node; content; }
variables() {
  small; branch feature-invoices
  b click '#branch-head .tabs a[href$="/variables"]'; b wait "#branch-tab-variables:not([hidden])"
  content
}
search() {
  over; page "${world}#environments" .twig
  b click "#palette-open"; b wait "#palette[open]"; b keyboard type inv; b wait "#palette .palette-row"
  window
}
disk() { small; page "${world}#disk" '#disk-kinds [data-action="free-space"]'; content; } # there when it is counted
first_run() { over 680; page "$newcomer" .first-steps; window; }
set_up() {
  over 640; page "${world}#repos" .repo
  b click '.repo[data-name="acme-docs"] button[data-setup]'; b wait "#setup[open] .agent"
  window
}
start_a_branch() { over 640; page "${world}#start-a-branch" "#start[open]"; window; }
two_branches() { small 480; page "${world}#environments" .twig; b fill "#filter" acme-web; calm; content; }

pictures="${*:-environments branch_page hybrid_app resources startup variables search disk first_run set_up start_a_branch two_branches}"
trap 'agent-browser --session stackfork-pictures close >/dev/null 2>&1 || true' EXIT
for theme in light dark; do
  b set media "$theme" reduced-motion
  for picture in $pictures; do
    name="${picture//_/-}"
    "$picture"
    echo "$name-$theme.png"
  done
done
