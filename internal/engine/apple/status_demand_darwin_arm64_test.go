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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

// The complete replies, written out so that any extra detail fails.
var (
	demandVerified = demandReply("200 OK", "status record verified\n")
	demandMissing  = demandReply("404 Not Found", "")
	demandBusy     = demandReply("503 Service Unavailable", "")
	demandFailed   = demandReply("500 Internal Server Error", "")
)

func demandReply(status, body string) string {
	return fmt.Sprintf("HTTP/1.1 %s\r\nCache-Control: no-store\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", status, len(body), body)
}

// demandSink receives the publication without blocking the owner.
type demandSink chan string

func (s demandSink) Write(p []byte) (int, error) {
	s <- string(p)
	return len(p), nil
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// demand returns the owner that ServeStatus uses, with the test's own
// directory for private copies.
func (r statusReader) demand() statusDemand {
	return statusDemand{temp: r.temp, limit: statusDemandLimit, visits: statusVisits, power: r.power, reserve: reserveDemand}
}

type serveFunc func(ctx context.Context, root, base, bundle, kernel, entry string, out io.Writer) error

// statusServer is one published owner that runs beside the test.
type statusServer struct {
	host, target string
	sink         demandSink
	cancel       context.CancelFunc
	done         chan struct{}
	err          error
}

func startDemand(t *testing.T, r statusReader, serve serveFunc) *statusServer {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s := &statusServer{sink: make(demandSink, 4), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.err = serve(ctx, r.root, r.base, r.bundle, r.kernel, r.entry, s.sink)
	}()
	// Join the owner before the test's files and boot pins go away.
	t.Cleanup(func() {
		cancel()
		<-s.done
	})
	select {
	case <-s.done:
		t.Fatal("no publication", s.err)
	case line := <-s.sink:
		s.host, s.target = splitDemandURL(t, r, line)
	}
	return s
}

func splitDemandURL(t *testing.T, r statusReader, line string) (host, target string) {
	t.Helper()
	host = fmt.Sprintf("127.0.0.1:%d", r.port)
	target, ok := strings.CutPrefix(line, "http://"+host)
	if !ok || !regexp.MustCompile(`^/[0-9a-f]{32}\n$`).MatchString(target) {
		t.Fatalf("unexpected publication %q", line)
	}
	return host, strings.TrimSuffix(target, "\n")
}

// wait returns the result of the owner, which must have published once.
func (s *statusServer) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the owner did not return")
	}
	if len(s.sink) != 0 {
		t.Fatal("published more than one URL")
	}
	return s.err
}

func (s *statusServer) request() string {
	return "GET " + s.target + " HTTP/1.1\r\nHost: " + s.host + "\r\n\r\n"
}

// exchange sends raw bytes on a new connection and reads to its end. It
// never repeats a request.
func exchange(host, request string) (string, error) {
	conn, err := net.DialTimeout("tcp4", host, 2*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return "", err
	}
	if _, err := io.WriteString(conn, request); err != nil {
		return "", err
	}
	data, err := io.ReadAll(conn)
	return string(data), err
}

func (s *statusServer) expect(t *testing.T, request, want string) {
	t.Helper()
	if got, err := exchange(s.host, request); err != nil || got != want {
		t.Fatalf("got reply %q, want %q: %v", got, want, err)
	}
}

// checkIdle requires no private copy and exactly this many earlier boots.
func (r statusReader) checkIdle(t *testing.T, boots int) {
	t.Helper()
	r.checkRemoved(t)
	data, err := os.ReadFile(filepath.Join(r.temp, fakeReads))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	seen := strings.Fields(string(data))
	if len(seen) != boots || slices.Contains(seen, r.entry) {
		t.Fatal("wrong number of boots", len(seen), boots, r.fault())
	}
	slices.Sort(seen)
	if len(slices.Compact(seen)) != boots {
		t.Fatal("reused a challenge")
	}
}

