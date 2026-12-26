package dashboard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/redact"
	"github.com/pedropinheiro75/stackfork/internal/secretstore"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// The logs of a branch are one stream with the lines of its containers and of its
// local apps: GET /api/logs?project=P[&tail=500][&follow=1]. The values of its
// secrets are masked in the bytes as they come, before anything looks at a line,
// and no log goes out while one of them is unknown (design D11).

// logLine is one line of the answer, as JSON.
type logLine struct {
	// Service is the name in the inventory, host:web for a local app. It is empty
	// for what docker says by itself.
	Service string `json:"service,omitempty"`
	// Time is when the line was written, in UTC and with nine digits, so it sorts as
	// text.
	Time string `json:"time,omitempty"`
	// Before says that the line was written at Time or before: the file of a local
	// app has no times, and only its last line has the time of the file.
	Before bool   `json:"before,omitempty"`
	Text   string `json:"text"`
	part   int    // of a line that was cut, see cutLine
}

const logTime = "2006-01-02T15:04:05.000000000Z"

// logPause is how long a stream waits before it looks again at a file, or at a
// branch that stopped, and how long its reader has to take a write. A var so that
// tests do not wait.
var logPause = struct{ file, branch, write time.Duration }{500 * time.Millisecond, 2 * time.Second, 15 * time.Second}

// maxLogTail is more than the page shows.
const maxLogTail = 10000

// handleLogs serves GET /api/logs. With follow=1 the stream ends when the reader
// goes, or the dashboard stops. At most maxLogStreams run at once.
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	project, follow := q.Get("project"), q.Get("follow") == "1"
	if project == "" {
		http.Error(w, "project is required", http.StatusBadRequest)
		return
	}
	tail, err := strconv.Atoi(cmp.Or(q.Get("tail"), "500"))
	if err != nil || tail < 0 || tail > maxLogTail {
		http.Error(w, "invalid tail", http.StatusBadRequest)
		return
	}
	instanceDir, root, _, _, err := s.resolveInstance(project)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	select {
	case s.logSlots <- struct{}{}:
		defer func() { <-s.logSlots }()
	default:
		http.Error(w, "too many concurrent log streams", http.StatusTooManyRequests)
		return
	}
	mask, info, err := newLogMask(instanceDir)
	if err != nil {
		s.hideLogs(w, root, err)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	out := newLogStream(ctx, cancel, w)
	out.mask = mask
	go func() {
		select {
		case <-s.done:
			cancel()
			out.rc.SetWriteDeadline(time.Now()) //nolint:errcheck // a write that waits for its reader ends now
		case <-ctx.Done():
		}
	}()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close") // the deadlines are for this answer only
	w.WriteHeader(http.StatusOK)
	out.send(nil) // the reader knows at once that the logs are open
	var sources sync.WaitGroup
	if configPath := filepath.Join(instanceDir, "compose.json"); hasServices(configPath) {
		sources.Go(func() {
			s.containerLogs(ctx, out, project, []string{"compose", "-p", project, "--project-directory", root,
				"--env-file", os.DevNull, "-f", configPath, "--profile", "*"}, mask.containers(project), tail, follow)
		})
	}
	for name := range info.HostProcs {
		sources.Go(func() {
			hostLog{out: out, dir: instanceDir, app: name, secrets: mask.secrets, tail: tail, follow: follow}.read(ctx)
		})
	}
	sources.Wait()
}

// logMask has the values that a stream masks. The branch can start again with other
// ones while somebody reads: then the stream ends before the next line goes out, and
// the page opens a new one.
type logMask struct {
	dir     string
	secrets []redact.Secret
	files   string // what a start or a change of the variables writes
	cached  lifecycle.SecretValues
}

func newLogMask(dir string) (*logMask, *state.Manifest, error) {
	m := &logMask{dir: dir}
	info, err := m.read()
	return m, info, err
}

