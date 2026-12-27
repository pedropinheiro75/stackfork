package dashboard

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dockerdisk"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/prune"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// The question before an action that takes something away: what goes and what stays when
// a branch is reset or removed, what stops together with a service, and what a stop of
// the proxy changes. ask.js shows it. It only reads, and the action does not count on it:
// a reset and a removal ask once more in a window of the system (Confirm), which names
// the volumes by itself. An agent can forge the request of a page, not that click.

// askView is the content of the dialog.
type askView struct {
	Title, Text string
	Lists       []askList
	Warnings    []string
	System      string // whose window asks once more: macOS or Windows
	Command     string // for a terminal, on a system without such a window
	Hint        string
	Do          string // the word on the button
	Danger      bool
	Also        []string // what stops with a service, restarts with the proxy or goes with Free or Preview: the page sends it back
}

type askList struct {
	Title string
	Rows  []askRow
}

// Group says that the lines are environments (askPrune): a repository needs more place than
// "Volume", and there can be many of them.
func (l askList) Group() bool { return len(l.Rows) > 0 && l.Rows[0].Icon == "branch" }
func (v askView) Group() bool { return len(v.Lists) > 0 && v.Lists[0].Group() }

// askRow is one line: what it is, which one, and what happens to it.
type askRow struct {
	Icon       string // of the icon sheet, or
	Tile       string // the kind of a service
	Name, Note string
	What       string // which one, by its name in Docker or on the disk
	Words      bool   // What has no name of a thing: it says which ones, or
	Where      string // where it is, in words
	Lost       bool   // nobody gets it back
}

// askSystem names the system whose window asks before something is deleted (Confirm). It
// is empty where there is none. A var, so tests can be on another one.
var askSystem = func() string {
	return map[string]string{"darwin": "macOS", "windows": "Windows"}[runtime.GOOS]
}

