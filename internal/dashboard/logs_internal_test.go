package dashboard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/redact"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// logReader is the browser at the other end of a stream.
type logReader struct {
	mu     sync.Mutex
	header http.Header
	body   bytes.Buffer
	gone   error // what a write answers then
}

func (r *logReader) Header() http.Header { return r.header }
func (r *logReader) WriteHeader(int)     {}
func (r *logReader) Flush()              {}
func (r *logReader) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gone != nil {
		return 0, r.gone
	}
	return r.body.Write(p)
}

func (r *logReader) lines(t *testing.T) []logLine {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []logLine
	for _, text := range strings.Split(strings.TrimSuffix(r.body.String(), "\n"), "\n") {
		if text == "" {
			continue
		}
		var l logLine
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			t.Fatalf("%v: %q", err, text)
		}
		out = append(out, l)
	}
	return out
}

// comes waits until the stream has n lines, and gives the text of the ones from
// the first one that was not asked for yet.
func (r *logReader) comes(t *testing.T, from, n int) string {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		lines := r.lines(t)
		if len(lines) >= n {
			var out []string
			for _, l := range lines[from:] {
				out = append(out, strings.TrimSpace(l.Service+" "+strings.TrimPrefix(l.Text, "\r\x1b[K"))) // docker clears its line first
			}
			return strings.Join(out, " | ")
		}
		if time.Now().After(end) {
			t.Fatalf("%d lines, want %d: %+v", len(lines), n, lines)
		}
	}
}

func quickLogs(t *testing.T) {
	t.Helper()
	old := logPause
	logPause.file, logPause.branch, logPause.write = 10*time.Millisecond, 20*time.Millisecond, 5*time.Second
	t.Cleanup(func() { logPause = old })
}

func openStream(t *testing.T) (*logReader, *logStream) {
	r := &logReader{header: http.Header{}}
	return r, newLogStream(t.Context(), func() {}, r)
}

// maskWith masks these values, whatever the containers have.
func maskWith(secrets ...redact.Secret) func(context.Context) (lifecycle.ContainerValues, error) {
	return func(context.Context) (lifecycle.ContainerValues, error) {
		return lifecycle.ContainerValues{Secrets: secrets}, nil
	}
}

func TestContainerLine(t *testing.T) {
	for text, want := range map[string]logLine{
		"web-1  | 2026-12-26T14:02:11.5Z GET / 200":                    {Service: "web", Time: "2026-12-26T14:02:11.500000000Z", Text: "GET / 200"},
		"web-1  | 2026-12-26T16:02:11.123456789+02:00   at total (x)":  {Service: "web", Time: "2026-12-26T14:02:11.123456789Z", Text: "  at total (x)"},
		"db-replica-2-1 | 2026-12-26T14:02:11Z a | b":                  {Service: "db-replica-2", Time: "2026-12-26T14:02:11.000000000Z", Text: "a | b"},
		"web-1  | 2026-12-26T14:02:11Z ":                               {Service: "web", Time: "2026-12-26T14:02:11.000000000Z"},
		"web-1  | no time":                                             {Service: "web", Text: "no time"},
		"web-1 exited with code 0":                                     {Text: "web-1 exited with code 0"},
		"error during connect: | the pipe | is not a name":             {Text: "error during connect: | the pipe | is not a name"},
		"Cannot connect to the Docker daemon at unix:///x/docker.sock": {Text: "Cannot connect to the Docker daemon at unix:///x/docker.sock"},
	} {
		if got := containerLine(text); got != want {
			t.Errorf("%q:\n got %+v\nwant %+v", text, got, want)
		}
	}
}

func TestLogCutter(t *testing.T) {
	var got []string
	take := func(lines []cutLine) {
		for _, l := range lines {
			got = append(got, map[bool]string{true: "+"}[l.more]+l.text)
		}
	}
	secrets := []redact.Secret{{Name: "tok", Value: "supersecret123"}}
	cut := newLogCutter(secrets, take)
	long := strings.Repeat("x", maxLogLine+10)
	for _, p := range []string{"one\r\ntw", "o\n\nkey supers", "ecret123\n", long, long, "yz\n", long[:maxLogLine-1] + "\u00e9\n", "no end"} {
		cut.Write([]byte(p)) //nolint:errcheck // it never fails
	}
	cut.Close()
	want := []string{"one", "two", "", "key [redacted:tok]", long[:maxLogLine], "+" + long[:maxLogLine], "+" + long[:20] + "yz", long[:maxLogLine-1], "+\u00e9", "no end"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%d lines: %.200q", len(got), got)
	}
	// a log that breaks off does not show the start of a value
	got = nil
	cut = newLogCutter(secrets, take)
	cut.Write([]byte("a\nkey supersecret12")) //nolint:errcheck // it never fails
	cut.Drop()
	if s := strings.Join(got, "|"); s != "a|key " {
		t.Errorf("%q", s)
	}
}

