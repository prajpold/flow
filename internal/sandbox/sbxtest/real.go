package sbxtest

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/prajpold/flow/internal/sandbox"
)

const realSbx = `#!/bin/bash
export HOME="$REAL_HOME"
unset XDG_CONFIG_HOME GIT_CONFIG_NOSYSTEM
[ "$2" = create ] || exec sbx "$@"
name=
for ((i = 1; i < $#; i++)); do
	next=$((i + 1))
	[ "${!i}" != --name ] || name=${!next}
done
echo "$name" >>"$LAB/created"
sbx "$@" || exit
sbx --no-input exec -i --no-progress "$name" -- sh -c '
rm -f "$HOME/.local/bin/claude" && cat >"$HOME/.local/bin/claude" && chmod 755 "$HOME/.local/bin/claude" &&
	rm -rf "$HOME/.local/share/claude" && [ "$(command -v claude)" = "$HOME/.local/bin/claude" ] && claude --version' <"$LAB/claude" >&2
`

func NeedReal(t testing.TB) {
	t.Helper()
	if os.Getenv("FLOW_REAL_SBX") != "1" {
		t.Skip("set FLOW_REAL_SBX=1 to create real sandboxes")
	}
	if os.Getenv("REAL_HOME") == "" {
		t.Setenv("REAL_HOME", os.Getenv("HOME"))
	}
}

func Real(t testing.TB, root, claude string) (program, name string) {
	t.Helper()
	t.Setenv("LAB", root)
	program, name = filepath.Join(root, "sbx"), "flow-trial-"+strconv.Itoa(os.Getpid())
	for path, text := range map[string]string{program: realSbx, filepath.Join(root, "claude"): "#!/bin/sh\n" + claude} {
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if created, _ := os.ReadFile(filepath.Join(root, "created")); len(created) == 0 {
			return
		}
		if err := (sandbox.Box{CLI: sandbox.CLI{Program: program}, Name: name}).Delete(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return program, name
}
