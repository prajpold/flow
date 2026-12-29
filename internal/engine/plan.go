package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/plan"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/termtext"
)

const maxProblems = 30

func (s *session) supported(ctx context.Context) error {
	return s.each(func(_ int, r state.Repo, git Repo) error {
		for _, name := range []string{openspec.Config, openspec.OldConfig} {
			text, found, err := git.File(ctx, r.BaseCommit, name)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			if err := openspec.CheckConfig(text); err != nil {
				return usage("%v", err)
			}
			if hooks := openspec.SkippedActions(text); len(hooks) > 0 {
				s.note("%s: flow does not run the actions of %s for %s", r.Name, name, strings.Join(hooks, ", "))
			}
		}
		return nil
	})
}

func (s *session) repoNames() (out []string) {
	for _, r := range s.st.Repos {
		out = append(out, r.Name)
	}
	return out
}

func (s *session) specs(ctx context.Context) (files []map[string]string, err error) {
	err = s.each(func(_ int, r state.Repo, git Repo) error {
		found, err := git.Files(ctx, r.BaseCommit, openspec.Root)
		maps.DeleteFunc(found, func(_, text string) bool { return strings.HasPrefix(text, "\x00") })
		files = append(files, found)
		return err
	})
	return files, err
}

func capabilities(files map[string]string) map[string]string {
	out := map[string]string{}
	for name, text := range files {
		if capability, ok := openspec.Capability(name); ok {
			out[capability] = text
		}
	}
	return out
}

func (s *session) plan(ctx context.Context) error {
	if err := s.ready(ctx, true); err != nil {
		return err
	}
	base, err := s.specs(ctx)
	if err != nil {
		return err
	}
	if s.st.Change == "" {
		taken := map[string]bool{}
		for _, files := range base {
			maps.Copy(taken, openspec.Names(slices.Collect(maps.Keys(files))))
		}
		if err := s.update(func(st *state.State) { st.Change = openspec.ChangeName(st.Slug, taken) }); err != nil {
			return err
		}
	}
	req, previous, err := s.planRequest()
	if err != nil {
		return err
	}
	if err := s.unchanged(ctx, nil); err != nil {
		return err
	}
	for i, files := range base {
		guides, err := s.Sandbox.Guides(ctx, s.st.Change, files)
		if err != nil {
			return s.named(i, envErr(ctx, err))
		}
		req.Guides = append(req.Guides, RepoGuides{s.st.Repos[i].Name, guides})
	}
	draft, err := s.draftPlan(ctx, req, previous, base)
	if err != nil {
		return err
	}
	if err := draft.err(); err != nil {
		return err
	}
	if err := s.task.Keep(time.Now(), state.PlanFile); err != nil {
		return err
	}
	draft.plan.Divide(s.tracks())
	if err := s.task.SavePlan(draft.plan); err != nil {
		return err
	}
	err = s.update(func(st *state.State) { st.Phase, st.PlanRevision = state.PlanReview, draft.plan.Revision })
	if err != nil {
		return err
	}
	return s.task.Archive(time.Now(), state.HintFile)
}

func (s *session) tracks() int {
	return cmp.Or(s.st.MaxTracks, s.Tracks, config.DefaultUser().MaxTracksPerTask)
}

func (s *session) divideAgain(p plan.Plan, tracks int) error {
	if err := s.task.Keep(time.Now(), state.PlanFile); err != nil {
		return err
	}
	p.Divide(tracks)
	if err := s.task.SavePlan(p); err != nil {
		return err
	}
	return s.update(func(st *state.State) { st.MaxTracks = tracks })
}

func (s *session) planRequest() (req PlanRequest, previous *plan.Plan, err error) {
	if req.Task, err = s.task.Read(state.TaskFile); err != nil {
		return req, nil, err
	}
	if req.Hint, err = s.task.Read(state.HintFile); err != nil {
		return req, nil, err
	}
	req.Tracks = s.tracks()
	p, _, found, err := s.task.Plan()
	if err != nil || !found {
		return req, nil, err
	}
	comments, err := s.task.Comments()
	req.Previous, req.Comments = p.Answer(), plan.TextOf(comments.SentFor(p.Revision))
	return req, &p, err
}

type draft struct {
	plan     plan.Plan
	answer   string
	problems []string
}

func (d draft) err() error {
	switch {
	case d.answer == "":
		return stop(state.PlanMissing, "Claude returned no plan")
	case len(d.problems) > 0:
		return stop(state.PlanInvalid, "the plan is wrong also after a correction: %s", strings.Join(d.problems[:min(len(d.problems), 5)], "; "))
	}
	return nil
}

