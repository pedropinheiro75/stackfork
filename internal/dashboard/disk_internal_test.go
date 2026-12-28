package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dockerdisk"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

const kb, mb, gb = 1_000, 1_000_000, 1_000_000_000

// usageOf is a disk of 34 GB with this much in use.
func usageOf(used int64) dockerdisk.Usage {
	return dockerdisk.Usage{SizeKB: 34 * gb >> 10, AvailKB: (34*gb - used) >> 10, Percent: int((used*100 + 34*gb - 1) / (34 * gb))}
}

func contentsOf() dockerdisk.Contents {
	return dockerdisk.Contents{
		Cache: dockerdisk.Kind{Count: 90, Idle: 90, Size: 9600 * mb, Can: 9600 * mb}, Loose: dockerdisk.Kind{Count: 3, Idle: 3, Size: 1800 * mb, Can: 1800 * mb},
		Images: dockerdisk.Kind{Count: 21, Used: 9, Size: 4600 * mb}, Nameless: dockerdisk.Kind{Count: 142, Used: 8, Idle: 134, Size: 222 * mb, Can: 210 * mb},
		Volumes: dockerdisk.Kind{Count: 7, Used: 3, Size: 1700 * mb}, Containers: dockerdisk.Kind{Count: 14, Size: 48 * mb},
	}
}

// diskHTML is a part of the view, without its icons.
func diskHTML(t *testing.T, v diskView, part string) string {
	t.Helper()
	return icons.ReplaceAllString(diskPartOf(t, v, part), "")
}

func diskPartOf(t *testing.T, v diskView, part string) string {
	t.Helper()
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "disk-parts", v); err != nil {
		t.Fatal(err)
	}
	_, html, ok := strings.Cut(b.String(), `<div data-part="`+part+`">`)
	html, _, _ = strings.Cut(html, `<div data-part="`)
	if !ok {
		t.Fatalf("no part %s:\n%s", part, b.String())
	}
	return strings.TrimSuffix(html, "</div>")
}

// iconsOf are the names of the icons of a part.
func iconsOf(html string) string {
	var out []string
	for _, m := range regexp.MustCompile(`href="#i-([a-z]+)"`).FindAllStringSubmatch(html, -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, " ")
}

var tags = regexp.MustCompile(`<[^>]*>`)

// cells are the rows of a table as a person reads them.
func cells(html string) (rows []string) {
	html = strings.NewReplacer("</td>", " | ", `<span class="bp-note">`, " / ", "&hellip;", "\u2026").Replace(html)
	_, body, _ := strings.Cut(html, "<tbody role=\"rowgroup\">")
	for _, row := range strings.Split(body, "</tr>") {
		if text := strings.Join(strings.Fields(tags.ReplaceAllString(strings.ReplaceAll(row, "</th>", " | "), "")), " "); text != "" {
			rows = append(rows, strings.TrimSuffix(text, " |"))
		}
	}
	return rows
}

// The rows are always the same, first what can go. A row says how much of it that is, and has
// a button when it is something.
func TestDiskKinds(t *testing.T) {
	c := contentsOf()
	v := diskView{usage: usageOf(18 * gb), contents: &c}
	want := []string{
		"Build cache / Rebuilt on the next build | 9.6 GB | All of it can go | Free",
		"Images without a tag / Left behind by old builds | 1.8 GB | All 3 can go | Free",
		"Volumes without a name / Left behind by old containers | 222 MB | 134 of 142 can go, 210 MB | Free",
		"Other images / 9 in use, 12 unused | 4.6 GB | Kept |",
		"Volumes with a name / The databases and uploads of your branches | 1.7 GB | Kept |",
		"Containers / What they wrote outside of the volumes | 48 MB | Kept |",
	}
	html := diskHTML(t, v, "disk-kinds")
	if got := cells(html); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
	lacks(t, "a row", html,
		`<tr role="row"><th scope="row" role="rowheader"><div class="disk-name"><span class="tree-tile" aria-hidden="true"></span><div>Build cache<span class="bp-note">Rebuilt on the next build</span></div></div></th><td role="cell">9.6 GB</td><td role="cell" class="disk-can-go">All of it can go</td><td role="cell"><button type="button" class="btn btn-small" data-key="disk/free/cache" data-action="free-space" data-service="cache" data-doing="Freeing&hellip;" aria-label="Free 9.6 GB of Build cache">Free</button></td></tr>`,
		`data-service="images" data-doing=`, `data-key="disk/free/volumes" data-action="free-space" data-service="volumes" data-ask="free" data-doing=`,
		`<tr role="row" class="disk-kept"><th scope="row" role="rowheader"><div class="disk-name"><span class="tree-tile" aria-hidden="true"></span><div>Other images<span`, `<td role="cell" class="disk-can-go">Kept</td><td role="cell"></td></tr>`)
	if got := iconsOf(diskPartOf(t, v, "disk-kinds")); strings.Count(html, "<button") != 3 || got != "box layers database layers database box" {
		t.Error(got, html)
	}
	// what no kind has: 2 % of what is used, or more
	for used, want := range map[int64]string{18 * gb: "", 18_300 * mb: "", 18_400 * mb: "The rest / Logs, and what Docker keeps for itself | 430 MB | Kept |", 31 * gb: "The rest / Logs, and what Docker keeps for itself | 13 GB | Kept |"} {
		got := cells(diskHTML(t, diskView{usage: usageOf(used), contents: &c}, "disk-kinds"))
		if want == "" && len(got) != 6 || want != "" && (len(got) != 7 || got[6] != want) {
			t.Errorf("%d: %q", used, got[6:])
		}
	}
	// what somebody uses stays, and so does what Docker keeps for itself
	c = dockerdisk.Contents{Cache: dockerdisk.Kind{Count: 9, Idle: 8, Size: 300 * mb, Can: 250 * mb}, Loose: dockerdisk.Kind{Count: 2, Used: 2, Size: 90 * mb}}
	v.usage = dockerdisk.Usage{}
	got := cells(diskHTML(t, v, "disk-kinds"))
	for i, want := range []string{"| 300 MB | 250 MB can go | Free", "| 90 MB | Containers use them |", "| 0 B | Nothing to free |", "0 in use, 0 unused | 0 B | Kept |"} {
		if !strings.HasSuffix(got[i], want) {
			t.Errorf("%q does not end with %q", got[i], want)
		}
	}
	c.Cache.Can, c.Cache.Idle = 0, 0
	if got := cells(diskHTML(t, v, "disk-kinds"))[0]; !strings.HasSuffix(got, "| 300 MB | Nothing to free |") {
		t.Error(got)
	}
	// Docker does not know every size: no row says 0 B then, and what can go still goes
	c = dockerdisk.Contents{Cache: dockerdisk.Kind{Count: 9, Idle: 9, Size: 300 * mb, Can: 250 * mb, Least: true}, Loose: dockerdisk.Kind{Count: 2, Idle: 2, Least: true},
		Images: dockerdisk.Kind{Count: 2, Least: true}, Nameless: dockerdisk.Kind{Count: 5, Used: 2, Idle: 3, Size: 80 * mb, Can: 70 * mb, Least: true}}
	html = diskHTML(t, v, "disk-kinds")
	for i, want := range []string{"| 300 MB or more | 250 MB or more can go | Free", "| Not known | All 2 can go | Free", "| 80 MB or more | 3 of 5 can go, 70 MB or more | Free", "| Not known | Kept |"} {
		if got := cells(html)[i]; !strings.HasSuffix(got, want) {
			t.Errorf("%q does not end with %q", got, want)
		}
	}
	lacks(t, "a size that nobody knows", html, `aria-label="Free Images without a tag"`, `aria-label="Free 70 MB or more of Volumes without a name"`)
	c.Nameless = dockerdisk.Kind{Count: 5, Used: 2, Idle: 3, Least: true}
	if got := cells(diskHTML(t, v, "disk-kinds"))[2]; !strings.HasSuffix(got, "| Not known | 3 of 5 can go | Free") {
		t.Error(got)
	}
	if html := diskHTML(t, v, "disk-do"); !strings.Contains(html, `data-doing="Freeing&hellip;">Free space</button>`) {
		t.Error(html)
	}
	c = dockerdisk.Contents{Cache: dockerdisk.Kind{Count: 1, Idle: 1, Least: true}}
	if html := diskHTML(t, v, "disk-kinds"); !strings.HasSuffix(cells(html)[0], "| Not known | All of it can go | Free") || !strings.Contains(html, `aria-label="Free Build cache"`) {
		t.Error(html)
	}
	c = dockerdisk.Contents{Nameless: dockerdisk.Kind{Count: 1, Idle: 1}} // an empty one goes too
	if html := diskHTML(t, v, "disk-do"); !strings.Contains(html, `data-doing="Freeing&hellip;">Free space</button>`) || !strings.HasSuffix(cells(diskHTML(t, v, "disk-kinds"))[2], "| 0 B | It can go | Free") {
		t.Error(html)
	}
	// nothing goes while Docker is away
	c, v.Away = contentsOf(), true
	if html := diskHTML(t, v, "disk-kinds") + diskHTML(t, v, "disk-do"); strings.Contains(html, "free-space") || strings.Count(html, `class="disk-kept"`) != 6 {
		t.Error(html)
	}
}

