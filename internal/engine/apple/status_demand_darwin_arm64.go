//go:build enginevm

package apple

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

const (
	// statusDemandLimit covers the whole call: the checks, every wait and
	// every boot. More visits do not extend it.
	statusDemandLimit = time.Minute

	// statusPortWait bounds the optional wait for the saved port. It is part
	// of the minute above. The rest is for the checks and the visits.
	statusPortWait = 35 * time.Second

	// Each limit applies to one connection. The port admits 64 at a time.
	statusRequestLimit = 2 * time.Second
	statusRequestSize  = 4096
)

var errStatusPublish = errors.New("build status URL not published")

// ServeStatus verifies the record in entry once for each visit, a request to
// one private URL on the saved port. The number of visits is one to eight.
// Without warm, every verification is a ReadStatus boot on a new copy of the
// disk, and no VM or copy exists between requests.
//
// The call checks everything that ReadStatus checks, takes the port, checks
// the saved files again and then writes the URL and a newline to out in one
// Write. The caller must trust out, because the URL is the only credential,
// and its Write must not block. A short or failed write withdraws the URL.
//
// It returns nil only after a verified reply to every visit. The first
// failed check, a cancellation or the one-minute limit ends the call and is
// never retried. The journal stays locked until the port has closed, and
// nothing under the preparation changes.
//
// With waitPort the call tries a busy port again for up to 35 seconds of the
// same minute. It keeps the journal locked and refuses a changed preparation
// before every try. A listener on the port ends the wait at once.
//
// With warm a guest stays after a reply and also answers a visit that comes
// within one second. It gets no visit later than ten seconds after its
// launch. Each visit has its own challenge and its own checks of the guest's
// job and of the saved files, but its reply comes before the guest ends. Only
// a nil result covers the clean shutdown of every guest, the detached copies,
// the last check of the saved files and the removal of the copies. A visit
// after that second gets a new guest at the same URL. A host suspend ends the
// call only if a guest is live at that time.
//
// ErrStatusPortBusy means that the last attempt found the port taken. After a
// wait the port may be free by now. No URL was written then, and the journal
// is free again.
func ServeStatus(ctx context.Context, root, base, bundle, kernel, entry string, visits int, waitPort, warm bool, out io.Writer) error {
	return newStatusDemand(visits, waitPort, warm).serve(ctx, root, base, bundle, kernel, entry, out)
}

func newStatusDemand(visits int, waitPort, warm bool) statusDemand {
	d := statusDemand{
		temp: "/private/tmp", limit: statusDemandLimit, visits: visits, power: macPower,
		reserve: reserveDemand, reclaim: reclaimDemand,
	}
	if waitPort {
		d.wait = statusPortWait
	}
	if warm {
		d.idle, d.life = statusWarmIdle, statusWarmLife
	}
	return d
}

// demandPort is a reservation that can also admit connections.
type demandPort interface {
	statusPort
	Address() string
	Activate(forward.Route, forward.Handler) error
}

func reserveDemand(service forward.Service, port int) (demandPort, error) {
	return forward.Reserve(service, port)
}

func reclaimDemand(ctx context.Context, service forward.Service, port int, validate func() error) (demandPort, error) {
	return forward.ReclaimConflict(ctx, service, port, validate)
}

type statusDemand struct {
	temp    string
	limit   time.Duration
	visits  int
	power   func() (powerState, error)
	reserve func(forward.Service, int) (demandPort, error)

	// A zero wait makes one attempt with reserve. Otherwise reclaim has this
	// long to take the port.
	wait    time.Duration
	reclaim func(ctx context.Context, service forward.Service, port int, validate func() error) (demandPort, error)

	// A zero idle boots one guest for each visit. Otherwise a guest waits this
	// long for another visit and takes none once it is older than life.
	idle, life time.Duration
}

