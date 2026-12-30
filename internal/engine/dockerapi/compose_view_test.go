package dockerapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestComposeViews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := serveCompose(t, ctx, unexpectedRun(t))
		fixed := map[string]string{
			"image":    `{"Id":"` + p.project.Image + `","Os":"linux","Architecture":"arm64"}` + "\n",
			"info":     `{"ServerVersion":"0.0.0-experimental","OSType":"linux","Architecture":"aarch64"}` + "\n",
			"networks": "[]\n",
			"volumes":  `{"Volumes":[]}` + "\n",
		}
		const labels = `"Labels":{"com.docker.compose.config-hash":"` + composeHash + `","com.docker.compose.container-number":"1",` +
			`"com.docker.compose.oneoff":"False","com.docker.compose.project":"sf-sample","com.docker.compose.service":"hello"}`
		check := func(rows string) {
			t.Helper()
			for _, step := range append([]string{"list monitor"}, composeViews...) {
				want, ok := fixed[step]
				if !ok {
					want = rows
				}
				if got := p.read(step, 200); got != want {
					t.Error(step, got)
				}
			}
		}
		check("[]\n")
		p.refuse("inspect")
		p.read("create", 201)
		// The replies leave out the checkout path, although the client sent it.
		check(`[{"Id":"` + p.job.id + `","Names":["/sf-sample-hello-1"],"Image":"hello-world",` + labels + `,"State":"created"}]` + "\n")
		if got, want := p.read("inspect", 200), `{"Id":"`+p.job.id+`","Name":"/sf-sample-hello-1","Config":{`+labels+
			`},"State":{"Status":"created","Running":false,"ExitCode":0},"NetworkSettings":{"Networks":{}}}`+"\n"; got != want {
			t.Error(got)
		}
		cancel()
		p.finished(context.Canceled)
		p.refuse("inspect")
		if got := p.read("list monitor", 200); !strings.Contains(got, `"State":"exited"`) {
			t.Error(got)
		}
	})
}

func TestComposeRoutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveCompose(t, t.Context(), unexpectedRun(t))
		p.read("create", 201)
		own := prefix + "/containers/" + p.job.id
		_, list := p.target("list")
		_, start := p.target("list start")
		_, events := p.target("events")
		_, networks := p.target("networks")
		for _, target := range []string{
			"GET " + listPath,
			"GET " + listPath + "?all=1",
			"GET " + strings.Replace(list, "all=1", "all=0", 1),
			"GET " + strings.Replace(list, "all=1&", "", 1),
			"GET " + list + "&limit=1",
			"GET " + list + "&all=1",
			"GET " + strings.ReplaceAll(list, "%22", `"`),
			"GET " + strings.Replace(list, "sf-sample", "sf-simple", 1),
			"GET " + strings.Replace(start, "False", "True", 1),
			"GET " + strings.TrimPrefix(list, prefix),
			"HEAD " + list,
			"POST " + list,
			"GET " + prefix + "/events",
			"GET " + events + "&since=0",
			"GET " + strings.Replace(events, "container", "image", 1),
			"POST " + events,
			"GET " + prefix + "/networks",
			"DELETE " + networks,
			"GET " + prefix + "/images/hello-world/json",
			"GET " + prefix + "/images/hello-world:latest/json?manifests=1",
			"POST " + prefix + "/images/create?fromImage=hello-world&tag=latest",
			"POST " + prefix + "/networks/create",
			"POST " + prefix + "/volumes/create",
			"GET /info",
			"GET " + prefix + "/info?a=b",
			"GET " + prefix + "/containers/" + p.job.id[:12] + "/json",
			"GET " + prefix + "/containers/" + p.name() + "/json",
			"GET " + own + "/json?size=1",
			"GET " + own + "/%6Ason",
			"GET " + own + "/logs?follow=1&stderr=1&stdout=1",
			"DELETE " + own,
			"POST " + own + "/kill?signal=SIGKILL",
			"POST " + own + "/stop?t=0",
			"POST " + own + "/start?",
			"POST " + own + "/exec",
			"POST " + own + "/attach?stderr=1&stdin=1&stdout=1&stream=1",
			"POST " + own + "/wait?condition=removed",
		} {
			method, path, _ := strings.Cut(target, " ")
			resp, err := p.client.Do(p.request(method, path, ""))
			if err != nil {
				t.Fatal(target, err)
			}
			got := readAll(t, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 400 && resp.StatusCode != 501 || strings.Contains(got, p.job.id) {
				t.Error(target, resp.Status, got)
			}
		}
		// A body or an upgrade can't take a step or read a view either.
		stream := p.attach()
		defer stream.Close()
		for _, step := range append([]string{"inspect", "events", "start", "stop", "list monitor"}, composeViews...) {
			for name, change := range map[string]func(*http.Request){
				"body":    func(r *http.Request) { r.Body, r.ContentLength = io.NopCloser(strings.NewReader("x")), 1 },
				"chunked": func(r *http.Request) { r.Body, r.ContentLength = io.NopCloser(strings.NewReader("x")), -1 },
				"upgrade": func(r *http.Request) { r.Header.Set("Connection", "Upgrade"); r.Header.Set("Upgrade", "tcp") },
			} {
				method, path := p.target(step)
				r := p.request(method, path, "")
				change(r)
				resp, err := p.client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != 400 {
					t.Error(step, name, resp.Status)
				}
			}
		}
		if got := p.read("inspect", 200); !strings.Contains(got, `"Status":"created"`) {
			t.Error(got)
		}
	})
}

