package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/client"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/daemon"
	"github.com/prajpold/flow/internal/daemon/daemontest"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/sock"
)

func TestMain(m *testing.M) {
	if root := os.Getenv("FLOW_TEST_LAB"); root != "" && len(os.Args) == 2 && os.Args[1] == "tui" {
		if err := window(root); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	daemontest.Main(m)
}

func want(t *testing.T, err error, code api.Code) {
	t.Helper()
	if api.CodeOf(err) != code {
		t.Fatalf("error %q (%v), want %q", api.CodeOf(err), err, code)
	}
}

func watch(t *testing.T, c *client.Client) (latest func() api.Overview, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var mu sync.Mutex
	var now api.Overview
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Watch(ctx, make(chan struct{}), func(o api.Overview) {
			mu.Lock()
			defer mu.Unlock()
			now = o
		})
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return func() api.Overview {
		mu.Lock()
		defer mu.Unlock()
		return now
	}, stop
}

func act(c *client.Client, ctx context.Context, a api.Act) error {
	_, err := c.Run(ctx, api.KindAct, a, nil)
	return err
}

func planRef(t *testing.T, c *client.Client, slug string) api.PlanRef {
	t.Helper()
	var d api.PlanData
	daemontest.Must(t, c.Call(t.Context(), api.CallPlan, api.Target{Task: slug}, &d))
	return d.Ref()
}

func TestWorkOutlivesClientsAndWindowsShowTheSame(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client("SSH_AUTH_SOCK=/somewhere/agent")
	first, stopFirst := watch(t, c)
	second, _ := watch(t, l.Client())
	l.Until("both windows are connected", func() bool { return first().Known && second().Known })
	slug := l.Create(c, "Say hello\nloudly", "me/api")
	for _, view := range []func() api.Overview{first, second} {
		l.Until("the plan is shown", func() bool {
			o := view()
			return len(o.Items) == 1 && o.Items[0].State.Phase == api.PlanReview && o.Items[0].Group == api.GroupBlocked && o.Items[0].Name == "Say hello"
		})
	}
	ref := planRef(t, c, slug)
	want(t, act(c, t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: api.PlanRef{Revision: ref.Revision, SHA: "old"}}), api.CodeStale)

	l.Hold("code")
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- act(c, ctx, api.Act{Task: slug, Action: api.ActApprove, Plan: ref}) }()
	l.Reached("code")
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	stopFirst()
	if strings.Contains(l.BoxFile("env"), "SSH_AUTH_SOCK") {
		t.Fatal("the agent sees SSH_AUTH_SOCK")
	}
	l.Until("the work is shown", func() bool { return second().Items[0].Group == api.GroupWorking && len(second().Work) == 1 })
	want(t, act(l.Client(), t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: ref}), api.CodeLocked)
	l.Free("code")
	l.Phase(slug, api.HumanReview)

	var info api.MergeInfo
	raw, err := c.Run(t.Context(), api.KindAcceptPreview, api.Target{Task: slug}, nil)
	daemontest.Must(t, err)
	daemontest.Must(t, json.Unmarshal(raw, &info))
	_, err = c.Run(t.Context(), api.KindAccept, api.MergeRequest{Task: slug, Info: info}, nil)
	daemontest.Must(t, err)
	if _, err = c.Run(t.Context(), api.KindAccept, api.MergeRequest{Task: slug, Info: info}, nil); err == nil {
		t.Fatal("the same code was accepted twice")
	}
	if got := l.Git(l.Remote("api"), "rev-list", "--count", "--merges", "main"); got != "1" {
		t.Fatal("merges:", got)
	}
	l.Until("the task is done", func() bool { return second().Items[0].Group == api.GroupDone })
}

