package lifecycle

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// TriggerProxy is the run trigger of the restarts a proxy start or stop causes.
const TriggerProxy = "proxy"

// proxyTarget is a running host app whose command has a URL placeholder that
// the proxy changes.
type proxyTarget struct {
	Name string
	Step *knowledge.Step // the plan's host step; nil for a recorded app outside the plan
}

// proxyTargets selects the running host apps of an instance whose expanded
// command changes when the proxy starts or stops (knowledge.UsesProxyURL).
// running says whether a recorded process is alive.
func proxyTargets(m *state.Manifest, k *knowledge.Knowledge, plan knowledge.Plan, mode string, running func(state.HostProc) bool) []proxyTarget {
	entry := knowledge.ProxyEntryApp(k, m)
	if entry == "" {
		return nil
	}
	run, _ := plan.ForMode(mode)
	planned := map[string]*knowledge.Step{}
	for i, s := range run {
		if s.Kind == knowledge.KindHost {
			planned[s.Name] = &run[i]
		}
	}
	recorded := knowledge.HostApps(m)
	var out []proxyTarget
	for name, proc := range m.HostProcs {
		if !running(proc) {
			continue
		}
		var argv []string
		if s := planned[name]; s != nil {
			argv, _ = knowledge.SplitArgv(s.Cmd)
		} else {
			argv = recorded[name].Argv
		}
		if knowledge.UsesProxyURL(argv, name, entry) {
			out = append(out, proxyTarget{Name: name, Step: planned[name]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// RestartHostAppsForProxy runs after the proxy started or stopped (what is
// "proxy up" or "proxy down"). It restarts, in every instance, the running
// host apps whose URL placeholders now expand differently, so their env
// matches the URL the person opens. Per instance it takes lockProject (nil:
// none) and a run (trigger "proxy"); an instance with a run in progress or
// a project another action holds is skipped, and so is one whose plan is not
// trusted here, which gets a warning on its card instead. So does an app that
// named (nil: every app is) says no to: it can start after a person agreed to
// the restarts. The returned error joins what failed; the proxy change itself
// already happened.
func RestartHostAppsForProxy(out io.Writer, what, newBase, legacyBase string, lockProject func(project string) (unlock func(), ok bool), named func(project, app string) bool) error {
	var errs []string
	eachWithProxyApps(newBase, legacyBase, func(m *state.Manifest, instanceDir string, plan knowledge.Plan, mode string, targets []proxyTarget) {
		if err := restartForProxy(out, what, m, instanceDir, plan, mode, targets, newBase, legacyBase, lockProject, named); err != nil {
			errs = append(errs, m.Project+": "+err.Error())
		}
	})
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// ProxyApps are the local apps that RestartHostAppsForProxy would restart now, by
// project. One whose plan is not trusted here keeps running as it is, and so do the ones
// of a branch with a run in progress.
func ProxyApps(newBase, legacyBase string) map[string][]string {
	out := map[string][]string{}
	eachWithProxyApps(newBase, legacyBase, func(m *state.Manifest, instanceDir string, plan knowledge.Plan, mode string, targets []proxyTarget) {
		if runs.Busy(instanceDir) {
			return
		}
		trusted, _ := TrustedHere(newBase, identity.MainRepoOf(m.Root), plan, mode)
		for _, t := range targets {
			if t.Step == nil || trusted {
				out[m.Project] = append(out[m.Project], t.Name)
			}
		}
	})
	return out
}

// eachWithProxyApps calls do for every instance with a running local app that the
// proxy matters to.
func eachWithProxyApps(newBase, legacyBase string, do func(m *state.Manifest, instanceDir string, plan knowledge.Plan, mode string, targets []proxyTarget)) {
	for _, b := range []struct{ base, prefix string }{{newBase, identity.Prefix}, {legacyBase, identity.LegacyPrefix}} {
		paths, _ := state.Manifests(b.base, b.prefix)
		for _, p := range paths {
			m, err := state.ReadManifest(p)
			if err != nil || m == nil || m.Root == "" || len(m.HostProcs) == 0 {
				continue
			}
			if _, err := os.Stat(m.Root); err != nil {
				continue
			}
			main := identity.MainRepoOf(m.Root)
			k, _ := knowledge.LoadForCheckout(m.Root)
			plan, mode := LoadPlan(m.Root, main), PlanMode(m.Root, main)
			if targets := proxyTargets(m, k, plan, mode, state.HostIdentity); len(targets) > 0 {
				do(m, filepath.Dir(p), plan, mode, targets)
			}
		}
	}
}

func restartForProxy(out io.Writer, what string, m *state.Manifest, instanceDir string, plan knowledge.Plan, mode string, targets []proxyTarget, newBase, legacyBase string, lockProject func(string) (func(), bool), named func(project, app string) bool) error {
	root, main := m.Root, identity.MainRepoOf(m.Root)
	if lockProject != nil {
		unlock, ok := lockProject(m.Project)
		if !ok {
			fmt.Fprintf(out, "%s: an action is running; host apps keep their old URL until restarted\n", m.Project)
			return nil
		}
		defer unlock()
	}
	rec, err := runs.Begin(instanceDir, runs.Meta{Command: what, Trigger: TriggerProxy, Mode: mode, Project: m.Project, Branch: m.Branch, Out: out, NoWait: true})
	if err != nil {
		fmt.Fprintf(out, "%s: %s; host apps keep their old URL until restarted\n", m.Project, err)
		return nil
	}
	trusted, _ := TrustedHere(newBase, main, plan, mode)
	base := []string{"--root", root, "--state-dir", newBase, "--legacy-state-dir", legacyBase}
	var errs []error
	var stale []string
	for _, t := range targets {
		id := "host-" + t.Name
		if t.Step != nil {
			id = t.Step.ID
		}
		step := rec.Step(id, knowledge.KindHost, "restart host app "+t.Name)
		if t.Step != nil && !trusted {
			step.Skip("the plan is not trusted here; run: stackfork plan --trust")
			stale = append(stale, t.Name)
			continue
		}
		if named != nil && !named(m.Project, t.Name) {
			step.Skip("the question before the proxy change did not name it; restart it to apply the new URL")
			stale = append(stale, t.Name)
			continue
		}
		w := step.Start()
		if t.Step != nil {
			err = restartPlanStep(w, base, root, instanceDir, *t.Step)
		} else {
			err = HostRestart(w, root, instanceDir, t.Name, newBase, legacyBase)
		}
		step.End(err, 0)
		if err != nil {
			errs = append(errs, fmt.Errorf("host app %s: %w", t.Name, err))
		}
	}
	state.SetProxyStale(instanceDir, stale, m.HostProcs)
	err = errors.Join(errs...)
	rec.Finish(err)
	return err
}

// restartPlanStep stops the running app (not as a person's stop) and starts
// the plan's step again, which expands its placeholders anew.
func restartPlanStep(w io.Writer, base []string, root, instanceDir string, s knowledge.Step) error {
	lock, err := state.AcquireLock(filepath.Join(instanceDir, ".lock"))
	if err != nil {
		return err
	}
	err = StopHost(w, instanceDir, s.Name, HostStopTimeout(), false)
	lock.Release()
	if err != nil {
		return err
	}
	return HostStart(w, w, base, root, instanceDir, s)
}