// Header.Get shows only the first value of a header. A request with another
// value, or with a header that the profile doesn't have, must not take a step.
func TestComposeHeaders(t *testing.T) {
	const kind, connection, upgrade = "Content-Type: application/json", "Connection: Upgrade", "Upgrade: tcp"
	refused := map[string]map[string][]string{
		"create": {
			"no type":           {},
			"other type last":   {kind, "Content-Type: text/plain"},
			"other type first":  {"Content-Type: text/plain", kind},
			"repeated type":     {kind, kind},
			"joined types":      {kind + ", text/plain"},
			"empty upgrade":     {kind, "Upgrade:"},
			"upgrade last":      {kind, "Upgrade:", upgrade},
			"upgrade both ways": {kind, connection, "Upgrade:", upgrade},
		},
		"attach": {
			"no upgrade":             {connection},
			"no connection":          {upgrade},
			"other upgrade last":     {connection, upgrade, "Upgrade: other"},
			"other upgrade first":    {connection, "Upgrade: other", upgrade},
			"empty upgrade last":     {connection, upgrade, "Upgrade:"},
			"repeated upgrade":       {connection, upgrade, upgrade},
			"joined upgrades":        {connection, upgrade + ", other"},
			"other connection last":  {connection, "Connection: close", upgrade},
			"other connection first": {"Connection: close", connection, upgrade},
			"repeated connection":    {connection, connection, upgrade},
		},
	}
	for _, step := range append([]string{"ping", "events", "start", "stop", "inspect", "list monitor"}, composeViews...) {
		refused[step] = map[string][]string{
			"empty upgrade": {"Upgrade:"},
			"upgrade last":  {"Upgrade:", upgrade},
			"upgrade first": {upgrade, "Upgrade:"},
		}
	}
	for step, cases := range refused {
		for name, headers := range cases {
			t.Run(step+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := serveCompose(t, t.Context(), func(context.Context) (Result, error) { return Result{}, nil })
					if step != "create" {
						p.read("create", 201)
					}
					var stream io.ReadWriteCloser
					if step != "create" && step != "attach" {
						stream = p.attach()
					}
					stage := p.stage()
					if status, got := p.reply(p.raw(step, headers...)); status != 400 || !strings.HasPrefix(got, `{"message":"unsupported `) {
						t.Error(status, got)
					}
					if p.stage() != stage || p.job.ctx.Err() != nil {
						t.Fatal("a refused request changed the job")
					}
					// The same job still takes the valid requests.
					if step == "create" {
						p.read("create", 201)
					}
					if stream == nil {
						stream = p.attach()
					}
					p.complete(stream, "start")
				})
			})
		}
	}
}

// A client can close its side of a request and still read the reply. It must
// not read a success for a start that never happened.
func TestComposeHalfClosedStart(t *testing.T) {
	for _, first := range []string{"start", "events"} {
		t.Run(first, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				p := serveCompose(t, t.Context(), func(context.Context) (Result, error) {
					calls.Add(1)
					return Result{}, nil
				})
				p.read("create", 201)
				stream := p.attach()
				conn := p.raw("start")
				synctest.Wait()
				conn.CloseWrite()
				if status, got := p.reply(conn); status != 400 || got != `{"message":"start request ended early"}`+"\n" {
					t.Error(status, got)
				}
				if p.stage() != jobAttached || calls.Load() != 0 {
					t.Error(p.stage(), calls.Load())
				}
				p.complete(stream, first)
				if calls.Load() != 1 {
					t.Error(calls.Load())
				}
			})
		})
	}
}

func TestComposeHalfClosedStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		p := serveCompose(t, t.Context(), func(context.Context) (Result, error) {
			<-release
			return Result{}, nil
		})
		_, events := p.launch()
		conn := p.raw("stop")
		synctest.Wait()
		conn.CloseWrite()
		if status, got := p.reply(conn); status != 500 || got != `{"message":"job is still stopping"}`+"\n" {
			t.Error(status, got)
		}
		p.die(events, "125")
		if got := p.read("inspect", 500); got != stoppedInspection {
			t.Error(got)
		}
		synctest.Wait()
		select {
		case <-p.Done():
			t.Error("done before the function returned")
		default:
		}
		close(release)
		p.read("stop", 204)
		p.finished(errStopped)
	})
}