func (s *session) draftPlan(ctx context.Context, req PlanRequest, previous *plan.Plan, base []map[string]string) (draft, error) {
	first, err := s.askPlan(ctx, req, previous, base)
	if err != nil || first.answer == "" {
		return first, err
	}
	wrong := append(slices.Clone(first.problems), first.plan.Doubts()...)
	if len(wrong) == 0 {
		return first, nil
	}
	req.Rejected, req.Problems = first.answer, wrong[:min(len(wrong), maxProblems)]
	second, err := s.askPlan(ctx, req, previous, base)
	if len(first.problems) > 0 {
		return second, err
	}
	var h *halt
	switch {
	case ctx.Err() != nil, errors.As(err, &h) && h.reason == state.WorkspaceModified:
		return second, err
	case err != nil, second.err() != nil:
		return first, nil
	}
	return second, nil
}

func (s *session) askPlan(ctx context.Context, req PlanRequest, previous *plan.Plan, base []map[string]string) (d draft, err error) {
	err = s.claude(ctx, s.Timeouts.Plan, func(ctx context.Context, call Call) error {
		req.Call = call
		answer, err := s.Claude.Plan(ctx, req)
		if errors.Is(err, ErrNoOutput) {
			return nil
		}
		d.answer = string(answer)
		return err
	})
	if err != nil {
		return d, err
	}
	if err := s.unchanged(ctx, nil); err != nil || d.answer == "" {
		return d, err
	}
	revision, created := 1, time.Now().Format(time.DateOnly)
	if previous != nil {
		revision, created = previous.Revision+1, previous.Created
	}
	d.plan, d.problems = plan.Build([]byte(d.answer), previous, revision, created, s.repoNames())
	if len(d.problems) > 0 {
		return d, nil
	}
	err = s.each(func(i int, r state.Repo, git Repo) error {
		if err := confirm(ctx, git, r, &d.plan); err != nil {
			return err
		}
		if d.problems = append(d.problems, openspec.Compare(&d.plan, r.Name, capabilities(base[i]))...); len(d.problems) > 0 {
			return nil
		}
		files := maps.Clone(base[i])
		change := openspec.Files(d.plan, r.Name)
		if change == nil {
			return nil
		}
		for name, text := range change {
			files[path.Join(openspec.ChangeDir(s.st.Change), name)] = text
		}
		problems, err := s.Sandbox.CheckChange(ctx, s.st.Change, files)
		for _, p := range problems {
			if s.prefix(i) != "" {
				p = r.Name + ": " + p
			}
			d.problems = append(d.problems, p)
		}
		return envErr(ctx, err)
	})
	return d, err
}

func confirm(ctx context.Context, git Repo, r state.Repo, p *plan.Plan) error {
	for i, step := range p.Steps {
		if step.Repo != r.Name {
			continue
		}
		p.Steps[i].MissingFiles = []string{}
		for _, name := range step.Files {
			found, err := git.Exists(ctx, r.BaseCommit, name)
			if err != nil {
				return err
			}
			if !found && !p.Creates(r.Name, name) {
				p.Steps[i].MissingFiles = append(p.Steps[i].MissingFiles, name)
			}
		}
		for j := range step.Evidence {
			e := &p.Steps[i].Evidence[j]
			text, found, err := git.File(ctx, r.BaseCommit, e.File)
			if err != nil {
				return err
			}
			e.Confirm(text, found)
		}
	}
	return nil
}

func (s *session) approvedPlan() (plan.Plan, error) {
	p, sum, found, err := s.task.Plan()
	if err != nil {
		return p, err
	}
	if !found || sum != s.st.PlanSHA {
		return p, fmt.Errorf("%s changed after flow approve", s.task.Path(state.PlanFile))
	}
	return p, nil
}

func (s *session) commitPlan(ctx context.Context) (plan.Plan, error) {
	p, err := s.approvedPlan()
	if err != nil {
		return p, err
	}
	dir := openspec.ChangeDir(s.st.Change)
	err = s.each(func(i int, r state.Repo, git Repo) error {
		files := openspec.Files(p, r.Name)
		if files == nil || r.ImportedCommit != r.BaseCommit {
			return nil
		}
		if err := s.writeFiles(ctx, i, dir, files, "Plan: "+p.Goal); err != nil {
			return err
		}
		head := s.st.Repos[i].ImportedCommit
		saved, err := changeFiles(ctx, git, head, dir)
		if err != nil {
			return err
		}
		names, err := git.Changed(ctx, r.BaseCommit, head)
		if err != nil {
			return err
		}
		if !maps.Equal(saved, files) || len(names) != len(files) {
			return stop(state.GitImportFailed, "the first commit does not hold exactly the approved plan, run flow reset --force and start again")
		}
		return nil
	})
	return p, err
}

func (s *session) writeFiles(ctx context.Context, i int, dir string, files map[string]string, message string) error {
	return s.flowCommit(ctx, i, func(agent AgentRepo) error { return agent.WriteFiles(ctx, dir, files, message) })
}