// keepFile returns the bytes of a file and a function that puts them back
// with the same modification time.
func keepFile(t *testing.T, path string) ([]byte, func()) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Clone(data), func() {
		t.Helper()
		writeTrialFile(t, path, data)
		if err := os.Chtimes(path, time.Time{}, info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
}

// swapFile moves the file at path to aside and puts the same bytes in a new
// file at path. It has no test handle, because an owner may call it from
// another goroutine.
func swapFile(path, aside string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := os.Rename(path, aside); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func TestStatusDemand(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	before := r.evidence(t)
	s := startDemand(t, r, r.demand().serve)
	for boots := range statusVisits {
		r.checkIdle(t, boots)
		// The waiting owner excludes every other reader.
		if err := r.read(t.Context()); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal("expected a locked source", err)
		}
		s.expect(t, s.request(), demandVerified)
		r.checkIdle(t, boots+1)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	if _, err := exchange(s.host, s.request()); err == nil {
		t.Fatal("still listening after the last visit")
	}
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("a visit changed the preparation")
	}
	if err := r.read(t.Context()); err != nil {
		t.Fatal("source not readable by the next owner", err, r.fault())
	}
	if r.evidence(t) != before {
		t.Fatal("the next owner changed the preparation")
	}
}

// One owner, port and URL last for exactly the requested visits.
func TestStatusDemandVisits(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	for _, visits := range []int{1, 3, 8} {
		t.Run(fmt.Sprint(visits), func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, fakeStored)
			before := r.evidence(t)
			d := r.demand()
			d.visits = visits
			s := startDemand(t, r, d.serve)
			for boots := range visits {
				r.checkIdle(t, boots)
				if err := r.read(t.Context()); !errors.Is(err, syscall.EWOULDBLOCK) {
					t.Fatal("expected a locked source", err)
				}
				s.expect(t, "HEAD "+s.target+" HTTP/1.1\r\nHost: "+s.host+"\r\n\r\n", demandMissing)
				s.expect(t, s.request(), demandVerified)
				r.checkIdle(t, boots+1)
			}
			if err := s.wait(t); err != nil {
				t.Fatal(err, r.fault())
			}
			if _, err := exchange(s.host, s.request()); err == nil {
				t.Fatal("still listening after the last visit")
			}
			r.checkIdle(t, visits)
			r.checkStored(t, r.entry)
			if r.evidence(t) != before {
				t.Fatal("a visit changed the preparation")
			}
		})
	}

	// Two verified visits confirm nothing when the caller asked for more.
	t.Run("canceled before the last", func(t *testing.T) {
		r := newStatusReader(t, bundle, kernel, fakeStored)
		before := r.evidence(t)
		d := r.demand()
		d.visits = 3
		s := startDemand(t, r, d.serve)
		for range 2 {
			s.expect(t, s.request(), demandVerified)
		}
		s.cancel()
		if err := s.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a canceled owner", err)
		}
		r.checkIdle(t, 2)
		r.checkStored(t, r.entry)
		if r.evidence(t) != before {
			t.Fatal("canceled owner changed the preparation")
		}
	})

	t.Run("one deadline", func(t *testing.T) {
		r := newStatusReader(t, bundle, kernel, fakeStored)
		before := r.evidence(t)
		d := r.demand()
		d.visits, d.limit = 8, 6*time.Second
		start := time.Now()
		s := startDemand(t, r, d.serve)
		time.Sleep(time.Until(start.Add(d.limit / 2)))
		s.expect(t, s.request(), demandVerified)
		if err := s.wait(t); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected the end of the session", err, r.fault())
		}
		// A limit that starts again at the visit would last half as long again.
		if elapsed := time.Since(start); elapsed >= d.limit*3/2 {
			t.Fatal("a visit extended the session", elapsed)
		}
		r.checkIdle(t, 1)
		r.checkStored(t, r.entry)
		if r.evidence(t) != before {
			t.Fatal("expired owner changed the preparation")
		}
	})

	t.Run("invalid", func(t *testing.T) {
		silent := writerFunc(func([]byte) (int, error) {
			t.Error("published a URL for a wrong number")
			return 0, io.ErrClosedPipe
		})
		// The number is wrong before anything else is looked at.
		for _, visits := range []int{-1, 0, 9} {
			if err := ServeStatus(t.Context(), "", "", "", "", "", visits, visits == 0, visits == 9, silent); err != errStatusVisits {
				t.Errorf("%d visits: %v", visits, err)
			}
		}
	})
}

// Nothing but the exact request may cause a copy or a boot, and none of the
// refused requests may use up a visit.
func TestStatusDemandRequests(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	var allowed atomic.Bool
	r.power = func() (powerState, error) {
		if !allowed.Load() {
			t.Error("refused request reached the launcher")
		}
		return steadyPower()
	}
	s := startDemand(t, r, r.demand().serve)
	host := "Host: " + s.host + "\r\n"
	get := "GET " + s.target + " HTTP/1.1\r\n" + host
	for name, request := range map[string]string{
		"head":       "HEAD " + s.target + " HTTP/1.1\r\n" + host + "\r\n",
		"options":    "OPTIONS " + s.target + " HTTP/1.1\r\n" + host + "\r\n",
		"post":       "POST " + s.target + " HTTP/1.1\r\n" + host + "Content-Length: 0\r\n\r\n",
		"lower case": "get " + s.target + " HTTP/1.1\r\n" + host + "\r\n",
		"root":       "GET / HTTP/1.1\r\n" + host + "\r\n",
		"health":     "GET /health HTTP/1.1\r\n" + host + "\r\n",
		"query":      "GET " + s.target + "?a=1 HTTP/1.1\r\n" + host + "\r\n",
		"no query":   "GET " + s.target + "? HTTP/1.1\r\n" + host + "\r\n",
		"slash":      "GET " + s.target + "/ HTTP/1.1\r\n" + host + "\r\n",
		"encoded":    "GET /%" + fmt.Sprintf("%x", s.target[1]) + s.target[2:] + " HTTP/1.1\r\n" + host + "\r\n",
		"absolute":   "GET http://" + s.host + s.target + " HTTP/1.1\r\n" + host + "\r\n",
		"old":        "GET " + s.target + " HTTP/1.0\r\n" + host + "\r\n",
		"no host":    "GET " + s.target + " HTTP/1.1\r\n\r\n",
		"name":       "GET " + s.target + " HTTP/1.1\r\nHost: " + strings.Replace(s.host, "127.0.0.1", "localhost", 1) + "\r\n\r\n",
		"no port":    "GET " + s.target + " HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n",
		"body":       get + "Content-Length: 1\r\n\r\nx",
		"chunked":    get + "Transfer-Encoding: chunked\r\n\r\n0\r\n\r\n",
		"extra":      get + "\r\nx",
		"pipelined":  get + "\r\n" + get + "\r\n",
		"upgrade":    get + "Connection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
		"expect":     get + "Expect: 100-continue\r\n\r\n",
		"prefetch":   get + "Sec-Purpose: prefetch\r\n\r\n",
		"purpose":    get + "Purpose: prefetch\r\n\r\n",
		"x-purpose":  get + "X-Purpose: preview\r\n\r\n",
		"x-moz":      get + "X-Moz: prefetch\r\n\r\n",
	} {
		if got, err := exchange(s.host, request); err != nil || got != demandMissing {
			t.Errorf("%s: got %q %v", name, got, err)
		}
	}
	for name, request := range map[string]string{
		"malformed": "hello\r\n\r\n",
		"two hosts": get + host + "\r\n",
		"oversized": get + "X-Fill: " + strings.Repeat("x", 2*statusRequestSize) + "\r\n\r\n",
		// ReadRequest accepts these names, but no lookup finds them.
		"spaced prefetch": get + "Sec-Purpose : prefetch\r\n\r\n",
		"spaced upgrade":  get + "Upgrade : websocket\r\n\r\n",
		"spaced length":   get + "Content-Length : 1\r\n\r\n",
		"spaced host":     get + "Host : example.test\r\n\r\n",
		"inner space":     get + "Sec Purpose: prefetch\r\n\r\n",
		// An unfinished header ends at the deadline of the connection.
		"unfinished": get,
	} {
		start := time.Now()
		got, err := exchange(s.host, request)
		if got != "" || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s: got %q %v", name, got, err)
		}
		if elapsed := time.Since(start); elapsed > 5*statusRequestLimit {
			t.Errorf("%s: held for %v", name, elapsed)
		}
	}
	r.checkIdle(t, 0)
	allowed.Store(true)
	for range statusVisits {
		s.expect(t, s.request(), demandVerified)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkIdle(t, statusVisits)
}