// Before the first count the rows are there, without a size. When nobody counts, the page says
// why, and a button asks for it.
func TestDiskWithoutACount(t *testing.T) {
	v := diskView{usage: usageOf(18 * gb), Looking: true}
	if got := cells(diskHTML(t, v, "disk-kinds")); len(got) != 6 || got[2] != "Volumes without a name / Left behind by old containers | \u2026 | |" || got[3] != "Other images / With a tag | \u2026 | |" {
		t.Errorf("%q", got)
	}
	lacks(t, "the head", diskHTML(t, v, "disk-do"), `<span class="page-note">Measuring&hellip;</span>`, `data-disk-again aria-busy="true" aria-disabled="true" aria-label="Measure again"`, `data-doing="Freeing&hellip;">Free space</button>`)
	v.Looking, v.silent = false, true
	if got := diskHTML(t, v, "disk-kinds"); got != `<p class="none">Docker did not say what takes the space.<button type="button" class="btn btn-small" data-key="disk/count" data-disk-again>Try again</button></p>` {
		t.Error(got)
	}
	v.silent, v.Asleep = false, true
	if got := diskHTML(t, v, "disk-kinds"); got != `<p class="none">Every environment sleeps, so stackfork leaves Docker alone.<button type="button" class="btn btn-small" data-key="disk/count" data-disk-again>Count it now</button></p>` {
		t.Error(got)
	}
	// a count from before stays on the page when the next one has no answer, and the head says so
	c := contentsOf()
	v = diskView{usage: usageOf(18 * gb), contents: &c, silent: true, Late: true, Read: time.Now().Add(-12 * time.Minute)}
	if got := cells(diskHTML(t, v, "disk-kinds")); len(got) != 6 || !strings.Contains(got[0], "9.6 GB") {
		t.Errorf("%q", got)
	}
	if got := diskHTML(t, v, "disk-do"); !strings.Contains(got, ">Measured 12 min ago. No answer from Docker since</span>") {
		t.Error(got)
	}
}

