package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

func TestConfigSetHostname(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	var out bytes.Buffer
	if _, err := cmdConfig(&out, []string{"set", "hostname", "{worktree}-{hash}"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if _, err := cmdConfig(&out, nil); err != nil || !strings.Contains(out.String(), `"hostname": "{worktree}-{hash}"`) {
		t.Fatalf("got %s, %v", out.String(), err)
	}
	for _, bad := range []string{"{branch}", "a.b", "UPPER"} {
		_, err := cmdConfig(&out, []string{"set", "hostname", bad})
		if err == nil || !strings.Contains(err.Error(), "{app}, {worktree} and {hash}") {
			t.Errorf("%q: got %v", bad, err)
		}
	}
}

func writeHostnameFixture(t *testing.T, base, project, hostname string) {
	t.Helper()
	dir := filepath.Join(base, project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := &state.Manifest{Project: project, Root: "/x", Branch: "main", Hostname: hostname}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
}

func TestChooseHostname(t *testing.T) {
	base, legacy := t.TempDir(), t.TempDir()
	root := filepath.Join(t.TempDir(), "acme-web")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	project, _ := identity.ProjectName(root, "main")
	choose := func(flag, saved, tmpl string) (string, string) {
		var errb bytes.Buffer
		got, err := chooseHostname(&errb, flag, saved, tmpl, root, "main", project, base, legacy)
		if err != nil {
			t.Fatal(err)
		}
		return got, errb.String()
	}
	_, hash, _ := identity.PlannedHostname("", "", root, "main")

	if got, note := choose("", "", ""); got != "acme-web.localhost" || note != "" {
		t.Fatalf("default: %s %q", got, note)
	}
	// a re-prepare keeps the saved name after the template changed
	if got, _ := choose("", "acme-web.localhost", "stackfork-{app}-{worktree}"); got != "acme-web.localhost" {
		t.Fatalf("saved: %s", got)
	}
	// the flag wins over the saved name
	if got, _ := choose("web-274.localhost", "acme-web.localhost", ""); got != "web-274.localhost" {
		t.Fatalf("flag: %s", got)
	}
	// the reserved name gets the suffix, with a note
	got, note := choose("", "", "stackfork")
	if want := "stackfork-" + hash[:6] + ".localhost"; got != want || !strings.Contains(note, "stackfork.localhost is taken") {
		t.Fatalf("reserved: %s %q", got, note)
	}
	// a name held by another instance (current or legacy state dir) gets the suffix
	writeHostnameFixture(t, base, "sf-other-aaaaaaaaaaaa", "acme-web.localhost")
	if got, note := choose("", "", ""); got != "acme-web-"+hash[:6]+".localhost" || note == "" {
		t.Fatalf("held: %s %q", got, note)
	}
	writeHostnameFixture(t, legacy, "idv-other-bbbbbbbbbbbb", "feature-x.localhost")
	if got, _ := choose("", "", "feature-x"); got != "feature-x-"+hash[:6]+".localhost" {
		t.Fatalf("legacy held: %s", got)
	}
	// this instance's own saved name never counts as taken
	writeHostnameFixture(t, base, project, "acme-web.localhost")
	writeHostnameFixture(t, base, "sf-other-aaaaaaaaaaaa", "elsewhere.localhost")
	if got, _ := choose("", "", ""); got != "acme-web.localhost" {
		t.Fatalf("own: %s", got)
	}
}

// The state directories are paths and not patterns: what is in state1 and legacy1 is not in
// state[1] and legacy[1].
func TestChooseHostnameReadsTheStateDirectoriesLiterally(t *testing.T) {
	root := filepath.Join(t.TempDir(), "acme-web")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	project, _ := identity.ProjectName(root, "main")
	_, hash, _ := identity.PlannedHostname("", "", root, "main")
	for _, c := range []struct{ name, holder, want string }{
		{"free", "", "acme-web.localhost"},
		{"held", "sf-other-aaaaaaaaaaaa", "acme-web-" + hash[:6] + ".localhost"},
		{"legacy held", "idv-other-bbbbbbbbbbbb", "acme-web-" + hash[:6] + ".localhost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			parent := t.TempDir()
			base, legacy := filepath.Join(parent, "state[1]"), filepath.Join(parent, "legacy[1]")
			writeHostnameFixture(t, filepath.Join(parent, "state1"), "sf-decoy-aaaaaaaaaaaa", "acme-web.localhost")
			writeHostnameFixture(t, filepath.Join(parent, "legacy1"), "idv-decoy-bbbbbbbbbbbb", "acme-web.localhost")
			switch {
			case strings.HasPrefix(c.holder, "sf-"):
				writeHostnameFixture(t, base, c.holder, "acme-web.localhost")
			case c.holder != "":
				writeHostnameFixture(t, legacy, c.holder, "acme-web.localhost")
			}
			var errOut bytes.Buffer
			got, err := chooseHostname(&errOut, "", "", "", root, "main", project, base, legacy)
			if err != nil || got != c.want {
				t.Errorf("got %s, %v, want %s: %s", got, err, c.want, errOut.String())
			}
		})
	}
}

// Two branches whose names give one address, prepared at the same time. Compose takes its
// time between the choice and the manifest, so both would find the address free.
func TestTwoPreparesAtOnceGetTwoAddresses(t *testing.T) {
	for _, stateDir := range []string{"state", "state[1]"} {
		t.Run(stateDir, func(t *testing.T) { twoPreparesGetTwoAddresses(t, stateDir, true) })
	}
}

// The same two branches, one after the other: the second reads the manifest of the first.
func TestTwoPreparesInSequenceGetTwoAddresses(t *testing.T) {
	for _, stateDir := range []string{"state", "state[1]"} {
		t.Run(stateDir, func(t *testing.T) { twoPreparesGetTwoAddresses(t, stateDir, false) })
	}
}

func twoPreparesGetTwoAddresses(t *testing.T, stateDir string, atOnce bool) {
	// Only `compose config` goes to the real docker, so no daemon gets a request.
	installFakeDocker(t)
	fake, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	if atOnce {
		bin := t.TempDir()
		testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = config ] && sleep 0.5; done\nexec \""+filepath.ToSlash(fake)+"\" \"$@\"\n")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	parent := t.TempDir()
	main, base, legacy := filepath.Join(parent, "ready"), filepath.Join(parent, stateDir), filepath.Join(parent, "legacy[1]")
	// The neighbours that state[1] and legacy[1] match as patterns hold the address.
	writeHostnameFixture(t, filepath.Join(parent, "state1"), "sf-decoy-aaaaaaaaaaaa", "ready-feat-one.localhost")
	writeHostnameFixture(t, filepath.Join(parent, "legacy1"), "idv-decoy-bbbbbbbbbbbb", "ready-feat-one.localhost")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-C", main}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, "compose.yaml"), []byte(fixtureCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("add", ".")
	git("commit", "-q", "-m", "init")
	names := make(chan string, 2)
	for _, branch := range []string{"feat.one", "feat-one"} {
		root := filepath.Join(main, ".worktrees", branch)
		git("worktree", "add", "-q", "-b", branch, root)
		prepare := func() {
			var out, errOut bytes.Buffer
			code := Run([]string{"--root", root, "--state-dir", base, "--legacy-state-dir", legacy, "prepare", "--force", "-f", filepath.Join(root, "compose.yaml")}, &out, &errOut)
			var prepared prepareOutput
			if err := json.Unmarshal(out.Bytes(), &prepared); err != nil || code != 0 {
				t.Errorf("%d %v %s %s", code, err, out.String(), errOut.String())
			}
			names <- prepared.Hostname
		}
		if atOnce {
			go prepare()
		} else {
			prepare()
		}
	}
	got := []string{<-names, <-names}
	slices.Sort(got) // a - is before the dot, so the address with the suffix is the first
	if !strings.HasPrefix(got[0], "ready-feat-one-") || got[1] != "ready-feat-one.localhost" {
		t.Errorf("addresses: %q", got)
	}
	// What is on the disk, read without a pattern.
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	var manifests, saved []string
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(base, e.Name(), "hostname.claim")); err == nil {
			t.Errorf("the claim of %s stays", e.Name())
		}
		path := filepath.Join(base, e.Name(), "manifest.json")
		if m, err := state.ReadManifest(path); err == nil && m != nil {
			manifests, saved = append(manifests, path), append(saved, m.Hostname)
		}
	}
	slices.Sort(manifests)
	slices.Sort(saved)
	if !slices.Equal(saved, got) {
		t.Errorf("the manifests have %q, want %q", saved, got)
	}
	if found, err := state.Manifests(base, identity.Prefix); err != nil || !slices.Equal(found, manifests) {
		t.Errorf("found %q, %v, want %q", found, err, manifests)
	}
}