// Only one caller may win each turn, however many arrive together.
func TestStatusDemandAdmission(t *testing.T) {
	o := statusOffer{host: "127.0.0.1:20000", target: "/only"}
	request := func() *http.Request {
		req, err := http.ReadRequest(bufio.NewReader(strings.NewReader("GET /only HTTP/1.1\r\nHost: 127.0.0.1:20000\r\n\r\n")))
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	for range statusVisits {
		const callers = 32
		start, codes := make(chan struct{}), make(chan int, callers)
		for range callers {
			req := request()
			go func() {
				<-start
				codes <- o.admit(req)
			}()
		}
		close(start)
		won := 0
		for range callers {
			switch code := <-codes; code {
			case http.StatusOK:
				won++
			case http.StatusServiceUnavailable:
			default:
				t.Error("unexpected admission", code)
			}
		}
		if won != 1 {
			t.Fatal("expected one winner", won)
		}
		o.busy.Store(false)
	}
}

// Requests that arrive during a boot are refused. They neither join it nor
// wait for the next one.
func TestStatusDemandBusy(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	var hold atomic.Bool
	release := make(chan struct{})
	r.power = func() (powerState, error) {
		// The first sample of a boot comes after the copy and before launch.
		if hold.CompareAndSwap(true, false) {
			select {
			case <-release:
			case <-t.Context().Done():
			}
		}
		return steadyPower()
	}
	s := startDemand(t, r, r.demand().serve)
	const callers = 8
	for boots := range statusVisits {
		hold.Store(true)
		type answer struct {
			reply string
			err   error
		}
		answers := make(chan answer, callers)
		for range callers {
			go func() {
				reply, err := exchange(s.host, s.request())
				answers <- answer{reply, err}
			}()
		}
		for range callers - 1 {
			if got := <-answers; got.err != nil || got.reply != demandBusy {
				t.Fatalf("expected a busy reply: %q %v", got.reply, got.err)
			}
		}
		// A busy owner gives no hint to other requests either.
		s.expect(t, "HEAD "+s.target+" HTTP/1.1\r\nHost: "+s.host+"\r\n\r\n", demandMissing)
		release <- struct{}{}
		if got := <-answers; got.err != nil || got.reply != demandVerified {
			t.Fatalf("expected one verified reply: %q %v %s", got.reply, got.err, r.fault())
		}
		r.checkIdle(t, boots+1)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
}

// No refusal may publish a URL, copy the disk or change the preparation.
// Until the inputs are valid the call must not take the port either.
func TestStatusDemandRefusals(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	r.power = func() (powerState, error) {
		t.Error("refused call reached the launcher")
		return steadyPower()
	}
	silent := writerFunc(func(p []byte) (int, error) {
		t.Error("refused call published a URL")
		return len(p), nil
	})
	noPort := func(forward.Service, int) (demandPort, error) {
		t.Error("refused call took the port")
		return nil, net.ErrClosed
	}
	refuse := func(name string, ctx context.Context, r statusReader, reserve func(forward.Service, int) (demandPort, error), want error) {
		t.Helper()
		before := r.evidence(t)
		d := r.demand()
		d.reserve = reserve
		err := d.serve(ctx, r.root, r.base, r.bundle, r.kernel, r.entry, silent)
		if err == nil || want != nil && !errors.Is(err, want) {
			t.Fatal("expected a refusal", name, err)
		}
		if errors.Is(err, ErrStatusPortBusy) != (want == ErrStatusPortBusy) {
			t.Fatal("wrong reason for a refusal", name, err)
		}
		r.checkIdle(t, 0)
		if r.evidence(t) != before {
			t.Fatal("refusal changed the preparation", name)
		}
	}

	for name, entry := range map[string]string{
		"empty": "", "newline": r.entry + "\n", "other build": statusEntry(t, fakeStored), "other record": statusRecord,
	} {
		bad := r
		bad.entry = entry
		refuse(name, t.Context(), bad, noPort, nil)
	}
	bad := r
	bad.kernel = ""
	refuse("missing kernel", t.Context(), bad, noPort, errBootFile)
	compose := filepath.Join(r.root, "compose.yaml")
	for _, path := range []string{
		compose, filepath.Join(r.base, r.project, "manifest.json"),
		filepath.Join(bundle, "status"), filepath.Join(bundle, "launcher"), filepath.Join(kernel, "Image"),
		filepath.Join(r.journal, statusReceiptFile), filepath.Join(r.journal, "volume.img"),
	} {
		data, restore := keepFile(t, path)
		data[len(data)/2] ^= 1
		writeTrialFile(t, path, data)
		refuse("changed "+path, t.Context(), r, noPort, nil)
		restore()
	}
	owner, err := recovery.OpenCommitted(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	refuse("active owner", t.Context(), r, noPort, syscall.EWOULDBLOCK)
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	refuse("canceled", stopped, r, noPort, context.Canceled)
	unused := r
	unused.statusTrial = newStatusTrial(t)
	refuse("no attempt", t.Context(), unused, noPort, nil)
	unused.unclaimed(t)

	// A checkout that changes once the port is taken is refused too.
	before := r.evidence(t)
	_, restore := keepFile(t, compose)
	d := r.demand()
	d.reserve = func(service forward.Service, port int) (demandPort, error) {
		p, err := reserveDemand(service, port)
		writeTrialFile(t, compose, []byte("services: {}\n"))
		return p, err
	}
	err = d.serve(t.Context(), r.root, r.base, bundle, kernel, r.entry, silent)
	if !errors.Is(err, composeplan.ErrIdentity) {
		t.Fatal("expected a changed checkout", err)
	}
	restore()
	r.checkIdle(t, 0)
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("refusal changed the preparation")
	}

	// Only a port in use has a reason of its own.
	for _, cause := range []error{syscall.EACCES, syscall.EADDRNOTAVAIL, forward.ErrRoute, errors.New("proxy port already in use")} {
		refuse("failed reservation", t.Context(), r, func(forward.Service, int) (demandPort, error) { return nil, cause }, cause)
	}

	var refused error
	reserve := func(service forward.Service, port int) (demandPort, error) {
		p, err := reserveDemand(service, port)
		refused = err
		return p, err
	}
	// A bound socket that does not listen makes the bind itself fail.
	release := bindPort(t, r.port)
	refuse("bound port", t.Context(), r, reserve, ErrStatusPortBusy)
	release()
	if !errors.Is(refused, syscall.EADDRINUSE) || errors.Is(refused, proxy.ErrPortInUse) {
		t.Fatal("expected a failed bind", refused)
	}

	held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", r.port))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	refuse("busy port", t.Context(), r, reserve, ErrStatusPortBusy)
	// forward.Reclaim retries EADDRINUSE, so a listener must not match it.
	if !errors.Is(refused, proxy.ErrPortInUse) || errors.Is(refused, syscall.EADDRINUSE) || refused.Error() != "proxy port already in use" {
		t.Fatal("expected an active listener", refused)
	}
	ending, end := context.WithCancel(t.Context())
	defer end()
	refuse("busy port after a cancellation", ending, r, func(service forward.Service, port int) (demandPort, error) {
		end()
		return reserve(service, port)
	}, proxy.ErrPortInUse)
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reserveError(t.Context(), refused, os.ErrClosed); errors.Is(err, ErrStatusPortBusy) || !errors.Is(err, os.ErrClosed) || !errors.Is(err, refused) {
		t.Fatal("a failed close must keep the plain errors", err)
	}
}

// bindPort takes a port without listening on it, so that only an exclusive
// bind fails there. The returned function frees the port again.
func bindPort(t *testing.T, port int) (release func()) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(fd)
	release = sync.OnceFunc(func() {
		if err := syscall.Close(fd); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(release)
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	return release
}

// waiting returns an owner that waits for the saved port. The function at
// runs before each check of the preparation. Reclaim makes one before every
// bind and one more after a bind that succeeded.
func (r statusReader) waiting(at func(ctx context.Context, check int)) (statusDemand, *atomic.Int32) {
	checks := new(atomic.Int32)
	d := newStatusDemand(statusVisits, true, false)
	d.temp, d.power, d.reserve = r.temp, r.power, nil
	d.reclaim = func(ctx context.Context, service forward.Service, port int, validate func() error) (demandPort, error) {
		return reclaimDemand(ctx, service, port, func() error {
			at(ctx, int(checks.Add(1)))
			return validate()
		})
	}
	return d, checks
}

// The wait ends as soon as the exact port is free. Until then nothing is
// published and every other owner stays out.
func TestStatusDemandWait(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	before := r.evidence(t)
	release := bindPort(t, r.port)
	var free atomic.Bool
	d, checks := r.waiting(func(ctx context.Context, check int) {
		if check == 1 {
			if end, ok := ctx.Deadline(); !ok || time.Until(end) > 35*time.Second {
				t.Error("the wait has no limit of its own")
			}
		}
		if check != 3 {
			return
		}
		// Two binds have failed by now.
		if err := r.read(t.Context()); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Error("expected a locked source", err)
		}
		free.Store(true)
		release()
	})
	s := startDemand(t, r, func(ctx context.Context, root, base, bundle, kernel, entry string, out io.Writer) error {
		return d.serve(ctx, root, base, bundle, kernel, entry, writerFunc(func(p []byte) (int, error) {
			if !free.Load() {
				t.Error("published a URL for a busy port")
			}
			return out.Write(p)
		}))
	})
	if got := checks.Load(); got != 4 {
		t.Fatal("expected three attempts and a last check", got)
	}
	for boots := range statusVisits {
		r.checkIdle(t, boots)
		s.expect(t, s.request(), demandVerified)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkIdle(t, statusVisits)
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("the wait changed the preparation")
	}
}

// The wait is an option with a fixed limit inside the minute of the call.
func TestStatusDemandWaitLimit(t *testing.T) {
	if d := newStatusDemand(3, false, false); d.wait != 0 || d.visits != 3 || d.limit != time.Minute || d.idle != 0 || d.life != 0 {
		t.Error("changed the default call", d.wait, d.visits, d.limit, d.idle, d.life)
	}
	if d := newStatusDemand(3, true, false); d.wait != 35*time.Second || d.visits != 3 || d.limit != time.Minute || d.idle != 0 {
		t.Error("wrong limits for a wait", d.wait, d.visits, d.limit, d.idle)
	}
}

// A wait that fails publishes nothing, frees the port and the journal, and
// leaves the preparation as it was. Only a port in use is called busy.
func TestStatusDemandWaitRefusals(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	for _, tc := range []struct {
		name   string
		want   error
		checks int32 // zero if the number depends on time
	}{
		{"deadline", ErrStatusPortBusy, 0},
		{"expired before a bind", context.DeadlineExceeded, 1},
		{"expired after a check", context.DeadlineExceeded, 1},
		{"expired after a bind", context.DeadlineExceeded, 2},
		{"end of the session", context.DeadlineExceeded, 1},
		{"canceled", context.Canceled, 2},
		{"changed checkout", composeplan.ErrIdentity, 2},
		{"changed after a bind", composeplan.ErrIdentity, 2},
		{"replaced disk", errStatusEvidence, 3},
		{"other error", syscall.EACCES, 1},
		{"listener", ErrStatusPortBusy, 1},
		{"late listener", ErrStatusPortBusy, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, fakeStored)
			r.power = func() (powerState, error) {
				t.Error("refused call reached the launcher")
				return steadyPower()
			}
			before := r.evidence(t)
			compose, disk := filepath.Join(r.root, "compose.yaml"), filepath.Join(r.journal, "volume.img")
			_, restore := keepFile(t, compose)
			journalInfo, err := os.Stat(r.journal)
			if err != nil {
				t.Fatal(err)
			}
			aside := filepath.Join(physicalTemp(t), "volume.img")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			release := func() {}
			switch tc.name {
			case "expired after a check", "expired after a bind", "changed after a bind", "listener":
			default:
				release = bindPort(t, r.port)
			}
			var held *net.TCPListener
			listen := func() {
				var err error
				if held, err = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: r.port}); err != nil {
					t.Error(err)
				}
			}
			if tc.name == "listener" {
				listen()
			}
			d, checks := r.waiting(func(wait context.Context, check int) {
				switch tc.name {
				case "expired before a bind":
					<-wait.Done()
				case "expired after a bind":
					if check == 2 {
						<-wait.Done()
					}
				}
				if check != 2 {
					return
				}
				switch tc.name {
				case "canceled":
					cancel()
				case "changed checkout", "changed after a bind":
					writeTrialFile(t, compose, []byte("services: {}\n"))
				case "replaced disk":
					// The checks during the wait do not read the disk.
					if err := swapFile(disk, aside); err != nil {
						t.Error(err)
					}
					release()
				case "late listener":
					release()
					listen()
				}
			})
			switch tc.name {
			case "deadline":
				d.wait = 1200 * time.Millisecond
			case "expired before a bind":
				d.wait = 50 * time.Millisecond
			case "expired after a check":
				d.wait = 2 * time.Second
				// The wait ends between a check that passed and the first
				// bind. The port is free, so nothing may call it busy.
				d.reclaim = func(ctx context.Context, service forward.Service, port int, validate func() error) (demandPort, error) {
					return reclaimDemand(ctx, service, port, func() error {
						checks.Add(1)
						if err := validate(); err != nil {
							return err
						}
						if err := ctx.Err(); err != nil {
							t.Error("the wait ended before the check passed", err)
						}
						<-ctx.Done()
						return nil
					})
				}
			case "expired after a bind":
				d.wait = 2 * time.Second
			case "end of the session", "other error":
				// Reclaim cannot be made to fail like this on request.
				d.reclaim = func(_ context.Context, _ forward.Service, _ int, validate func() error) (demandPort, error) {
					checks.Add(1)
					if err := validate(); err != nil {
						return nil, err
					}
					if tc.name == "end of the session" {
						cancel()
					}
					return nil, tc.want
				}
			}
			err = d.serve(ctx, r.root, r.base, bundle, kernel, r.entry, writerFunc(func([]byte) (int, error) {
				t.Error("refused call published a URL")
				return 0, io.ErrClosedPipe
			}))
			if !errors.Is(err, tc.want) || errors.Is(err, ErrStatusPortBusy) != (tc.want == ErrStatusPortBusy) {
				t.Fatal("wrong reason for a failed wait", err)
			}
			if got := checks.Load(); tc.checks != 0 && got != tc.checks {
				t.Fatal("wrong number of checks", got, tc.checks)
			}
			if held != nil {
				if !errors.Is(err, proxy.ErrPortInUse) {
					t.Fatal("expected an active listener", err)
				}
				// The one connection that found the listener carries no data.
				if err := held.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				conn, err := held.Accept()
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				if data, err := io.ReadAll(conn); err != nil || len(data) != 0 {
					t.Fatal("sent data to another listener", len(data), err)
				}
				if err := held.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
					t.Fatal(err)
				}
				if other, err := held.Accept(); err == nil {
					other.Close()
					t.Fatal("tried an active listener again")
				}
				if err := held.Close(); err != nil {
					t.Fatal(err)
				}
			}
			release()
			r.checkIdle(t, 0)

			// Undo only the change that this test made.
			switch tc.name {
			case "changed checkout", "changed after a bind":
				restore()
			case "replaced disk":
				if err := errors.Join(os.Rename(aside, disk), os.Chtimes(r.journal, time.Time{}, journalInfo.ModTime())); err != nil {
					t.Fatal(err)
				}
			}
			r.checkStored(t, r.entry)
			if r.evidence(t) != before {
				t.Fatal("refusal changed the preparation")
			}
		})
	}
}