// serve owns the source, the port and every boot. Connection handlers only
// parse requests and hand over an admitted connection.
func (d statusDemand) serve(ctx context.Context, root, base, bundle, kernel, entry string, out io.Writer) (result error) {
	if err := checkStatusVisits(d.visits); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, d.limit)
	defer cancel()
	source, err := openStatusSource(ctx, root, base, bundle, kernel, entry)
	if err != nil {
		return err
	}
	service := forward.Service{Project: source.session.owner, Slot: 1}
	port, err := d.take(ctx, source, service)
	if err != nil {
		return reserveError(ctx, err, source.close())
	}
	// This runs last, after the port has closed.
	defer func() { result = errors.Join(result, source.close()) }()

	// A listener failure frees the port, so it must interrupt the work.
	work, interrupt := context.WithCancel(ctx)
	waited := make(chan error, 1)
	go func() {
		err := port.Wait()
		interrupt()
		waited <- err
	}()
	// Close drains the handlers. They return as soon as it cancels them.
	defer func() { result = errors.Join(result, port.Close(context.Background()), <-waited) }()

	offer := &statusOffer{host: port.Address(), target: "/" + newTrialToken(), admitted: make(chan statusVisit, 1)}
	if err := port.Activate(forward.Route{Service: service, Generation: 1}, offer.serve); err != nil {
		return err
	}
	// The files may have changed while the port was taken.
	if err := source.check(work); err != nil {
		return err
	}
	line := "http://" + offer.host + offer.target + "\n"
	if n, err := io.WriteString(out, line); err != nil || n != len(line) {
		return errors.Join(errStatusPublish, err)
	}

	if d.idle > 0 {
		burst := &statusBurst{offer: offer, left: d.visits, idle: d.idle, life: d.life}
		return burst.run(work, source, d.temp, d.power)
	}
	for left := d.visits; left > 0; left-- {
		select {
		case <-work.Done():
			return work.Err()
		case visit := <-offer.admitted:
			// Refuse a changed source before copying or booting it.
			err := source.check(work)
			if err == nil {
				err = source.read(work, d.temp, d.power)
			}
			if err := offer.finish(work, visit, err, left > 1); err != nil {
				return err
			}
		}
	}
	return nil
}

// take reserves the saved port. The source stays open, and so its journal
// stays locked, for the whole wait.
func (d statusDemand) take(ctx context.Context, source *statusSource, service forward.Service) (demandPort, error) {
	saved := source.prepared.manifest.Ports[0].Host
	if d.wait == 0 {
		return d.reserve(service, saved)
	}
	ctx, cancel := context.WithTimeout(ctx, d.wait)
	defer cancel()
	// The check runs before every bind and after a successful one, so it must
	// not hash the disk. The caller makes the full check before it publishes
	// the URL.
	return d.reclaim(ctx, service, saved, source.current)
}

// reserveError adds ErrStatusPortBusy to a failed reservation of a port that
// was taken. A call that has ended or a source that did not close keeps the
// plain errors, because the port is then not the only problem.
func reserveError(ctx context.Context, err, closed error) error {
	busy := errors.Is(err, proxy.ErrPortInUse) || errors.Is(err, syscall.EADDRINUSE)
	if busy && closed == nil && ctx.Err() == nil {
		return errors.Join(ErrStatusPortBusy, err)
	}
	return errors.Join(err, closed)
}

// statusOffer admits one request at a time to one exact URL.
type statusOffer struct {
	host, target string
	busy         atomic.Bool
	admitted     chan statusVisit

	// first is set for another URL of the same owner. Both then share the busy
	// and the admitted of first, so one request at a time gets into either.
	first *statusOffer

	// mu makes a claim and its handoff one step for retire. Nobody replies
	// to a client while holding it.
	mu sync.Mutex

	// replied is when the last write of a verified reply returned. Only the
	// owner uses it.
	replied time.Time
}

// statusVisit is an admitted connection. The owner replies on it and then
// closes done. The handler keeps it open until then.
type statusVisit struct {
	conn net.Conn
	done chan struct{}
}

// serve never waits for anything but its own request, the owner and ctx.
// It never reports why it refused a connection.
func (o *statusOffer) serve(ctx context.Context, _ forward.Route, conn net.Conn) {
	if err := conn.SetDeadline(time.Now().Add(statusRequestLimit)); err != nil {
		return
	}
	in := bufio.NewReader(io.LimitReader(conn, statusRequestSize))
	req, err := http.ReadRequest(in)
	if err != nil {
		return
	}
	// ReadRequest keeps a field name with spaces as it is, so the lookups in
	// admit would miss it. It rejects every other invalid name itself.
	for name := range req.Header {
		if strings.Contains(name, " ") {
			return
		}
	}
	visit := statusVisit{conn: conn, done: make(chan struct{})}
	code := http.StatusNotFound
	// Bytes after the header are a body without a length or another request.
	if in.Buffered() == 0 {
		code = o.enter(req, visit)
	}
	if code != http.StatusOK {
		_, _ = writeStatusReply(ctx, conn, code, "")
		return
	}
	select {
	case <-visit.done:
	case <-ctx.Done():
	}
}