func changeFiles(ctx context.Context, git Repo, commit, dir string) (map[string]string, error) {
	files, err := git.Files(ctx, commit, dir)
	out := map[string]string{}
	for name, text := range files {
		out[strings.TrimPrefix(name, dir+"/")] = text
	}
	return out, err
}

func (s *session) changeDir(r state.Repo) string {
	if r.ChangeArchived != "" {
		return openspec.ArchiveDir + "/" + r.ChangeArchived
	}
	return openspec.ChangeDir(s.st.Change)
}

func finished(files map[string]string) map[string]string {
	files = maps.Clone(files)
	files[openspec.TasksFile] = openspec.MarkAll(files[openspec.TasksFile])
	return files
}

func (s *session) protect(ctx context.Context) error {
	p, err := s.approvedPlan()
	if err != nil {
		return err
	}
	var marked progress
	err = s.each(func(i int, _ state.Repo, git Repo) error {
		r := s.st.Repos[i]
		want := openspec.Files(p, r.Name)
		if want == nil {
			return nil
		}
		dir := s.changeDir(r)
		have, err := changeFiles(ctx, git, r.ImportedCommit, dir)
		if err != nil {
			return err
		}
		if r.ChangeArchived != "" {
			want = finished(want)
		} else {
			want[openspec.TasksFile] = openspec.KeepMarks(want[openspec.TasksFile], have[openspec.TasksFile])
		}
		done, all := openspec.Count(want[openspec.TasksFile])
		marked.done, marked.all = marked.done+done, marked.all+all
		if maps.Equal(have, want) {
			return nil
		}
		if err := s.writeFiles(ctx, i, dir, want, "flow: restore the approved plan"); err != nil {
			return err
		}
		have, err = changeFiles(ctx, git, s.st.Repos[i].ImportedCommit, dir)
		if err == nil && !maps.Equal(have, want) {
			err = stop(state.EnvError, "could not restore the approved plan in %s", dir)
		}
		return err
	})
	if err != nil {
		return err
	}
	return s.saveProgress(marked)
}

func (s *session) planText(ctx context.Context, p plan.Plan) (text PlanText, err error) {
	var evidence strings.Builder
	for _, step := range p.Steps {
		for _, e := range step.Evidence {
			if !e.Confirmed {
				continue
			}
			where := e.File
			if len(s.st.Repos) > 1 {
				where = step.Repo + "/" + where
			}
			fmt.Fprintf(&evidence, "- %s\n  %s:%d-%d, %s\n", step.Text, where, e.FocusStart, e.FocusEnd, e.Reason)
		}
	}
	text.Evidence, text.Change = evidence.String(), s.st.Change
	err = s.each(func(i int, r state.Repo, git Repo) error {
		if !p.HasRepo(r.Name) {
			return nil
		}
		text.Repos = append(text.Repos, r.Name)
		dir := s.changeDir(r)
		files, err := changeFiles(ctx, git, r.ImportedCommit, dir)
		text.Files += openspec.Describe(files, path.Join(s.prefix(i), dir))
		text.Archived = r.ChangeArchived != ""
		return err
	})
	return text, err
}

type progress struct{ done, all int }

func (s *session) saveProgress(p progress) error {
	return s.task.Write(state.ProgressFile, fmt.Appendf(nil, "%d/%d\n", p.done, p.all))
}

var progressEvery = 20 * time.Second

