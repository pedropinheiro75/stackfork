package dockerapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	setupLimit  = 10 * time.Second // From an admitted create to its start.
	runLimit    = 30 * time.Second // For the owner's function.
	socketLimit = 5 * time.Second  // For one request body or one delivery.
	outputLimit = 1 << 20          // For each output stream.
)

// ErrWithdrawn is the reason of a job that ended before any client created it.
var ErrWithdrawn = errors.New("job was withdrawn")

var (
	errJob    = errors.New("invalid job")
	errSetup  = errors.New("job was not started in time")
	errRun    = errors.New("job exceeded its run time")
	errClient = errors.New("Docker client disconnected")
	errInput  = errors.New("unexpected input for the job")
	errOutput = errors.New("job output is too large")
	errDone   = errors.New("job finished")
)

// Result is the complete output of a job. Each stream can hold 1 MiB.
type Result struct {
	Stdout, Stderr []byte
	ExitCode       uint8
}

// Each stage admits one request. No stage is ever repeated, so a job
// can't be created or started twice. A stage doesn't show that the client
// got the reply. The function also waits for that.
type jobStage int

const (
	jobIdle jobStage = iota
	jobCreated
	jobAttaching
	jobAttached
	jobWaiting
	jobStarted
)

// Job lets one Docker client run one function that its owner authorized
// in advance. It starts no container and passes no client input on.
type Job struct {
	id       string
	profile  string
	run      func(context.Context) (Result, error)
	ctx      context.Context
	cancel   context.CancelCauseFunc
	attached chan struct{} // Closes after the attach reply is sent.
	waiting  chan struct{} // Closes after the headers of the watched reply are sent.
	started  chan struct{} // Closes after the start reply is sent.
	done     chan struct{}
	work     sync.WaitGroup // Accepted requests and the owner's function.
	err      error          // Read only after done closes.

	mu     sync.Mutex
	stage  jobStage
	stream net.Conn
}

// NewJob authorizes one run for an exact image reference with a registry
// host or namespace and a sha256 digest. The function must honor
// cancellation. Cancel ctx to retire the job at any stage, also when no
// client ever creates it.
func NewJob(ctx context.Context, image string, run func(context.Context) (Result, error)) (*Job, error) {
	if len(image) > 512 || !imagePattern.MatchString(image) || run == nil {
		return nil, errJob
	}
	return newJob(ctx, image, run), nil
}

// newJob needs a checked image reference, because it goes into a JSON string.
func newJob(ctx context.Context, image string, run func(context.Context) (Result, error)) *Job {
	var id [32]byte
	rand.Read(id[:])
	j := &Job{id: hex.EncodeToString(id[:]), profile: createProfile(image), run: run,
		attached: make(chan struct{}), waiting: make(chan struct{}), started: make(chan struct{}), done: make(chan struct{})}
	j.ctx, j.cancel = context.WithCancelCause(ctx)
	context.AfterFunc(j.ctx, j.release)
	return j
}

// Done closes after the job ends, every accepted request has left its handler
// and the function, if it ran, has returned. A function that ignores
// cancellation keeps it open, even though the client already has an error.
func (j *Job) Done() <-chan struct{} { return j.done }

// Err returns nil if the socket accepted the complete output and the exit
// status, including a nonzero status. Call it after Done closes.
func (j *Job) Err() error { return j.err }

func (j *Job) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	container := prefix + "/containers/" + j.id
	var handle http.HandlerFunc
	switch r.RequestURI {
	case prefix + "/containers/create":
		handle = j.create
	case container + "/attach?stderr=1&stdout=1&stream=1":
		handle = j.attach
	case container + "/wait?condition=removed":
		handle = j.wait
	case container + "/start":
		handle = j.start
	}
	if handle == nil || r.Method != http.MethodPost {
		Handshake(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	// The handlers set socket deadlines. Don't let a later request on
	// the same connection inherit them.
	w.Header().Set("Connection", "close")
	handle(w, r)
}

// claim moves the job from one stage to the next, for one caller only. It
// also counts the caller's handler as work, under the same lock, so the job
// can't finish between the two. The caller must call work.Done on return.
func (j *Job) claim(from jobStage) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.stage != from || j.ctx.Err() != nil {
		return false
	}
	if from != jobAttaching { // Attach claims twice, but is one handler.
		j.work.Add(1)
	}
	j.stage++
	return true
}

// Withdraw ends a job that no client has created. It does nothing after an
// accepted create, because the setup limit applies from then on.
func (j *Job) Withdraw() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.stage == jobIdle {
		j.cancel(ErrWithdrawn)
	}
}

// expire ends a job that is still in setup.
func (j *Job) expire() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.stage < jobStarted {
		j.cancel(errSetup)
	}
}

