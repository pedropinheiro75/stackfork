package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// A scan that began before an action ended can have missed it. Another one follows, and a
// request waits for that one.
func TestAnActionDuringAScan(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir()) // no folders: every new scan is empty
	old := repos.Result{Configured: true}
	s := emptyServer(t)
	during := func(what func()) {
		s.Wait()
		s.repos.res, s.repos.at, s.repos.scanning = &old, time.Now(), true
		what()
	}
	during(s.acted)
	s.scanned(old, nil, 0)
	if res, _ := s.currentRepos(); res.Configured {
		t.Error("it has the scan from before the action")
	}
	during(func() { s.rescanAsync(false) })
	if res, scanning := s.currentRepos(); !res.Configured || !scanning {
		t.Error("a change of the settings does not make the last scan wrong")
	}
	s.scanned(old, nil, 1)
	if s.repos.scanning {
		t.Error("the scan has everything, and another one follows")
	}
	during(func() { s.rescanAsync(true) })
	s.scanned(old, nil, 1)
	s.Wait()
	if s.repos.res.Configured || s.repos.full {
		t.Error("nobody looked for new repositories")
	}
}

// The list says that a scan is on its way when a person asked for it, until that one ends.
// It says nothing about the ones that run every few seconds.
func TestTheScanThatAPersonAskedFor(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	cfg := &config.Config{Roots: []string{t.TempDir()}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	s := emptyServer(t)
	// each scan stands still where it asks for the environments
	stands := func(full bool) (goes func()) {
		s.Wait()
		stop := make(chan struct{})
		s.cache.mu.Lock()
		s.cache.pending = stop
		s.cache.mu.Unlock()
		s.rescanAsync(full)
		return func() {
			s.cache.mu.Lock()
			s.cache.pending = nil
			s.cache.mu.Unlock()
			close(stop)
			s.Wait()
		}
	}
	goes := stands(false)
	if s.rescanning() {
		t.Error("nobody asked for it")
	}
	s.rescanAsync(true)
	if !s.rescanning() {
		t.Error("it comes after the one that runs")
	}
	goes()
	if s.rescanning() {
		t.Error("it ended")
	}
	goes = stands(true)
	for began := time.Now(); time.Since(began) < 5*time.Second; time.Sleep(time.Millisecond) {
		s.repos.mu.Lock()
		began := !s.repos.full
		s.repos.mu.Unlock()
		if began {
			break
		}
	}
	if !s.rescanning() {
		t.Error("it runs")
	}
	goes()
	if s.rescanning() {
		t.Error("it ended too")
	}
}

// A scan can end while the server makes the list. The list never says that it ended with the
// rows from before: the page would give the old number of repositories.
func TestAScanThatEndsWhileTheListIsMade(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		s := emptyServer(t)
		s.repos.res, s.repos.at, s.repos.scanning, s.repos.whole = &repos.Result{Configured: true}, time.Now(), true, true
		stop := make(chan struct{}) // it stands still where it asks for the environments
		s.cache.pending = stop
		list := func() string {
			rec := httptest.NewRecorder()
			s.handleReposFragment(rec, httptest.NewRequest("GET", "/fragments/repos", nil))
			return rec.Body.String()
		}
		var html string
		go func() { html = list() }()
		synctest.Wait()
		s.scanned(repos.Result{Configured: true, Repos: []repos.Repo{{Name: "late", Path: "/src/late"}}}, nil, 0)
		s.cache.mu.Lock()
		s.cache.pending, s.cache.lastAt = nil, time.Now()
		s.cache.mu.Unlock()
		close(stop)
		synctest.Wait()
		if !strings.Contains(html, "Scanning the folders") || strings.Contains(html, "late") {
			t.Errorf("the list from before the end:\n%s", html)
		}
		if html = list(); strings.Contains(html, "Scanning the folders") || !strings.Contains(html, `data-name="late"`) {
			t.Errorf("the next one:\n%s", html)
		}
	})
}

// The first scan is one for everybody who asks before it ends. What somebody asks for
// meanwhile comes after it, and not beside it.
func TestTheFirstScan(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	s := emptyServer(t)
	s.repos.scanning = true
	came := make(chan bool)
	for range 2 {
		go func() { s.currentRepos(); came <- true }()
	}
	select {
	case <-came:
		t.Error("it answers without a scan")
	case <-time.After(100 * time.Millisecond):
	}
	s.rescanAsync(true) // a folder is new
	s.repos.mu.Lock()
	if s.repos.res != nil {
		t.Error("another scan went by the first one")
	}
	s.repos.mu.Unlock()
	s.scanned(repos.Result{Configured: true}, nil, 0)
	<-came
	<-came
	s.Wait()
	if s.repos.res.Configured {
		t.Error("nobody looked at the new folder")
	}
	s.repos.mu.Lock()
	if s.goScan(); !s.repos.scanning {
		t.Error("another scan can begin beside this one")
	}
	s.repos.mu.Unlock()
	s.Wait()
}

func TestARequestDoesNotWaitForEver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{}
		s.repos.res, s.repos.at, s.repos.scanning, s.repos.asked = &repos.Result{}, time.Now(), true, 1
		began := time.Now()
		if _, scanning := s.currentRepos(); !scanning || time.Since(began) != scanWait {
			t.Errorf("after %s", time.Since(began))
		}
	})
}