func TestTwoClientsStartOneDaemon(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t)
	var wg sync.WaitGroup
	pids := make([]int, 6)
	for i := range pids {
		wg.Go(func() {
			c := l.Client()
			if _, err := c.Connect(t.Context()); err != nil {
				t.Error(err)
				return
			}
			h, err := c.Hello(t.Context())
			if err != nil {
				t.Error(err)
			}
			pids[i] = h.PID
		})
	}
	wg.Wait()
	for _, pid := range pids {
		if pid == 0 || pid != pids[0] {
			t.Fatal("several daemons:", pids)
		}
	}
	dir := host.DataDir(l.Home)
	for name, mode := range map[string]os.FileMode{"": 0o700, sock.Name: 0o600, client.LogFile: 0o600, "daemon.lock": 0o600} {
		info, err := os.Stat(filepath.Join(dir, name))
		daemontest.Must(t, err)
		if info.Mode().Perm() != mode {
			t.Errorf("%s has mode %v", name, info.Mode())
		}
	}
	syscall.Kill(pids[0], syscall.SIGHUP)
	time.Sleep(100 * time.Millisecond)
	if l.PID() != pids[0] {
		t.Fatal("SIGHUP stopped the daemon")
	}
	daemontest.Must(t, l.Client().Stop(t.Context(), false))
	l.Until("the daemon is gone", func() bool { return syscall.Kill(pids[0], 0) != nil })
	if _, err := os.Stat(filepath.Join(dir, sock.Name)); !errors.Is(err, os.ErrNotExist) {
		log, _ := os.ReadFile(filepath.Join(dir, client.LogFile))
		t.Fatalf("the socket is left: %v\n%s", err, log)
	}
	time.Sleep(time.Second)
	if pid := l.PID(); pid != 0 {
		t.Fatal("a late daemon runs after the stop:", pid)
	}
}

func TestLateDaemonDoesNotRunAfterAStop(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t)
	c := l.Client()
	start := func(at time.Time) error {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, c.Program, "daemon", "run")
		cmd.Env = append(append(os.Environ(), c.Env...), fmt.Sprintf("%s=%d", api.SpawnedEnv, at.UnixNano()))
		return cmd.Run()
	}
	_, err := c.Connect(t.Context())
	daemontest.Must(t, err)
	before := time.Now()
	daemontest.Must(t, c.Stop(t.Context(), false))
	l.Until("the daemon is gone", func() bool { return l.PID() == 0 })
	daemontest.Must(t, start(before))
	if l.PID() != 0 {
		t.Fatal("a daemon asked for before the stop runs")
	}
	_, err = c.Connect(t.Context())
	daemontest.Must(t, err)
	if l.PID() == 0 {
		t.Fatal("no daemon after a new command")
	}
}

func TestStoppedByAHumanIsNotInterrupted(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client()
	l.Hold("plan")
	ids := make(chan string, 1)
	ended := make(chan error, 1)
	go func() {
		_, err := c.Run(t.Context(), api.KindCreate, api.NewTask{Repos: []string{"me/api"}, Description: "Wait"}, func(e api.Event) {
			if e.Task != "" {
				ids <- e.Task
			}
		})
		ended <- err
	}()
	slug := <-ids
	l.Reached("plan")
	daemontest.Must(t, c.Call(t.Context(), api.CallCancel, api.Target{}, nil))
	want(t, <-ended, api.CodeBlocked)
	st := l.State(slug)
	if !st.Stopped() || st.Blocked.ResumePhase != api.Plan || api.GroupOf(st, false) != api.GroupIdle {
		t.Fatalf("%+v", st.Blocked)
	}
	l.Hold("plan")
	go func() { ended <- act(c, t.Context(), api.Act{Task: slug, Action: api.ActResume}) }()
	select {
	case err := <-ended:
		t.Fatal(err)
	case <-time.After(300 * time.Millisecond):
	}
	l.Reached("plan")
	pid := l.PID()
	syscall.Kill(pid, syscall.SIGTERM)
	l.Until("the daemon is gone", func() bool { return syscall.Kill(pid, 0) != nil })
	if st := l.State(slug); st.Phase != api.Blocked || st.Blocked.Reason != api.Interrupted || api.GroupOf(st, false) != api.GroupBlocked {
		t.Fatalf("%+v", st)
	}
}