// A file that is replaced while the call takes the port must keep the URL
// private, even with the same bytes.
func TestStatusDemandReserved(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	for _, tc := range []struct{ name, file string }{
		{"disk", "volume.img"},
		{"journal", "volume-00000001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, fakeStored)
			before := r.evidence(t)
			info, err := os.Stat(r.journal)
			if err != nil {
				t.Fatal(err)
			}
			path, aside := filepath.Join(r.journal, tc.file), filepath.Join(physicalTemp(t), tc.file)
			d := r.demand()
			d.power = func() (powerState, error) {
				t.Error("replaced file reached the launcher")
				return steadyPower()
			}
			d.reserve = func(service forward.Service, port int) (demandPort, error) {
				p, err := reserveDemand(service, port)
				if err := swapFile(path, aside); err != nil {
					t.Error(err)
				}
				return p, err
			}
			err = d.serve(t.Context(), r.root, r.base, bundle, kernel, r.entry, writerFunc(func([]byte) (int, error) {
				t.Error("published a URL for a replaced file")
				return 0, io.ErrClosedPipe
			}))
			if !errors.Is(err, errStatusEvidence) {
				t.Fatal("expected a replaced file", err)
			}
			r.checkIdle(t, 0)
			if err := errors.Join(os.Rename(aside, path), os.Chtimes(r.journal, time.Time{}, info.ModTime())); err != nil {
				t.Fatal(err)
			}
			r.checkStored(t, r.entry)
			if r.evidence(t) != before {
				t.Fatal("refusal changed the preparation")
			}
		})
	}
}

