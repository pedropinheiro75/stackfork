// Package dashboard serves stackfork's local web page: a read-mostly view
// of every instance (internal/inventory) plus the safe actions from
// design.md D4, behind the D5 security boundary. It runs in the foreground
// for the lifetime of `stackfork dashboard`.
package dashboard

import (
	"cmp"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/pedropinheiro75/stackfork/internal/metrics"
	"html/template"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

//go:embed static
var staticFS embed.FS

//go:embed templates/index.html.tmpl templates/icons.html.tmpl templates/environments.html.tmpl templates/firstrun.html.tmpl templates/branch.html.tmpl templates/ask.html.tmpl templates/processes.html.tmpl templates/start.html.tmpl templates/setup.html.tmpl templates/palette.html.tmpl templates/repository.html.tmpl templates/repositories.html.tmpl templates/settings.html.tmpl templates/disk.html.tmpl
var indexTemplateSrc embed.FS

// indexFuncs are the view helpers that the page needs beyond plain fields.
var indexFuncs = template.FuncMap{
	"icon":            icon,
	"glyph":           glyph,
	"viewChip":        viewChip,
	"serviceChip":     serviceChip,
	"plural":          plural,
	"onMac":           func() bool { return askSystem() == "macOS" },            // the page is on the same machine
	"lines":           func(l []string) string { return strings.Join(l, "\n") }, // a break in the source of a page is dropped
	"runnable":        runnable,
	"warningCommands": warningCommands,
	"domID":           domID,
	"endOf":           endOf,
	"portText":        portText,
	"endpointTitle":   endpointTitle,
	"isWeb":           isWeb,
	"serviceOf":       serviceOf,
	"usedBy":          usedBy,
	"envName":         envName,
	"buttonOf":        buttonOf,
	"retryOf":         retryOf,
	"stamp":           stamp,
	"withCode":        withCode,
	"tilde":           tildePath,
	"ago":             ago,
	"shq":             shq,
	"entryCommand":    entryCommand,
	"worktreeAt":      repos.WorktreeDir,
	"relPath":         relPath,
	"liveSwitch":      liveSwitch,
	"rowIn":           rowIn,
	"repoHref":        repoHref,
	"repoAt":          repoAt,
}

var indexTemplate = parseIndexTemplate()

// parseIndexTemplate parses the page, its icons, the list and the page of a
// branch. The source of the last two has one element per line. The line breaks
// and indents are dropped: a page with many branches carries many of them.
func parseIndexTemplate() *template.Template {
	t := template.New("dashboard").Funcs(indexFuncs)
	for _, name := range []string{"index", "icons", "environments", "firstrun", "branch", "ask", "processes", "start", "setup", "palette", "repository", "repositories", "settings", "disk"} {
		src, err := indexTemplateSrc.ReadFile("templates/" + name + ".html.tmpl")
		if err != nil {
			panic(err)
		}
		text := string(src)
		if name != "index" {
			text = leadingBreaks.ReplaceAllString(text, "")
		}
		template.Must(t.New(name + ".html.tmpl").Parse(text))
	}
	return t.Lookup("index.html.tmpl")
}

var leadingBreaks = regexp.MustCompile(`\n[ \t]*`)

// Server holds everything a request handler needs; every field is set once
// at construction and read-only afterward except the inventory cache.
type Server struct {
	NewStateBase    string
	LegacyStateBase string
	Version         string
	Port            int // this server's own listening port (Host allowlist)
	Token           string

	// ProfileDirs and StartEnv are set by the CLI after New: profile
	// directories for readiness, and the Start button's code path.
	ProfileDirs []string
	StartEnv    StartFunc
	// ResetEnv and ResetPreview back "Reset environment...": the preview is the
	// text of the native confirmation (it names the volumes) and whether the
	// checkout cannot be updated; the CLI supplies both.
	ResetEnv     ResetFunc
	ResetPreview ResetPreviewFunc
	// DerivePlan backs the plan list of a repo with no recorded plan steps: the
	// steps a Start would run, with their sources. The CLI supplies it
	// (cli.DerivePlan); nil shows no list for such a repo.
	DerivePlan DeriveFunc
	// RescanAfter is how old the repo scan may get before a request refreshes
	// it; 0 means 5 seconds. Tests raise it so the clock cannot drop caches.
	RescanAfter time.Duration
	// LiveCleanup backs the cleanup ops of POST /api/live; nil answers 503.
	LiveCleanup *LiveCleanup
	// Live backs the Live switch and the live state on the page; nil hides it.
	Live *LiveOps

	mux          http.Handler
	cache        *inventoryCache
	idleFailures sync.Map // project to idleFailure, local to the watching dashboard
	doing        sync.Map // project to the word for what a yes in the native dialog began
	disk         diskState
	repos        reposState
	configMu     sync.Mutex
	secrets      secretsState

	// actionMu serializes actions per project (design.md D4: "one at a
	// time per instance"); a project already running an action gets 409.
	actionMu   sync.Mutex
	actionsRun map[string]bool

	// logSlots caps concurrent log streams at 10 (task 4.3, design.md
	// Risks: "max 10 concurrent log streams"); a buffered channel used as
	// a counting semaphore.
	logSlots chan struct{}

	// StartSampler runs the metrics sampler until stop closes; nil (the
	// default, and in tests) never starts it.
	StartSampler func(m *metrics.Sampler, stop <-chan struct{})
	sm           *metrics.Sampler
	smOnce       sync.Once
	// ctx is over after Close, and so is what runs in the background. done is its channel.
	ctx     context.Context
	stop    context.CancelFunc
	done    <-chan struct{}
	watch   sync.WaitGroup // the resume/cascade watcher
	retryMu sync.Mutex
	retry   map[string]bool // projects resume skipped only because a run or the lock was busy
}

// maxLogStreams is design.md's documented cap.
const maxLogStreams = 10

// New builds a Server with a fresh per-process token (design.md D5).
func New(newStateBase, legacyStateBase, version string, port int) (*Server, error) {
	token, err := randomToken()
	if err != nil {
		return nil, err
	}
	s := &Server{
		NewStateBase: newStateBase, LegacyStateBase: legacyStateBase,
		Version: version, Port: port, Token: token,
		cache: &inventoryCache{}, actionsRun: map[string]bool{},
		logSlots: make(chan struct{}, maxLogStreams),
	}
	s.ctx, s.stop = context.WithCancel(context.Background())
	s.done = s.ctx.Done()
	s.mux = s.routes()
	return s, nil
}

// Warm fills the inventory cache and the repo scan, so the first page load
// finds them ready. Best effort; callers run it in the background.
func (s *Server) Warm() {
	s.collect() //nolint:errcheck // a failure just leaves the cache cold
	s.currentRepos()
	s.lookAtDisk(0, false)
	s.sampler() // history starts with the dashboard, not with the first Project page view
}

// Close stops what runs in the background: the metrics sampler, and the looks at the disk.
// Safe to call twice.
func (s *Server) Close() { s.stop() }

// Handler returns the full stack: security headers and the Host allowlist
// wrap every route (design.md D5). What a page did changes what the next read
// finds, so that read does not come from the cache.
func (s *Server) Handler() http.Handler {
	return s.withSecurity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mux.ServeHTTP(w, r)
		if r.Method == http.MethodPost && s.tokenValid(r) {
			s.cache.stale() // before the page has the end of the answer
		}
	}))
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /api/instances", s.handleInstances)
	mux.HandleFunc("GET /api/environments", s.handleEnvironments)
	mux.HandleFunc("GET /api/repos", s.handleRepos)
	mux.HandleFunc("GET /api/project", s.handleProject)
	mux.HandleFunc("GET /api/project/resources", s.handleProjectResources)
	mux.HandleFunc("GET /fragments/environments", s.handleEnvironmentsFragment)
	mux.HandleFunc("GET /fragments/environment", s.handleBranchFragment)
	mux.HandleFunc("GET /fragments/ask", s.handleAsk)
	mux.HandleFunc("GET /fragments/start", s.handleStart)
	mux.HandleFunc("GET /fragments/setup", s.handleSetup)
	mux.HandleFunc("GET /fragments/palette", s.handlePalette)
	mux.HandleFunc("GET /fragments/repository", s.handleRepository)
	mux.HandleFunc("GET /fragments/repos", s.handleReposFragment)
	mux.HandleFunc("GET /fragments/settings", s.handleSettingsFragment)
	mux.HandleFunc("GET /fragments/disk", s.handleDiskFragment)
	mux.HandleFunc("POST /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/disk", s.handleDisk)
	mux.HandleFunc("POST /api/run", s.handleRun)
	mux.HandleFunc("POST /api/learn", s.handleLearn)
	mux.HandleFunc("GET /api/logs", s.handleLogs)
	mux.HandleFunc("GET /api/secrets", s.handleSecrets)
	mux.HandleFunc("POST /api/secrets/check", s.handleSecretsCheck)
	mux.HandleFunc("POST /api/secrets/set", s.handleSecretsSet)
	mux.HandleFunc("POST /api/secrets/map", s.handleSecretsMap)
	mux.HandleFunc("POST /api/secrets/unmap", s.handleSecretsUnmap)
	mux.HandleFunc("GET /api/env", s.handleEnvGet)
	mux.HandleFunc("POST /api/env", s.handleEnvPost)
	mux.HandleFunc("GET /api/runs", s.handleRuns)
	mux.HandleFunc("GET /api/runs/log", s.handleRunLog)
	mux.HandleFunc("POST /api/actions", s.handleActions)
	mux.HandleFunc("POST /api/live", s.handleLive)
	mux.HandleFunc("POST /api/copy", s.handleCopy)
	mux.HandleFunc("GET /static/", s.handleStatic)
	return mux
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.StripPrefix("/static/", http.FileServer(http.FS(sub))).ServeHTTP(w, r)
}

