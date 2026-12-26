package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	minClaude     = "2.1.259"
	maxClaudeHome = 32 << 20
)

const saveClaudeScript = `
mkdir -p .claude
[ -e .claude.json ] || echo '{}' >.claude.json
exec tar -cf - .claude .claude.json
`

func (b Box) SaveClaudeHome(ctx context.Context) ([]byte, error) {
	var out bytes.Buffer
	err := b.Script(ctx, nil, &capped{w: &out, left: maxClaudeHome}, saveClaudeScript)
	if err == nil && out.Len() == 0 {
		err = errors.New("the Claude settings in the sandbox are empty")
	}
	return out.Bytes(), err
}

const restoreClaudeScript = `
rm -rf .claude .claude.json CLAUDE.md .mcp.json
rm -rf workspace/.claude workspace/CLAUDE.md workspace/CLAUDE.local.md workspace/.mcp.json
exec tar -xf -
`

func (b Box) RestoreClaudeHome(ctx context.Context, saved []byte) error {
	if len(saved) == 0 {
		return errors.New("there is no saved copy of the Claude settings")
	}
	return b.Script(ctx, bytes.NewReader(saved), io.Discard, restoreClaudeScript)
}

func (b Box) ClaudeVersion(ctx context.Context) (string, error) {
	var out bytes.Buffer
	if err := b.Script(ctx, nil, &capped{w: &out, left: 4 << 10}, `exec claude --version </dev/null`); err != nil {
		return "", err
	}
	version, _, _ := strings.Cut(strings.TrimSpace(out.String()), " ")
	var got, want [3]int
	if _, err := fmt.Sscanf(version, "%d.%d.%d", &got[0], &got[1], &got[2]); err != nil {
		return "", fmt.Errorf("unknown Claude Code version %.40q", version)
	}
	fmt.Sscanf(minClaude, "%d.%d.%d", &want[0], &want[1], &want[2])
	for i := range got {
		if got[i] > want[i] {
			break
		}
		if got[i] < want[i] {
			return "", fmt.Errorf("Claude Code %s or newer is needed in the sandbox, found %s", minClaude, version)
		}
	}
	return version, nil
}