// Docker cuts a long line and writes the time before each part.
func TestLogParts(t *testing.T) {
	const at, next = "2026-12-26T14:02:11.123456789Z ", "2026-12-26T14:02:11.223456789Z "
	full := strings.Repeat("x", dockerPart)
	for name, c := range map[string]struct{ in, want string }{
		"short lines":       {"web-1  | " + at + "a\nweb-1  | " + at + "\nweb-1 exited with code 0\n", ""},
		"three parts":       {"web-1  | " + at + full + next + full + next + "end\ndb-1  | " + at + "b\n", "web-1  | " + at + full + full + "end\ndb-1  | " + at + "b\n"},
		"a value over two":  {"w-1 | " + at + full[:dockerPart-5] + "super" + next + "secret123\n", "w-1 | " + at + full[:dockerPart-5] + "supersecret123\n"},
		"a full last part":  {"web-1  | " + at + full + next + "\nweb-1  | " + at + "b\n", "web-1  | " + at + full + "\nweb-1  | " + at + "b\n"},
		"a time of the app": {"web-1  | " + at + "it is " + next + "now\n", ""},
		"no parts":          {"web-1  | " + at + full + strings.Repeat("y", 100) + "\nweb-1  | " + at + "b\n", ""},
		"words of docker":   {strings.Repeat("word ", 300) + "\nCannot connect\n", ""},
		"no end":            {"web-1  | " + at + "a\nweb-1  | 2026-12-26T14", ""},
	} {
		want := cmp.Or(c.want, c.in)
		for _, size := range []int{1, 7, 1000, 1 << 20} {
			var got bytes.Buffer
			p := &logParts{to: &got}
			for b := range slices.Chunk([]byte(c.in), size) {
				if n, err := p.Write(b); n != len(b) || err != nil {
					t.Fatal(n, err)
				}
			}
			p.Close()
			if got.String() != want {
				t.Errorf("%s, %d bytes at once: %d bytes, want %d: %.100q", name, size, got.Len(), len(want), got.String())
			}
		}
	}
}

