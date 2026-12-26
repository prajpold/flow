package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/gitx"
)

const configFile = ".flow/config.json"

var ErrNoConfig = errors.New("no " + configFile)

type Base struct {
	Branch string
	Commit string
	Config config.Repo
	Data   []byte
}

func ReadBase(ctx context.Context, git gitx.Repo, defaultBranch string) (Base, error) {
	b, err := readBase(ctx, git, defaultBranch)
	if err != nil || b.Config.BaseBranch == "" || b.Config.BaseBranch == defaultBranch {
		return b, err
	}
	other := b.Config.BaseBranch
	if b, err = readBase(ctx, git, other); err != nil {
		return Base{}, err
	}
	if b.Config.BaseBranch != "" && b.Config.BaseBranch != other {
		return Base{}, fmt.Errorf("branch %s on GitHub: base_branch in %s is %s, but branch %s says %s",
			other, configFile, b.Config.BaseBranch, defaultBranch, other)
	}
	return b, nil
}

func readBase(ctx context.Context, git gitx.Repo, branch string) (Base, error) {
	b := Base{Branch: branch}
	var err error
	if b.Commit, err = git.OriginHead(ctx, branch); err != nil {
		return Base{}, err
	}
	fail := func(err error) (Base, error) {
		return Base{}, fmt.Errorf("branch %s on GitHub: %w", branch, err)
	}
	tree, err := git.Tree(ctx, b.Commit)
	if err != nil {
		return fail(err)
	}
	for _, mode := range tree {
		if mode == gitx.ModeGitlink {
			return fail(errors.New("repositories with submodules are not supported"))
		}
	}
	data, found, err := git.BaseFile(ctx, b.Commit, configFile)
	if err != nil {
		return fail(err)
	}
	if !found {
		return fail(fmt.Errorf(`%w, add it with at least a test command, for example: {"test_cmd": "npm test"}`, ErrNoConfig))
	}
	if b.Config, err = config.ParseRepo(data); err != nil {
		return fail(err)
	}
	b.Data = data
	return b, nil
}