// release runs once, after the context ends. No request can claim another
// stage then. A claimed wait still has to answer, so it settles the job.
func (j *Job) release() {
	j.mu.Lock()
	unowned := j.stage < jobWaiting
	j.mu.Unlock()
	if unowned {
		j.settle(context.Cause(j.ctx))
		return
	}
	j.closeStream()
}

// settle doesn't wait for the remaining work itself. The wait handler calls
// it, and is part of that work.
func (j *Job) settle(err error) {
	j.err = err
	j.cancel(errDone)
	// This takes the lock after the context ends. A claim in progress has
	// then added its work, and any later claim fails.
	j.closeStream()
	go func() {
		j.work.Wait()
		close(j.done)
	}()
}

func (j *Job) closeStream() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.stream != nil {
		j.stream.Close()
	}
}

type waitError struct{ Message string }

type waitReply struct {
	StatusCode int
	Error      *waitError `json:",omitempty"`
}

func (j *Job) wait(w http.ResponseWriter, r *http.Request) {
	if !bodyless(r) || r.Header.Get("Upgrade") != "" {
		reject(w, http.StatusBadRequest, "unsupported wait request")
		return
	}
	if !j.claim(jobAttached) {
		conflict(w)
		return
	}
	j.serve(w, r, j.deliver, func(result Result, err error) error {
		reply := waitReply{StatusCode: int(result.ExitCode)}
		if err != nil {
			// Docker run hides a broken attach stream. Report the failure here,
			// or the client could exit 0 with partial output.
			reply = waitReply{StatusCode: 125, Error: &waitError{"job failed"}}
		}
		json.NewEncoder(w).Encode(reply)
		return flush(w)
	})
}

// serve owns the run and its delivery, for a handler that has claimed the
// wait. Its connection is the only one that shows a lost client, because
// docker run half-closes attach at once. It calls deliver only for a complete
// result, and report once at the end.
func (j *Job) serve(w http.ResponseWriter, r *http.Request, deliver func(Result) error, report func(Result, error) error) {
	defer j.work.Done()
	defer context.AfterFunc(r.Context(), func() { j.cancel(errClient) })()
	// A server read timeout would look like a lost client.
	if err := http.NewResponseController(w).SetReadDeadline(time.Time{}); err != nil {
		j.cancel(err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	// The client sends start only after it receives these headers.
	if err := flush(w); err != nil {
		j.cancel(err)
	} else {
		close(j.waiting)
	}
	result, err := j.execute()
	if err == nil {
		err = deliver(result)
	}
	if err != nil {
		// The client can read the output to its end before it reads the
		// report. End the stream first, also after a partial delivery.
		j.closeStream()
	}
	if lost := report(result, err); err == nil {
		err = lost
	}
	j.settle(err)
}

func (j *Job) start(w http.ResponseWriter, r *http.Request) {
	if !bodyless(r) || r.Header.Get("Upgrade") != "" {
		reject(w, http.StatusBadRequest, "unsupported start request")
		return
	}
	if !j.claim(jobWaiting) {
		conflict(w)
		return
	}
	defer j.work.Done()
	w.WriteHeader(http.StatusNoContent)
	// Never run a job whose client didn't get the start reply.
	if err := flush(w); err != nil {
		j.cancel(err)
		return
	}
	close(j.started)
}

// execute calls the owner's function at most once. Only the claimed wait
// reaches it, after its headers are sent. A competing wait and start can be
// admitted while the attach reply is still on its way, so wait for both.
func (j *Job) execute() (Result, error) {
	for _, sent := range []chan struct{}{j.attached, j.started} {
		select {
		case <-sent:
		case <-j.ctx.Done():
		}
	}
	if err := context.Cause(j.ctx); err != nil {
		return Result{}, err
	}
	limit := time.AfterFunc(runLimit, func() { j.cancel(errRun) })
	defer limit.Stop()
	var result Result
	var failure error
	returned := make(chan struct{})
	j.work.Go(func() {
		defer close(returned)
		result, failure = j.run(j.ctx)
	})
	select {
	case <-returned:
	case <-j.ctx.Done():
	}
	if err := context.Cause(j.ctx); err != nil {
		return Result{}, err
	}
	if failure != nil {
		return Result{}, failure
	}
	if len(result.Stdout) > outputLimit || len(result.Stderr) > outputLimit {
		return Result{}, errOutput
	}
	return result, nil
}

func bodyless(r *http.Request) bool {
	return r.ContentLength == 0 && len(r.TransferEncoding) == 0
}

func conflict(w http.ResponseWriter) {
	reject(w, http.StatusConflict, "job is not available for this request")
}

// flush sends the reply so far, or fails within the socket limit.
func flush(w http.ResponseWriter) error {
	c := http.NewResponseController(w)
	if err := c.SetWriteDeadline(time.Now().Add(socketLimit)); err != nil {
		return err
	}
	return c.Flush()
}
