package dashboard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// Environments without a branch shows the way to the first one, in three steps. The server
// decides which one is next (firstrun.html.tmpl), so a poll opens it without a reload.

// firstRun is the view.
type firstRun struct {
	Step    int        // the one that is next: 1 a folder, 2 a set up, 3 a start
	Folders folderList // the ones in Settings
	Likely  string     // a folder of this machine that can have the code
	Looking bool       // the first look in the folders is on its way
	Repos   int        // that are in them
	Ready   int        // how many of those have a set up
	Next    repos.Repo // the one that the step is about
}

// folderList are folders as a person writes them.
type folderList []string

func foldersAt(roots []string) folderList {
	var out folderList
	for _, root := range roots {
		out = append(out, tildePath(root))
	}
	return out
}

// More is how many there are beside the first one.
func (f folderList) More() int { return len(f) - 1 }

// firstRunOf decides it. roots are the folders that are set now, and found is nil while
// nobody looked in them.
func firstRunOf(cfg *config.Config, roots []string, found *repos.Result) firstRun {
	f := firstRun{Step: 1, Folders: foldersAt(roots)}
	if len(f.Folders) > 0 && found == nil {
		f.Looking = true
		return f
	}
	if len(f.Folders) == 0 || len(found.Repos) == 0 {
		f.Likely = likelyFolder(cfg)
		return f
	}
	all := sortRepos(found.Repos)
	first := func(readiness string) int {
		return slices.IndexFunc(all, func(r repos.Repo) bool { return r.Readiness == readiness })
	}
	f.Repos, f.Step, f.Next = len(all), 2, all[max(0, first(repos.Draft))] // somebody began with a draft
	if at := first(repos.Ready); at >= 0 {
		f.Step, f.Next = 3, all[at]
		for _, r := range all {
			if r.Readiness == repos.Ready {
				f.Ready++
			}
		}
	}
	return f
}

// Draft says that its set up began, and that nobody confirmed it.
func (f firstRun) Draft() bool { return f.Next.Readiness == repos.Draft }

// likelyFolders are the names that people give to the folder of their code.
var likelyFolders = []string{"code", "projects", "developer", "dev", "work", "workspace", "src", "source", "repos", "repositories", "git"}

// likelyFolder is a folder with such a name, of the ones that can be added. It is only what
// the field begins with: nobody looks in it before a person adds it.
func likelyFolder(cfg *config.Config) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	there, _ := os.ReadDir(home) //nolint:errcheck // the field is empty then
	for _, name := range likelyFolders {
		for _, e := range there {
			if e.IsDir() && strings.EqualFold(e.Name(), name) {
				if _, err := cfg.ValidateRoot(filepath.Join(home, e.Name())); err == nil {
					return "~/" + e.Name()
				}
			}
		}
	}
	return ""
}

// isAbout says that a scan looked in these folders, and in no other one.
func isAbout(res repos.Result, roots []string) bool {
	return slices.EqualFunc(res.Roots, roots, func(r repos.RootInfo, root string) bool { return r.Path == root })
}

// foundIn is the last scan, when it is about these folders, and nil before that. It never
// waits: it asks for a new scan when the last one is old. The caller asked the file system
// for the folders before, because a slow one must not hold the lock.
func (s *Server) foundIn(roots []string) *repos.Result {
	s.repos.mu.Lock()
	defer s.repos.mu.Unlock()
	if !s.repos.scanning && time.Since(s.repos.at) > s.rescanAfter() {
		s.goScan()
	}
	if s.repos.res == nil || !isAbout(*s.repos.res, roots) {
		return nil
	}
	return s.repos.res
}
