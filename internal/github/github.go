package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	CredentialHelper = "!gh auth git-credential"

	listPath   = "user/repos?per_page=100&sort=full_name&affiliation=owner,collaborator,organization_member"
	exitNoAuth = 4
)

var (
	ErrNotLoggedIn = errors.New("flow is not logged in to GitHub, run: flow login github")
	ErrNotFound    = errors.New("GitHub does not show this repository to your account")
)

type Repository struct {
	ID            int64  `json:"id"`
	Owner         string `json:"owner"`
	Name          string `json:"name"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	CanPush       bool   `json:"can_push"`
	CloneURL      string `json:"clone_url"`
}

func (r Repository) FullName() string { return r.Owner + "/" + r.Name }

type Client struct{ Bin string }

func (c Client) Repositories(ctx context.Context) ([]Repository, error) {
	data, err := c.api(ctx, "--paginate", "--slurp", listPath)
	if err != nil {
		return nil, err
	}
	var pages [][]answer
	if err := json.Unmarshal(data, &pages); err != nil {
		return nil, fmt.Errorf("gh returned an unexpected list of repositories: %w", err)
	}
	seen := map[int64]bool{}
	list := []Repository{}
	for _, page := range pages {
		for _, a := range page {
			r, err := a.repository()
			if err != nil {
				return nil, err
			}
			if !seen[r.ID] {
				seen[r.ID] = true
				list = append(list, r)
			}
		}
	}
	return list, nil
}

func (c Client) Repository(ctx context.Context, fullName string) (Repository, error) {
	if !validFullName(fullName) {
		return Repository{}, fmt.Errorf("bad repository name %q, use owner/name", fullName)
	}
	data, err := c.api(ctx, "repos/"+fullName)
	if err != nil {
		return Repository{}, err
	}
	var a answer
	if err := json.Unmarshal(data, &a); err != nil {
		return Repository{}, fmt.Errorf("gh returned an unexpected repository: %w", err)
	}
	return a.repository()
}

func (c Client) CanPushWorkflows(ctx context.Context) (bool, error) {
	data, err := c.api(ctx, "--include", "user")
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(data)) {
		name, value, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found && name == "" {
			break
		}
		if strings.EqualFold(name, "X-Oauth-Scopes") {
			for scope := range strings.SplitSeq(value, ",") {
				if strings.TrimSpace(scope) == "workflow" {
					return true, nil
				}
			}
			return false, nil
		}
	}
	return true, nil
}

type answer struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	Disabled      bool   `json:"disabled"`
	CloneURL      string `json:"clone_url"`
	Permissions   struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

func (a answer) repository() (Repository, error) {
	r := Repository{
		ID: a.ID, Owner: a.Owner.Login, Name: a.Name, DefaultBranch: a.DefaultBranch,
		Private: a.Private, Archived: a.Archived, CanPush: a.Permissions.Push && !a.Disabled, CloneURL: a.CloneURL,
	}
	if r.ID <= 0 || !validFullName(r.FullName()) || r.CloneURL == "" {
		return r, fmt.Errorf("gh returned an incomplete repository %q", r.FullName())
	}
	return r, nil
}

var namePart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func validFullName(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	for _, part := range []string{owner, name} {
		ok = ok && namePart.MatchString(part) && !strings.HasPrefix(part, "-") && part != "." && part != ".."
	}
	return ok
}

func (c Client) api(ctx context.Context, args ...string) ([]byte, error) {
	bin := c.Bin
	if bin == "" {
		bin = "gh"
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"api", "--hostname", "github.com", "--method", "GET"}, args...)...)
	cmd.Env = append(Env(os.Environ()), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1")
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if err == nil {
		return out.Bytes(), nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, exec.ErrNotFound) {
		return nil, errors.New("gh is not installed, install it with: brew install gh")
	}
	text := strings.TrimSpace(errOut.String())
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == exitNoAuth, strings.Contains(text, "HTTP 401"):
		return nil, ErrNotLoggedIn
	case strings.Contains(text, "HTTP 404"):
		return nil, ErrNotFound
	case text == "":
		return nil, fmt.Errorf("gh: %w", err)
	}
	return nil, fmt.Errorf("gh: %s", text)
}

func Env(environ []string) []string {
	var out []string
	for _, kv := range environ {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST", "GH_REPO", "GH_DEBUG", "DEBUG":
		default:
			out = append(out, kv)
		}
	}
	return out
}
