// open.go implements `stackfork open [NAME] [--instance NAME] [--print]`:
// the instance's app URL (the portless one when the proxy routes it), or the
// URL of a named link or service, opened in the browser or just printed.
package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
)

// Both open and env need a live service. An unreadable manifest has no
// root and is independent of whether Docker answered the inventory query.
func notRunningError(inst *inventory.Instance, docker inventory.DockerStatus) error {
	switch {
	case docker.Silent() && inst.State == inventory.StateUnknown && inst.Root != "":
		return errors.New("instance state is unknown: Docker does not answer. Check the Docker connection and try again")
	case docker.Silent():
		return fmt.Errorf("instance is %s, not running, and Docker does not answer. Start Docker, then run `stackfork up`", inst.State)
	}
	return fmt.Errorf("instance is %s, not running; run `stackfork up` first", inst.State)
}

func cmdOpen(stdout io.Writer, subArgs []string, project, newStateBase, legacyStateBase string) error {
	fs := newFlagSet(stdout, "open")
	printFlag := fs.Bool("print", false, "")
	// SERVICE may come before or after --print.
	var service string
	args := subArgs
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		service, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return parseFailureErr(fs, err)
	}
	if service == "" && fs.NArg() > 0 {
		service = fs.Arg(0)
	}

	inv, err := inventory.Collect(inventory.Options{NewStateBase: newStateBase, LegacyStateBase: legacyStateBase, Version: Version})
	if err != nil {
		return err
	}
	var inst *inventory.Instance
	for i := range inv.Instances {
		if inv.Instances[i].Project == project {
			inst = &inv.Instances[i]
		}
	}
	if inst == nil {
		return errors.New("No prepared stack for this checkout/branch. Run prepare first.")
	}
	if inst.WakeURL != "" && service == "" {
		fmt.Fprintln(stdout, inst.WakeURL)
		if !*printFlag {
			openBrowser(inst.WakeURL)
		}
		return nil
	}
	if service == "" && inst.IdlePending && (inst.State == inventory.StatePartial || inst.State == inventory.StateRunning) {
		// A direct port bypasses the gateway that can finish recovery.
		return errors.New("sleep or wake is pending and the wake URL is unavailable. Check the dashboard and proxy or run `stackfork up` to start manually.")
	}
	url := ""
	if inst.State == inventory.StateUnknown {
		url = localURL(inst, service)
	}
	if inst.State != inventory.StateRunning && inst.State != inventory.StatePartial && url == "" {
		return notRunningError(inst, inv.Docker)
	}

	if service != "" && url == "" {
		// An app or link name wins over a service of the same name (D11).
		for _, app := range inst.Apps {
			if (app.Source == "entry" || app.Source == "link" || app.Label == "App") && strings.EqualFold(app.Label, service) {
				if app.URL == "" {
					return fmt.Errorf("%s has no URL yet%s", app.Label, openWhy(app))
				}
				url = app.URL
				break
			}
		}
	}
	if service == "" && url == "" {
		k, _ := knowledge.LoadForCheckout(inst.Root)
		app, err := inventory.OpenApp(inst.Apps, k != nil && k.Entry != nil && k.Entry.None, false)
		if err != nil {
			return fmt.Errorf("%w; see `stackfork urls`", err)
		}
		url = app.URL
	}
	for _, app := range inst.Apps {
		if url == "" && app.URL != "" && app.Service == service {
			url = app.URL
		}
	}
	if url == "" {
		if service != "" {
			return fmt.Errorf("service %q has no HTTP URL", service)
		}
		return errors.New("this instance has no app URL; see `stackfork urls`")
	}

	fmt.Fprintln(stdout, url)
	if !*printFlag {
		openBrowser(url)
	}
	return nil
}

// localURL is what can be opened while Docker does not answer: the branch's
// app, or the one called name, when it runs outside a container. "" when
// nothing shows that it runs.
func localURL(inst *inventory.Instance, name string) string {
	if name == "" {
		if a := inst.View.Action(inventory.ActOpen); a != nil {
			return a.URL
		}
		return ""
	}
	for _, app := range inst.Apps {
		if app.Running && (app.Service == name || strings.EqualFold(app.Label, name)) {
			return app.URL
		}
	}
	return ""
}

// openWhy names why a chip has no URL.
func openWhy(a inventory.AppLink) string {
	switch {
	case a.Warning != "":
		return ": " + a.Warning
	case a.Hint != "":
		return ": " + a.Hint
	}
	return ""
}
