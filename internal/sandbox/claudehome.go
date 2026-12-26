package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

const (
	minClaude     = "2.1.259"
	maxClaudeHome = 32 << 20
)

const credentials = ".credentials.json"

func (b Box) SaveClaudeHome(ctx context.Context) ([]byte, error) {
	var out bytes.Buffer
	err := b.Script(ctx, nil, &capped{w: &out, left: maxClaudeHome}, `
mkdir -p .claude
[ -e .claude.json ] || echo '{}' >.claude.json
exec tar -cf - .claude .claude.json
`)
	if err != nil {
		return nil, err
	}
	return configDir(&out)
}

func configDir(in io.Reader) ([]byte, error) {
	return rewrite(in, func(h *tar.Header, content []byte) ([]byte, error) {
		h.Name = path.Clean(h.Name)
		if h.Name == ".claude.json" {
			var settings map[string]json.RawMessage
			if err := json.Unmarshal(content, &settings); err != nil {
				return nil, fmt.Errorf("the Claude settings in the sandbox are not readable: %w", err)
			}
			delete(settings, "mcpServers")
			delete(settings, "oauthAccount")
			return json.Marshal(settings)
		}
		name, ok := strings.CutPrefix(h.Name, ".claude/")
		if !ok {
			h.Name = ""
		} else {
			h.Name = name
		}
		return content, nil
	})
}

func rewrite(in io.Reader, change func(h *tar.Header, content []byte) ([]byte, error)) ([]byte, error) {
	var out bytes.Buffer
	r, w := tar.NewReader(in), tar.NewWriter(&out)
	files := 0
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("the Claude settings from the sandbox: %w", err)
		}
		content, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		if content, err = change(h, content); err != nil {
			return nil, err
		}
		if h.Name == "" {
			continue
		}
		h.Size = int64(len(content))
		if err := w.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := w.Write(content); err != nil {
			return nil, err
		}
		files++
	}
	if files == 0 {
		return nil, errors.New("the Claude settings in the sandbox are empty")
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (b Box) UpdateLogin(ctx context.Context, saved []byte) ([]byte, error) {
	var login bytes.Buffer
	err := b.Script(ctx, nil, &capped{w: &login, left: 64 << 10}, `
f=.claude/.credentials.json
[ ! -f "$f" ] || [ -L "$f" ] || exec cat "$f"
`)
	if err != nil || login.Len() == 0 {
		return saved, err
	}
	if !json.Valid(login.Bytes()) {
		return nil, errors.New("the login in the sandbox is not readable, run: flow login")
	}
	clean, err := rewrite(bytes.NewReader(saved), func(h *tar.Header, content []byte) ([]byte, error) {
		if h.Name == credentials {
			h.Name = ""
		}
		return content, nil
	})
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	if err := w.WriteHeader(&tar.Header{Name: credentials, Mode: 0o600, Size: int64(login.Len()), Typeflag: tar.TypeReg}); err != nil {
		return nil, err
	}
	if _, err := w.Write(login.Bytes()); err != nil {
		return nil, err
	}
	if err := w.Flush(); err != nil {
		return nil, err
	}
	return append(out.Bytes(), clean...), nil
}

const restoreClaudeScript = `
rm -rf .claude/CLAUDE.md .claude/rules CLAUDE.md CLAUDE.local.md .mcp.json
for d in tasks "tasks/$FLOW_TASK"; do
	rm -rf "$d/.claude" "$d/CLAUDE.md" "$d/CLAUDE.local.md" "$d/.mcp.json"
done
sudo -n rm -rf "$t/claude" && mkdir -m 700 "$t/claude" || fail "cannot renew the Claude settings"
exec tar -xf - -C "$t/claude"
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