// The listener must answer before the URL is out. A URL that did not get
// out completely must stop working, even if somebody already used it.
func TestStatusDemandPublication(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	// The same error means a busy port only while the call takes the port.
	errSink := fmt.Errorf("closed sink: %w", syscall.EADDRINUSE)
	for _, tc := range []struct {
		name   string
		result func(size int) (int, error)
	}{
		{"short", func(size int) (int, error) { return size - 1, nil }},
		{"failed", func(int) (int, error) { return 0, errSink }},
		{"late error", func(size int) (int, error) { return size, errSink }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, fakeStored)
			before := r.evidence(t)
			r.power = func() (powerState, error) {
				t.Error("withdrawn URL reached the launcher")
				return steadyPower()
			}
			var early net.Conn
			writes := 0
			sink := writerFunc(func(p []byte) (int, error) {
				writes++
				host, target := splitDemandURL(t, r, string(p))
				if got, err := exchange(host, "GET / HTTP/1.1\r\nHost: "+host+"\r\n\r\n"); err != nil || got != demandMissing {
					t.Errorf("listener not ready: %q %v", got, err)
				}
				r.checkIdle(t, 0)
				var err error
				if early, err = net.DialTimeout("tcp4", host, 2*time.Second); err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(early, "GET "+target+" HTTP/1.1\r\nHost: "+host+"\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				return tc.result(len(p))
			})
			err := r.demand().serve(t.Context(), r.root, r.base, bundle, kernel, r.entry, sink)
			if !errors.Is(err, errStatusPublish) || tc.name != "short" && !errors.Is(err, errSink) || writes != 1 {
				t.Fatal("expected a failed publication", err, writes)
			}
			if errors.Is(err, ErrStatusPortBusy) {
				t.Fatal("reported a busy port after the publication", err)
			}
			defer early.Close()
			if err := early.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if data, err := io.ReadAll(early); len(data) != 0 || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("early request got %q %v", data, err)
			}
			r.checkIdle(t, 0)
			r.checkStored(t, r.entry)
			if r.evidence(t) != before {
				t.Fatal("failed publication changed the preparation")
			}
		})
	}
}