// The bar has the whole disk: what can go, what stays and what is free. A part without a place
// for its size has it in the legend.
func TestDiskBarAndHead(t *testing.T) {
	c := contentsOf()
	v := diskView{usage: usageOf(18 * gb), contents: &c, Read: time.Now().Add(-3 * time.Minute)}
	if got, want := diskHTML(t, v, "disk-bar"), `<div class="disk-bar" role="img" aria-label="Can be freed now: 11.6 GB, Stays: images, volumes, containers: 6.4 GB, Free: 16 GB">`+
		`<span class="disk-can" data-w="34.1">11.6 GB</span><span class="disk-stays" data-w="18.8">6.4 GB</span><span class="disk-free" data-w="47.1">16 GB</span></div>`+
		`<p class="disk-legend" aria-hidden="true"><span class="disk-says"><i class="disk-key disk-can"></i>Can be freed now<b>11.6 GB</b></span><span class="disk-says"><i class="disk-key disk-stays"></i>Stays: images, volumes, containers<b>6.4 GB</b></span><span class="disk-says"><i class="disk-key disk-free"></i>Free<b>16 GB</b></span></p>`; got != want {
		t.Errorf("%s\nwant\n%s", got, want)
	}
	if got := diskHTML(t, v, "disk-used"); got != `<span class="disk-used">18 of 34 GB used by Docker</span>` {
		t.Error(got)
	}
	lacks(t, "the head", diskHTML(t, v, "disk-do"), `>Measured 3 min ago</span><button type="button" class="icon-btn" data-key="disk/again" data-disk-again aria-label="Measure again" title="Measure again"></button>`,
		`<button type="button" class="btn btn-primary" data-key="disk/free" data-action="free-space" data-ask="free" data-doing="Freeing&hellip;">Free 11.6 GB</button>`)

	parts := func() (out []string) {
		for _, p := range v.Bar() {
			out = append(out, fmt.Sprint(p.Class, " ", p.Size, " ", p.Share, p.Tight))
		}
		return out
	}
	is := func(what string, want ...string) {
		t.Helper()
		if got := parts(); strings.Join(got, ", ") != strings.Join(want, ", ") {
			t.Errorf("%s: %q", what, got)
		}
	}
	c = dockerdisk.Contents{Cache: dockerdisk.Kind{Size: 2 * gb, Can: 2 * gb}}
	is("a small part", "can 2 GB 5.9 disk-tiny", "stays 16 GB 47.1", "free 16 GB 47.1")
	c = dockerdisk.Contents{Cache: dockerdisk.Kind{Size: 5 * gb, Can: 5 * gb}}
	is("a part that a narrow page has no place for", "can 5 GB 14.7 disk-small", "stays 13 GB 38.2", "free 16 GB 47.1")
	if html := diskHTML(t, v, "disk-bar"); !strings.Contains(html, `<span class="disk-can disk-small" data-w="14.7">5 GB</span>`) || !strings.Contains(html, `<span class="disk-says disk-small"><i class="disk-key disk-can"></i>`) {
		t.Error(html)
	}
	c = dockerdisk.Contents{Cache: dockerdisk.Kind{Size: 40 * gb, Can: 40 * gb}} // counted another way
	is("never more than what is used", "can 18 GB 52.9", "stays 0 B 0 disk-tiny", "free 16 GB 47.1")
	c = dockerdisk.Contents{}
	is("nothing can go", "stays 18 GB 52.9", "free 16 GB 47.1")
	if html := diskHTML(t, v, "disk-do"); strings.Contains(html, "free-space") {
		t.Error("a button without a use: " + html)
	}
	v.contents = nil
	is("nobody counted", "stays 18 GB 52.9", "free 16 GB 47.1")
	if says := v.Bar()[0].Says; says != "Used" {
		t.Error(says)
	}
	v.usage = dockerdisk.Usage{}
	if html := diskHTML(t, v, "disk-used") + diskHTML(t, v, "disk-bar"); html != "" || strings.Contains(diskHTML(t, v, "disk-do"), "Measured") {
		t.Error("before the first measure: " + html)
	}
	for used, want := range map[int64]string{31 * gb: "tone-attention\">31 of 34 GB", 33 * gb: "tone-failed\">33 of 34 GB", 32_300 * mb: "tone-failed\">32 of 34 GB", 31_900 * mb: "tone-attention\">32 of 34 GB", 640 * mb: "disk-used\">640 MB of 34 GB", 8400 * mb: "disk-used\">8.4 of 34 GB", 34 * gb: "tone-failed\">34 of 34 GB"} {
		if v.usage = usageOf(used); !strings.Contains(diskHTML(t, v, "disk-used"), want+" used by Docker") {
			t.Errorf("%d: %s", used, diskHTML(t, v, "disk-used"))
		}
	}
	if got := iconsOf(diskPartOf(t, diskView{usage: usageOf(31 * gb)}, "disk-used")) + iconsOf(diskPartOf(t, diskView{usage: usageOf(18 * gb)}, "disk-used")); got != "warning" {
		t.Errorf("a colour alone says nothing: %q", got)
	}
	// no place at all: the container that measures does not start
	v.usage = dockerdisk.Usage{Percent: 100}
	if html := diskHTML(t, v, "disk-used"); !strings.Contains(html, `tone-failed">Docker has no space left<`) || v.Bar() != nil {
		t.Error(html)
	}
}

// Every view says when the disk is almost full, and the sidebar how full it is.
func TestDiskOnEveryView(t *testing.T) {
	html := func(name string, v diskView) string {
		t.Helper()
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, name, v); err != nil {
			t.Fatal(err)
		}
		return icons.ReplaceAllString(b.String(), "")
	}
	c := contentsOf()
	for _, x := range []struct {
		v            diskView
		count, title string
	}{
		{diskView{}, "", ""},
		{diskView{usage: usageOf(18 * gb), contents: &c}, "<span>53 %</span>", ""},
		{diskView{usage: usageOf(28 * gb)}, "<span>83 %</span>", ""},
		{diskView{usage: usageOf(29 * gb)}, `<span class="tone-attention">86 %</span>`, `<div class="notice notice-attention" role="status"><div class="notice-text"><span class="notice-title">Docker&#39;s disk is 86 % full</span>`},
		{diskView{usage: usageOf(33 * gb)}, `<span class="tone-failed">98 %</span>`, `<div class="notice notice-failed" role="status"><div class="notice-text"><span class="notice-title">Docker&#39;s disk is 98 % full</span>`},
	} {
		if got := html("disk-count", x.v); got != x.count {
			t.Errorf("%q, want %q", got, x.count)
		}
		if got := html("disk-banner", x.v); !strings.HasPrefix(got, x.title) || (x.title == "") != (got == "") {
			t.Errorf("%q, want %q", got, x.title)
		}
	}
	free := func(says string) string {
		return `<button type="button" class="btn btn-small" data-key="disk-banner/free" data-action="free-space" data-ask="free" data-doing="Freeing&hellip;">Free ` + says + `</button>`
	}
	full := diskView{usage: usageOf(31 * gb)}
	lacks(t, "nobody counted", html("disk-banner", full), free("space"), "Freeing space keeps the databases of your branches.", `data-goto="disk" data-key="disk-banner/open">Open Disk</button>`)
	full.contents = &c
	lacks(t, "counted", html("disk-banner", full), free("11.6 GB"))
	full.contents = &dockerdisk.Contents{}
	if got := html("disk-banner", full); strings.Contains(got, "Free") || !strings.Contains(got, "Open Disk") {
		t.Error("nothing can go: " + got)
	}
}