func (s *Server) inventoryOptions() inventory.Options {
	return inventory.Options{NewStateBase: s.NewStateBase, LegacyStateBase: s.LegacyStateBase, Version: s.Version}
}

// collect returns the cached inventory (2 s TTL, one collection in flight
// at a time - design.md D2), scoped to this server's state directories.
func (s *Server) collect() (inventory.Inventory, error) {
	return s.decided(s.cache.get(s.inventoryOptions()))
}

func (s *Server) decided(inv inventory.Inventory, err error) (inventory.Inventory, error) {
	inv.Instances = s.decorateCleanup(s.decide(inv, time.Now()))
	return inv, err
}

func (s *Server) handleInstances(w http.ResponseWriter, r *http.Request) {
	inv, err := s.cardInventory()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(inv); err != nil {
		// Headers/body may already be partially written; nothing more to
		// do but note it happened (there is no client left to answer).
		return
	}
}

// cliCommands are the commands in the menu of a branch: `down --volumes`
// always (it never gets a button of its own), plus whatever a warning's own
// text already names (gc for an orphaned/branchless instance,
// --reassign-ports for a busy port) - read back off the warning strings
// rather than re-deriving the same conditions inventory.Collect already
// computed, so the two can't drift apart.
func cliCommands(inst inventory.Instance) []string {
	cmds := []string{fmt.Sprintf("stackfork down --instance %s --volumes", inst.Project)}
	seen := map[string]bool{cmds[0]: true} // a warning repeating `down` adds nothing
	for _, w := range inst.Warnings {
		start := strings.IndexByte(w, '`')
		if start < 0 {
			continue
		}
		end := strings.IndexByte(w[start+1:], '`')
		if end < 0 {
			continue
		}
		cmd := w[start+1 : start+1+end]
		if !seen[cmd] {
			seen[cmd] = true
			cmds = append(cmds, cmd)
		}
	}
	return cmds
}

