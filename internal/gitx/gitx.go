package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

type Repo struct {
	Dir    string
	Remote Remote
}

func Bare(dir string, remote Remote) Repo { return Repo{Dir: dir, Remote: remote} }

func git(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd
}

func Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := git(ctx, append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	return cmd
}

func (r Repo) Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := Command(ctx, append([]string{
		"-c", "core.quotePath=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "--git-dir=" + r.Dir,
	}, args...)...)
	cmd.Dir = r.Dir
	return cmd
}

func (r Repo) run(ctx context.Context, args ...string) (string, error) {
	return output(ctx, r.Command(ctx, args...))
}

func (r Repo) line(ctx context.Context, args ...string) (string, error) {
	out, err := r.run(ctx, args...)
	return strings.TrimSuffix(out, "\n"), err
}

func output(ctx context.Context, cmd *exec.Cmd) (string, error) {
	var out bytes.Buffer
	err := pipe(ctx, cmd, &out)
	return out.String(), err
}

func pipe(ctx context.Context, cmd *exec.Cmd, out io.Writer) error {
	var errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &errOut
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if text := strings.TrimSpace(errOut.String()); text != "" {
		return fmt.Errorf("git: %w: %s", err, text)
	}
	return fmt.Errorf("git: %w", err)
}

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func (r Repo) commit(ctx context.Context, rev string) (string, error) {
	return r.line(ctx, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
}

func (r Repo) Resolve(ctx context.Context, branch string) (string, error) {
	c, err := r.commit(ctx, "refs/heads/"+branch)
	if exitCode(err) > 0 {
		return "", fmt.Errorf("there is no branch %s in the repository of flow", branch)
	}
	return c, err
}

func (r Repo) refExists(ctx context.Context, ref string) (bool, error) {
	_, err := r.run(ctx, "show-ref", "--verify", "--quiet", ref)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

func ValidBranch(ctx context.Context, name string) (bool, error) {
	_, err := output(ctx, Command(ctx, "check-ref-format", "refs/heads/"+name))
	if exitCode(err) > 0 {
		return false, nil
	}
	return err == nil && !strings.HasPrefix(name, "-"), err
}

func (r Repo) BranchTaken(ctx context.Context, branch string) (bool, error) {
	for _, ref := range []string{"refs/heads/" + branch, originHeads + branch} {
		if ok, err := r.refExists(ctx, ref); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func (r Repo) CreateBranch(ctx context.Context, branch, commit string) error {
	_, err := r.run(ctx, "update-ref", "refs/heads/"+branch, commit, "")
	return err
}

func (r Repo) DeleteBranch(ctx context.Context, branch, commit string) error {
	_, err := r.run(ctx, "update-ref", "-d", "refs/heads/"+branch, commit)
	return err
}

func (r Repo) IsAncestor(ctx context.Context, ancestor, commit string) (bool, error) {
	_, err := r.run(ctx, "merge-base", "--is-ancestor", ancestor, commit)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

func (r Repo) MergeBase(ctx context.Context, a, b string) (string, error) {
	out, err := r.line(ctx, "merge-base", a, b)
	if exitCode(err) == 1 {
		return "", errors.New("the task branch and the main branch share no history")
	}
	return out, err
}

func (r Repo) CommitTree(ctx context.Context, commit string) (string, error) {
	return r.line(ctx, "rev-parse", "--verify", "--end-of-options", commit+"^{tree}")
}

func (r Repo) CountCommits(ctx context.Context, from, to string) (int, error) {
	out, err := r.line(ctx, "rev-list", "--count", from+".."+to, "--")
	if err != nil {
		return 0, err
	}
	var n int
	_, err = fmt.Sscan(out, &n)
	return n, err
}

const (
	ModeFile    = "100644"
	ModeExec    = "100755"
	ModeGitlink = "160000"
)

func (r Repo) HasSubmodules(ctx context.Context, commit string) (bool, error) {
	out, err := r.run(ctx, "ls-tree", "-r", "-z", "--full-tree", commit)
	return strings.HasPrefix(out, ModeGitlink+" ") || strings.Contains(out, "\x00"+ModeGitlink+" "), err
}

func Identity(ctx context.Context) (name, email string, err error) {
	for key, value := range map[string]*string{"user.name": &name, "user.email": &email} {
		cmd := git(ctx, "config", "--get", key)
		cmd.Dir = "/"
		out, err := output(ctx, cmd)
		if err != nil && exitCode(err) != 1 {
			return "", "", err
		}
		*value = strings.TrimSpace(out)
	}
	if name == "" || email == "" {
		return "", "", errors.New("Git does not know the commit author, run: git config --global user.name \"<name>\" and git config --global user.email <email>")
	}
	return name, email, nil
}

func (Repo) Identity(ctx context.Context) (name, email string, err error) { return Identity(ctx) }