// The scopes are the ones of `stackfork prune`, and hold what their environments have.
func TestDiskScopes(t *testing.T) {
	inv := inventory.Inventory{Instances: []inventory.Instance{
		{Project: "sf-up", State: "running", Runs: true}, {Project: "sf-down", State: "stopped"}, {Project: "sf-sleeps", State: "stopped", Sleeping: true},
		{Project: "sf-gone", State: inventory.StateMissingCheckout}, {Project: "sf-broken", State: inventory.StateUnknown},
	}}
	s, _, _ := diskServer(t)
	if err := os.MkdirAll(filepath.Join(s.NewStateBase, "sf-up"), 0o700); err != nil {
		t.Fatal(err)
	}
	// the image of a service that has another name since then stays: `stackfork prune` leaves it
	if err := os.WriteFile(filepath.Join(s.NewStateBase, "sf-up", "compose.json"), []byte(`{"services": {"web": {"image": "sf-up-web:dev"}, "db": {"image": "postgres:17"}, "new": {"image": "sf-up-new:dev"}},
		"volumes": {"db": {"name": "sf-up_db"}, "copy": {"name": "sf-up_copy"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	v := diskView{Scopes: s.diskScopes(inv, nil)}
	want := func(sizes ...string) []string {
		return []string{
			"Stopped / Nothing runs in them | 2" + sizes[0] + " | stackfork prune --stopped | Preview",
			"Branch or checkout is gone / Left behind by a removed worktree | 1" + sizes[1] + " | stackfork prune --orphaned | Preview",
			"Everything / Running environments included | 4" + sizes[2] + " | stackfork prune --all | Preview",
		}
	}
	if got := cells(diskHTML(t, v, "disk-scopes")); strings.Join(got, "\n") != strings.Join(want("", "", ""), "\n") {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
	volume := func(project string, size int64) dockerdisk.Volume {
		return dockerdisk.Volume{Project: project, Size: size, Known: size > 0}
	}
	c := dockerdisk.Contents{
		Volume:    map[string]dockerdisk.Volume{"sf-up_db": volume("sf-up", 400*mb), "sf-up_copy": volume("", 100*mb), "sf-up_backup": volume("", 9*gb), "sf-down_db": volume("sf-down", 300*mb), "by-hand": volume("", 9*gb), "sf-gone_db": volume("sf-gone", 40*mb)},
		ImageSize: map[string]int64{"sf-up-web:dev": 200 * mb, "sf-up-old:dev": 7 * gb, "sf-up-web:other": 7 * gb, "sf-upper-web:dev": 7 * gb, "node:22": 7 * gb, "postgres:17": 7 * gb},
	}
	v.Scopes = s.diskScopes(inv, &c)
	html := diskHTML(t, v, "disk-scopes")
	if got := cells(html); strings.Join(got, "\n") != strings.Join(want(" / 340 MB", " / 40 MB", " / 1 GB"), "\n") {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
	lacks(t, "a scope", html, `<span class="disk-command"><code class="mono">stackfork prune --stopped</code><button type="button" class="icon-btn" data-key="disk/copy/stopped" data-copy="stackfork prune --stopped" aria-label="Copy stackfork prune --stopped" title="Copy the command"></button></span>`,
		`data-key="disk/preview/stopped" data-action="prune" data-service="stopped" data-ask="prune" data-doing="Removing&hellip;" aria-label="Preview: Stopped"`)
	if strings.Contains(html, "disk-kept") {
		t.Error(html)
	}
	// Docker does not know one of the sizes
	c.Volume["sf-gone_db"], c.Volume["sf-up_cache"] = volume("sf-gone", 0), volume("sf-up", 0)
	v.Scopes = s.diskScopes(inv, &c)
	if got := cells(diskHTML(t, v, "disk-scopes")); strings.Join(got, "\n") != strings.Join(want(" / 300 MB or more", " / Not known", " / 1 GB or more"), "\n") {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
	c.Volume = nil
	c.ImageSize["sf-up-web:dev"] = -1
	v.Scopes = s.diskScopes(inv, &c)
	if got := cells(diskHTML(t, v, "disk-scopes")); strings.Join(got, "\n") != strings.Join(want(" / 0 B", " / 0 B", " / Not known"), "\n") {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
	v.Scopes = s.diskScopes(inventory.Inventory{}, &c)
	if html := diskHTML(t, v, "disk-scopes"); strings.Contains(html, "Preview:") || strings.Count(html, `<tr role="row" class="disk-kept">`) != 3 || cells(html)[0] != "Stopped / Nothing runs in them | 0 | stackfork prune --stopped |" {
		t.Error("nothing to preview: " + html)
	}
	v.Scopes = nil
	if got := diskHTML(t, v, "disk-scopes"); got != `<p class="none">Docker does not answer, so nobody knows which ones run.</p>` {
		t.Error(got)
	}
}

// Each part of the two tables names its role: a narrow page gives them another layout.
func TestDiskTablesAreTables(t *testing.T) {
	s, _, _ := diskServer(t)
	v := diskView{Scopes: s.diskScopes(inventory.Inventory{Instances: []inventory.Instance{{Project: "sf-down", State: "stopped"}}}, nil)}
	for _, part := range []string{"disk-kinds", "disk-scopes"} {
		html := diskHTML(t, v, part)
		for _, m := range regexp.MustCompile(`<(table|thead|tbody|tr|th|td)[^>]*>`).FindAllStringSubmatch(html, -1) {
			want := map[string]string{"table": "table", "thead": "rowgroup", "tbody": "rowgroup", "tr": "row", "td": "cell", "th": "columnheader"}[m[1]]
			if strings.Contains(m[0], `scope="row"`) {
				want = "rowheader"
			}
			if !strings.Contains(m[0], ` role="`+want+`"`) {
				t.Errorf("%s: %s", part, m[0])
			}
		}
	}
	css, err := staticFS.ReadFile("static/disk.css")
	if err != nil || regexp.MustCompile(`thead[^{]*\{[^}]*display: *none`).Match(css) {
		t.Error("a narrow page hides the names of the columns from everybody")
	}
}

func TestSpaceText(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", kb: "1 kB", 999_499: "999 kB", 999_500: "1 MB", 209_600_000: "210 MB", 999_600_000: "1 GB",
		9600 * mb: "9.6 GB", 16 * gb: "16 GB", 99_940 * mb: "99.9 GB", 146_600 * mb: "147 GB", 1500 * gb: "1.5 TB", 5_000_000 * gb: "5000 TB"} {
		if got := spaceText(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}

func TestFreedText(t *testing.T) {
	cache, images, volumes := dockerdisk.Freed{Kind: dockerdisk.Cache, Size: 9600 * mb}, dockerdisk.Freed{Kind: dockerdisk.Images, Size: 1800 * mb}, dockerdisk.Freed{Kind: dockerdisk.Volumes, Names: []string{"1", "2"}}
	for _, c := range []struct {
		freed   []dockerdisk.Freed
		volumes int64
		want    string
	}{
		{nil, 0, "There was nothing to free"},
		{[]dockerdisk.Freed{{Kind: dockerdisk.Cache}, {Kind: dockerdisk.Images}, {Kind: dockerdisk.Volumes}}, 0, "There was nothing to free"},
		{[]dockerdisk.Freed{cache}, 0, "Freed 9.6 GB of build cache"},
		{[]dockerdisk.Freed{images}, 0, "Freed 1.8 GB of images without a tag"},
		{[]dockerdisk.Freed{volumes}, 0, "Freed 2 volumes without a name"},
		{[]dockerdisk.Freed{cache, volumes}, 0, "Freed 9.6 GB: 9.6 GB of build cache, 2 volumes without a name"},
		{[]dockerdisk.Freed{cache, volumes}, -1, "Freed 9.6 GB or more: 9.6 GB of build cache, 2 volumes without a name"},
		{[]dockerdisk.Freed{cache, images, {Kind: dockerdisk.Volumes}}, -1, "Freed 11.4 GB: 9.6 GB of build cache, 1.8 GB of images without a tag"},
		{[]dockerdisk.Freed{volumes}, 210 * mb, "Freed 210 MB of volumes without a name"},
		{[]dockerdisk.Freed{cache, images, volumes}, 210 * mb, "Freed 11.6 GB: 9.6 GB of build cache, 1.8 GB of images without a tag, 210 MB of volumes without a name"},
	} {
		if got := freedText(c.freed, c.volumes); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

// dockerCalls returns a reader for the complete lines since its last call.
// Keep the file in place. A writer may already have it open for append.
func dockerCalls(t *testing.T, dir string) func() string {
	path := filepath.Join(dir, "asked")
	seen := 0
	return func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) && seen == 0 {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		end := bytes.LastIndexByte(b, '\n') + 1
		if end < seen {
			t.Fatal("the Docker call log shrank")
		}
		calls := string(b[seen:end])
		seen = end
		return calls
	}
}

// The shell opens the redirect before echo writes the call. Polling then must
// leave the writer's file in place, even when only part of a line is ready.
func TestDockerCallLog(t *testing.T) {
	for _, fixture := range []string{"disk", "prune"} {
		t.Run(fixture, func(t *testing.T) {
			var asked func() string
			want := "df count"
			if fixture == "disk" {
				_, asked, _ = diskServer(t)
			} else {
				asked = groupServer(t).asked
				want = "df, count"
			}
			path := filepath.Join(os.Getenv("DOCKER_TEST_DIR"), "asked")
			f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			check := func(want string) {
				t.Helper()
				if got := asked(); got != want {
					t.Fatalf("got %q, want %q", got, want)
				}
			}
			check("")
			if _, err := f.WriteString("df\ncount\ndown sf-"); err != nil {
				t.Fatal(err)
			}
			check(want)
			check("")
			if _, err := f.WriteString("login\n"); err != nil {
				t.Fatal(err)
			}
			check("down sf-login")
			check("")
		})
	}
}

// diskServer has a docker that writes down what it is asked. df and count are its answers, and
// each file with the name of a word waits until it is gone.
func diskServer(t *testing.T) (s *Server, asked func() string, set func(name, text string)) {
	t.Helper()
	dir := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(dir, "docker"), `#!/bin/sh
cd "$DOCKER_TEST_DIR" || exit 1
case "$*" in
run*) word=df ;;
"system df -v"*) word=count ;;
"system df"*) exit ;;
"volume ls"*) word=unused ;;
"volume rm"*) word=rm; shift 2; [ -e rm ] || printf '%s\n' "$@" ;;
*) word=$1 ;;
esac
echo "$word" >> asked
while [ -e "hold-$word" ]; do sleep 0.02; done
[ -e "$word" ] || exit 0
cat "$word" >&2; cat "$word"; [ ! -e "bad-$word" ]
`)
	t.Setenv("DOCKER_TEST_DIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	s, err := New(t.TempDir(), t.TempDir(), "test", 55512)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	set = func(name, text string) {
		t.Helper()
		if text == "" {
			os.Remove(filepath.Join(dir, name))
		} else if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	calls := dockerCalls(t, dir)
	return s, func() string {
		return strings.Join(strings.Fields(calls()), " ")
	}, set
}

// settled waits for what runs in the background.
func settled(t *testing.T, s *Server) diskView {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		s.disk.mu.Lock()
		busy := s.disk.measure.end != nil || s.disk.count.end != nil
		s.disk.mu.Unlock()
		if !busy {
			return s.disk.known()
		}
	}
	t.Fatal("still measuring")
	return diskView{}
}

const (
	fakeDF    = "overlay 33203125 17578125 15625000 53% /\n"
	fakeCount = `{"BuildCache":[{"CacheType":"regular","InUse":"false","Shared":"false","Size":"9.6GB"}],"Images":[],"Containers":[],"Volumes":[]}`
)

// A measure starts a container, and a count reads every volume: each has its own time, and a
// person can ask for both.
func TestLookAtDisk(t *testing.T) {
	s, asked, set := diskServer(t)
	set("df", fakeDF)
	set("count", fakeCount)
	set("hold-df", "x")
	set("hold-count", "x")
	s.lookAtDisk(0, false)
	if v := s.disk.known(); !v.Looking {
		t.Error("the first measure")
	}
	set("hold-df", "")
	if v := settled(t, s); asked() != "df" || v.Used() != "18 of 34 GB used by Docker" || v.contents != nil || time.Since(v.Read) > time.Minute {
		t.Errorf("a measure alone: %+v", v)
	}
	s.lookAtDisk(diskTTL, false)
	if v := s.disk.known(); !v.Looking {
		t.Error("the first count")
	}
	set("hold-count", "")
	if v := settled(t, s); asked() != "count" || v.Free() != "9.6 GB" {
		t.Errorf("a count, and the measure is new: %+v", v)
	}
	s.lookAtDisk(diskTTL, false)
	settled(t, s)
	if got := asked(); got != "" {
		t.Errorf("both are new: %s", got)
	}
	s.lookAtDisk(0, true)
	settled(t, s)
	if got := asked(); got != "df count" && got != "count df" {
		t.Errorf("a person asks: %s", got)
	}

	age := func(by time.Duration) {
		s.disk.mu.Lock()
		defer s.disk.mu.Unlock()
		s.disk.measure.at, s.disk.count.at = time.Now().Add(-by), time.Now().Add(-by)
	}
	for _, c := range []struct {
		percent int
		by      time.Duration
		want    string
	}{{40, 4 * time.Minute, ""}, {40, 6 * time.Minute, "both"}, {92, 20 * time.Second, ""}, {92, time.Minute, "df"}} {
		s.disk.mu.Lock()
		s.disk.usage = &dockerdisk.Usage{Percent: c.percent}
		s.disk.mu.Unlock()
		age(c.by)
		s.lookAtDisk(diskTTL, false)
		settled(t, s)
		if got := asked(); got != c.want && !(c.want == "both" && len(got) == len("df count")) {
			t.Errorf("%d %% after %s: %q", c.percent, c.by, got)
		}
	}

	// without an answer the last one stays, and it is old. The rows say that there never was one
	s.disk.count.silent = true
	if v := s.disk.known(); !v.Late || !v.silent {
		t.Errorf("%+v", v)
	}
	was := s.disk.contents
	s.disk.contents = nil
	if v := s.disk.known(); v.Late || !v.silent {
		t.Errorf("%+v", v)
	}
	s.disk.contents = was
	set("bad-df", "x")
	set("bad-count", "x")
	read := s.disk.known().Read
	s.lookAtDisk(diskTTL, true)
	if v := settled(t, s); v.Read != read || v.Free() != "9.6 GB" || !v.silent || !v.Late {
		t.Errorf("%+v", v)
	}
	set("bad-df", "")
	s.lookAtDisk(diskTTL, true)
	if v := settled(t, s); !v.Late {
		t.Error("the count has no answer")
	}
	set("bad-count", "")
	set("bad-df", "x")
	s.lookAtDisk(diskTTL, true)
	if v := settled(t, s); !v.Late || v.silent {
		t.Error("the measure has no answer")
	}
	set("bad-df", "")
	s.lookAtDisk(diskTTL, true)
	if v := settled(t, s); v.Late {
		t.Error("both have one again")
	}
	// one of each at a time. In the background nobody sees it, and a person who asks waits for
	// both
	asked()
	set("hold-count", "x")
	set("hold-df", "x")
	age(6 * time.Minute)
	s.lookAtDisk(diskTTL, false)
	if v := s.disk.known(); v.Looking {
		t.Error("the page says that it measures, and has all it needs")
	}
	s.lookAtDisk(diskTTL, true)
	s.lookAtDisk(diskTTL, true)
	if v := s.disk.known(); !v.Looking {
		t.Error("the page does not say it to a person who asked")
	}
	waits := func(what func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !what(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("it does not end")
			}
		}
	}
	set("hold-df", "")
	waits(func() bool { s.disk.mu.Lock(); defer s.disk.mu.Unlock(); return s.disk.measure.end == nil })
	if v := s.disk.known(); !v.Looking {
		t.Error("the count goes on")
	}
	set("hold-count", "")
	if v := settled(t, s); v.Looking {
		t.Error("both are done")
	}
	if got := asked(); len(got) != len("df count") {
		t.Errorf("two at once: %s", got)
	}
	set("hold-df", "x")
	s.lookAtDisk(0, true)
	waits(func() bool { s.disk.mu.Lock(); defer s.disk.mu.Unlock(); return s.disk.count.end == nil })
	if v := s.disk.known(); !v.Looking {
		t.Error("the measure goes on")
	}
	set("hold-df", "")
	if v := settled(t, s); v.Looking {
		t.Error("both are done, the count first")
	}
}

// begun waits until docker works on a question.
func begun(t *testing.T, asked func() string, word string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !strings.Contains(asked(), word); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s", word)
		}
	}
}

// What Docker says about the time before something went away is of no use.
func TestDiskAfterARemoval(t *testing.T) {
	s, asked, set := diskServer(t)
	set("df", fakeDF)
	set("count", fakeCount)
	set("hold-df", "x")
	set("hold-count", "x")
	s.lookAtDisk(diskTTL, false)
	begun(t, asked, "df")
	s.disk.old()
	set("df", "overlay 33203125 9765625 23437500 30% /\n")
	set("count", strings.Replace(fakeCount, "9.6GB", "2GB", 1))
	set("hold-df", "")
	set("hold-count", "")
	if v := settled(t, s); v.Used() != "10 of 34 GB used by Docker" || v.Free() != "2 GB" {
		t.Errorf("%s, %s", v.Used(), v.Free())
	}
	asked()
	s.lookAtDisk(diskTTL, false)
	if settled(t, s); asked() != "" {
		t.Error("both are new")
	}
	s.disk.old()
	s.lookAtDisk(diskTTL, false)
	if settled(t, s); len(asked()) != len("df count") {
		t.Error("the sizes of what is gone stay")
	}
}

// After the end of the dashboard Docker hears nothing more of it, and it lets Docker rest when
// every environment went to sleep meanwhile.
func TestDiskLooksEnd(t *testing.T) {
	s, asked, set := diskServer(t)
	set("df", fakeDF)
	set("count", fakeCount)
	set("hold-count", "x")
	s.lookAtDisk(diskTTL, false)
	begun(t, asked, "count")
	s.disk.old()
	s.Close()
	s.Close()
	if v := settled(t, s); v.contents != nil || v.Late || v.Looking {
		t.Errorf("%+v", v)
	}
	set("hold-count", "")
	time.Sleep(50 * time.Millisecond)
	if got := asked(); strings.Contains(got, "count") {
		t.Errorf("%q", got)
	}
	s.lookAtDisk(diskTTL, true)
	if v := settled(t, s); v.contents != nil || v.Looking {
		t.Errorf("%+v", v)
	}
	s.disk.measured() // nothing to wait for

	s, asked, set = diskServer(t)
	set("df", fakeDF)
	set("count", fakeCount)
	set("hold-count", "x")
	s.lookAtDisk(diskTTL, false)
	begun(t, asked, "count")
	s.disk.old()
	sleeper(t, s)
	set("hold-count", "")
	if v := settled(t, s); v.contents != nil || strings.Contains(asked(), "count") {
		t.Errorf("it woke Docker up: %+v", v)
	}
	// a person who asks gets an answer all the same
	set("hold-count", "x")
	s.lookAtDisk(diskTTL, true)
	begun(t, asked, "count")
	s.disk.old()
	set("hold-count", "")
	if v := settled(t, s); v.Free() != "9.6 GB" || v.Looking {
		t.Errorf("%+v", v)
	}
}

// The page is as old as the older one of the measure and the count.
func TestDiskSaysHowOldItIs(t *testing.T) {
	s, _, _ := diskServer(t)
	now, c := time.Now(), contentsOf()
	s.disk.usage, s.disk.read, s.disk.from = &dockerdisk.Usage{Percent: 92}, now, now.Add(-4*time.Minute)
	if got := s.disk.known().Read; got != now {
		t.Errorf("nobody counted yet: %s", got)
	}
	s.disk.contents = &c
	if got := s.disk.known().Read; got != s.disk.from {
		t.Errorf("the count is older: %s", got)
	}
	s.disk.from = now.Add(time.Second)
	if got := s.disk.known().Read; got != now {
		t.Errorf("the measure is older: %s", got)
	}
}

// countOf is what docker answers about some volumes without a name, a build cache of 9.6 GB
// and images without a tag of 1.8 GB. "-" is a volume that a container has.
func countOf(volumes ...string) string {
	var rows []string
	for i := 0; i < len(volumes); i += 2 {
		name, used := strings.CutPrefix(volumes[i], "-")
		links := map[bool]string{true: "1", false: "0"}[used]
		rows = append(rows, `{"Name":"`+name+`","Links":"`+links+`","Size":"`+volumes[i+1]+`","Labels":"com.docker.volume.anonymous="}`)
	}
	return `{"BuildCache":[{"CacheType":"regular","InUse":"false","Shared":"false","Size":"9.6GB"}],"Images":[{"Repository":"<none>","Tag":"<none>","Containers":"0","UniqueSize":"1.8GB"}],"Containers":[],"Volumes":[` + strings.Join(rows, ",") + `]}`
}

var volume1, volume2, volume3 = strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64)

// counted has the answer of docker in the server.
func counted(t *testing.T, s *Server, asked func() string, set func(name, text string), count string) {
	t.Helper()
	set("count", count)
	s.lookAtDisk(diskTTL, true)
	if v := settled(t, s); v.contents == nil || v.Late {
		t.Fatalf("%+v", v)
	}
	asked()
}

// What a page shows after Free is true at once: the numbers of the last count without what
// went, a new measure, and a new count. A count that began before is of no use.
func TestFreeSpace(t *testing.T) {
	s, asked, set := diskServer(t)
	set("df", fakeDF)
	set("builder", "Total:\t9.6GB\n")
	set("image", "Total reclaimed space: 1.8GB\n")
	set("unused", volume1+"\n"+volume2+"\nacme_db\n")
	do := func(kind string, agreed ...string) actionResponse {
		t.Helper()
		also := &agreed
		if agreed == nil {
			also = nil
		}
		return s.freeSpace(kind, also)
	}
	both := countOf(volume1, "200MB", volume2, "10MB", "-"+volume3, "12MB")
	counted(t, s, asked, set, both)
	set("hold-count", "x")
	s.lookAtDisk(diskTTL, true) // a count that is on its way
	begun(t, asked, "count")
	set("df", "overlay 33203125 9765625 23437500 30% /\n")
	if got := do("cache"); !got.OK || got.Message != "Freed 9.6 GB of build cache" {
		t.Errorf("%+v", got)
	}
	v := s.disk.known()
	if v.Used() != "10 of 34 GB used by Docker" {
		t.Errorf("the page has the answer, and the disk of before: %s", v.Used())
	}
	if v.contents.Cache != (dockerdisk.Kind{}) || v.Free() != "2 GB" || !v.Looking || !strings.Contains(asked(), "builder df") {
		t.Errorf("%+v", v.contents)
	}
	set("hold-count", "")
	if settled(t, s); !strings.HasPrefix(asked(), "count") {
		t.Error("the count from before that stays")
	}

	counted(t, s, asked, set, both)
	if got := do("", volume1, volume2, volume3); !got.OK || got.Message != "Freed 11.6 GB: 9.6 GB of build cache, 1.8 GB of images without a tag, 210 MB of volumes without a name" {
		t.Errorf("%+v", got)
	}
	settled(t, s)
	if got := asked(); got != "builder image unused rm df count" && got != "builder image unused rm count df" {
		t.Error(got)
	}
	counted(t, s, asked, set, both)
	if got := do("volumes", volume2, volume1[:12]); got.Message != "Freed 10 MB of volumes without a name" {
		t.Errorf("only one that the question named: %+v", got)
	}
	settled(t, s)
	asked()
	if got := do("volumes"); got.Message != nothingFreed || strings.Contains(asked(), "rm") {
		t.Errorf("nobody was asked: %+v", got)
	}
	settled(t, s)
	asked()
	if got := do("databases"); got.OK || got.Message != "unknown kind of space" || asked() != "" {
		t.Errorf("%+v", got)
	}
	// nobody knows how much it was
	for what, count := range map[string]string{"Docker does not know it": countOf(volume1, "200MB", volume2, "N/A"), "it came later": countOf(volume1, "200MB")} {
		counted(t, s, asked, set, count)
		if got := do("volumes", volume1, volume2); got.Message != "Freed 2 volumes without a name" {
			t.Errorf("%s: %+v", what, got)
		}
		settled(t, s)
	}
	s.disk.contents = nil
	if got := do("volumes", volume1); got.Message != "Freed 1 volume without a name" {
		t.Errorf("nobody counted: %+v", got)
	}
	settled(t, s)
	set("bad-image", "x")
	if got := do(""); got.OK || got.Message != "Freed 9.6 GB of build cache. docker image prune: Total reclaimed space: 1.8GB" {
		t.Errorf("%+v", got)
	}
	set("bad-builder", "x")
	if got := do(""); got.OK || got.Message != "docker builder prune: Total:\t9.6GB" {
		t.Errorf("%+v", got)
	}
	settled(t, s)
}

// A part of the volumes goes, and Docker does not count again: the rest stays on the page, as
// old as it is.
func TestAPartIsFreed(t *testing.T) {
	s, asked, set := diskServer(t)
	set("df", fakeDF)
	set("unused", volume1+"\n"+volume2+"\n")
	counted(t, s, asked, set, countOf(volume1, "10MB", volume2, "90MB"))
	set("bad-count", "x")
	from := time.Now().Add(-4 * time.Minute)
	s.disk.from = from
	if got := s.freeSpace("volumes", &[]string{volume1}); got.Message != "Freed 10 MB of volumes without a name" {
		t.Errorf("%+v", got)
	}
	v := settled(t, s)
	if want := (dockerdisk.Kind{Count: 1, Idle: 1, Size: 90 * mb, Can: 90 * mb}); v.contents.Nameless != want || v.Read != from || !v.Late {
		t.Errorf("%+v from %s, late: %v", v.contents.Nameless, v.Read, v.Late)
	}
	lacks(t, "the head", diskHTML(t, v, "disk-do"), "Measured 4 min ago. No answer from Docker since<", "Free 11.5 GB")
}

// Volumes are lost for good, so a question comes first. The page sends back which ones it
// named.
func TestAskFree(t *testing.T) {
	s, asked, set := diskServer(t)
	get := func(kind string) *askView {
		t.Helper()
		v, err := s.askFree(t.Context(), kind)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	set("unused", "acme_db\n")
	if get("") != nil || get("volumes") != nil {
		t.Error("a question about nothing")
	}
	asked()
	if get("cache") != nil || get("images") != nil || asked() != "" {
		t.Error("Docker makes these again")
	}
	set("unused", volume1+"\n"+volume2+"\nacme_db\n")
	set("df", fakeDF)
	const stays = `Stays:
Volumes every one with a name, and so your databases : not touched
Images every one with a tag : not touched
Containers all of them, also the stopped ones : not touched
`
	for _, x := range []struct{ kind, count, want string }{
		{"volumes", countOf(volume1, "200MB", volume2, "10MB", "-"+volume3, "12MB"), `Remove 2 volumes without a name?
No container uses them. Docker named them itself, so nobody can tell what was in them.
Goes away:
Volumes 2 without a name, 210 MB : data is lost!
Stays:
Volumes every one with a name, and so your databases : not touched
 |  |  | Remove 2 volumes`},
		{"", countOf(volume1, "200MB", volume2, "10MB", "-"+volume3, "12MB"), `Free 11.6 GB?
Docker makes the cache and the images again when it needs them. It cannot do that with the volumes.
Goes away:
Volumes 2 without a name, 210 MB : data is lost!
Build cache of old builds, 9.6 GB : made again
Images without a tag, 1.8 GB : made again
` + stays + ` |  |  | Free 11.6 GB`},
		{"", "", `Free space?
Docker makes the cache and the images again when it needs them. It cannot do that with the volumes.
Goes away:
Volumes 2 without a name : data is lost!
Build cache of old builds : made again
Images without a tag : made again
` + stays + ` |  |  | Free space`},
		{"", strings.Replace(strings.Replace(countOf(volume1, "0B", volume2, "1MB"), "9.6GB", "0B", 1), `"Containers":"0"`, `"Containers":"1"`, 1), `Free 1 MB?