// read gets the values. It looks at the files first, so a change meanwhile is seen
// the next time.
func (m *logMask) read() (info *state.Manifest, err error) {
	m.files, m.cached = m.look()
	info, err = state.ReadManifest(filepath.Join(m.dir, "manifest.json"))
	if err == nil && info == nil {
		err = os.ErrNotExist
	}
	if err == nil {
		m.secrets, err = lifecycle.LogSecrets(m.dir, info)
	}
	return info, err
}

func (m *logMask) look() (files string, cached lifecycle.SecretValues) {
	paths := []string{filepath.Join(m.dir, "manifest.json"), filepath.Join(m.dir, state.EnvOverridesFile), filepath.Join(m.dir, lifecycle.SecretsGivenFile)}
	if p, err := config.Path(); err == nil {
		paths = append(paths, p)
	}
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil {
			files += fi.ModTime().String()
		}
		files += "|"
	}
	cached, _ = lifecycle.CachedSecrets(m.dir)
	return files, cached
}

// holds says that the values are still the ones of the branch.
func (m *logMask) holds() bool {
	files, cached := m.look()
	if files == m.files && maps.Equal(cached, m.cached) {
		return true
	}
	now := logMask{dir: m.dir}
	if _, err := now.read(); err != nil || !slices.Equal(now.secrets, m.secrets) {
		return false
	}
	m.files, m.cached = now.files, now.cached
	return true
}

// containers gives the values for the lines of the containers: the ones of the branch,
// and the ones that the containers have now. They can have earlier ones.
func (m *logMask) containers(project string) func(context.Context) (lifecycle.ContainerValues, error) {
	return func(ctx context.Context) (lifecycle.ContainerValues, error) {
		info, err := state.ReadManifest(filepath.Join(m.dir, "manifest.json"))
		if err != nil || info == nil {
			return lifecycle.ContainerValues{}, cmp.Or(err, os.ErrNotExist)
		}
		v, err := lifecycle.ContainerSecrets(ctx, project, m.dir, info, m.secrets)
		v.Secrets = slices.Concat(m.secrets, v.Secrets)
		return v, err
	}
}

// hiddenLog is the line in place of the log of a service that can have a value that
// nobody can mask. do is what makes its log start again.
func hiddenLog(service string, secrets []string, do string) logLine {
	return logLine{Service: service, Time: time.Now().UTC().Format(logTime), Text: "stackfork hides this log. It can have an earlier value of " +
		strings.Join(secrets, ", ") + ", and nobody knows that value any more. " + do + " to see its log."}
}

// hiddenLogs is the card that the page shows in place of the logs.
type hiddenLogs struct {
	Repo   string
	Rows   []secretView
	Why    []string // what a check alone does not solve
	Vault  bool     // 1Password can ask the person
	Locked bool     // it was asked, and it was locked
}

