package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sync"
)

var (
	configPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

	errPrinted = errors.New("Docker client did not close the output stream in time")
	errReceipt = errors.New("Docker client did not ask for the exit status")
	errStopped = errors.New("Docker client stopped the job")
	errHalf    = errors.New("job needs a connection that closes in one direction")
)

// ComposeProject is what the owner approves. Directory is the absolute path
// that holds compose.yaml, with symbolic links resolved. Image is the digest
// of the image config that the owner chose for hello-world.
type ComposeProject struct {
	Name, Directory, Image string
}

// ComposeJob lets one `docker compose up` run one function that its owner
// authorized in advance. It starts no container, reads no file and passes no
// client input on.
type ComposeJob struct {
	job     *Job
	project ComposeProject
	body    string // The only accepted create request.
	routes  map[string]http.HandlerFunc
	printed chan struct{} // Closes when attach sees the end of its input after the output.
	receipt chan struct{} // Closes after the socket takes a reply with the final state.
	confirm func()        // Closes receipt once.

	mu    sync.Mutex
	ended bool   // The complete output is on its way.
	final *final // Set once, before the client hears about the exit.
}

// final is how the job ended, as the client may see it.
type final struct {
	code    uint8
	failure string // Empty after a complete run.
}

// NewComposeJob authorizes one run for the hello service of one project. The
// function must honor cancellation. Cancel ctx to retire the job at any
// stage, also when no client ever creates it.
func NewComposeJob(ctx context.Context, project ComposeProject, run func(context.Context) (Result, error)) (*ComposeJob, error) {
	if !namePattern.MatchString(project.Name) || !validDirectory(project.Directory) ||
		!configPattern.MatchString(project.Image) || run == nil {
		return nil, errJob
	}
	c := &ComposeJob{job: newJob(ctx, HelloReference, run), project: project,
		body:    composeBody(project.Name, project.Directory, project.Image),
		printed: make(chan struct{}), receipt: make(chan struct{})}
	c.confirm = sync.OnceFunc(func() { close(c.receipt) })
	c.routes = c.requests()
	return c, nil
}

// Done closes after the job ends, every accepted create, attach, events and
// start request has left its handler and the function, if it ran, has
// returned.
func (c *ComposeJob) Done() <-chan struct{} { return c.job.Done() }

// Err returns nil if the socket took the complete output, the handler then saw
// that the attach peer had closed its side, and the socket took an inspection
// reply with the exit status, including a nonzero status. That is how Compose
// behaves after it reads everything, but it doesn't prove that anyone read or
// displayed the bytes. Any peer on the socket can ask for that inspection.
// Compose exits 0 for every status, so only the owner's function knows it. Call
// Err after Done closes.
func (c *ComposeJob) Err() error { return c.job.Err() }

// Withdraw ends a job that no client has created.
func (c *ComposeJob) Withdraw() { c.job.Withdraw() }

// requests lists every request that the client may send, apart from
// discovery. A method and target must match a key byte for byte, so another
// project, container, filter, option or spelling has no handler.
func (c *ComposeJob) requests() map[string]http.HandlerFunc {
	project := projectLabel + "=" + c.project.Name
	service := serviceLabel + "=" + composeService
	oneoff := oneoffLabel + "=False"
	container := prefix + "/containers/" + c.job.id
	routes := map[string]http.HandlerFunc{
		"GET " + prefix + "/images/" + HelloReference + "/json?manifests=1": c.image,
		"GET " + prefix + "/info":                                            c.info,
		"GET " + prefix + "/networks?" + filters("", project):                c.networks,
		"GET " + prefix + "/volumes?" + filters("", project):                 c.volumes,
		"GET " + prefix + "/events?" + filters("container", oneoff, project): c.events,
		"GET " + container + "/json":                                         c.inspect,
		"POST " + prefix + "/containers/create?name=" + c.name():             c.create,
		"POST " + container + "/attach?stderr=1&stdout=1&stream=1":           c.attach,
		"POST " + container + "/start":                                       c.start,
		"POST " + container + "/stop":                                        c.stop,
	}
	// Compose sends this one also after Ctrl-C, to find what it has to stop.
	routes["GET "+listPath+"?all=1&"+filters("", hashLabel, oneoff, project)] = c.monitor
	for _, labels := range [][]string{
		{hashLabel, project},
		{oneoff, project},
		{hashLabel, oneoff, project, service},
	} {
		routes["GET "+listPath+"?all=1&"+filters("", labels...)] = c.list
	}
	return routes
}

// filters encodes labels and an optional object type the way the client does.
func filters(kind string, labels ...string) string {
	f := map[string]map[string]bool{"label": {}}
	for _, label := range labels {
		f["label"][label] = true
	}
	if kind != "" {
		f["type"] = map[string]bool{kind: true}
	}
	text, err := json.Marshal(f)
	if err != nil {
		panic(err) // These maps always encode.
	}
	return url.Values{"filters": {string(text)}}.Encode()
}

func (c *ComposeJob) name() string { return c.project.Name + "-" + composeService + "-1" }

func (c *ComposeJob) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	handle := c.routes[r.Method+" "+r.RequestURI]
	if handle == nil {
		if plain(w, r) {
			Handshake(w, r)
		}
		return
	}
	// The handlers set socket deadlines. Don't let a later request on
	// the same connection inherit them.
	w.Header().Set("Connection", "close")
	handle(w, r)
}

// only checks every value of a header. Header.Get returns the first one and
// hides the others.
func only(r *http.Request, name string, values ...string) bool {
	return slices.Equal(r.Header.Values(name), values)
}
