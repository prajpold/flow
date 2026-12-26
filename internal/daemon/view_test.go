package daemon

import (
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/sock"
	"github.com/prajpold/flow/internal/state"
)

func TestNameOfATask(t *testing.T) {
	s := &Server{Host: host.Host{Home: t.TempDir()}}
	st := state.State{SchemaVersion: state.SchemaVersion, Phase: state.PlanReview, Slug: "add-search-a1b2c3", Branch: "add-search", PortBase: 20000,
		Repos: []state.Repo{{ID: "api-1", Name: "api", Dir: "api", Main: true}}}
	task := s.Host.Store().Task(st.Slug)
	check := func(want string) {
		t.Helper()
		if err := task.Save(st); err != nil {
			t.Fatal(err)
		}
		all, err := s.overview()
		if err != nil || len(all.Items) != 1 || all.Items[0].Name != want || all.Items[0].Path != "~/tasks/add-search-a1b2c3/api" {
			t.Fatalf("%+v %v, want %q", all.Items, err, want)
		}
	}
	check("add-search")
	if err := task.Write(state.TaskFile, []byte("zrob wyszukiwanie\npo nazwie")); err != nil {
		t.Fatal(err)
	}
	check("zrob wyszukiwanie")
	st.Title = "Add search by name"
	check("Add search by name")
}

func TestOnlyOneDaemonWaitsForTheLock(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "flow-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := &Server{Host: host.Host{Home: dir}, Log: io.Discard}
	data := host.DataDir(dir)
	hold := func(l net.Listener, after time.Duration) {
		t.Helper()
		lock, err := s.Host.Store().LockDaemon(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(after, func() {
			if l != nil {
				l.Close()
			}
			lock.Release()
		})
	}
	if err := sock.Dir(data); err != nil {
		t.Fatal(err)
	}
	l, err := sock.Listen(data)
	if err != nil {
		t.Fatal(err)
	}
	hold(l, 50*time.Millisecond)
	if lock, err := s.alone(t.Context(), data); lock != nil || err != nil {
		t.Fatal("the second daemon waited for the first one to stop:", lock, err)
	}
	time.Sleep(100 * time.Millisecond)
	hold(nil, 300*time.Millisecond)
	lock, err := s.alone(t.Context(), data)
	if lock == nil || err != nil {
		t.Fatal("a new daemon did not wait for a closing one:", err)
	}
	lock.Release()
}