func appLog(t *testing.T, path string) (put func(flag int, text string)) {
	return func(flag int, text string) {
		t.Helper()
		f, err := os.OpenFile(path, flag|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
}

// The file of a local app: its last lines, what it writes next, an app that starts
// again, and a file that is not there yet.
func TestLogOfALocalApp(t *testing.T) {
	quickLogs(t)
	path := filepath.Join(t.TempDir(), "host-web.log")
	write := appLog(t, path)
	write(os.O_TRUNC, "one\ntwo\nthree\nfour\nfi")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, out := openStream(t)
	var starts atomic.Int32
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		hostLog{out: out, app: "web", secrets: []redact.Secret{{Name: "tok", Value: "supersecret123"}}, tail: 3, follow: true}.file(ctx, path, func() string { return fmt.Sprint(starts.Load()) })
	}()

	if got := r.comes(t, 0, 3); got != "host:web two | host:web three | host:web four" {
		t.Fatal(got)
	}
	for i, l := range r.lines(t) {
		if l.Time != old.UTC().Format(logTime) || l.Before != (i < 2) {
			t.Errorf("only the last line has the time of the file: %+v", l)
		}
	}
	start := time.Now().UTC().Format(logTime)
	n := 3
	// next writes, and wants these lines after it
	next := func(what string, flag int, text string, want ...string) {
		t.Helper()
		write(flag, text)
		if got := r.comes(t, n, n+len(want)); got != "host:web "+strings.Join(want, " | host:web ") {
			t.Errorf("%s: %s", what, got)
		}
		n += len(want)
	}
	next("the end of a line", os.O_APPEND, "ve\nkey supers", "five")
	next("the end of a value", os.O_APPEND, "ecret123\n", "key [redacted:tok]")
	if l := r.lines(t)[4]; l.Before || l.Time < start {
		t.Errorf("a new line has the time when it came: %+v", l)
	}
	next("shorter than before", os.O_TRUNC, "again\n", "again")
	next("longer than before", os.O_TRUNC, "and again, with more than before\n", "and again, with more than before")
	os.Remove(path)
	next("a new file", os.O_TRUNC, "a new file\n", "a new file")
	banner := strings.Repeat("the same line at every start\n", 5)
	lines := strings.Split(strings.TrimSpace(banner), "\n")
	next("a start", os.O_TRUNC, banner, lines...)
	starts.Add(1)
	next("the same words from the next start", os.O_TRUNC, banner, lines...)
	starts.Add(1)
	next("the same words from the next start, and more", os.O_TRUNC, banner+"more\n", slices.Concat(lines, []string{"more"})...)
	starts.Add(1)
	next("a start with less", os.O_TRUNC, banner, lines...)
	other := "THE" + banner[3:] // as long, with the same end
	next("written again with the same size", os.O_TRUNC, other, append([]string{"THE" + lines[0][3:]}, lines[1:]...)...)

	// it breaks off inside of a value, and the rest of it is gone with the file
	write(os.O_APPEND, "key supersecret12")
	time.Sleep(10 * logPause.file)
	starts.Add(1)
	next("a start in the middle of a value", os.O_TRUNC, "up\n", "key", "up")
	if err := os.WriteFile(path+".new", []byte("up\nand on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	next("another file that starts like this one", os.O_APPEND, "", "up", "and on")
	big := strings.Repeat("a line of text that fills the file of the app\n", 2*hostLogWindow/46)
	write(os.O_APPEND, big)
	r.comes(t, n, n+strings.Count(big, "\n"))
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("it goes on without a reader")
	}
	if strings.Contains(r.body.String(), "supersecret") {
		t.Error("the start of a value went out")
	}
}

func TestLogOfALocalAppReadsTheEndOfABigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-web.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("a line of text that fills the file of the app\n", 20000)+"the last\nno end"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, out := openStream(t)
	log := hostLog{out: out, app: "web", tail: maxLogTail}
	log.file(t.Context(), path, func() string { return "" })
	lines, size := r.lines(t), 0
	for _, l := range lines {
		size += len(l.Text) + 1
	}
	if n := len(lines); size > hostLogWindow || size < hostLogWindow-100 || lines[0].Text != "a line of text that fills the file of the app" || lines[n-2].Text != "the last" || lines[n-1].Text != "no end" {
		t.Errorf("%d bytes in %d lines, from %+v to %+v", size, n, lines[0], lines[n-1])
	}
	// no file, and nobody waits for one
	r, log.out = openStream(t)
	log.file(t.Context(), path+".no", func() string { return "" })
	if got := r.lines(t); got != nil {
		t.Errorf("%+v", got)
	}
}

// A value of a local app was replaced, and nobody knows the old one any more: its log
// stays hidden until the app starts again.
func TestLogOfALocalAppWithAValueThatNobodyKnows(t *testing.T) {
	quickLogs(t)
	dir := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("manifest.json", `{"project": "sf-a", "root": "/r", "branch": "main", "host_procs": {"web": {"pid": 1}}}`)
	put("host-web.log", "key the-old-value\n")
	put(state.EnvOverridesFile, `{"version": 1, "services": {"web": {"API_TOKEN": "the-new-value"}}, "replaced": {"web": ["API_TOKEN", "X_KEY"]}}`)
	r, out := openStream(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := hostLog{out: out, dir: dir, app: "web", secrets: lifecycle.EnvOverrideSecrets(dir), tail: 10}
	log.read(ctx)
	const hidden = "host:web stackfork hides this log. It can have an earlier value of API_TOKEN, X_KEY, and nobody knows that value any more. Restart web to see its log."
	if got := r.comes(t, 0, 1); got != hidden || len(r.lines(t)) != 1 {
		t.Errorf("%s, %d lines", got, len(r.lines(t)))
	}
	log.follow = true
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		log.read(ctx)
	}()
	r.comes(t, 1, 2)
	time.Sleep(10 * logPause.branch)
	if n := len(r.lines(t)); n != 2 {
		t.Errorf("it is said once: %d lines", n)
	}
	put("host-web.log", "key the-new-value\n")
	if err := lifecycle.HostLogStarts(dir, "web"); err != nil {
		t.Fatal(err)
	}
	if got := r.comes(t, 2, 3); got != "host:web key [redacted:web/API_TOKEN]" {
		t.Error(got)
	}
	cancel()
	<-ended
}

// logDocker is a docker that has an answer for each time that it is asked for logs.
// An answer that ends with "..." stays open, as with --follow, and one that ends with
// "!" fails. It has no containers until a test writes their names in ids and what they
// were made with in made.
func logDocker(t *testing.T, answers ...string) (calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("ids", "")
	for i, a := range answers {
		text, stays := strings.CutSuffix(a, "...")
		if text, fails := strings.CutSuffix(text, "!"); fails {
			put(fmt.Sprint(i+1), text)
			put(fmt.Sprint(i+1, ".fails"), "")
			continue
		}
		put(fmt.Sprint(i+1), text)
		if stays {
			put(fmt.Sprint(i+1, ".stay"), "")
		}
	}
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
cd "$STACKFORK_TEST_LOGS" || exit 1
case "$1" in ps) cat ids; exit;; container) cat made; exit;; esac
echo "$*" >> calls
n=$(grep -c '' calls)
[ -f "$n" ] && cat "$n"
[ -f "$n.fails" ] && exit 1
[ -f "$n.stay" ] || exit 0
sleep 60 & # as docker does with its compose plugin
echo $! > child
wait
`)
	t.Setenv("STACKFORK_TEST_LOGS", dir)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		b, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

func serverWith(t *testing.T, states ...string) *Server {
	t.Helper()
	s, err := New(t.TempDir(), t.TempDir(), "test", 55413)
	if err != nil {
		t.Fatal(err)
	}
	in := inventory.Instance{Project: "sf-a", Branch: "main"}
	for i, state := range states {
		in.Services = append(in.Services, inventory.Service{Name: fmt.Sprint("s", i), State: state})
	}
	s.cache.last, s.cache.lastAt = inventory.Inventory{Instances: []inventory.Instance{in}}, time.Now().Add(time.Hour)
	return s
}

// docker ends when every container stopped. When the branch runs again the stream
// goes on after its last line, and an error that comes with every try is told once.
func TestLogsGoOnAfterAStop(t *testing.T) {
	quickLogs(t)
	s := serverWith(t, "running")
	calls := logDocker(t,
		"web-1  | 2026-12-26T14:02:11.000000002Z two\ndb-1   | 2026-12-26T14:02:11.000000001Z one\na word of docker\n\n",
		"Cannot connect\n", "Cannot connect\n",
		"web-1  | 2026-12-26T14:05:00Z three\n...")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, out := openStream(t)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.containerLogs(ctx, out, "sf-a", []string{"compose", "-p", "sf-a"}, maskWith(), 200, true)
	}()
	if got := r.comes(t, 0, 5); got != "web two | db one | a word of docker | Cannot connect | web three" {
		t.Error(got)
	}
	got := calls()
	if len(got) != 4 || got[0] != "compose -p sf-a logs --no-color --timestamps --tail 200 --follow" || got[3] != "compose -p sf-a logs --no-color --timestamps --since 2026-12-26T14:02:11.000000003Z --follow" {
		t.Errorf("%q", got)
	}
	child := ""
	for end := time.Now().Add(10 * time.Second); child == "" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(os.Getenv("STACKFORK_TEST_LOGS"), "child"))
		child = strings.TrimSpace(string(b))
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("docker goes on without a reader")
	}
	if child == "" {
		t.Fatal("docker had no child")
	}
	if runtime.GOOS == "windows" {
		return
	}
	for end := time.Now().Add(5 * time.Second); exec.Command("ps", "-p", child).Run() == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the child of docker goes on without a reader")
		}
	}
}

// Docker does not send the first lines of a container that starts again. The one that
// ended is asked once more, and only what did not come goes out.
func TestLogsHaveTheFirstLinesAfterARestart(t *testing.T) {
	quickLogs(t)
	s := serverWith(t, "running")
	line := func(service string, second int, text string) string {
		return fmt.Sprintf("%s-1  | 2026-12-26T14:02:%02dZ %s\n", service, second, text)
	}
	calls := logDocker(t,
		line("web", 1, "a")+line("db", 1, "b")+"\r\x1b[Kweb-1 exited with code 1 (restarting)\n"+line("web", 5, "ready")+line("db", 6, "c")+"...",
		line("web", 1, "a")+line("web", 3, "starts")+line("web", 4, "Error: no config")+line("web", 5, "ready")+line("web", 7, "new"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, out := openStream(t)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.containerLogs(ctx, out, "sf-a", []string{"compose", "-p", "sf-a"}, maskWith(), 200, true)
	}()
	if got := r.comes(t, 0, 8); got != "web a | db b | web-1 exited with code 1 (restarting) | web ready | db c | web starts | web Error: no config | web new" {
		t.Error(got)
	}
	time.Sleep(10 * logPause.branch)
	if got := calls(); len(got) != 2 || got[1] != "compose -p sf-a logs --no-color --timestamps --since 2026-12-26T14:02:01.000000001Z web" || len(r.lines(t)) != 8 {
		t.Errorf("%q, %d lines", got, len(r.lines(t)))
	}
	cancel()
	<-ended
}

// A container that ends again and again is asked after each time, and the same words
// of docker come each time.
func TestLogsOfAContainerThatKeepsEnding(t *testing.T) {
	r, out := openStream(t)
	c := newContainerLog(out, []string{"compose"})
	c.opened = "2026-12-26T14:00:00.000000000Z"
	const end = "web-1 exited with code 1 (restarting)"
	take := func(texts ...string) bool {
		var lines []logLine
		for _, text := range texts {
			lines = append(lines, containerLine(text))
		}
		return c.take(lines, false)
	}
	if !take("web-1  | 2026-12-26T14:02:01Z a", end) {
		t.Error("somebody has to fill the gap")
	}
	// The gap of web begins at its first end, whatever came since.
	if take("web-1  | 2026-12-26T14:02:02Z up", end, "db-1 exited with code 0") {
		t.Error("one at a time")
	}
	const ends = "map[db:2026-12-26T14:00:00.000000000Z web:2026-12-26T14:02:01.000000000Z]"
	if got := fmt.Sprint(c.ended, c.again); got != ends+" "+ends {
		t.Error(got)
	}
	if got := r.comes(t, 0, 5); got != "web a | "+end+" | web up | "+end+" | db-1 exited with code 0" {
		t.Error(got)
	}
	// fill asked for the two of them. web ended once more meanwhile: it is asked again,
	// from the newest line that was there after the first answer.
	quickLogs(t)
	calls := logDocker(t, "web-1  | 2026-12-26T14:02:03Z b\n", "web-1  | 2026-12-26T14:02:03Z b\nweb-1  | 2026-12-26T14:02:05Z d\nweb-1  | 2026-12-26T14:02:06Z e\n")
	var fills sync.WaitGroup
	fills.Go(func() { c.fill(t.Context()) })
	r.comes(t, 5, 6)
	if take(end, "web-1  | 2026-12-26T14:02:06Z e") {
		fills.Go(func() { c.fill(t.Context()) }) // a slow machine: the first one was ready
	}
	fills.Wait()
	if got := r.comes(t, 5, 9); got != "web b | "+end+" | web e | web d" {
		t.Error(got)
	}
	want := []string{"compose logs --no-color --timestamps --since 2026-12-26T14:00:00.000000001Z db web", "compose logs --no-color --timestamps --since 2026-12-26T14:02:03.000000001Z web"}
	if got := calls(); !slices.Equal(got, want) || c.filling || len(c.ended)+len(c.sent) != 0 {
		t.Errorf("%q, %+v", got, c)
	}
}

// Docker answers badly for a moment: the missing lines are asked for again, and when it
// never answers the page says so.
func TestLogsAskAgainForTheMissingLines(t *testing.T) {
	quickLogs(t)
	const line, end = "web-1  | 2026-12-26T14:02:01Z a\n", "web-1 exited with code 1 (restarting)\n"
	s := serverWith(t, "running")
	calls := logDocker(t, line+end+"...", "Error response from daemon: busy\n!", "web-1  | 2026-12-26T14:02:02Z half\nunexpected EOF\n!", "web-1  | 2026-12-26T14:02:02Z half\nweb-1  | 2026-12-26T14:02:03Z whole\n")
	ctx, cancel := context.WithCancel(t.Context())
	r, out := openStream(t)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.containerLogs(ctx, out, "sf-a", []string{"compose"}, maskWith(), 200, true)
	}()
	if got := r.comes(t, 0, 4); got != "web a | web-1 exited with code 1 (restarting) | web half | web whole" {
		t.Error(got)
	}
	time.Sleep(10 * logPause.branch)
	if n := len(calls()); n != 4 || len(r.lines(t)) != 4 {
		t.Errorf("docker was asked %d times for %d lines", n, len(r.lines(t)))
	}
	cancel()
	<-ended

	answers := []string{line + end + "..."}
	for range fillTries {
		answers = append(answers, "Error response from daemon: busy\n!")
	}
	calls = logDocker(t, answers...)
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	r, out = openStream(t)
	ended = make(chan struct{})
	go func() {
		defer close(ended)
		s.containerLogs(ctx, out, "sf-a", []string{"compose"}, maskWith(), 200, true)
	}()
	if got := r.comes(t, 2, 3); got != "The first lines of web after a start are missing: Error response from daemon: busy" {
		t.Error(got)
	}
	time.Sleep(10 * logPause.branch)
	if n := len(calls()); n != 1+fillTries || len(r.lines(t)) != 3 {
		t.Errorf("docker was asked %d times for %d lines", n, len(r.lines(t)))
	}
	cancel()
	<-ended
}

// A container that starts again and again keeps the stream asking. What it remembers of
// the lines stays small.
func TestLogsRememberLittleOfAContainerThatKeepsEnding(t *testing.T) {
	r, out := openStream(t)
	c := newContainerLog(out, []string{"compose"})
	at := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	most, lines := 0, 0
	for range 500 { // as fill does, without its waits
		names, _ := c.gaps()
		var came []logLine
		for range 50 {
			at = at.Add(time.Millisecond)
			came = append(came, logLine{Service: "web", Time: at.Format(logTime), Text: "a line"})
		}
		lines += len(came)
		c.take(append(came, logLine{Text: "web-1 exited with code 1 (restarting)"}), false)
		c.take(came, true) // the answer of docker has them too
		most = max(most, len(c.sent))
		if c.filled(names) {
			t.Fatal("it ended again")
		}
	}
	if most > 100 {
		t.Errorf("%d of %d lines at once", most, lines)
	}
	if n := len(r.lines(t)); n != lines+500 {
		t.Errorf("%d lines came, want %d", n, lines+500)
	}
	names, _ := c.gaps()
	if !c.filled(names) || c.filling || len(c.sent)+len(c.ended) != 0 {
		t.Errorf("nothing ended since, and %d lines are left of %v", len(c.sent), c.ended)
	}

	// one that writes too much is not waited for any more, and the page says so
	c = newContainerLog(out, []string{"compose"})
	r.body.Reset()
	c.take([]logLine{{Text: "web-1 exited with code 1"}, {Text: "db-1 exited with code 1"}, {Service: "db", Time: at.Format(logTime), Text: "b"}}, false)
	came := make([]logLine, maxSent+1)
	for i := range came {
		came[i] = logLine{Service: "web", Time: at.Add(time.Duration(i)).Format(logTime), Text: "x"}
	}
	c.take(came, false)
	if len(c.sent) != 1 || len(c.ended) != 1 || c.ended["db"] == "" {
		t.Errorf("%d lines are remembered, of %v", len(c.sent), c.ended)
	}
	all := r.lines(t)
	if n := len(all); n != maxSent+5 || all[n-3].Text != "web writes so much that its first lines after a start can be missing." {
		t.Errorf("%d lines, %+v", n, all[n-3:])
	}
}

// A line that is too long for one row stays a line of its service.
func TestLogsOfALongLine(t *testing.T) {
	long := strings.Repeat("x", 70<<10)
	logDocker(t, "web-1  | 2026-12-26T14:02:01Z "+long+"\nweb-1  | 2026-12-26T14:02:02Z next\na word of docker\n")
	r, out := openStream(t)
	serverWith(t, "running").containerLogs(t.Context(), out, "sf-a", []string{"compose"}, maskWith(), 200, false)
	got := r.lines(t)
	if len(got) != 4 {
		t.Fatalf("%d lines", len(got))
	}
	if got[0].Text+got[1].Text != long || got[1].Service != "web" || got[1].Time != "2026-12-26T14:02:01.000000000Z" {
		t.Errorf("%d and %d bytes, the second of %q at %q", len(got[0].Text), len(got[1].Text), got[1].Service, got[1].Time)
	}
	if got[2].Text != "next" || got[3].Service != "" {
		t.Errorf("%+v", got[2:])
	}
	// docker cuts it inside of a value, and says a time there. Then docker breaks off.
	secret := redact.Secret{Name: "tok", Value: "supersecret123"}
	logDocker(t, "web-1  | 2026-12-26T14:02:01.000000001Z "+long[:dockerPart-5]+"super2026-12-26T14:02:01.000000002Z secret123 end\nweb-1  | 2026-12-26T14:02:02.000000000Z key supersecret12!")
	r, out = openStream(t)
	serverWith(t, "running").containerLogs(t.Context(), out, "sf-a", []string{"compose"}, maskWith(secret), 200, false)
	if got = r.lines(t); len(got) != 2 || got[0].Text != long[:dockerPart-5]+"[redacted:tok] end" || got[1].Text != "key " {
		t.Errorf("%d lines, the last one %+v", len(got), got[len(got)-1])
	}
}

// Nobody knows what the containers have: no line goes out, and the page says why.
func TestLogsNeedTheValuesOfTheContainers(t *testing.T) {
	quickLogs(t)
	calls := logDocker(t, "web-1  | 2026-12-26T14:02:01Z a the-value-123\n...")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, out := openStream(t)
	asked := 0
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		serverWith(t, "running").containerLogs(ctx, out, "sf-a", []string{"compose"}, func(ctx context.Context) (lifecycle.ContainerValues, error) {
			if asked++; asked < 3 {
				return lifecycle.ContainerValues{}, errors.New("Cannot connect to the Docker daemon")
			}
			return maskWith(redact.Secret{Name: "tok", Value: "the-value-123"})(ctx)
		}, 200, true)
	}()
	if got := r.comes(t, 0, 2); got != "Cannot connect to the Docker daemon | web a [redacted:tok]" || len(calls()) != 1 {
		t.Errorf("%s, docker was asked %q", got, calls())
	}
	cancel()
	<-ended
}

// When a write fails, the reader is gone.
func TestLogsEndWithTheirReader(t *testing.T) {
	r, out := openStream(t)
	stopped := 0
	r.gone, out.stop = errors.New("broken pipe"), func() { stopped++ }
	out.send([]logLine{{Text: "a"}})
	if stopped != 1 || r.lines(t) != nil {
		t.Errorf("stopped %d times", stopped)
	}
}

// Nobody can say what the secret of one container is: only the log of that service is
// hidden, until it has another container.
func TestLogsHideAServiceWithAnUnknownValue(t *testing.T) {
	quickLogs(t)
	const lines = "web-1  | 2026-12-26T14:02:01Z a\ndb-1  | 2026-12-26T14:02:02Z b\nweb-1  | 2026-12-26T14:02:03Z c\n"
	hides := map[string][]string{"web": {"DB_PASSWORD", "TOK"}}
	logDocker(t, lines)
	r, out := openStream(t)
	s := serverWith(t, "running")
	values := func(context.Context) (lifecycle.ContainerValues, error) {
		return lifecycle.ContainerValues{Unknown: hides}, nil
	}
	s.containerLogs(t.Context(), out, "sf-a", []string{"compose"}, values, 200, false)
	const hidden = "web stackfork hides this log. It can have an earlier value of DB_PASSWORD, TOK, and nobody knows that value any more. Stop this environment and start it again to see its log."
	if got := r.comes(t, 0, 2); got != hidden+" | db b" || len(r.lines(t)) != 2 {
		t.Errorf("%s, %d lines", got, len(r.lines(t)))
	}

	// docker ends and comes back: the line is not said again. Then there is a new container.
	calls := logDocker(t, lines, "web-1  | 2026-12-26T14:02:04Z d\ndb-1  | 2026-12-26T14:02:05Z e\n...")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, out = openStream(t)
	var made atomic.Bool
	stopped := make(chan struct{})
	out.stop = sync.OnceFunc(func() { close(stopped); cancel() })
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.containerLogs(ctx, out, "sf-a", []string{"compose"}, func(context.Context) (lifecycle.ContainerValues, error) {
			if made.Load() {
				return lifecycle.ContainerValues{}, nil
			}
			return lifecycle.ContainerValues{Unknown: hides}, nil
		}, 200, true)
	}()
	if got := r.comes(t, 0, 3); got != hidden+" | db b | db e" {
		t.Error(got)
	}
	time.Sleep(20 * logPause.branch)
	select {
	case <-stopped:
		t.Error("nothing changed")
	default:
	}
	if got := calls(); len(got) != 2 || !strings.Contains(got[1], "--since 2026-12-26T14:02:03.000000001Z") {
		t.Errorf("%q", got)
	}
	made.Store(true)
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Error("the page does not hear of the new container")
	}
	cancel()
	<-ended
}

// A reader that does not read is not waited for: not when the dashboard stops, and not
// for ever, because it has one of the few places.
func TestLogsDoNotWaitForAReader(t *testing.T) {
	quickLogs(t)
	line := "web-1  | 2026-12-26T14:02:01Z " + strings.Repeat("x", 1000) + "\n"
	open := func(s *Server) (took func() time.Duration) {
		t.Helper()
		dir := filepath.Join(s.NewStateBase, "sf-a-0123456789ab")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{"manifest.json": `{"project": "sf-a-0123456789ab", "root": "/r", "branch": "main"}`, "compose.json": `{"services": {"web": {}}}`} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		logDocker(t, strings.Repeat(line, 30000)+"...") // more than the sockets take
		ended := make(chan struct{})
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(ended)
			r.Host = "127.0.0.1:55413"
			s.Handler().ServeHTTP(w, r)
		}))
		t.Cleanup(web.Close)
		conn, err := net.Dial("tcp", web.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if _, err := conn.Write([]byte("GET /api/logs?project=sf-a-0123456789ab&follow=1 HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
			t.Fatal(err)
		}
		head := make([]byte, 12)
		if _, err := io.ReadFull(conn, head); err != nil || string(head) != "HTTP/1.1 200" {
			t.Fatal(string(head), err)
		}
		from := time.Now()
		return func() time.Duration {
			t.Helper()
			select {
			case <-ended:
			case <-time.After(20 * time.Second):
				t.Fatal("the stream waits for its reader")
			}
			return time.Since(from)
		}
	}
	logPause.write = 300 * time.Millisecond
	s := serverWith(t, "running")
	if took := open(s)(); took < logPause.write {
		t.Errorf("it had %v to read", took)
	}
	if len(s.logSlots) != 0 {
		t.Error("the place is still taken")
	}
	logPause.write = time.Minute
	s = serverWith(t, "running")
	took := open(s)
	time.Sleep(500 * time.Millisecond) // it waits in a write now
	s.Close()
	if d := took(); d > 10*time.Second {
		t.Errorf("the dashboard waited %v", d)
	}
}

func TestLogsWaitForABranchThatIsStopped(t *testing.T) {
	quickLogs(t)
	s := serverWith(t, "exited")
	calls := logDocker(t, "web-1  | 2026-12-26T14:02:11Z the last one\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, out := openStream(t)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.containerLogs(ctx, out, "sf-a", []string{"compose"}, maskWith(), 200, true)
	}()
	got := r.comes(t, 0, 1)
	time.Sleep(10 * logPause.branch) // it looks at the branch again and again, and leaves docker alone
	if got != "web the last one" || len(calls()) != 1 {
		t.Errorf("%s, asked %q", got, calls())
	}
	cancel()
	<-ended
	// without a docker at all the page says why there is nothing
	t.Setenv("PATH", t.TempDir())
	r, out = openStream(t)
	s.containerLogs(t.Context(), out, "sf-a", []string{"compose"}, maskWith(), 200, false)
	if got := r.lines(t); len(got) != 1 || got[0].Service != "" || !strings.Contains(got[0].Text, "docker") {
		t.Errorf("%+v", got)
	}
}

// A dashboard that stops does not wait for the pages that read a log.
func TestLogsEndWithTheDashboard(t *testing.T) {
	quickLogs(t)
	s := serverWith(t, "running")
	dir := filepath.Join(s.NewStateBase, "sf-a-0123456789ab")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"manifest.json": `{"project": "sf-a-0123456789ab", "root": "/r", "branch": "main", "host_procs": {"web": {"pid": 1}}}`,
		"compose.json":  `{"services": {"db": {"image": "postgres:17"}}}`, "host-web.log": "from the app\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logDocker(t, "db-1  | 2026-12-26T14:02:11Z from docker\n...")
	r := &logReader{header: http.Header{}}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		req := httptest.NewRequest("GET", "/api/logs?project=sf-a-0123456789ab&follow=1", nil)
		req.Host = "127.0.0.1:55413"
		s.Handler().ServeHTTP(r, req)
	}()
	if got := r.comes(t, 0, 2); !strings.Contains(got, "db from docker") || !strings.Contains(got, "host:web from the app") {
		t.Error(got)
	}
	s.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream stays open")
	}
	if got := r.header.Get("Content-Type") + " " + r.header.Get("Cache-Control") + " " + r.header.Get("Connection"); got != "application/x-ndjson no-store close" {
		t.Error(got)
	}
}

// The branch starts again with another value for a secret while somebody reads: the
// stream ends before a line with it goes out.
func TestLogsEndWhenASecretChanges(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	quickLogs(t)
	dir := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("manifest.json", `{"project": "sf-a", "root": "/r", "branch": "main", "secrets": {"tok": "op://Dev/a/b"}}`)
	if _, _, err := newLogMask(dir); err == nil {
		t.Fatal("nobody knows the value yet")
	}
	value := func(v string) {
		lifecycle.CacheSecrets(dir, lifecycle.SecretValues{"tok": {Ref: "op://Dev/a/b", Value: v}}, lifecycle.SecretsGiven(dir))
	}
	value("the-old-value")
	mask, _, err := newLogMask(dir)
	if err != nil {
		t.Fatal(err)
	}
	stopped := 0
	r, out := openStream(t)
	out.mask, out.stop = mask, func() { stopped++ }
	cut := newLogCutter(mask.secrets, func(lines []cutLine) { out.send([]logLine{{Text: lines[0].text}}) })
	cut.Write([]byte("a the-old-value\n")) //nolint:errcheck // it never fails
	put("manifest.json", `{"project": "sf-a", "root": "/r", "branch": "main", "stopped": true, "secrets": {"tok": "op://Dev/a/b"}}`)
	put(state.EnvOverridesFile, `{"version": 1, "services": {"app": {"LOG_LEVEL": "debug"}}}`)
	cut.Write([]byte("b the-old-value\n")) //nolint:errcheck // it never fails
	if got := r.comes(t, 0, 2); got != "a [redacted:tok] | b [redacted:tok]" || stopped != 0 {
		t.Fatalf("a start with the same values goes on: %s, stopped %d", got, stopped)
	}
	// a branch without a secret gets one that nobody knows yet
	put("manifest.json", `{"project": "sf-a", "root": "/r", "branch": "main"}`)
	if mask, _, err = newLogMask(dir); err != nil || !mask.holds() {
		t.Fatal(err)
	}
	lifecycle.CacheSecrets(dir, nil, lifecycle.SecretsGiven(dir))
	put("manifest.json", `{"project": "sf-a", "root": "/r", "branch": "main", "secrets": {"tok": "op://Dev/a/b"}}`)
	if mask.holds() {
		t.Error("a line can have the value of a secret that nobody checked")
	}
	for name, change := range map[string]func(){
		"another value":         func() { value("the-new-value") },
		"a start in a terminal": func() { put(lifecycle.SecretsGivenFile, `"2026-12-26T14:02:01Z"`) }, // nobody knows here what it gave
		"a variable that is one too": func() {
			put(state.EnvOverridesFile, `{"version": 1, "services": {"app": {"API_TOKEN": "the-new-value"}}}`)
		},
		"another reference": func() { put("manifest.json", `{"project": "sf-a", "root": "/r", "secrets": {"tok": "op://Dev/c/d"}}`) },
	} {
		value("the-old-value")
		put("manifest.json", `{"project": "sf-a", "root": "/r", "branch": "main", "secrets": {"tok": "op://Dev/a/b"}}`)
		os.Remove(filepath.Join(dir, state.EnvOverridesFile))
		if mask, _, err = newLogMask(dir); err != nil {
			t.Fatal(err)
		}
		r, out = openStream(t)
		stopped, out.mask, out.stop = 0, mask, func() { stopped++ }
		change()
		out.send([]logLine{{Text: "c the-new-value"}})
		if got := r.lines(t); got != nil || stopped != 1 {
			t.Errorf("%s: %+v went out, stopped %d", name, got, stopped)
		}
	}
}

func TestOnlyABranchWithContainersAsksDocker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "compose.json")
	for text, want := range map[string]bool{`{"services": {"db": {}}}`: true, `{"services": {}}`: false, `{}`: false, `not json`: false} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := hasServices(path); got != want {
			t.Errorf("%s: %v", text, got)
		}
	}
}