// handleAsk serves GET /fragments/ask?what=reset|reset-main|remove|prune|stop|proxy|free
// [&project=P][&service=S]. 204 says that there is nothing to ask about, so the page acts at
// once.
func (s *Server) handleAsk(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	q := r.URL.Query()
	s.cache.stale() // a service that started a second ago counts
	inv, err := s.collect()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var v *askView
	switch q.Get("what") {
	case "proxy":
		v = askProxy(inv, s.proxyApps())
	case "free":
		v, err = s.askFree(ctx, q.Get("service"))
	case "prune":
		v, err = s.askPrune(ctx, inv, q.Get("service"))
	default:
		at := slices.IndexFunc(inv.Instances, func(i inventory.Instance) bool { return i.Project == q.Get("project") })
		if at < 0 {
			http.Error(w, notInTheList, http.StatusNotFound)
			return
		}
		in := inv.Instances[at]
		var dir string
		var info *state.Manifest
		if dir, _, _, info, err = s.resolveInstance(in.Project); err == nil {
			switch what := q.Get("what"); what {
			case "reset", "reset-main", "remove":
				if inv.Docker.Silent() {
					err = errors.New("Docker does not answer. Start Docker, then try again.")
				} else if runs.Busy(dir) || s.ActionLocked(in.Project) {
					err = errors.New(runInProgress)
				} else if what == "remove" {
					v, err = askRemove(ctx, in, dir, info)
				} else {
					v, err = s.askReset(ctx, in, info, what == "reset-main")
				}
			case "stop":
				v = askStop(in, dir, q.Get("service"))
			default:
				http.Error(w, "what must be reset, reset-main, remove, prune, stop, proxy or free", http.StatusBadRequest)
				return
			}
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "ask", v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}

func (s *Server) askReset(ctx context.Context, in inventory.Instance, info *state.Manifest, fromMain bool) (*askView, error) {
	if s.ResetPreview == nil {
		return nil, errors.New("reset is not available in this build")
	}
	p, err := s.previewReset(ctx, in.Root, in.Project, fromMain, false)
	if err != nil {
		return nil, err
	}
	where := "the worktree"
	if in.IsMain {
		where = "the main checkout"
	}
	v := askView{Title: "Reset " + in.Branch + "?", Do: "Reset", Command: "stackfork --root " + shq(in.Root) + " reset",
		Text: "The environment of " + appName(in) + " starts again from zero, with the code in " + where + "."}
	if fromMain {
		v = askView{Title: "Reset " + in.Branch + " from main?", Do: "Reset from main", Command: v.Command + " --from-main",
			Text: "It starts again from zero, and it is prepared the way the main checkout is."}
	}
	v = deleting(in, v)
	gone := append(volumeRows(in, p.Volumes), madeOf(in, "built again")...)
	code := askRow{Icon: "folder", Name: "Code", What: in.RelRoot, Note: "not touched"}
	if wt := s.lastScan(in.Root); wt != nil && wt.Behind > 0 {
		behind := plural(wt.Behind, "commit") + " behind"
		if wt.Dirty || wt.Ahead > 0 {
			v.Warnings = append(v.Warnings, "The branch is "+behind+" and has local work, so the reset uses the code as it is now.")
		} else {
			code.Note = "updated first, " + behind
		}
	}
	stays := []askRow{code}
	if fromMain {
		var files []string
		for _, f := range strings.Fields(p.Recipe) {
			if !strings.HasPrefix(f, "-") {
				files = append(files, f)
			}
		}
		gone = append(gone, askRow{Icon: "wrench", Name: "Setup", What: strings.Join(files, ", "), Note: "replaced by the one of main", Lost: true})
		if len(p.Aside) > 0 {
			stays = append(stays, askRow{Icon: "aside", Name: "Local files", What: strings.Join(p.Aside, ", "), Note: "moved to .stackfork-aside"})
		}
	}
	if p.Gap != "" {
		v.Warnings = append(v.Warnings, p.Gap)
	}
	v.Lists = []askList{{"Goes away", gone}, {"Stays", append(append(stays, overrideRows(in, "kept")...), secretRows(info.ResolvedSecrets(), "kept")...)}}
	return &v, nil
}

func askRemove(ctx context.Context, in inventory.Instance, dir string, info *state.Manifest) (*askView, error) {
	volumes, err := lifecycle.ProjectVolumes(ctx, in.Project, dir)
	if err != nil {
		return nil, err
	}
	v := deleting(in, askView{Title: "Remove " + in.Branch + " and its data?", Do: "Remove", Command: removeCommand(in.Project),
		Text: "The environment of " + appName(in) + " leaves the list."})
	data := volumeRows(in, volumes)
	gone := append(data, madeOf(in, "")...)
	var built []string
	for _, image := range lifecycle.BuiltImages(dir, in.Project) {
		built = append(built, strings.TrimSuffix(strings.TrimPrefix(image, in.Project+"-"), ":dev"))
	}
	if len(built) > 0 {
		gone = append(gone, askRow{Icon: "layers", Name: "Images", What: strings.Join(built, ", "), Note: "removed"})
	}
	gone = append(gone, overrideRows(in, "removed")...)
	if list, _ := runs.List(dir); len(list) > 0 { //nolint:errcheck // a folder without runs
		gone = append(gone, askRow{Icon: "history", Name: "Runs", What: plural(len(list), "run") + " with the logs", Note: "removed"})
	}
	v.Lists = []askList{{"Goes away", gone}}
	if _, err := os.Stat(in.Root); err != nil { // nothing can prepare it again, so its references go too
		v.Text += " Its folder is gone already."
		v.Lists[0].Rows = append(gone, secretRows(info.ResolvedSecrets(), "removed")...)
		return &v, nil
	}
	switch {
	case len(data) == 0:
		v.Text += " A later start prepares it again."
	case data[0].Name == "Database":
		v.Text += " A later start prepares it again, with an empty database."
	default:
		v.Text += " A later start prepares it again, with empty volumes."
	}
	v.Lists = append(v.Lists, askList{"Stays", append([]askRow{{Icon: "folder", Name: "Code", What: in.RelRoot, Note: "not touched"},
		{Icon: "branch", Name: "Branch", What: in.Branch, Note: "not touched"}}, secretRows(info.ResolvedSecrets(), "kept")...)})
	return &v, nil
}

// deleting adds what the questions about a deletion have in common. Where no window of
// the system can ask, the command for a terminal takes the place of the button.
func deleting(in inventory.Instance, v askView) askView {
	v.Danger, v.System = true, askSystem()
	if v.System != "" {
		v.Command = ""
	}
	if in.View.Live {
		v.Hint = "To keep the data, use Stop."
	}
	return v
}

var databaseKinds = []string{"postgres", "mysql", "mariadb", "mongo", "neo4j"}

// volumeRows has the databases first: they are what a person misses.
func volumeRows(in inventory.Instance, volumes []string) []askRow {
	var data, other []askRow
	for _, name := range volumes {
		ofDatabase := slices.ContainsFunc(in.Services, func(s inventory.Service) bool {
			return slices.Contains(databaseKinds, s.Logo()) && (strings.HasPrefix(name, s.Name+lifecycle.Nameless) ||
				slices.ContainsFunc(s.Volumes, func(m inventory.VolumeMount) bool { return in.Project+"_"+m.Name == name }))
		})
		if ofDatabase {
			data = append(data, askRow{Icon: "database", Name: "Database", What: name, Note: "its data is lost", Lost: true})
		} else {
			other = append(other, askRow{Icon: "database", Name: "Volume", What: name, Note: "its data is lost", Lost: true})
		}
	}
	return append(data, other...)
}

// madeOf are the containers and the local apps of a branch. again is what happens to the
// containers of a reset, "" when they only go. The plan starts its own local apps again,
// and nobody starts the ones that a person began by hand.
func madeOf(in inventory.Instance, again string) []askRow {
	var made, local, planned []string
	for _, s := range in.Services {
		switch {
		case s.Host != nil && s.Planned && again != "":
			planned = append(planned, envName(s))
		case s.Host != nil:
			local = append(local, envName(s))
		case s.State != inventory.StateNotStarted && s.State != inventory.ServiceOptional:
			made = append(made, s.Name)
		}
	}
	var rows []askRow
	if len(made) > 0 {
		rows = append(rows, askRow{Icon: "box", Name: "Containers", What: strings.Join(made, ", "), Note: cmp.Or(again, "removed")})
	}
	if len(planned) > 0 {
		rows = append(rows, askRow{Icon: "laptop", Name: "Local apps", What: strings.Join(planned, ", "), Note: "start again"})
	}
	if len(local) > 0 {
		rows = append(rows, askRow{Icon: "laptop", Name: "Local apps", What: strings.Join(local, ", "), Note: "stop"})
	}
	return rows
}

func overrideRows(in inventory.Instance, note string) []askRow {
	if in.EnvOverrides == 0 {
		return nil
	}
	return []askRow{{Icon: "variables", Name: "Variables", What: plural(in.EnvOverrides, "override"), Note: note}}
}

// secretRows has the names of the secrets, and never a reference or a value.
func secretRows(references map[string]string, note string) []askRow {
	names := slices.Sorted(maps.Keys(references))
	if len(names) == 0 {
		return nil
	}
	return []askRow{{Icon: "key", Name: "Secrets", What: strings.Join(names, ", "), Note: note}}
}

// lastScan is what the last scan of the repositories knows of a checkout. It starts no
// scan: a question must not wait for one.
func (s *Server) lastScan(root string) *repos.Worktree {
	s.repos.mu.Lock()
	defer s.repos.mu.Unlock()
	if s.repos.res == nil {
		return nil
	}
	for _, r := range s.repos.res.Repos {
		for _, wt := range r.Worktrees {
			if wt.Path == root {
				return &wt
			}
		}
	}
	return nil
}

// stopsWith names what runs and stops together with a service, because the plan of the
// branch has stop_cascade.
func stopsWith(in inventory.Instance, dir, service string) []string {
	services, apps := lifecycle.CascadeFor(in.Root, dir, []string{service})
	if strings.HasPrefix(service, "host:") {
		services = nil // a local app takes only local apps along (lifecycle.StopHostCascadeLocked)
	}
	for _, a := range apps {
		services = append(services, "host:"+a)
	}
	names := []string{}
	for _, s := range in.Services {
		if s.Name != service && slices.Contains(services, s.Name) && (s.State == inventory.StateRunning || s.State == "starting") {
			names = append(names, s.Name)
		}
	}
	return names
}

// askFree is the question before space is freed (freeSpace), when volumes go with it: their
// data is lost. Docker makes the build cache and the images again, so nobody asks about those.
// The volumes are the ones of now. The sizes are from the last count, and one that nobody
// knows is left out.
func (s *Server) askFree(ctx context.Context, kind string) (*askView, error) {
	if kind != "" && kind != dockerdisk.Volumes {
		return nil, nil
	}
	volumes, err := dockerdisk.Unused(ctx)
	if err != nil || len(volumes) == 0 {
		return nil, err
	}
	c := s.disk.known().contents // nil when nobody counted yet
	data, sized := c.SizeOf(volumes)
	size := func(n int64, known bool) string {
		if !known {
			return ""
		}
		return ", " + spaceText(n)
	}
	what := plural(len(volumes), "volume")
	v := askView{Title: "Remove " + what + " without a name?", Do: "Remove " + what, Danger: true, Also: volumes,
		Text: "No container uses them. Docker named them itself, so nobody can tell what was in them."}
	row := func(icon, name, which, note string) askRow {
		return askRow{Icon: icon, Name: name, What: which, Words: true, Note: note}
	}
	lost := row("database", "Volumes", fmt.Sprintf("%d without a name", len(volumes))+size(data, sized), "data is lost")
	lost.Lost = true
	gone, stays := []askRow{lost}, []askRow{row("database", "Volumes", "every one with a name, and so your databases", "not touched")}
	if kind == "" {
		v.Do = "Free space"
		var cache, images dockerdisk.Kind
		if c != nil {
			cache, images = c.Cache, c.Loose
		}
		if sum := cache.Can + images.Can + data; sum > 0 && sized && !cache.Least && !images.Least {
			v.Do = "Free " + spaceText(sum)
		}
		v.Title, v.Text = v.Do+"?", "Docker makes the cache and the images again when it needs them. It cannot do that with the volumes."
		if c == nil || cache.Idle > 0 {
			gone = append(gone, row("box", "Build cache", "of old builds"+size(cache.Can, c != nil && !cache.Least), "made again"))
		}
		if c == nil || images.Idle > 0 {
			gone = append(gone, row("layers", "Images", "without a tag"+size(images.Can, c != nil && !images.Least), "made again"))
		}
		stays = append(stays, row("layers", "Images", "every one with a tag", "not touched"), row("box", "Containers", "all of them, also the stopped ones", "not touched"))
	}
	v.Lists = []askList{{"Goes away", gone}, {"Stays", stays}}
	return &v, nil
}

// pruneScopes are the groups of environments that Disk removes, as `stackfork prune` has them.
var pruneScopes = map[string]prune.Scopes{"stopped": {Stopped: true}, "orphaned": {Orphaned: true}, "all": {All: true}}

// inScope selects a group as `stackfork prune` does.
func (s *Server) inScope(inv inventory.Inventory, scope string) ([]prune.Candidate, error) {
	of, ok := pruneScopes[scope]
	if !ok {
		return nil, errors.New("service must be stopped, orphaned or all")
	}
	if inv.Docker.Silent() {
		return nil, errors.New("Docker does not answer. Start Docker, then try again.") //nolint:staticcheck // a sentence for the page
	}
	return prune.Select(prune.Known(inv, s.NewStateBase, s.LegacyStateBase), of, 0, time.Time{}), nil
}

// ofScope are the environments of a group, by repository and branch. busy are the ones of
// it that a run, a command (a copy of a database) or another action has now: they stay.
func (s *Server) ofScope(inv inventory.Inventory, scope string) (list, busy []inventory.Instance, err error) {
	group, err := s.inScope(inv, scope)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range group {
		in := inv.Instances[slices.IndexFunc(inv.Instances, func(i inventory.Instance) bool { return i.Project == c.Project })]
		if runs.Busy(c.StateDir) || state.Held(filepath.Join(c.StateDir, ".lock")) || s.ActionLocked(in.Project) {
			busy = append(busy, in)
		} else {
			list = append(list, in)
		}
	}
	byName := func(a, b inventory.Instance) int {
		return cmp.Or(cmp.Compare(appName(a), appName(b)), cmp.Compare(a.Branch, b.Branch))
	}
	slices.SortStableFunc(list, byName)
	slices.SortStableFunc(busy, byName)
	return list, busy, nil
}

// askPrune is the question before a group of environments goes: each of them, with the data
// that is lost. The volumes are the ones of now. A size is from the last count, and one that
// nobody knows is left out. The proxy stays, also when all of them go: the next one needs it.
func (s *Server) askPrune(ctx context.Context, inv inventory.Inventory, scope string) (*askView, error) {
	list, busy, err := s.ofScope(inv, scope)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		if len(busy) > 0 {
			return nil, errors.New(runInProgress)
		}
		return nil, errors.New("There is nothing to remove any more.") //nolint:staticcheck // a sentence for the page
	}
	volumes, err := s.volumesOf(ctx, list)
	if err != nil {
		return nil, err
	}
	v := groupWords(scope, list, busy, slices.ContainsFunc(list, func(in inventory.Instance) bool { return len(volumes[in.Project]) > 0 }))
	c := s.disk.known().contents // nil when nobody counted yet
	var gone []askRow
	frees, sized := int64(0), c != nil
	kept, lost := map[string]string{}, map[string]string{} // the references of secrets
	for _, in := range list {
		dir, root, _, info, err := s.resolveInstance(in.Project)
		if err != nil {
			return nil, err
		}
		row := askRow{Icon: "branch", Name: appName(in), What: in.Branch, Note: "no volumes"}
		if its := volumes[in.Project]; len(its) > 0 {
			row.Note, row.Lost = plural(len(its), "volume"), true
			var names []string
			for _, one := range its {
				names = append(names, one.Name)
			}
			size, known := c.SizeOf(names)
			if known {
				row.Note += ", " + spaceText(size)
			}
			frees, sized = frees+size, sized && known
		}
		if c != nil {
			for _, ref := range lifecycle.BuiltImages(dir, in.Project) {
				n := c.ImageSize[ref] // 0 for one that nobody built yet
				frees, sized = frees+max(n, 0), sized && n >= 0
			}
		}
		to := kept
		if _, err := os.Stat(root); err != nil { // nothing can prepare it again, so its references go too
			to = lost
		}
		maps.Copy(to, info.ResolvedSecrets())
		gone, v.Also = append(gone, row), append(v.Also, shown(in.Project, volumes[in.Project]))
	}
	if sized && frees > 0 {
		v.Hint = "Frees about " + spaceText(frees)
	}
	stays := append([]askRow{{Icon: "folder", Name: "Code", What: "every folder and branch", Words: true, Note: "not touched"}}, secretRows(kept, "kept")...)
	if scope == "all" && inv.Proxy.Running {
		stays = append(stays, askRow{Icon: "link", Name: "Proxy", What: "for the next environment", Words: true, Note: "keeps running"})
	}
	v.Lists = []askList{{"Goes away", append(gone, secretRows(lost, "removed")...)}, {"Stays", stays}}
	return &v, nil
}

// volumesOf are the volumes of some environments, by project.
func (s *Server) volumesOf(ctx context.Context, list []inventory.Instance) (map[string][]lifecycle.Volume, error) {
	dirs := map[string]string{}
	for _, in := range list {
		dir, _, _, _, err := s.resolveInstance(in.Project)
		if err != nil {
			return nil, err
		}
		dirs[in.Project] = dir
	}
	return lifecycle.AllVolumes(ctx, dirs)
}

// shown is an environment of the question with its volumes. The page sends it back, and one
// that has other volumes by then is not the one that a person saw.
func shown(project string, volumes []lifecycle.Volume) string {
	for _, v := range volumes {
		project += "/" + v.Name
	}
	return project
}

// groupWords is what the question says about a group as a whole. data says that one of them
// has volumes.
func groupWords(scope string, list, busy []inventory.Instance, data bool) askView {
	one := func(single, many string) string {
		if len(list) == 1 {
			return single
		}
		return many
	}
	what, its := plural(len(list), "environment"), ""
	v := askView{Danger: true, System: askSystem(), Do: one("Remove", "Remove "+what)}
	if v.System == "" {
		v.Command = "stackfork prune --" + scope
	}
	if scope == "stopped" {
		what = plural(len(list), "stopped environment")
	} else if scope == "all" && len(busy) == 0 {
		what = one(what, "all "+what)
	}
	if data {
		its = one(" and its data", " and their data")
	}
	v.Title, v.Text = "Remove "+what+its+"?", one("It goes", "Each one goes")+" with its containers, volumes, images, variables and runs."
	var running, orphans int
	for _, in := range list {
		if in.Runs || in.AppRuns {
			running++
		}
		if in.State == inventory.StateMissingCheckout || in.State == inventory.StateMissingBranch {
			orphans++
		}
	}
	switch orphans {
	case 0:
		v.Text += " A later start prepares it again, with empty volumes."
	case len(list):
		v.Text += " Its branch or checkout is gone, so nothing can start it again."
	default:
		v.Text += " A later start prepares it again, with empty volumes, unless its branch or checkout is gone."
	}
	switch running {
	case 0:
	case 1:
		v.Warnings = append(v.Warnings, one("It runs now, and stops first.", "One of them runs now, and stops first."))
	default:
		v.Warnings = append(v.Warnings, fmt.Sprintf("%d of them run now, and stop first.", running))
	}
	var names []string
	for _, in := range busy {
		names = append(names, longName(in))
	}
	switch len(busy) {
	case 0:
	case 1:
		v.Warnings = append(v.Warnings, names[0]+" is busy now, so it stays.")
	default:
		v.Warnings = append(v.Warnings, strings.Join(names, ", ")+" are busy now, so they stay.")
	}
	return v
}

// longName names an environment in a sentence: "acme-web / fix/login".
func longName(in inventory.Instance) string { return appName(in) + " / " + in.Branch }

// askStop has what stops together with a service. Nil says that the service stops alone.
func askStop(in inventory.Instance, dir, service string) *askView {
	also := stopsWith(in, dir, service)
	if len(also) == 0 {
		return nil
	}
	var rows []askRow
	for _, s := range in.Services {
		row := askRow{Tile: cmp.Or(s.Logo(), "unknown"), Name: envName(s), Where: "in Docker"}
		if strings.HasPrefix(s.Name, "host:") {
			row.Where = "on this machine"
		}
		switch {
		case s.Name == service:
			if len(s.Volumes) > 0 {
				row.Note = "its data stays"
			}
			rows = append([]askRow{row}, rows...)
		case slices.Contains(also, s.Name):
			row.Note = "needs " + strings.TrimPrefix(service, "host:")
			rows = append(rows, row)
		}
	}
	v := askView{Title: "Stop " + rows[0].Name + " and what needs it?", Also: also, Text: "The plan of " + appName(in) + " stops the services that need another one together with it.",
		Lists: []askList{{"Stops", rows}}, Do: fmt.Sprintf("Stop all %d", len(rows)), Hint: fmt.Sprintf("Start brings all %d back.", len(rows))}
	switch len(rows) {
	case 2:
		v.Do, v.Hint = "Stop both", "Start brings both back."
	case 3:
		v.Do, v.Hint = "Stop all three", "Start brings the three back."
	}
	return &v
}

// proxyApps are the local apps that a stop of the proxy restarts now, by project. It leaves
// a branch alone while an action or a run of it is in progress.
func (s *Server) proxyApps() map[string][]string {
	apps := lifecycle.ProxyApps(s.NewStateBase, s.LegacyStateBase)
	maps.DeleteFunc(apps, func(project string, _ []string) bool { return s.ActionLocked(project) })
	return apps
}

// proxyNames is the same as a list: "PROJECT/web".
func proxyNames(apps map[string][]string) []string {
	names := []string{}
	for _, project := range slices.Sorted(maps.Keys(apps)) {
		for _, app := range apps[project] {
			names = append(names, project+"/"+app)
		}
	}
	return names
}

// askProxy has what notices that the proxy stops: the local apps that restart, by project,
// and the branches that sleep. Nil says that nothing does.
func askProxy(inv inventory.Inventory, apps map[string][]string) *askView {
	var restart, asleep []askRow
	for _, in := range inv.Instances {
		for _, name := range apps[in.Project] {
			restart = append(restart, askRow{Tile: "host", Name: name, Where: appName(in) + " / " + in.Branch, Note: "restarts"})
		}
		if in.View.State == inventory.ViewSleeping {
			asleep = append(asleep, askRow{Icon: "moon", Name: in.Branch, Where: appName(in), Note: "start it by hand"})
		}
	}
	if len(restart)+len(asleep) == 0 {
		return nil
	}
	v := askView{Title: "Stop the proxy?", Text: "Addresses that end in .localhost do not open until it is back. Ports still work.", Do: "Stop proxy", Also: proxyNames(apps)}
	if len(restart) > 0 {
		v.Lists = append(v.Lists, askList{"Restarts now, because the address changes", restart})
	}
	if len(asleep) > 0 {
		v.Lists = append(v.Lists, askList{"Does not wake from its address", asleep})
	}
	return &v
}