Docker makes the cache and the images again when it needs them. It cannot do that with the volumes.
Goes away:
Volumes 2 without a name, 1 MB : data is lost!
` + stays + ` |  |  | Free 1 MB`},
		{"", strings.Replace(strings.Replace(countOf(volume1, "0B", volume2, "0B"), "9.6GB", "0B", 1), `"Containers":"0"`, `"Containers":"1"`, 1), `Free space?
Docker makes the cache and the images again when it needs them. It cannot do that with the volumes.
Goes away:
Volumes 2 without a name, 0 B : data is lost!
` + stays + ` |  |  | Free space`},
		// a container had the big one when Docker counted, and it has the small one now
		{"volumes", countOf("-"+volume1, "9GB", volume2, "10MB", volume3, "5MB"), `Remove 2 volumes without a name?
No container uses them. Docker named them itself, so nobody can tell what was in them.
Goes away:
Volumes 2 without a name, 9 GB : data is lost!
Stays:
Volumes every one with a name, and so your databases : not touched
 |  |  | Remove 2 volumes`},
		// one came after the count
		{"", countOf(volume1, "200MB"), `Free space?
Docker makes the cache and the images again when it needs them. It cannot do that with the volumes.
Goes away:
Volumes 2 without a name : data is lost!
Build cache of old builds, 9.6 GB : made again
Images without a tag, 1.8 GB : made again
` + stays + ` |  |  | Free space`},
		// Docker does not know some of the sizes
		{"", strings.Replace(countOf(volume1, "200MB", volume2, "10MB"), `"1.8GB"`, `"N/A"`, 1), `Free space?
