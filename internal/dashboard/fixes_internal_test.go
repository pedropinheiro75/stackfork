package dashboard

import (
	"os"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
)

// A warning that repeats the `down` command must not add a second copy of it
// (app.js commandsOf does the same).
func TestCLICommandsSkipsWarningRepeatingDown(t *testing.T) {
	down := "stackfork down --instance sf-x --volumes"
	got := cliCommands(inventory.Instance{Project: "sf-x", Warnings: []string{
		"orphaned; run `" + down + "`", "orphaned; run `stackfork gc --apply`", "again `stackfork gc --apply`",
	}})
	want := []string{down, "stackfork gc --apply"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("cliCommands = %q, want %q", got, want)
	}
}

// .menu-item sets display:flex at the same specificity as .mobile-only's
// display:none, so desktop menus listed the mobile duplicates. The compound
// selector must exist and come before the <720px block that re-shows it.
// A phone has space for one button in a row. The menu then has the others too.
func TestNarrowOnlyItemsShowOnAPhone(t *testing.T) {
	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	hide := strings.Index(css, "\n.narrow-only { display: none !important; }")
	phone := strings.Index(css, "\n@media (max-width: 719px) {\n  .app {")
	show := strings.Index(css, "\n  .narrow-only { display: flex !important; }")
	if hide < 0 || phone < hide || show < phone || !strings.Contains(css[phone:show], ".wide-only { display: none !important; }") {
		t.Fatalf("hide at %d, the phone at %d, show at %d", hide, phone, show)
	}
}