// projectSlug strips the sf-/idv- instance prefix off a project name: what is
// left is the part that a person recognizes.
func projectSlug(project string) string {
	for _, p := range []string{identity.Prefix + "-", identity.LegacyPrefix + "-"} {
		if strings.HasPrefix(project, p) {
			return project[len(p):]
		}
	}
	return project
}

// appName is the app an instance belongs to: the main checkout folder
// computed by inventory, else the project's display name.
func appName(inst inventory.Instance) string {
	if inst.App != "" {
		return inst.App
	}
	return displayName(inst.Project)
}

// isRunningState reports whether an instance counts as "running" in the
// header's count: any service running counts, one that may run does not.
func isRunningState(state string) bool {
	return state == inventory.StateRunning || state == inventory.StatePartial
}

// mainOf is the path of the repository that an instance belongs to: its main
// checkout, or the folder itself when it is no git checkout.
func mainOf(inst inventory.Instance) string { return cmp.Or(inst.Repo, inst.Root) }

// domID turns free text into the name of an element. Two texts never give the
// same one: anything but a letter, a digit or "-" becomes its code.
func domID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-') {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "_%x_", r)
		}
	}
	return b.String()
}

// hostHint is the "how to run the host app" sentence of a knowledge-only app
// chip; the chip never prints it, only its tooltip and the menu item do.
func hostHint(apps []inventory.AppLink) string {
	for _, a := range apps {
		if a.Source == "knowledge" && a.Hint != "" {
			return a.Hint
		}
	}
	return ""
}

