package dashboard

import (
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/config"
)

func TestTailLinesCapsLinesAndBytes(t *testing.T) {
	if got := tailLines("a\nb\nc\n", 2); got != "b\nc" {
		t.Errorf("lines: %q", got)
	}
	long := strings.Repeat("x", 500)
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString(long + "\n")
	}
	got := tailLines(b.String(), 30)
	if len(got) > logTailBytes || !strings.HasSuffix(got, long) || strings.HasPrefix(got, "\n") {
		t.Errorf("len %d, must fit %d and end on the last line", len(got), logTailBytes)
	}
	one := tailLines(strings.Repeat("y", 3*logTailBytes), 30) // one huge line
	if len(one) != logTailBytes {
		t.Errorf("single line len %d", len(one))
	}
}

func TestProjectPartialOpen(t *testing.T) {
	s := resourcesServer(t)
	repo := s.repos.res.Repos[0]
	repo.Path = t.TempDir()
	repo.Worktrees[0].Path = repo.Path
	repo.Worktrees[1].Path = t.TempDir()
	const wake = "http://branch.localhost"
	const direct = "http://127.0.0.1:21001"
	for _, tc := range []struct {
		pending bool
		url     string
		want    string
	}{
		{true, "", ""},
		{true, wake, wake},
		{false, "", direct},
	} {
		main := partialApp(tc.pending, tc.url)
		main.Project = "sf-a"
		peer := partialApp(false, "")
		peer.Project, peer.State = "sf-b", "running"
		peer.Apps[0].URL = "http://peer.localhost"
		s.cache.last.Instances[0], s.cache.last.Instances[1] = main, peer
		p := s.projectFor(repo, &config.Config{}, "")
		if p.Checkouts[0].State != "partial" || p.Checkouts[0].OpenURL != tc.want || p.Entry.URL != tc.want || p.Checkouts[1].OpenURL != peer.Apps[0].URL {
			t.Errorf("pending %t wake %q: main %q entry %q peer %q", tc.pending, tc.url, p.Checkouts[0].OpenURL, p.Entry.URL, p.Checkouts[1].OpenURL)
		}
	}
}