func TestKilledDaemonRecovers(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client()
	latest, _ := watch(t, c)
	slug := l.Create(c, "Crash", "me/api")
	l.Hold("code")
	ref := planRef(t, c, slug)
	ended := make(chan error, 1)
	go func() { ended <- act(l.Client(), t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: ref}) }()
	l.Reached("code")
	l.Kill()
	want(t, <-ended, api.CodeLost)
	l.Phase(slug, api.Blocked)
	if st := l.State(slug); st.Blocked.Reason != api.Interrupted {
		t.Fatalf("%+v", st.Blocked)
	}
	l.Until("the window is connected again", func() bool {
		o := latest()
		return !o.Link.Down && len(o.Items) == 1 && o.Items[0].Group == api.GroupBlocked && o.Items[0].State.Phase == api.Blocked
	})
	l.Free("code")
	daemontest.Must(t, act(c, t.Context(), api.Act{Task: slug, Action: api.ActResume}))
	l.Phase(slug, api.HumanReview)
}

func TestRecoveredTaskWaitsForTheEndOfItsWork(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client()
	latest, _ := watch(t, c)
	slug := l.Create(c, "Slow recovery", "me/api")
	l.Hold("code")
	ref := planRef(t, c, slug)
	ended := make(chan error, 1)
	go func() { ended <- act(l.Client(), t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: ref}) }()
	l.Reached("code")
	l.Hold("stop")
	l.Kill()
	want(t, <-ended, api.CodeLost)
	l.Reached("stop")
	l.Free("code")
	time.Sleep(1200 * time.Millisecond)
	if it := latest().Items[0]; it.Group != api.GroupWorking {
		t.Fatalf("the window shows an unfinished recovery as ready: %+v", it)
	}
	resumed := make(chan error, 1)
	go func() { resumed <- act(l.Client(), t.Context(), api.Act{Task: slug, Action: api.ActRetry}) }()
	select {
	case err := <-resumed:
		t.Fatal("the resume did not wait:", err)
	case <-time.After(700 * time.Millisecond):
	}
	l.Free("stop")
	daemontest.Must(t, <-resumed)
	l.Phase(slug, api.HumanReview)
}

func deletion(l *daemontest.Lab, slug string) api.DeleteRequest {
	st := l.State(slug)
	return api.DeleteRequest{Task: slug, Phase: st.Phase, RunID: st.Run.RunID}
}

func TestDeleteWorkingTaskKeepsCommits(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client()
	slug := l.Create(c, "Delete me", "me/api")
	l.Hold("code")
	ref := planRef(t, c, slug)
	stale := deletion(l, slug)
	go act(l.Client(), t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: ref})
	l.Reached("code")
	_, err := c.Run(t.Context(), api.KindDelete, stale, nil)
	want(t, err, api.CodeStale)
	st := l.State(slug)
	_, err = c.Run(t.Context(), api.KindDelete, deletion(l, slug), nil)
	daemontest.Must(t, err)
	if l.State(slug).Exists() {
		t.Fatal("the task still exists")
	}
	if _, err := os.Stat(filepath.Join(l.Sbx.Home("flow"), "tasks", slug)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the worktree is left:", err)
	}
	if got := l.Git(l.Store().RepoGit(st.Repos[0].ID), "log", "-1", "--format=%s", st.Branch); got != "agent work" {
		t.Fatal("the commits were lost:", got)
	}
}

