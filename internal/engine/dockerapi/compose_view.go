package dockerapi

import (
	"encoding/json"
	"net/http"
)

// viewable admits a read-only request while the job can still go on. After
// the job ends, a new client must not find a container or an empty project.
func (c *ComposeJob) viewable(w http.ResponseWriter, r *http.Request) bool {
	if !plain(w, r) {
		return false
	}
	if c.job.ctx.Err() != nil {
		conflict(w)
		return false
	}
	return true
}

func plain(w http.ResponseWriter, r *http.Request) bool {
	if !bodyless(r) || !only(r, "Upgrade") {
		reject(w, http.StatusBadRequest, "unsupported request framing")
		return false
	}
	return true
}

func show(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// image answers with the owner's digest. The client copies it into its create
// request. Nothing here shows that such an image exists.
func (c *ComposeJob) image(w http.ResponseWriter, r *http.Request) {
	if c.viewable(w, r) {
		show(w, struct {
			ID           string `json:"Id"`
			OS           string `json:"Os"`
			Architecture string
		}{c.project.Image, "linux", "arm64"})
	}
}

// info has no label of Docker Desktop, so the client doesn't look for its
// socket. Compose asks only in a terminal, and gives up without an answer.
func (c *ComposeJob) info(w http.ResponseWriter, r *http.Request) {
	if c.viewable(w, r) {
		show(w, struct{ ServerVersion, OSType, Architecture string }{"0.0.0-experimental", "linux", "aarch64"})
	}
}

func (c *ComposeJob) networks(w http.ResponseWriter, r *http.Request) {
	if c.viewable(w, r) {
		show(w, []struct{}{})
	}
}

func (c *ComposeJob) volumes(w http.ResponseWriter, r *http.Request) {
	if c.viewable(w, r) {
		show(w, struct{ Volumes []struct{} }{[]struct{}{}})
	}
}

// state is the container's state for the client. It is empty before create.
func (c *ComposeJob) state() (status string, end *final) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.final != nil {
		return "exited", c.final
	}
	stage := c.stage()
	if stage == jobIdle {
		return "", nil
	}
	select {
	case <-c.Done():
		return "exited", nil
	default:
	}
	if stage == jobStarted {
		return "running", nil
	}
	return "created", nil
}

func (c *ComposeJob) stage() jobStage {
	c.job.mu.Lock()
	defer c.job.mu.Unlock()
	return c.job.stage
}

// labels are the fewest that the client needs. The checkout path isn't one.
func (c *ComposeJob) labels() map[string]string {
	return map[string]string{projectLabel: c.project.Name, serviceLabel: composeService,
		numberLabel: "1", oneoffLabel: "False", hashLabel: composeHash}
}

func (c *ComposeJob) list(w http.ResponseWriter, r *http.Request) {
	if c.viewable(w, r) {
		c.rows(w)
	}
}

// monitor also lists the container of a job that is ending, because the
// client doesn't stop a container that it can't find.
func (c *ComposeJob) monitor(w http.ResponseWriter, r *http.Request) {
	if !plain(w, r) {
		return
	}
	if c.job.ctx.Err() != nil && c.stage() == jobIdle {
		conflict(w)
		return
	}
	c.rows(w)
}

func (c *ComposeJob) rows(w http.ResponseWriter) {
	type row struct {
		ID     string `json:"Id"`
		Names  []string
		Image  string
		Labels map[string]string
		State  string
	}
	rows := []row{}
	if status, _ := c.state(); status != "" {
		rows = append(rows, row{c.job.id, []string{"/" + c.name()}, HelloReference, c.labels(), status})
	}
	show(w, rows)
}

// inspect also answers after the job ends, because the client asks for the
// final state once it hears about the exit. A flushed reply shows that some peer
// asked and that the socket took the answer. It doesn't show who asked, or that
// anyone read it.
func (c *ComposeJob) inspect(w http.ResponseWriter, r *http.Request) {
	if !plain(w, r) {
		return
	}
	status, end := c.state()
	if status == "" || end == nil && c.job.ctx.Err() != nil {
		conflict(w)
		return
	}
	if end != nil && end.failure != "" {
		// Compose exits 0 even for a nonzero status. Only an error here makes
		// it report the failure.
		reject(w, http.StatusInternalServerError, end.failure)
	} else {
		v := composeInspection{ID: c.job.id, Name: "/" + c.name()}
		v.Config.Labels = c.labels()
		v.State.Status, v.State.Running = status, status == "running"
		if end != nil {
			v.State.ExitCode = end.code
		}
		v.NetworkSettings.Networks = map[string]struct{}{}
		show(w, v)
	}
	if end != nil && flush(w) == nil {
		c.confirm()
	}
}

type composeInspection struct {
	ID     string `json:"Id"`
	Name   string
	Config struct{ Labels map[string]string }
	State  struct {
		Status   string
		Running  bool
		ExitCode uint8
	}
	// The client crashes without this object.
	NetworkSettings struct{ Networks map[string]struct{} }
}