// IndexWait is how long the page waits for a cold inventory before it
// renders in its "loading" state instead (a var so tests can wait longer).
var IndexWait = 250 * time.Millisecond

// --- inventory cache -------------------------------------------------------

// cacheTTL is design.md D2's "cached for 2 s and shared by concurrent
// requests".
const cacheTTL = 2 * time.Second

// inventoryCache is a minimal TTL cache with single-flight collapsing: at
// most one inventory.Collect runs at a time, and every caller within the
// TTL window gets its result, so many dashboard tabs polling at once never
// multiply `docker ps` calls (design.md D2).
type inventoryCache struct {
	mu      sync.Mutex
	last    inventory.Inventory
	lastErr error
	lastAt  time.Time
	readAt  time.Time // when last was read. An action does not clear it (stale)
	pending chan struct{}
	old     bool                // the pending one began before an action ended
	seen    map[string]sighting // by project
}

// stale says that an action changed what is there: the next caller reads again.
func (c *inventoryCache) stale() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastAt, c.old = time.Time{}, c.pending != nil
}

func (c *inventoryCache) sighting(project string) sighting {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen[project]
}

// knownFor is how old the last look can be for a list that follows what a person types. A
// page that shows asks for a new one every three seconds.
const knownFor = 10 * time.Second

// known is the last look, also while the next one is on its way. Without a recent one it
// waits, as get does.
func (c *inventoryCache) known(opts inventory.Options) (inventory.Inventory, error) {
	c.mu.Lock()
	inv, err, at := c.last, c.lastErr, c.readAt
	c.mu.Unlock()
	if err == nil && time.Since(at) < knownFor {
		return inv, nil
	}
	return c.get(opts)
}

func (c *inventoryCache) get(opts inventory.Options) (inventory.Inventory, error) {
	c.mu.Lock()
	for c.pending != nil {
		ch, old := c.pending, c.old
		c.mu.Unlock()
		<-ch
		c.mu.Lock()
		if !old {
			inv, err := c.last, c.lastErr
			c.mu.Unlock()
			return inv, err
		}
	}
	if time.Since(c.lastAt) < cacheTTL {
		inv, err := c.last, c.lastErr
		c.mu.Unlock()
		return inv, err
	}
	ch := make(chan struct{})
	c.pending = ch
	c.mu.Unlock()

	inv, err := inventory.Collect(opts)

	c.mu.Lock()
	c.last, c.lastErr, c.lastAt = inv, err, time.Now()
	c.readAt = c.lastAt
	c.seen = sightings(c.seen, inv, c.lastAt)
	if c.old {
		c.lastAt = time.Time{}
	}
	c.pending, c.old = nil, false
	c.mu.Unlock()
	close(ch)
	return inv, err
}