func (s *session) watchTasks(ctx context.Context) (stopWatching func(), err error) {
	p, err := s.approvedPlan()
	if err != nil {
		return nil, err
	}
	names := map[int]string{}
	for i, r := range s.st.Repos {
		if p.HasRepo(r.Name) && r.ChangeArchived == "" {
			names[i] = openspec.ChangeDir(s.st.Change) + "/" + openspec.TasksFile
		}
	}
	if len(names) == 0 {
		return func() {}, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	repos := s.Repos
	go func() {
		defer close(ended)
		tick := time.NewTicker(progressEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			var now progress
			for i, name := range names {
				text, err := repos[i].Agent.ReadFile(ctx, name)
				done, all := openspec.Count(text)
				if err != nil || all == 0 {
					now = progress{}
					break
				}
				now.done, now.all = now.done+done, now.all+all
			}
			if now.all > 0 && ctx.Err() == nil {
				_ = s.saveProgress(now)
			}
		}
	}()
	return func() { cancel(); <-ended }, nil
}

func (s *session) unmarked(ctx context.Context) (out []Finding, err error) {
	p, err := s.approvedPlan()
	if err != nil {
		return nil, err
	}
	err = s.each(func(_ int, r state.Repo, git Repo) error {
		if !p.HasRepo(r.Name) || r.ChangeArchived != "" {
			return nil
		}
		name := openspec.ChangeDir(s.st.Change) + "/" + openspec.TasksFile
		text, _, err := git.File(ctx, r.ImportedCommit, name)
		for _, t := range openspec.Tasks(text) {
			if !t.Done {
				out = append(out, Finding{Severity: Blocking, Repo: r.Name, File: name, Line: &t.Line, Message: "This task is not marked as done: " + t.Text})
			}
		}
		return err
	})
	return out, err
}

const maxQuestion = 2000

func (s *session) finishedTasks(ctx context.Context, message string) error {
	left, err := s.unmarked(ctx)
	if err != nil || len(left) == 0 {
		return err
	}
	text := []rune(strings.TrimSpace(termtext.Strip(message)))
	if len(text) > maxQuestion {
		text = append([]rune("..."), text[len(text)-maxQuestion:]...)
	}
	if len(text) == 0 {
		text = []rune(left[0].Message)
	}
	return stop(state.AgentPaused, "the agent left %d of its tasks not done and says: %s", len(left), string(text))
}

func (s *session) archive(ctx context.Context) error {
	if err := s.ready(ctx, false); err != nil {
		return err
	}
	if err := s.unchanged(ctx, nil); err != nil {
		return err
	}
	p, err := s.approvedPlan()
	if err != nil {
		return err
	}
	err = s.each(func(i int, r state.Repo, git Repo) error {
		before := s.st.Iteration.Repos[i].Tree
		if r.ChangeArchived != "" || !p.HasRepo(r.Name) {
			return nil
		}
		tree, err := git.CommitTree(ctx, r.ImportedCommit)
		if err != nil {
			return err
		}
		if tree == before {
			if err := s.runArchive(ctx, i); err != nil {
				return err
			}
		}
		dir, err := s.archivedChange(ctx, git, before, s.st.Repos[i].ImportedCommit, finished(openspec.Files(p, r.Name)))
		if err != nil {
			return err
		}
		return s.update(func(st *state.State) { st.Repos[i].ChangeArchived = dir })
	})
	if err != nil {
		return err
	}
	trees, err := s.trees(ctx)
	if err != nil {
		return err
	}
	for i, r := range s.st.Repos {
		if (r.ChangeArchived == "" || !p.HasRepo(r.Name)) && trees[i] != s.st.Iteration.Repos[i].Tree {
			return stop(state.WorkspaceModified, "the code changed during the iteration")
		}
	}
	notesUsed := s.st.HumanNotes
	err = s.update(func(st *state.State) {
		st.Phase, st.HumanNotes = state.HumanReview, false
		for i := range st.Repos {
			st.Repos[i].VerifiedTree = trees[i]
		}
	})
	if err != nil || !notesUsed {
		return err
	}
	return s.task.Archive(time.Now(), state.HumanReviewFile)
}

func (s *session) runArchive(ctx context.Context, i int) error {
	problem := ""
	err := s.flowCommit(ctx, i, func(agent AgentRepo) (err error) {
		problem, err = agent.ArchiveChange(ctx, s.st.Change, "flow: archive the change "+s.st.Change)
		return err
	})
	if err == nil && problem != "" {
		err = stop(state.OpenSpecFailed, "OpenSpec could not archive the change: %s", problem)
	}
	return err
}

func (s *session) archivedChange(ctx context.Context, git Repo, before, after string, want map[string]string) (string, error) {
	names, err := git.Changed(ctx, before, after)
	if err != nil {
		return "", err
	}
	dir := ""
	for _, name := range names {
		if !inOpenSpec(name) {
			return "", stop(state.OpenSpecFailed, "archiving changed %s, which is outside %s/", name, openspec.Root)
		}
		if rest, ok := strings.CutPrefix(name, openspec.ArchiveDir+"/"); ok {
			folder, _, _ := strings.Cut(rest, "/")
			if change, _ := openspec.ArchivedName(folder); change != s.st.Change || dir != "" && dir != folder {
				return "", stop(state.OpenSpecFailed, "archiving changed another archived change: %s", folder)
			}
			dir = folder
			continue
		}
		if _, ok := openspec.Capability(name); !ok && !strings.HasPrefix(name, openspec.ChangeDir(s.st.Change)+"/") {
			return "", stop(state.OpenSpecFailed, "archiving changed an unexpected file: %s", name)
		}
	}
	if dir == "" {
		return "", stop(state.OpenSpecFailed, "OpenSpec did not move the change to %s", openspec.ArchiveDir)
	}
	have, err := changeFiles(ctx, git, after, openspec.ArchiveDir+"/"+dir)
	if err != nil {
		return "", err
	}
	left, err := git.Files(ctx, after, openspec.ChangeDir(s.st.Change))
	if err == nil && (!maps.Equal(have, want) || len(left) > 0) {
		err = stop(state.OpenSpecFailed, "the archived change differs from the approved plan")
	}
	return dir, err
}