// A canceled owner leaves nothing behind. The next one gets the same port
// and another URL.
func TestStatusDemandTakeover(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	before := r.evidence(t)
	first := startDemand(t, r, func(ctx context.Context, root, base, bundle, kernel, entry string, out io.Writer) error {
		return ServeStatus(ctx, root, base, bundle, kernel, entry, statusVisits, false, false, out)
	})
	first.cancel()
	if err := first.wait(t); !errors.Is(err, context.Canceled) {
		t.Fatal("expected a canceled owner", err)
	}
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("canceled owner changed the preparation")
	}
	next := startDemand(t, r, r.demand().serve)
	if next.host != first.host || next.target == first.target {
		t.Fatal("expected the same port and a fresh path")
	}
	next.expect(t, first.request(), demandMissing)
	r.checkIdle(t, 0)
	for range statusVisits {
		next.expect(t, next.request(), demandVerified)
	}
	if err := next.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkIdle(t, statusVisits)
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("the next owner changed the preparation")
	}
}

// lostPort holds a real reservation whose listener fails on request.
type lostPort struct {
	demandPort
	lost chan error
}

func (p lostPort) Wait() error {
	stopped := make(chan error, 1)
	go func() { stopped <- p.demandPort.Wait() }()
	select {
	case err := <-p.lost:
		return err
	case err := <-stopped:
		return err
	}
}

// replyConn is one end of a pipe. The test decides what a write and a new
// deadline do.
type replyConn struct {
	net.Conn
	write func([]byte) (int, error)
	limit func(time.Time) error
}

func (c *replyConn) Write(p []byte) (int, error)         { return c.write(p) }
func (c *replyConn) SetDeadline(at time.Time) error      { return c.limit(at) }
func (c *replyConn) SetWriteDeadline(at time.Time) error { return c.limit(at) }

func newReplyConn(t *testing.T) *replyConn {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() {
		server.Close()
		client.Close()
	})
	return &replyConn{Conn: server, write: server.Write, limit: server.SetWriteDeadline}
}

func checkReleased(t *testing.T, visit statusVisit) {
	t.Helper()
	select {
	case <-visit.done:
	default:
		t.Fatal("the handler was not released")
	}
}

// The read can succeed just before the owner is canceled or runs out of
// time. The removal of the copy leaves room for that.
func TestStatusDemandCanceled(t *testing.T) {
	errRead := errors.New("failed read")
	for _, tc := range []struct {
		name          string
		failure, want error
		writes        int
	}{
		{"canceled", nil, context.Canceled, 0},
		{"expired", nil, context.DeadlineExceeded, 0},
		{"failed", errRead, errRead, 0},
		// The whole reply goes out, but the owner is canceled by then.
		{"written", nil, context.Canceled, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end := time.Now().Add(time.Hour)
			if tc.name == "expired" {
				end = time.Unix(1, 0)
			}
			ctx, cancel := context.WithDeadline(t.Context(), end)
			defer cancel()
			if tc.name == "canceled" || tc.name == "failed" {
				cancel()
			}
			writes, conn := 0, newReplyConn(t)
			conn.write = func(p []byte) (int, error) {
				writes++
				cancel()
				return len(p), nil
			}
			var o statusOffer
			o.busy.Store(true)
			visit := statusVisit{conn: conn, done: make(chan struct{})}
			if err := o.finish(ctx, visit, tc.failure, true); !errors.Is(err, tc.want) {
				t.Fatal("expected a canceled owner", err)
			}
			if writes != tc.writes {
				t.Fatal("wrong number of replies", writes)
			}
			if tc.writes == 0 && !o.busy.Load() {
				t.Fatal("a canceled owner admits another request")
			}
			checkReleased(t, visit)
		})
	}
}