// hideLogs refuses to show a log that cannot be masked without a prompt (design
// D11). The answer is the card with the secrets and the button that checks them.
func (s *Server) hideLogs(w http.ResponseWriter, root string, why error) {
	card := hiddenLogs{Repo: cmp.Or(identity.MainRepoOf(root), root), Why: strings.Split(why.Error(), "\n")}
	if errors.Is(why, lifecycle.ErrCheckSecrets) {
		card.Why = card.Why[1:] // the card says this one itself
	}
	rows, _ := s.secretRows(card.Repo) //nolint:errcheck // the card says enough without them
	for _, r := range rows {
		card.Rows = append(card.Rows, secretView{secretJSON: r, Chip: secretChip(r)})
		if strings.HasPrefix(r.Reference, "op://") {
			card.Vault, card.Locked = true, card.Locked || r.Status == string(secretstore.Locked)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Stackfork-Needs", "secret-check")
	w.WriteHeader(http.StatusConflict)
	indexTemplate.ExecuteTemplate(w, "logs-hidden", card) //nolint:errcheck // client gone
}

// hasServices tells a branch that has containers from one with local apps only,
// where `docker compose` would answer with an error.
func hasServices(configPath string) bool {
	var config struct {
		Services map[string]json.RawMessage `json:"services"`
	}
	b, err := os.ReadFile(configPath)
	return err == nil && json.Unmarshal(b, &config) == nil && len(config.Services) > 0
}

// logStream writes to one reader. The containers and every local app write to it
// at the same time.
type logStream struct {
	ctx  context.Context
	stop func()
	w    http.ResponseWriter
	rc   *http.ResponseController
	mask *logMask
	mu   sync.Mutex
}

func newLogStream(ctx context.Context, stop func(), w http.ResponseWriter) *logStream {
	return &logStream{ctx: ctx, stop: stop, w: w, rc: http.NewResponseController(w)}
}

// send writes lines. The stream ends when the reader is gone, or does not read: one
// that waits for ever would keep its place among the maxLogStreams.
func (o *logStream) send(lines []logLine) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, l := range lines {
		enc.Encode(l) //nolint:errcheck // a buffer takes everything
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.mask != nil && !o.mask.holds() {
		o.stop()
		return
	}
	o.rc.SetWriteDeadline(time.Now().Add(logPause.write)) //nolint:errcheck // a writer without one never waits
	if o.ctx.Err() != nil {                               // after the deadline: whoever stops the stream sets an earlier one
		return
	}
	_, err := o.w.Write(b.Bytes())
	if err == nil {
		err = o.rc.Flush()
	}
	if err != nil {
		o.stop()
	}
}

// cutLine is one line of a log.
type cutLine struct {
	text string
	more bool // it goes on with the one before, which was longer than maxLogLine
}

// logCutter masks the values of the secrets in what is written to it, cuts it into
// lines, and gives take the ones that each write completes.
type logCutter struct {
	mask *redact.Writer
	rest []byte
	more bool
	take func(lines []cutLine)
}

func newLogCutter(secrets []redact.Secret, take func(lines []cutLine)) *logCutter {
	l := &logCutter{take: take}
	l.mask = redact.NewWriter(writerFunc(l.cut), secrets)
	return l
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func (l *logCutter) Write(p []byte) (int, error) { return l.mask.Write(p) }

// maxLogLine ends a line that has no end, such as the picture in base64 that an app
// prints.
const maxLogLine = 64 << 10

func (l *logCutter) cut(p []byte) (int, error) {
	l.rest = append(l.rest, p...)
	var lines []cutLine
	for {
		end, skip := bytes.IndexByte(l.rest, '\n'), 1
		if end < 0 || end > maxLogLine {
			if len(l.rest) <= maxLogLine {
				break
			}
			for end, skip = maxLogLine, 0; end > maxLogLine-utf8.UTFMax && !utf8.RuneStart(l.rest[end]); end-- {
			}
		}
		lines = append(lines, cutLine{string(bytes.TrimSuffix(l.rest[:end], []byte("\r"))), l.more})
		l.rest, l.more = l.rest[end+skip:], skip == 0
	}
	l.rest = bytes.Clone(l.rest) // what went out does not stay in memory
	if len(lines) > 0 {
		l.take(lines)
	}
	return len(p), nil
}

// Close gives the last line, which has no end.
func (l *logCutter) Close() {
	l.mask.Close() //nolint:errcheck // cut never fails
	l.last()
}

// Drop is Close for a log that breaks off: what can be the start of a value stays out.
func (l *logCutter) Drop() {
	l.mask.Drop()
	l.last()
}

func (l *logCutter) last() {
	if len(l.rest) > 0 {
		l.take([]cutLine{{string(l.rest), l.more}})
		l.rest = nil
	}
}

// logParts puts a long line together again. Docker cuts what an app writes every
// 16 KiB, and there is a time before each part. A value that lies over such a place
// would come in two pieces, and no mask knows those.
type logParts struct {
	to   io.Writer
	held []byte // can be a time, or has one at its end
	left int    // bytes until the part ends, -1 in a line without a time
	in   bool   // the line has a time: held can only be the one of the next part
}

const (
	dockerPart = 16 << 10
	dockerTime = "2006-01-02T15:04:05.000000000Z " // with the space after it
)

func (p *logParts) Write(b []byte) (int, error) {
	out := make([]byte, 0, len(p.held)+len(b))
	for _, c := range b {
		switch {
		case c == '\n':
			out = append(append(out, p.held...), c)
			p.held, p.left, p.in = p.held[:0], 0, false
		case p.left != 0:
			out = append(out, c)
			p.left = max(-1, p.left-1)
		default:
			p.held = append(p.held, c)
			n := len(p.held) - len(dockerTime)
			isTime := false
			if n >= 0 && c == ' ' {
				_, err := time.Parse(dockerTime, string(p.held[n:]))
				isTime = err == nil
			}
			if isTime && p.in {
				p.held, p.left = p.held[:0], dockerPart
			} else if isTime || p.in && n >= 0 || n > 512 { // the name of a service is shorter
				out = append(out, p.held...)
				p.held, p.left, p.in = p.held[:0], -1, isTime
				if isTime {
					p.left = dockerPart
				}
			}
		}
	}
	if _, err := p.to.Write(out); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (p *logParts) Close() {
	p.to.Write(p.held) //nolint:errcheck // logCutter never fails
	p.held = nil
}

// containerLog follows the containers of a branch for one reader.
type containerLog struct {
	out  *logStream
	base []string // docker compose -p PROJECT and so on

	mu      sync.Mutex
	secrets []redact.Secret
	unknown map[string][]string // services with a value that nobody can mask: their lines stay out
	note    string              // what docker said last by itself
	opened  string              // when this began
	newest  map[string]string   // the time of the newest line of each service
	last    string              // and of all of them
	// Docker leaves lines out when a container starts again, see fill.
	filling bool
	ended   map[string]string // services that ended, with the time of their newest line then
	again   map[string]string // the same, for an end since fill asked
	sent    map[sentLine]bool // what came from them since
}

// sentLine is a line that went out, without its text: it can be long.
type sentLine struct {
	service, time string
	part          int
	text          uint64
}

var sentSeed = maphash.MakeSeed()

// maxSent is how many of them a stream remembers, and fillTries how often it asks for
// the lines that are missing.
const (
	maxSent   = 20000
	fillTries = 5
)

func newContainerLog(out *logStream, base []string) *containerLog {
	return &containerLog{out: out, base: base, opened: time.Now().Add(-time.Minute).UTC().Format(logTime), // docker has a clock of its own
		newest: map[string]string{}, ended: map[string]string{}, again: map[string]string{}, sent: map[sentLine]bool{}}
}

// containerLogs sends what the containers wrote, and with follow what they write
// next. docker ends when nothing runs any more: then this waits until the branch
// runs again, and goes on after the last line. values are what to mask, and are asked
// for each time: without them no line goes out.
func (s *Server) containerLogs(ctx context.Context, out *logStream, project string, base []string, values func(context.Context) (lifecycle.ContainerValues, error), tail int, follow bool) {
	c := newContainerLog(out, base)
	var fills sync.WaitGroup
	defer fills.Wait()
	for {
		if v, err := values(ctx); err != nil {
			c.say(err.Error())
		} else {
			args := []string{"--tail", strconv.Itoa(tail)}
			for _, service := range slices.Sorted(maps.Keys(v.Unknown)) {
				if c.unknown[service] == nil {
					out.send([]logLine{hiddenLog(service, v.Unknown[service], "Stop this environment and start it again")})
				}
			}
			if follow && len(v.Unknown) > 0 && len(c.unknown) == 0 {
				fills.Go(func() { c.watch(ctx, values) })
			}
			c.mu.Lock()
			c.secrets, c.unknown = v.Secrets, v.Unknown
			if c.last != "" {
				args = []string{"--since", after(c.last)}
			}
			c.mu.Unlock()
			if follow {
				args = append(args, "--follow")
			}
			c.docker(ctx, args, func(lines []logLine) { //nolint:errcheck // what docker said is a line too
				if c.take(lines, false) && follow {
					fills.Go(func() { c.fill(ctx) })
				}
			})
		}
		for ok := false; !ok; ok = s.containersRun(project) {
			if !follow || !wait(ctx, logPause.branch) {
				return
			}
		}
	}
}

// docker asks for logs and gives their lines to take, until docker or ctx ends. The
// error is what docker said last.
func (c *containerLog) docker(ctx context.Context, args []string, take func(lines []logLine)) error {
	cmd := exec.CommandContext(ctx, "docker", slices.Concat(c.base, []string{"logs", "--no-color", "--timestamps"}, args)...)
	cmd.Env = compose.DockerEnv(nil)
	// docker runs compose as a child: both end with the reader, and nobody waits for
	// the output of one that stays
	cmd.SysProcAttr = state.DetachAttr()
	cmd.Cancel = func() error { return state.KillGroup(cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	var last logLine
	said := ""
	c.mu.Lock()
	cut := newLogCutter(c.secrets, func(lines []cutLine) {
		found := make([]logLine, len(lines))
		for i, l := range lines {
			if l.more { // the service and the time are at the start of the line
				last.Text, last.part = l.text, last.part+1
			} else {
				last = containerLine(l.text)
			}
			if last.Service == "" && last.Text != "" {
				said = last.Text
			}
			found[i] = last
		}
		take(found)
	})
	c.mu.Unlock()
	parts := &logParts{to: cut}
	cmd.Stdout, cmd.Stderr = parts, parts // what docker says about an error is in the stream too
	err := cmd.Run()
	parts.Close()
	if err == nil {
		cut.Close()
		return nil
	}
	cut.Drop()
	if cmd.ProcessState == nil && ctx.Err() == nil {
		take([]logLine{{Text: err.Error()}}) // it did not even start
	}
	return errors.New(cmp.Or(said, err.Error()))
}

// watch ends the stream when there is another container for a service whose log is
// hidden: the next stream has its lines from the start.
func (c *containerLog) watch(ctx context.Context, values func(context.Context) (lifecycle.ContainerValues, error)) {
	for wait(ctx, 5*logPause.branch) {
		v, err := values(ctx)
		c.mu.Lock()
		hides, same := len(c.unknown) > 0, maps.EqualFunc(v.Unknown, c.unknown, slices.Equal[[]string])
		c.mu.Unlock()
		if hides && err == nil && !same {
			c.out.stop()
		}
		if !hides || err == nil && !same {
			return
		}
	}
}

// say sends words that come from no container, once when they come again and again.
func (c *containerLog) say(text string) { c.take([]logLine{{Text: text}}, false) }

// take sends the lines that docker gave. With gap they are an answer to fill: only
// what did not come by itself goes on. It says when a container ended and nobody
// fills yet.
func (c *containerLog) take(lines []logLine, gap bool) (fill bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []logLine
	for _, l := range lines {
		if l.Service == "" {
			end := containerEnd.FindStringSubmatch(l.Text)
			if gap || end == nil && (l.Text == c.note || l.Text == "") { // an error of docker comes again with every try
				continue
			}
			c.note = l.Text
			if end != nil {
				name := containerNumber.ReplaceAllString(end[1], "")
				for _, ends := range []map[string]string{c.ended, c.again} {
					ends[name] = cmp.Or(ends[name], c.newest[name], c.opened)
				}
				fill, c.filling = fill || !c.filling, true
			}
		} else if from, ended := c.ended[l.Service]; ended || gap {
			key := sentLine{l.Service, l.Time, l.part, maphash.String(sentSeed, l.Text)}
			if c.sent[key] || gap && (!ended || l.Time <= from) {
				continue
			}
			c.sent[key] = true
			if len(c.sent) > maxSent {
				out = append(out, logLine{Text: l.Service + " writes so much that its first lines after a start can be missing."})
				c.forget(l.Service)
			}
		}
		c.newest[l.Service] = max(c.newest[l.Service], l.Time)
		c.last = max(c.last, l.Time)
		if c.unknown[l.Service] == nil {
			out = append(out, l)
		}
	}
	c.out.send(out)
	return fill
}

// forget ends the wait for the lines of a service.
func (c *containerLog) forget(service string) {
	delete(c.ended, service)
	delete(c.again, service)
	maps.DeleteFunc(c.sent, func(l sentLine, _ bool) bool { return l.service == service })
}

// fill gets what docker leaves out when a container starts again. It attaches some
// moments after the start, so the first lines do not come, and they are all that a
// container says that ends at once. Some time after a container ended this asks once
// for everything since then. When docker cannot answer it asks again, later each time.
func (c *containerLog) fill(ctx context.Context) {
	for tries := 0; wait(ctx, logPause.branch<<tries); {
		names, from := c.gaps()
		if len(names) > 0 {
			err := c.docker(ctx, append([]string{"--since", after(from)}, names...), func(lines []logLine) { c.take(lines, true) })
			if tries++; err != nil && tries < fillTries {
				continue
			}
			tries = 0
			if err != nil {
				c.say("The first lines of " + strings.Join(names, ", ") + " after a start are missing: " + err.Error())
			}
			if !wait(ctx, logPause.branch) { // docker can still bring the same lines
				return
			}
		}
		if c.filled(names) {
			return
		}
	}
}

// gaps are the services that miss lines, and the time of the last line before the
// first gap.
func (c *containerLog) gaps() (names []string, from string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.again)
	names = slices.Sorted(maps.Keys(c.ended))
	if len(names) > 0 {
		from = slices.Min(slices.Collect(maps.Values(c.ended)))
	}
	return names, from
}

// filled is for the services whose lines came. One that ended again meanwhile has a new
// gap: from there on its lines count, and the ones before are forgotten. It says when
// there are no more gaps.
func (c *containerLog) filled(names []string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range names {
		from, ended := c.again[name]
		if !ended {
			c.forget(name)
			continue
		}
		c.ended[name] = from
		maps.DeleteFunc(c.sent, func(l sentLine, _ bool) bool { return l.service == name && l.time <= from })
	}
	c.filling = len(c.ended) > 0
	return !c.filling
}

// after is the moment after a line, for --since.
func after(at string) string {
	t, _ := time.Parse(logTime, at) //nolint:errcheck // it is always one that this file wrote
	return t.Add(time.Nanosecond).Format(logTime)
}

// containersRun says that a container of the branch runs, from the last state that
// the dashboard has: it does not ask docker more often than the page does.
func (s *Server) containersRun(project string) bool {
	inv, _ := s.collect() //nolint:errcheck // nothing is known then
	return slices.ContainsFunc(inv.Instances, func(in inventory.Instance) bool {
		return in.Project == project && slices.ContainsFunc(in.Services, func(sv inventory.Service) bool { return sv.Host == nil && sv.State == inventory.StateRunning })
	})
}

// `docker compose logs --timestamps` writes "web-1  | 2026-12-26T14:02:11.123456789Z text",
// and "web-1 exited with code 1 (restarting)" by itself.
var (
	containerPrefix = regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9_.-]*) *\| ?(.*)$`)
	containerNumber = regexp.MustCompile(`-[0-9]+$`)
	containerEnd    = regexp.MustCompile(`(?:^|\x1b\[K)([a-zA-Z0-9][a-zA-Z0-9_.-]*) exited with code `)
)

func containerLine(text string) logLine {
	m := containerPrefix.FindStringSubmatch(text)
	if m == nil {
		return logLine{Text: text}
	}
	l := logLine{Service: containerNumber.ReplaceAllString(m[1], ""), Text: m[2]}
	at, rest, _ := bytes.Cut([]byte(m[2]), []byte(" "))
	if t, err := time.Parse(time.RFC3339Nano, string(at)); err == nil {
		l.Time, l.Text = t.UTC().Format(logTime), string(rest)
	}
	return l
}

// hostLogWindow bounds how much of the file of a local app is read at first, and at
// once: a dev server can log for days.
const hostLogWindow = 256 << 10

// hostLog follows a local app for one reader.
type hostLog struct {
	out     *logStream
	dir     string
	app     string
	secrets []redact.Secret
	tail    int
	follow  bool
}

// read sends the last lines that the app wrote to its file, and with follow the ones
// that it writes next. The file may not be there yet. Its lines stay hidden while they
// can have a value that nobody knows any more: that ends when the app starts again.
func (h hostLog) read(ctx context.Context) {
	hidden := func() []string {
		names, err := lifecycle.ReplacedSecrets(h.dir, h.app)
		if err != nil {
			return []string{"a variable"}
		}
		return names
	}
	if names := hidden(); len(names) > 0 {
		h.out.send([]logLine{hiddenLog("host:"+h.app, names, "Restart "+h.app)})
	}
	for len(hidden()) > 0 {
		if !h.follow || !wait(ctx, logPause.branch) {
			return
		}
	}
	h.file(ctx, filepath.Join(h.dir, "host-"+h.app+".log"), func() string {
		m, err := state.ReadManifest(filepath.Join(h.dir, "manifest.json"))
		if err != nil || m == nil {
			return ""
		}
		return fmt.Sprint(m.HostProcs[h.app].PID, m.HostProcs[h.app].StartedAt)
	})
}

// file is read for a file, and start says which start of the app writes it now.
func (h hostLog) file(ctx context.Context, path string, start func() string) {
	var was os.FileInfo // the file as it was read last
	var by string       // the start that wrote it
	var at int64        // what was read of it
	var seen []byte     // the end of that
	var doubt time.Time // of a change that added nothing
	var stamp time.Time
	first := true
	cut := newLogCutter(h.secrets, func(lines []cutLine) {
		found := make([]logLine, len(lines))
		for i, l := range lines {
			found[i] = logLine{Service: "host:" + h.app, Time: stamp.UTC().Format(logTime), Before: first && i < len(lines)-1, Text: l.text}
		}
		h.out.send(found)
	})
	look := func() {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()
		file, err := f.Stat()
		if err != nil || was != nil && os.SameFile(was, file) && file.Size() == at && file.ModTime().Equal(was.ModTime()) {
			return
		}
		now := start()
		another := was != nil && (!os.SameFile(was, file) || now != by || !bytes.Equal(part(f, at-int64(len(seen)), at), seen))
		if was != nil && !another && file.Size() == at { // it was written again with the same size, or it grows just now
			if another = doubt.Equal(file.ModTime()); !another {
				doubt = file.ModTime()
				return
			}
		}
		if another { // the app started again, and its file with it
			cut.Drop()
			at, seen = 0, nil
		}
		was, by, stamp = file, now, time.Now()
		from := at
		if first {
			stamp = file.ModTime()
		}
		if first || another {
			from = max(0, file.Size()-hostLogWindow)
		}
		for inside := from > at; from < file.Size() && ctx.Err() == nil; inside = false {
			b := part(f, from, min(file.Size(), from+hostLogWindow))
			if len(b) == 0 { // it got shorter, which the next look sees
				return
			}
			from += int64(len(b))
			seen = append(seen, b...)
			at, seen = from, bytes.Clone(seen[max(0, len(seen)-64):])
			if inside { // of a line
				_, b, _ = bytes.Cut(b, []byte("\n"))
			}
			if first {
				b = lastLines(b, h.tail)
			}
			cut.Write(b) //nolint:errcheck // it never fails
		}
	}
	for {
		look()
		first = false
		if !h.follow || !wait(ctx, logPause.file) {
			cut.Close()
			return
		}
	}
}

// part is what a file has from one place to another.
func part(f *os.File, from, to int64) []byte {
	b := make([]byte, max(0, to-from))
	n, _ := f.ReadAt(b, from) //nolint:errcheck // it got shorter
	return b[:n]
}

// lastLines are the last n lines. The one that is being written now, without its
// end, does not count.
func lastLines(b []byte, n int) []byte {
	lines := bytes.SplitAfter(b, []byte("\n"))
	return bytes.Join(lines[max(0, len(lines)-1-n):], nil)
}

// wait is false when ctx ended first.
func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
