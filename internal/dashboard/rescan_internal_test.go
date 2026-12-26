package dashboard

import (
	"testing"
	"testing/synctest"
	"time"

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
