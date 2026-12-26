package box

import (
	"context"
	"io"
	"strconv"
)

const prepareHome = `
[ -z "$(find . -mindepth 1 -print -quit)" ] || fail "$HOME is not empty, a previous task was not cleaned"
mkdir run tmp
`

func (u User) Prepare(ctx context.Context) error {
	if err := u.KillAll(ctx); err != nil {
		return err
	}
	return u.Script(ctx, nil, io.Discard, prepareHome)
}

const resetClaude = `
find . -mindepth 1 -maxdepth 1 ! -type d -delete || fail "cannot remove files from $HOME"
for d in .claude .config/claude .config/git; do
	[ ! -e "$d" ] || chmod -R u+rwX "$d"
	rm -rf "$d" || fail "cannot remove $HOME/$d"
done
mkdir .claude
`

func (u User) ResetClaude(ctx context.Context) error {
	return u.Script(ctx, nil, io.Discard, resetClaude)
}

const cleanHome = killAll + `
chmod -R u+rwX . 2>/dev/null
find . -mindepth 1 -delete || fail "cannot remove all files from $HOME"
ipcrm --all >/dev/null 2>&1
for d in /tmp /dev/shm /dev/mqueue; do
	find "$d" -mindepth 1 -user "$1" -type d -exec chmod u+rwx {} + 2>/dev/null
	find "$d" -mindepth 1 -depth -user "$1" -delete 2>/dev/null
	left=$(find "$d" -mindepth 1 -user "$1" -print -quit 2>/dev/null)
	[ -z "$left" ] || fail "cannot remove $left"
done
`

func (u User) Clean(ctx context.Context) error {
	return u.Script(ctx, nil, io.Discard, cleanHome, strconv.Itoa(u.ID))
}