func TestDeleteRefusesAndResumes(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client()
	slug := l.Create(c, "Keep me", "me/api")
	lock, err := l.Store().Lock(slug)
	daemontest.Must(t, err)
	_, err = c.Run(t.Context(), api.KindDelete, deletion(l, slug), nil)
	want(t, err, api.CodeLocked)
	lock.Release()
	if st := l.State(slug); st.Phase != api.PlanReview || st.Removing {
		t.Fatalf("%+v", st)
	}

	dir := filepath.Join(l.Sbx.Home("flow"), "tasks", slug, "api")
	l.Git(dir, "checkout", "-q", "--orphan", "other")
	l.Git(dir, "commit", "-qm", "unrelated")
	l.Git(dir, "branch", "-qM", l.State(slug).Branch)
	_, err = c.Run(t.Context(), api.KindDelete, deletion(l, slug), nil)
	if err == nil || !strings.Contains(err.Error(), "nothing was deleted") {
		t.Fatal(err)
	}
	st := l.State(slug)
	if st.Phase != api.PlanReview || st.Removing {
		t.Fatalf("%+v", st)
	}
}

func TestStartedDaemonFinishesTheDeletion(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client()
	slug := l.Create(c, "Half deleted", "me/api")
	l.Kill()
	daemontest.Must(t, l.Store().Task(slug).MarkRemoving())
	e, err := l.Task(slug)
	daemontest.Must(t, err)
	if err := e.Replan(t.Context(), "again", nil, 0); err == nil || !strings.Contains(err.Error(), "being deleted") {
		t.Fatal(err)
	}
	_, err = c.Connect(t.Context())
	daemontest.Must(t, err)
	l.Until("the task is gone", func() bool { return !l.State(slug).Exists() })
}

func TestVersions(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	old := l.Client(daemontest.Other("old-build", api.Protocol)...)
	old.Build = "old-build"
	_, err := old.Connect(t.Context())
	daemontest.Must(t, err)
	pid := l.PID()
	c := l.Client()
	note, err := c.Connect(t.Context())
	if err != nil || note != "" || l.PID() == pid {
		t.Fatal("an idle daemon was not replaced:", note, err)
	}

	latest, stop := watch(t, c)
	l.Until("a window is open", func() bool { return latest().Known })
	pid = l.PID()
	next := l.Client()
	next.Build = "next-build"
	note, err = next.Connect(t.Context())
	if err != nil || note == "" || l.PID() != pid {
		t.Fatal("a daemon in use was replaced:", note, err)
	}
	next.Protocol = api.Protocol + 1
	_, err = next.Connect(t.Context())
	want(t, err, api.CodeProtocol)
	if !strings.Contains(err.Error(), "older than this flow") {
		t.Fatal(err)
	}
	stop()
	l.Kill()
	newer := l.Client(daemontest.Other("newer", api.Protocol+1)...)
	newer.Build, newer.Protocol = "newer", api.Protocol+1
	_, err = newer.Connect(t.Context())
	daemontest.Must(t, err)
	_, err = c.Connect(t.Context())
	want(t, err, api.CodeProtocol)
	if !strings.Contains(err.Error(), "update this flow") {
		t.Fatal(err)
	}
}

func TestCrashingDaemonIsNotStartedForever(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t)
	c := l.Client(daemontest.Crash())
	latest, _ := watch(t, c)
	l.Until("the window gives up", func() bool { return latest().Link.Failed })
	if o := latest(); !strings.Contains(o.Link.Log, "crashed on purpose") {
		t.Fatalf("%+v", o.Link)
	}
	count := func() int {
		data, _ := os.ReadFile(c.LogPath())
		return strings.Count(string(data), "crashed on purpose")
	}
	before := count()
	time.Sleep(time.Second)
	if before != 3 || count() != 3 {
		t.Fatal("starts:", before, count())
	}
}

func TestIdleDaemonEndsAndOtherWorkKeepsIt(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t)
	s := &daemon.Server{Host: l.Host, Engine: l.Engine, New: l.NewTask, IdleFor: 1500 * time.Millisecond}
	lock, err := l.Store().Lock("login")
	daemontest.Must(t, err)
	ended := make(chan error, 1)
	go func() { ended <- s.Run(t.Context()) }()
	l.Until("the daemon runs", func() bool { return l.PID() != 0 })
	select {
	case err := <-ended:
		t.Fatal("the daemon left another flow process alone:", err)
	case <-time.After(4 * time.Second):
	}
	lock.Release()
	select {
	case err := <-ended:
		daemontest.Must(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the idle daemon does not end")
	}
}