// gate is the offer that admits the requests for this URL.
func (o *statusOffer) gate() *statusOffer {
	if o.first != nil {
		return o.first
	}
	return o
}

// enter admits one exact GET and hands its visit to the owner.
func (o *statusOffer) enter(req *http.Request, visit statusVisit) int {
	gate := o.gate()
	gate.mu.Lock()
	defer gate.mu.Unlock()
	code := o.admit(req)
	if code == http.StatusOK {
		// The owner took the previous visit before it cleared busy, so this
		// buffered send has room.
		gate.admitted <- visit
	}
	return code
}

// retire ends admission and returns the visit that was already admitted, if
// the owner has not taken it yet. Every later request is refused as busy. Call
// it only on an offer without first.
func (o *statusOffer) retire() *statusVisit {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.busy.Store(true)
	select {
	case visit := <-o.admitted:
		return &visit
	default:
		return nil
	}
}

// admit claims the next boot for one exact GET. Every other request leaves
// the offer unchanged.
func (o *statusOffer) admit(req *http.Request) int {
	if req.Method != http.MethodGet || req.Proto != "HTTP/1.1" || req.Host != o.host ||
		req.RequestURI != o.target || req.Body != http.NoBody {
		return http.StatusNotFound
	}
	// A browser can load a URL that nobody opened. Neither that nor a
	// protocol change is a request for a boot.
	for _, name := range []string{"Upgrade", "Expect", "Purpose", "Sec-Purpose", "X-Purpose", "X-Moz"} {
		if len(req.Header.Values(name)) != 0 {
			return http.StatusNotFound
		}
	}
	if !o.gate().busy.CompareAndSwap(false, true) {
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
}

// finish answers one visit and releases its handler. The read is over, so the
// next request may enter before this client can see the reply and send it.
// Only a warm guest can still be there with its copy. A canceled owner sends
// nothing and admits nobody. If the cancellation comes during the reply, it
// still returns an error, even when the client got the whole reply.
//
// After a whole verified reply the client gets a short time to close first.
// The owner keeps the port for that time, and nothing in it changes the
// result. It is not part of replied.
func (o *statusOffer) finish(ctx context.Context, visit statusVisit, failure error, again bool) error {
	defer close(visit.done)
	// Removing the copy does not depend on ctx, so check it again here.
	if err := ctx.Err(); err != nil {
		return errors.Join(failure, err)
	}
	if failure != nil {
		_, _ = writeStatusReply(ctx, visit.conn, http.StatusInternalServerError, "")
		return failure
	}
	if again {
		o.busy.Store(false)
	}
	var err error
	o.replied, err = writeStatusReply(ctx, visit.conn, http.StatusOK, statusVerifiedLine)
	return err
}

// writeStatusReply sends only fixed text. It gives up at the limit of the
// connection or the deadline of ctx, whichever is earlier. A cancellation
// interrupts it, and it then returns the error of ctx. Only a whole 200 reply
// is followed by awaitPeerClose, within the same limit. The returned time is
// the end of the write, before that wait.
func writeStatusReply(ctx context.Context, conn net.Conn, code int, body string) (time.Time, error) {
	return sendStatusReply(ctx, conn, code, body, nil)
}

// sendStatusReply is writeStatusReply with a call of sent, if it is set, between
// a whole 200 reply and awaitPeerClose. After a failed, short or canceled write
// it never calls sent.
func sendStatusReply(ctx context.Context, conn net.Conn, code int, body string, sent func()) (time.Time, error) {
	limit := time.Now().Add(statusRequestLimit)
	if end, ok := ctx.Deadline(); ok && end.Before(limit) {
		limit = end
	}
	if err := conn.SetWriteDeadline(limit); err != nil {
		return time.Time{}, err
	}
	// Register this only now, so that the limit cannot replace the past
	// deadline that ends the write.
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(interrupted)
		_ = conn.SetWriteDeadline(time.Unix(1, 0))
	})
	reply := fmt.Appendf(nil, "HTTP/1.1 %d %s\r\nCache-Control: no-store\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		code, http.StatusText(code), len(body), body)
	n, err := conn.Write(reply)
	written := time.Now()
	if !stop() {
		// Leave the connection alone once this returns.
		<-interrupted
	}
	err = errors.Join(ctx.Err(), err)
	if code == http.StatusOK && err == nil && n == len(reply) {
		if sent != nil {
			sent()
		}
		awaitPeerClose(ctx, conn, limit)
	}
	return written, err
}