// endingContext only announces a deadline. It never ends by itself, so the
// test does not depend on time.
type endingContext struct {
	context.Context
	at time.Time
}

func (c endingContext) Deadline() (time.Time, bool) { return c.at, true }

// A reply may not outlast the owner or the limit of one connection.
func TestStatusDemandReplyDeadline(t *testing.T) {
	for _, tc := range []struct {
		name string
		left time.Duration
	}{
		{"owner", statusRequestLimit / 4},
		{"connection", time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var limit time.Time
			conn := newReplyConn(t)
			conn.write = func(p []byte) (int, error) { return len(p), nil }
			conn.limit = func(at time.Time) error {
				limit = at
				return nil
			}
			start := time.Now()
			ctx := endingContext{t.Context(), start.Add(tc.left)}
			var o statusOffer
			visit := statusVisit{conn: conn, done: make(chan struct{})}
			if err := o.finish(ctx, visit, nil, false); err != nil {
				t.Fatal(err)
			}
			first, last := start.Add(statusRequestLimit), time.Now().Add(statusRequestLimit)
			if ctx.at.Before(first) {
				first, last = ctx.at, ctx.at
			}
			if limit.Before(first) || limit.After(last) {
				t.Fatal("wrong reply deadline", limit.Sub(start))
			}
			checkReleased(t, visit)
		})
	}
}

// A client that never reads must not delay a canceled owner.
func TestStatusDemandBlockedReply(t *testing.T) {
	errRead := errors.New("failed read")
	for _, tc := range []struct {
		name          string
		failure, want error
	}{
		{"verified", nil, context.Canceled},
		{"failed", errRead, errRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn, started := newReplyConn(t), make(chan struct{})
			conn.write = func(p []byte) (int, error) {
				close(started)
				return conn.Conn.Write(p)
			}
			// Drop every future deadline. Only an interruption can then end
			// the write.
			conn.limit = func(at time.Time) error {
				if at.After(time.Now()) {
					return nil
				}
				return conn.Conn.SetWriteDeadline(at)
			}
			var o statusOffer
			visit := statusVisit{conn: conn, done: make(chan struct{})}
			result := make(chan error, 1)
			go func() { result <- o.finish(ctx, visit, tc.failure, false) }()
			select {
			case <-started:
			case err := <-result:
				t.Fatal("returned without a reply", err)
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, tc.want) {
					t.Fatal("expected an interrupted reply", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the reply still blocks a canceled owner")
			}
			checkReleased(t, visit)
		})
	}
}

// Every case ends the owner before a second boot could hide the failure.
// The boots count the guests that got a challenge.
func TestStatusDemandFailures(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	errLost := errors.New("reservation lost")
	for _, tc := range []struct {
		name  string
		mode  uint32
		want  error
		reply string
		boots int
	}{
		{"deadline", fakeStored, context.DeadlineExceeded, "", 0},
		{"cancel boot", fakeSilent, context.Canceled, "", 1},
		{"lost port", fakeSilent, errLost, "", 1},
		{"replaced source", fakeStored, errStatusEvidence, demandFailed, 0},
		{"replaced before launch", fakeStored, errStatusEvidence, demandFailed, 0},
		{"replaced journal", fakeStored, errStatusEvidence, demandFailed, 0},
		{"replaced during boot", fakeStored, errStatusEvidence, demandFailed, 1},
		{"changed between visits", fakeStored, composeplan.ErrIdentity, demandFailed, 1},
		{"changed during boot", fakeStored, composeplan.ErrIdentity, demandFailed, 0},
		{"suspend", fakeStored, nil, demandFailed, 1},
		{"other record", fakeOther, errStatusReply, demandFailed, 1},
		{"lost reply", fakeLost, nil, demandFailed, 1},
		{"unclean exit", fakeUnclean, nil, demandFailed, 1},
		{"lost client", fakeStored, nil, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, tc.mode)
			before := r.evidence(t)
			compose, saved := filepath.Join(r.root, "compose.yaml"), filepath.Join(r.journal, "volume.img")
			if tc.name == "replaced journal" {
				saved = filepath.Join(r.journal, "volume-00000001")
			}
			_, restore := keepFile(t, compose)
			journalInfo, err := os.Stat(r.journal)
			if err != nil {
				t.Fatal(err)
			}
			aside := filepath.Join(physicalTemp(t), "original")
			changeCheckout := func() { writeTrialFile(t, compose, []byte("services: {}\n")) }
			// The same bytes in another file are not the original.
			replaceSaved := func() {
				if err := swapFile(saved, aside); err != nil {
					t.Error(err)
				}
			}

			d := r.demand()
			port := make(chan error, 1)
			client := make(chan *net.TCPConn, 1)
			var once sync.Once
			var samples atomic.Int32
			d.power = func() (powerState, error) {
				samples.Add(1)
				state, err := steadyPower()
				switch tc.name {
				case "suspend":
					// The Mac stays awake. Only the sampled time changes.
					if r.booted() != 0 {
						state.wake = "later"
					}
				case "changed during boot":
					once.Do(changeCheckout)
				case "replaced before launch", "replaced journal":
					// The first sample comes after the copy and before launch.
					once.Do(replaceSaved)
				case "replaced during boot":
					// The guest has its challenge, so only the last check is left.
					if r.booted() != 0 {
						once.Do(replaceSaved)
					}
				case "lost client":
					once.Do(func() {
						// Reset the connection, so that no reply can be sent.
						conn := <-client
						if err := errors.Join(conn.SetLinger(0), conn.Close()); err != nil {
							t.Error(err)
						}
					})
				}
				return state, err
			}
			switch tc.name {
			case "deadline":
				d.limit = 5 * time.Second
			case "lost port":
				d.reserve = func(service forward.Service, number int) (demandPort, error) {
					p, err := reserveDemand(service, number)
					return lostPort{p, port}, err
				}
			}
			s := startDemand(t, r, d.serve)

			var pid int
			switch tc.name {
			case "deadline":
				// Nobody asks, so the owner must end by itself.
			case "cancel boot", "lost port":
				reply := make(chan string, 1)
				go func() {
					got, _ := exchange(s.host, s.request())
					reply <- got
				}()
				for pid = r.booted(); pid == 0; pid = r.booted() {
					select {
					case <-s.done:
						t.Fatal("ended before the boot", s.err, r.fault())
					case <-time.After(5 * time.Millisecond):
					}
				}
				if tc.name == "lost port" {
					port <- errLost
				} else {
					s.cancel()
				}
				if got := <-reply; got != tc.reply {
					t.Fatalf("interrupted visit got %q", got)
				}
			case "lost client":
				conn, err := net.DialTimeout("tcp4", s.host, 2*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if _, err := io.WriteString(conn, s.request()); err != nil {
					t.Fatal(err)
				}
				client <- conn.(*net.TCPConn)
			default:
				switch tc.name {
				case "replaced source":
					replaceSaved()
				case "changed between visits":
					s.expect(t, s.request(), demandVerified)
					samples.Store(0)
					changeCheckout()
				}
				s.expect(t, s.request(), tc.reply)
			}
			err = s.wait(t)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed owner", err, r.fault())
			}
			if pid != 0 {
				if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
					t.Fatal("launcher still running", err)
				}
			}
			switch tc.name {
			case "deadline", "replaced source", "changed between visits":
				if samples.Load() != 0 {
					t.Fatal("an idle or changed source reached the launcher")
				}
			case "replaced before launch", "replaced journal", "changed during boot":
				// A started launcher would cause more samples.
				if samples.Load() != 1 {
					t.Fatal("a changed source started the launcher", samples.Load())
				}
			}
			r.checkIdle(t, tc.boots)

			// Undo only the change that this test made.
			switch tc.name {
			case "changed between visits", "changed during boot":
				restore()
			case "replaced source", "replaced before launch", "replaced journal", "replaced during boot":
				if err := os.Rename(aside, saved); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(r.journal, time.Time{}, journalInfo.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			r.checkStored(t, r.entry)
			if r.evidence(t) != before {
				t.Fatal("failed owner changed the preparation")
			}
			if tc.mode == fakeStored {
				if err := r.read(t.Context()); err != nil {
					t.Fatal("source not readable by the next owner", err, r.fault())
				}
			}
		})
	}
}

