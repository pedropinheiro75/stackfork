package apple

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// jobReference is the only image that a Docker client can run through ServeJob.
// The name is reserved, so a real registry can never answer for it.
const jobReference = "local.invalid/job@" + guest.JobPin

const (
	jobSocketName = "docker.sock"

	// jobAdmission starts with the publication and ends with the first
	// accepted create. The job has its own limits from then on.
	jobAdmission = 2 * time.Minute

	// jobDrain applies twice: to the last replies, and then to the close of
	// every connection.
	jobDrain = 2 * time.Second

	// jobIdle applies to the headers of a request and to a connection
	// without one.
	jobIdle = 5 * time.Second

	// One client needs up to five connections.
	jobConnections = 16
)

var (
	errJobEndpoint    = errors.New("invalid job endpoint directory")
	errJobConnections = errors.New("job connections did not close")
)

// jobEndpoint is a new private directory for one Unix socket. The directory
// is the access control: only its owner can reach the socket. Both the helper
// and the process that started it can remove it, whichever is left.
type jobEndpoint struct{ *jobDir }

// openJobEndpoint accepts only an empty directory that nobody else can enter.
func openJobEndpoint(dir string) (*jobEndpoint, error) {
	d, err := openJobDir(dir)
	if err != nil {
		return nil, errJobEndpoint
	}
	if !holdsNames(dir) {
		d.close()
		return nil, errJobEndpoint
	}
	return &jobEndpoint{d}, nil
}

func (e *jobEndpoint) path() string { return filepath.Join(e.dir, jobSocketName) }

// line is the only text that a user gets on stdout.
func (e *jobEndpoint) line() string { return "unix://" + e.path() + "\n" }

// listen binds the socket and remembers its identity. Closing the listener
// leaves the file in place, because by then the name could belong to another
// file.
func (e *jobEndpoint) listen() (*net.UnixListener, error) {
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: e.path(), Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	err = e.root.Chmod(jobSocketName, 0600)
	if err == nil {
		var info os.FileInfo
		if info, err = e.root.Lstat(jobSocketName); err == nil {
			err = e.take(idOf(info))
		}
	}
	if err != nil {
		return nil, errors.Join(err, l.Close())
	}
	return l, nil
}

// take makes the socket with this identity the only file of the endpoint. It
// fails if the name has any other file now, and remove then leaves that one.
func (e *jobEndpoint) take(id fileID) error {
	e.files = []jobFile{{name: jobSocketName, id: id, socket: true}}
	info, err := e.root.Lstat(jobSocketName)
	if err != nil || info.Mode() != os.ModeSocket|0600 || !owned(info) {
		return errJobReplaced
	}
	return e.intact()
}

// jobListener refuses connections above its number of slots.
type jobListener struct {
	net.Listener
	slots chan struct{}
}

type jobConn struct {
	net.Conn
	release func()
}

func (c *jobConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}

// CloseWrite ends the output and keeps the slot, because the peer can still
// answer until the full close.
func (c *jobConn) CloseWrite() error {
	stream, ok := c.Conn.(interface{ CloseWrite() error })
	if !ok {
		return errors.ErrUnsupported
	}
	return stream.CloseWrite()
}

func (l *jobListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.slots <- struct{}{}:
			return &jobConn{conn, sync.OnceFunc(func() { <-l.slots })}, nil
		default:
			conn.Close()
		}
	}
}

// join takes every slot, so it returns true only after every connection has
// closed, also one that the job took over from the server.
func (l *jobListener) join(limit time.Duration) bool {
	expired := time.After(limit)
	for range cap(l.slots) {
		select {
		case l.slots <- struct{}{}:
		case <-expired:
			return false
		}
	}
	return true
}

// dockerJob is what the server uses of a job. It answers one client. Done
// closes after its function has returned, and Err is valid from then on.
type dockerJob interface {
	http.Handler
	Done() <-chan struct{}
	Err() error
	Withdraw()
}

// newDockerJob authorizes one run for one Docker client.
type newDockerJob func(ctx context.Context, run func(context.Context) (dockerapi.Result, error)) (dockerJob, error)

func newApprovedJob(ctx context.Context, run func(context.Context) (dockerapi.Result, error)) (dockerJob, error) {
	return dockerapi.NewJob(ctx, jobReference, run)
}

// jobServer lets one Docker client run one function on a private socket.
type jobServer struct {
	newJob newDockerJob // newApprovedJob if nil
	run    func(context.Context) (dockerapi.Result, error)
	// publish hands the bound socket over. No client gets an answer before it
	// returns, and none at all after an error.
	publish          func(line string) error
	admission, drain time.Duration
}

// serve returns after the job, its function and every connection have ended.
// The caller removes the endpoint. A nil error means that the client's socket
// accepted the complete output and the exit status, and that ctx was still
// valid after that. It never runs the function twice.
func (s jobServer) serve(ctx context.Context, e *jobEndpoint) error {
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	newJob := s.newJob
	if newJob == nil {
		newJob = newApprovedJob
	}
	job, err := newJob(call, s.run)
	if err != nil {
		return err
	}
	socket, err := e.listen()
	if err != nil {
		cancel()
		<-job.Done()
		return err
	}
	// Until now an early client only waits in the socket's queue.
	if err := s.publish(e.line()); err != nil {
		cancel()
		<-job.Done()
		return errors.Join(err, socket.Close(), ctx.Err())
	}
	listener := &jobListener{Listener: socket, slots: make(chan struct{}, jobConnections)}
	server := &http.Server{
		Handler: job, ReadTimeout: jobIdle, WriteTimeout: jobIdle, IdleTimeout: jobIdle, MaxHeaderBytes: 16 << 10,
		// The server's own messages can quote a request.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	defer time.AfterFunc(s.admission, job.Withdraw).Stop()
	select {
	case <-job.Done():
	case err := <-served:
		// No client can finish the sequence without the listener.
		served <- err
		cancel()
		<-job.Done()
	}
	// The job has sent its last reply, but the server may still have to end it.
	drain, done := context.WithTimeout(context.Background(), s.drain)
	defer done()
	if server.Shutdown(drain) != nil {
		server.Close()
	}
	var failure error
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		failure = err
	}
	if !listener.join(s.drain) {
		failure = errors.Join(failure, errJobConnections)
	}
	return errors.Join(failure, job.Err(), ctx.Err())
}