func TestLimitsMayBeMissing(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t)
	now := time.Now()
	answers := make(chan func() (*api.Limits, error), 1)
	answers <- func() (*api.Limits, error) {
		return &api.Limits{FiveHours: &api.Limit{Percent: 62, ReadAt: now, ResetsAt: now.Add(time.Hour)}, SevenDays: &api.Limit{Percent: 9, ReadAt: now, ResetsAt: now.Add(-time.Minute)}}, nil
	}
	s := &daemon.Server{Host: l.Host, Engine: l.Engine, New: l.NewTask, Limits: func(context.Context) (*api.Limits, error) { return (<-answers)() }}
	lock, err := l.Store().Lock("login")
	daemontest.Must(t, err)
	defer lock.Release()
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- s.Run(ctx) }()
	latest, stop := watch(t, l.Client())
	l.Until("the limits are shown", func() bool { return latest().Limits != nil })
	if got := latest().Limits; got.FiveHours == nil || got.FiveHours.Percent != 62 || got.SevenDays != nil {
		t.Fatalf("%+v", got)
	}
	stop()
	cancel()
	daemontest.Must(t, <-ended)
}

func TestNextOperationWaitsForTheEndOfTheLastOne(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	l.Sbx.Program("docker", `while [ -e "$FAKE_BOX/../../hold-end" ]; do : >"$FAKE_BOX/../../at-end"; sleep 0.05; done`)
	c := l.Client()
	latest, _ := watch(t, c)
	l.Hold("plan")
	created := make(chan error, 1)
	go func() {
		_, err := c.Run(t.Context(), api.KindCreate, api.NewTask{Repos: []string{"me/api"}, Description: "Slow end"}, nil)
		created <- err
	}()
	l.Reached("plan")
	l.Hold("end")
	l.Free("plan")
	l.Reached("end")
	slugs, err := l.Store().Slugs()
	daemontest.Must(t, err)
	slug := slugs[0]
	l.Until("the plan is saved", func() bool { return l.State(slug).Phase == api.PlanReview })
	if _, held, _ := l.Store().LockOwner(slug); !held {
		t.Fatal("the work has ended too early for this test")
	}
	time.Sleep(1200 * time.Millisecond)
	if it := latest().Items[0]; it.Group != api.GroupWorking || !it.Ending {
		t.Fatalf("the window asks for a decision too early: %+v", it)
	}
	l.Hold("code")
	approved := make(chan error, 1)
	ref := planRef(t, c, slug)
	go func() {
		approved <- act(l.Client(), t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: ref})
	}()
	select {
	case err := <-approved:
		t.Fatal("the approval did not wait:", err)
	case <-time.After(700 * time.Millisecond):
	}
	l.Free("end")
	daemontest.Must(t, <-created)
	l.Reached("code")
	want(t, act(c, t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: ref}), api.CodeLocked)
	l.Free("code")
	daemontest.Must(t, <-approved)
}

func TestTaskStoppedInTheQueueIsKept(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client()
	var slots []func()
	for range config.DefaultUser().MaxParallelAgents {
		release, err := l.Store().Slot(t.Context(), config.DefaultUser().MaxParallelAgents, nil, func() error { return nil })
		daemontest.Must(t, err)
		slots = append(slots, release)
	}
	created := make(chan error, 1)
	go func() {
		_, err := c.Run(t.Context(), api.KindCreate, api.NewTask{Repos: []string{"me/api"}, Description: "Queued work"}, nil)
		created <- err
	}()
	var slug string
	l.Until("the task waits", func() bool {
		states, _ := l.Store().States()
		if len(states) == 1 && states[0].Run.Queued {
			slug = states[0].Slug
		}
		return slug != ""
	})
	daemontest.Must(t, c.Call(t.Context(), api.CallCancel, api.Target{Task: slug}, nil))
	want(t, <-created, api.CodeBlocked)
	if st := l.State(slug); !st.Stopped() || !st.Unprepared {
		t.Fatalf("%+v", st)
	}
	for _, release := range slots {
		release()
	}
	daemontest.Must(t, act(c, t.Context(), api.Act{Task: slug, Action: api.ActResume}))
	l.Phase(slug, api.PlanReview)
	if !strings.Contains(l.BoxFile("prompt"), "Queued work") {
		t.Fatal("the description was lost")
	}
}

