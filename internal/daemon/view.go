package daemon

import (
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
)

const nameBytes = 200

func (s *Server) overview() (api.View, error) {
	store := s.Host.Store()
	all, err := repos.Tasks(store, time.Now())
	if err != nil {
		return api.View{}, err
	}
	known, err := s.Host.Catalog().Load()
	if err != nil {
		return api.View{}, err
	}
	out := api.View{Repos: known.Entries(), Listed: known.FetchedAt, Errors: all.Errors}
	labels := map[string]string{}
	for _, e := range out.Repos {
		labels[e.ID] = e.Label
	}
	for _, t := range all.Tasks {
		if t.State.Phase.Working() && !t.Running {
			if t, err = again(store, t); err != nil {
				return api.View{}, err
			}
		}
		task := store.Task(t.State.Slug)
		name, err := taskName(task, t.State)
		if err != nil {
			return api.View{}, err
		}
		label := labels[t.State.Main().ID]
		if label == "" {
			label = t.State.Main().Name
		}
		it := api.Item{ID: t.State.Slug, Name: name, Label: label, State: t.State, Running: t.Running, Group: api.GroupOf(t.State, t.Running)}
		if len(t.State.Repos) > 0 && t.State.PortBase != 0 {
			it.Path = "~/tasks/" + it.ID + "/" + t.State.Main().Dir
		}
		it.Op = s.creator(it.ID)
		if o := s.phaseWork(it.ID, nil); it.Running && it.Group == api.GroupBlocked && o != nil {
			it.Group, it.Ending = api.GroupWorking, true
		}
		if err := details(task, &it); err != nil {
			out.Errors = append(out.Errors, err.Error())
		}
		out.Items = append(out.Items, it)
	}
	out.Items = append(out.Items, s.making(out.Items)...)
	api.SortItems(out.Items)
	return out, nil
}

func details(task state.Task, it *api.Item) error {
	notes, err := task.Read(state.NotesFile)
	if err != nil {
		return err
	}
	drafts, err := task.Read(state.CommentsFile)
	if err != nil {
		return err
	}
	it.Stamp = plan.Version(it.State.UpdatedAt.Format(time.RFC3339Nano), notes, drafts)
	seen := task.Reviews()
	it.Marks = seen.Stamp()
	if it.State.Phase == api.HumanReview {
		it.Seen, it.Pages = seen.Code.Count(it.State.CodeVersion())
		if list, err := task.Notes(); err == nil {
			it.Drafts = len(list)
		}
		return nil
	}
	if it.State.Phase == api.PlanReview {
		if _, sha, _, err := task.Plan(); err == nil {
			it.Seen, it.Pages = seen.Plan.Count(sha)
		}
		comments, err := task.Comments()
		it.Drafts = len(comments.Drafts)
		return err
	}
	if it.State.Phase.Working() || it.State.Phase == api.Blocked {
		it.Done, it.All, err = task.Progress()
	}
	return err
}

func taskName(task state.Task, st api.State) (string, error) {
	if st.Title != "" {
		return st.Title, nil
	}
	text, err := task.Read(state.TaskFile)
	if err != nil {
		return "", err
	}
	if name := firstLine(text); name != "" {
		return name, nil
	}
	return st.Branch, nil
}

func firstLine(text string) string {
	name, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if len(name) > nameBytes {
		name = strings.ToValidUTF8(name[:nameBytes], "")
	}
	return name
}

func (s *Server) creator(slug string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.ops {
		if _, task, making := o.item(); making && task == slug {
			return o.id
		}
	}
	return ""
}

func (s *Server) making(known []api.Item) (out []api.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.ops {
		it, task, making := o.item()
		if making && (task == "" || !slices.ContainsFunc(known, func(k api.Item) bool { return k.ID == task })) {
			out = append(out, it)
		}
	}
	return out
}

func again(store state.Store, t repos.Task) (repos.Task, error) {
	slug := t.State.Slug
	st, err := store.Task(slug).Load()
	if err != nil {
		return t, err
	}
	st.Slug, t.State = slug, st
	_, t.Running, err = store.LockOwner(slug)
	return t, err
}