// newStatusVM builds the real status files and stores a record in a real
// guest. The caller sets power before it reads the record.
func newStatusVM(t *testing.T) statusReader {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	kernel, err := filepath.EvalSymlinks(os.Getenv("STACKFORK_VM_INPUTS"))
	if err != nil {
		t.Fatal("set STACKFORK_VM_INPUTS to the verified kernel and module directory", err)
	}
	formatter := os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(formatter) {
		t.Fatal("expected an absolute mke2fs path")
	}
	bundle := filepath.Join(physicalTemp(t), "bundle")
	if out, err := exec.CommandContext(ctx, "../../../scripts/build-guest-trial.sh", "--status", bundle, formatter).CombinedOutput(); err != nil {
		t.Fatalf("build status trial: %v\n%s", err, out)
	}
	// The script pins these files in its own helper. Pin the same files here.
	saved := [...]string{initPin, launcherPin, blankPin}
	t.Cleanup(func() { initPin, launcherPin, blankPin = saved[0], saved[1], saved[2] })
	for name, pin := range map[string]*string{"init": &initPin, "launcher": &launcherPin, "blank.img": &blankPin} {
		data, err := os.ReadFile(filepath.Join(bundle, name))
		if err != nil {
			t.Fatal(err)
		}
		*pin = digest(data)
	}

	r := statusReader{
		statusTrial: newStatusTrial(t), bundle: bundle, kernel: kernel,
		entry: statusClaims[1].encoded, temp: physicalTemp(t),
	}
	if err := createStatus(ctx, r.root, r.base, bundle, kernel, r.entry, macPower); err != nil {
		t.Fatal(err)
	}
	r.checkStored(t, r.entry)
	return r
}

// countBoots makes this reader record every private copy that a boot samples
// the host power state beside. The result returns their number so far.
func (r *statusReader) countBoots(t *testing.T) func() int {
	var mu sync.Mutex
	copies := map[string]bool{}
	r.power = func() (powerState, error) {
		found, err := filepath.Glob(filepath.Join(r.temp, "sf-read-*"))
		if err != nil || len(found) != 1 {
			t.Error("expected one private copy during a boot", found, err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, path := range found {
			copies[path] = true
		}
		return macPower()
	}
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(copies)
	}
}

// Wake two real guests through one URL. Another owner then reads the same
// disk.
func TestStatusDemandVM(t *testing.T) {
	r := newStatusVM(t)
	before := r.evidence(t)

	boots := r.countBoots(t)
	checkBoots := func(want int) {
		t.Helper()
		r.checkRemoved(t)
		if got := boots(); got != want {
			t.Fatal("wrong number of guests", got, want)
		}
	}
	s := startDemand(t, r, r.demand().serve)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 30 * time.Second}
	for boots := range statusVisits {
		s.expect(t, "HEAD "+s.target+" HTTP/1.1\r\nHost: "+s.host+"\r\n\r\n", demandMissing)
		checkBoots(boots)
		res, err := client.Get("http://" + s.host + s.target)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 100))
		if err := errors.Join(err, res.Body.Close()); err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusOK || string(body) != "status record verified\n" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected reply %d %q", res.StatusCode, body)
		}
		checkBoots(boots + 1)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("a visit changed the preparation")
	}
	if err := ReadStatus(t.Context(), r.root, r.base, r.bundle, r.kernel, r.entry); err != nil {
		t.Fatal("source not readable by the next owner", err)
	}
	if r.evidence(t) != before {
		t.Fatal("the next owner changed the preparation")
	}
}
