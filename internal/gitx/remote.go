package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/github"
)

type Remote struct {
	URL    string
	Helper string
}

func Bare(dir string, remote Remote) Repo {
	return Repo{Root: dir, GitDir: dir, Common: dir, Remote: remote}
}

func Clone(ctx context.Context, dir string, remote Remote) (r Repo, defaultBranch string, err error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Repo{}, "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	if _, err := output(ctx, Command(ctx, "init", "--quiet", "--bare", "--template=", "--", dir)); err != nil {
		return Repo{}, "", err
	}
	r = Bare(dir, remote)
	defaultBranch, err = r.Fetch(ctx)
	return r, defaultBranch, err
}

func (r Repo) network(ctx context.Context, args ...string) *exec.Cmd {
	cmd := Command(ctx, append([]string{
		"-c", "credential.helper=", "-c", "credential.helper=" + r.Remote.Helper,
		"-c", "gc.auto=0", "-c", "maintenance.auto=false", "--git-dir=" + r.GitDir,
	}, args...)...)
	cmd.Dir = r.Root
	cmd.Env = append(github.Env(cmd.Env), "LC_ALL=C", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=false")
	return cmd
}

const originHeads = "refs/remotes/origin/"

func (r Repo) Fetch(ctx context.Context) (defaultBranch string, err error) {
	out, err := output(ctx, r.network(ctx, "ls-remote", "--symref", "--", r.Remote.URL, "HEAD"))
	if err != nil {
		return "", loginError(err)
	}
	first, _, _ := strings.Cut(out, "\n")
	ref, _, _ := strings.Cut(first, "\t")
	defaultBranch, ok := strings.CutPrefix(ref, "ref: refs/heads/")
	if !ok {
		return "", errors.New("the repository on GitHub has no commits")
	}
	if _, err := output(ctx, r.network(ctx, "fetch", "--quiet", "--atomic", "--prune", "--no-tags", "--no-write-fetch-head",
		"--no-recurse-submodules", "--no-auto-maintenance", "--refmap=", "--", r.Remote.URL, "+refs/heads/*:"+originHeads+"*")); err != nil {
		return "", err
	}
	if _, err := r.OriginHead(ctx, defaultBranch); err != nil {
		return "", err
	}
	return defaultBranch, nil
}

func (r Repo) OriginHead(ctx context.Context, branch string) (string, error) {
	c, err := r.commit(ctx, originHeads+branch)
	if exitCode(err) > 0 {
		return "", fmt.Errorf("there is no branch %s on GitHub", branch)
	}
	return c, err
}

func (r Repo) UpdateBase(ctx context.Context, base string) (string, error) {
	if r.Remote.URL == "" {
		return r.Resolve(ctx, base)
	}
	if _, err := r.Fetch(ctx); err != nil {
		return "", err
	}
	return r.OriginHead(ctx, base)
}

func (r Repo) Push(ctx context.Context, commit, branch string) error {
	cmd := r.network(ctx, "push", "--porcelain", "--no-verify", "--no-follow-tags", "--recurse-submodules=no", "--", r.Remote.URL, commit+":refs/heads/"+branch)
	var out bytes.Buffer
	if err := pipe(ctx, cmd, &out); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return pushError(branch, out.String(), err)
	}
	_, err := r.run(context.WithoutCancel(ctx), "update-ref", originHeads+branch, commit)
	return err
}

func loginError(err error) error {
	for _, text := range []string{"could not read Username", "could not read Password", "Authentication failed"} {
		if strings.Contains(err.Error(), text) {
			return github.ErrNotLoggedIn
		}
	}
	return err
}

func pushError(branch, report string, err error) error {
	status := ""
	for _, line := range strings.Split(report, "\n") {
		if rest, ok := strings.CutPrefix(line, "!\t"); ok {
			_, status, _ = strings.Cut(rest, "\t")
		}
	}
	text := status + "\n" + err.Error()
	contains := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(text, p) {
				return true
			}
		}
		return false
	}
	switch {
	case strings.HasPrefix(status, "[rejected]"), strings.HasPrefix(status, "[remote rejected]") && contains("cannot lock ref", "failed to update ref"):
		return fmt.Errorf("%w: %s", engine.ErrBaseMoved, branch)
	case contains("protected branch", "GH006", "GH013", "rule violations"):
		return fmt.Errorf("%w: %s", engine.ErrProtected, branch)
	case contains("without `workflow` scope", "without `workflows` permission"):
		return errors.New("GitHub rejected a change in .github/workflows, the login has no workflow permission, run: flow login github")
	}
	return loginError(err)
}

func (r Repo) MergeAndPush(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	if err := needVersion(ctx, 2, 38); err != nil {
		return "", err
	}
	merged, err := r.mergeCommit(ctx, baseHead, commit, message)
	if err == nil {
		err = r.Push(ctx, merged, base)
	}
	if err != nil {
		return "", err
	}
	return merged, nil
}

func (r Repo) BaseFile(ctx context.Context, commit, path string) (data []byte, found bool, err error) {
	out, err := r.run(ctx, "ls-tree", "-l", "-z", "--full-tree", commit, "--", path)
	if err != nil || out == "" {
		return nil, false, err
	}
	info, _, _ := strings.Cut(out, "\t")
	f := strings.Fields(info)
	if len(f) != 4 || f[0] != ModeFile && f[0] != ModeExec {
		return nil, false, fmt.Errorf("%s is not a regular file", path)
	}
	var size int64
	if _, err := fmt.Sscan(f[3], &size); err != nil || size > maxBaseFile {
		return nil, false, fmt.Errorf("%s is too large", path)
	}
	text, err := r.run(ctx, "cat-file", "blob", f[2])
	return []byte(text), err == nil, err
}

const maxBaseFile = 256 << 10