func accepted(t *testing.T, l *daemontest.Lab, c *client.Client) (slug string, info api.MergeInfo) {
	t.Helper()
	slug = l.Create(c, "Merge me", "me/api")
	daemontest.Must(t, act(c, t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: planRef(t, c, slug)}))
	raw, err := c.Run(t.Context(), api.KindAcceptPreview, api.Target{Task: slug}, nil)
	daemontest.Must(t, err)
	daemontest.Must(t, json.Unmarshal(raw, &info))
	return slug, info
}

func TestMergeIsNotDeletedNorRepeated(t *testing.T) {
	t.Parallel()
	for _, moment := range []string{"pre-receive", "post-receive"} {
		t.Run(moment, func(t *testing.T) {
			t.Parallel()
			l := daemontest.New(t, "api")
			killedMerge(t, l, l.Client(), moment, 1)
		})
	}
}

func killedMerge(t *testing.T, l *daemontest.Lab, c *client.Client, moment string, merges int) {
	t.Helper()
	slug, info := accepted(t, l, c)
	at, hold := filepath.Join(l.Root, "at-"+moment), filepath.Join(l.Root, "hold-"+moment)
	daemontest.Must(t, os.WriteFile(hold, nil, 0o600))
	hook := "#!/bin/sh\ncat >/dev/null\n: >'" + at + "'\nwhile [ -e '" + hold + "' ]; do sleep 0.05; done\n"
	path := filepath.Join(l.Remote("api"), "hooks", moment)
	daemontest.Must(t, os.MkdirAll(filepath.Dir(path), 0o700))
	daemontest.Must(t, os.WriteFile(path, []byte(hook), 0o700))
	ended := make(chan error, 1)
	go func() {
		_, err := c.Run(t.Context(), api.KindAccept, api.MergeRequest{Task: slug, Info: info}, nil)
		ended <- err
	}()
	l.Until("the push has begun", func() bool { _, err := os.Stat(at); return err == nil })
	_, err := c.Run(t.Context(), api.KindDelete, deletion(l, slug), nil)
	if err == nil || !strings.Contains(err.Error(), "sending the code") || l.State(slug).Removing {
		t.Fatal("a task was deleted during its merge:", err)
	}
	l.Kill()
	want(t, <-ended, api.CodeLost)
	os.Remove(hold)
	os.Remove(path)
	if _, err := c.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	var task api.Task
	daemontest.Must(t, c.Call(t.Context(), api.CallTask, api.Target{Task: slug}, &task))
	if task.State.Merged() {
		t.Fatal("the task claims a merge that flow did not see")
	}
	kind, preview := api.KindAccept, api.KindAcceptPreview
	if task.State.Phase == api.Done {
		kind, preview = api.KindMerge, api.KindMergePreview
	}
	raw, err := c.Run(t.Context(), preview, api.Target{Task: slug}, nil)
	daemontest.Must(t, err)
	daemontest.Must(t, json.Unmarshal(raw, &info))
	_, err = c.Run(t.Context(), kind, api.MergeRequest{Task: slug, Info: info}, nil)
	daemontest.Must(t, err)
	if got := l.Git(l.Remote("api"), "rev-list", "--count", "--merges", "main"); got != strconv.Itoa(merges) {
		t.Fatal("merges:", got)
	}
	if st := l.State(slug); !st.Merged() || st.Repos[0].MergeCommit != l.Git(l.Remote("api"), "rev-parse", "main") {
		t.Fatalf("%+v", st)
	}
}