Docker makes the cache and the images again when it needs them. It cannot do that with the volumes.
Goes away:
Volumes 2 without a name, 210 MB : data is lost!
Build cache of old builds, 9.6 GB : made again
Images without a tag : made again
` + stays + ` |  |  | Free space`},
	} {
		if s.disk.contents = nil; x.count != "" {
			counted(t, s, asked, set, x.count)
		}
		v := get(x.kind)
		if got := words(v); got != x.want {
			t.Errorf("%q:\n%s\nwant\n%s", x.kind, got, x.want)
		}
		if !v.Danger || !slices.Equal(v.Also, []string{volume1, volume2}) {
			t.Errorf("%+v", v)
		}
	}
	set("bad-unused", "x")
	if _, err := s.askFree(t.Context(), ""); err == nil {
		t.Error("no error")
	}
	req := httptest.NewRequest("GET", "/fragments/ask?what=free&service=volumes", nil)
	req.Host = "127.0.0.1:55512"
	for want, bad := range map[int]string{409: "x", 200: ""} {
		set("bad-unused", bad)
		rec := httptest.NewRecorder()
		if s.Handler().ServeHTTP(rec, req); rec.Code != want || want == 200 && !strings.Contains(rec.Body.String(), `<span class="ask-name">Volumes</span><span class="ask-what">2 without a name`) {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
}

// The view needs no answer of Docker: it has what is known, and starts what is missing.
func TestDiskFragment(t *testing.T) {
	s, asked, set := diskServer(t)
	set("df", fakeDF)
	set("count", fakeCount)
	get := func() string {
		t.Helper()
		req := httptest.NewRequest("GET", "/fragments/disk", nil)
		req.Host = "127.0.0.1:55512"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	lacks(t, "at first", get(), "Measuring&hellip;", "\u2026</td>", "stackfork prune --all")
	settled(t, s)
	lacks(t, "then", get(), "18 of 34 GB used by Docker", "Measured just now", "All of it can go")
	if got := asked(); strings.Count(got, "df") != 1 || strings.Count(got, "count") != 1 {
		t.Error(got)
	}
	set("ps", "Cannot connect to the Docker daemon")
	set("bad-ps", "x")
	s.cache.stale()
	if html := get(); strings.Contains(html, "free-space") || !strings.Contains(html, "nobody knows which ones run") {
		t.Error("Docker is away: " + html)
	}
}

// sleeper gives the server its only environment, and that one sleeps.
func sleeper(t *testing.T, s *Server) (dir string) {
	t.Helper()
	base, legacy := s.NewStateBase, s.LegacyStateBase
	dir = filepath.Join(legacy, "idv-sleep")
	for _, path := range []string{dir, filepath.Join(base, "proxy")} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.WritePrivate(filepath.Join(base, "proxy", "host.json"), struct{}{}); err != nil {
		t.Fatal(err)
	}
	m := state.Manifest{Project: "idv-sleep", Root: t.TempDir(), Branch: "main", WantRunning: true}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	idle := state.Idle{Minutes: 1, Containers: []string{"id"}}
	if err := idle.Save(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The legacy checkout is the only sleeper. The page should reuse even a stale reading without
// running the measurement container or renewing its TTL.
func TestSleepingDisk(t *testing.T) {
	s, asked, set := diskServer(t)
	set("df", "overlay 100 20 80 20% /\n")
	dir := sleeper(t, s)
	s.disk.usage = &dockerdisk.Usage{Percent: 90}
	read := func() int {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleDisk(rec, httptest.NewRequest("GET", "/api/disk", nil))
		var body struct{ Percent int }
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Percent
	}
	page := func() string {
		rec := httptest.NewRecorder()
		s.handleDiskFragment(rec, httptest.NewRequest("GET", "/fragments/disk", nil))
		return rec.Body.String()
	}
	if read() != 90 {
		t.Fatal("missing cached disk measurement")
	}
	lacks(t, "asleep", page(), "so stackfork leaves Docker alone")
	if v := s.disk.known(); v.Looking || !s.disk.measure.at.IsZero() || asked() != "" {
		t.Fatal("started disk measurement during sleep")
	}
	// a person who asks gets an answer
	set("count", fakeCount)
	s.lookAtDisk(diskTTL, true)
	if settled(t, s); read() != 20 || !strings.Contains(page(), "All of it can go") {
		t.Fatal("no measure for a person who asked")
	}
	s.disk.usage, s.disk.measure.at = &dockerdisk.Usage{Percent: 90}, time.Time{}
	idle, err := state.ReadIdle(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := idle.Awake(dir); err != nil {
		t.Fatal(err)
	}
	read()
	if settled(t, s); read() != 20 {
		t.Fatal("did not refresh disk measurement after wake")
	}
}

// An almost full disk is counted too, so that every view says how much can go.
func TestDiskEndpoint(t *testing.T) {
	s, asked, set := diskServer(t)
	set("df", fakeDF)
	set("count", fakeCount)
	get := func() string {
		rec := httptest.NewRecorder()
		s.handleDisk(rec, httptest.NewRequest("GET", "/api/disk", nil))
		settled(t, s)
		return strings.TrimSpace(rec.Body.String())
	}
	if got := get(); got != "{}" || asked() != "df" {
		t.Error(got)
	}
	if got := get(); got != `{"full":false,"percent":53,"text":"Docker disk: 53% used, 16.0 GB free of 34.0 GB"}` || asked() != "" {
		t.Error(got)
	}
	s.disk.usage = &dockerdisk.Usage{Percent: 91}
	if get(); asked() != "count" {
		t.Error("nobody counted")
	}
	// a notice needs no new count every five minutes
	for by, want := range map[time.Duration]string{50 * time.Minute: "", 70 * time.Minute: "count"} {
		s.disk.count.at = time.Now().Add(-by)
		if get(); asked() != want {
			t.Errorf("after %s", by)
		}
	}
	// a person who wants to know it now
	req := httptest.NewRequest("POST", "/api/actions", strings.NewReader(`{"action":"measure-disk"}`))
	req.Host = "127.0.0.1:55512"
	req.Header.Set("X-Stackfork-Token", s.Token)
	req.Header.Set("Origin", "http://127.0.0.1:55512")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	settled(t, s)
	if got := asked(); rec.Code != 200 || len(got) != len("df count") {
		t.Errorf("%d %s: %q", rec.Code, rec.Body, got)
	}
}
