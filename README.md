# flow

A terminal tool in Go that takes Claude Code through a plan, implementation, tests, review and fixes in a Dev Container. Nothing reaches the main branch without human approval.

## Status

The whole path works in the terminal: plan, implementation, tests, review, fixes, human approval and merge. It has been checked with a fake Claude in a real container, but not with the real Claude yet. The TUI is missing.

| Package | What it does |
|---|---|
| `internal/state` | `state.json`, task artifacts, locks, transition rules |
| `internal/config` | user and project configuration |
| `internal/auth` | login behind the `Provider` interface; the only implementation is the subscription |
| `internal/engine` | the state machine and the loop; `ports.go` describes what the engine needs from the container, Git and Claude |
| `internal/gitx` | the repository on the host: code fingerprint, import of agent commits, merge |
| `internal/trust` | approval of the project and container configuration (`flow trust`) |
| `internal/devcontainer` | the container and the separate agent repository |
| `internal/claude` | Claude Code calls, passing the token, reading the event stream, prompts |
| `internal/repos` | the list of known repositories and the state of their tasks |
| `internal/host` | connects the engine to the real Git, Docker and Claude |
| `internal/cli` | commands, human confirmations, printing the state |
| `internal/termtext` | removes terminal control sequences from logs |

## Running

You need Go 1.25, git 2.38, Docker and the [devcontainer CLI](https://github.com/devcontainers/cli) (`npm install -g @devcontainers/cli`), each in this version or newer. The project container must have Claude Code 2.1.259 or newer.

```sh
go build -o flow ./cmd/flow
./flow --help
```

Commands work on the repository in the current directory or in the one given with `--repo <path>`. `flow status --all` shows tasks from all repositories where `flow trust` was run, and works from any directory.

Exit codes: 0 success, 1 error or stopped work, 2 wrong usage, 3 another flow process is already working on the task or in its directory, 130 interrupted by the user.

The plan, review, summaries and commit messages are always written in English, whatever the language of the task description.

## Security

The agent works in the container without asking for permission to run commands, so the boundary is the container and whatever you let into it.

`flow up` refuses a configuration that gives the host to the agent: `privileged`, the Docker socket, the whole home directory, `initializeCommand`, Docker Compose and separate mounts of parts of the project directory. The deliberate exception is `"allow_unsafe_container": true` in `~/.config/flow/config.json`; it turns off all these refusals at once. Even then the container does not get the flow directories or the real `.git`, unless you let the whole home directory in.

When the approved configuration changes, flow recreates the container it made for the task. It never touches a container made by something else.

**Claude Code version.** The `claude-code` feature always installs the latest version. To pin it, install Claude Code in a Dockerfile and turn off updates in `devcontainer.json`:

```dockerfile
RUN npm install -g @anthropic-ai/claude-code@X.Y.Z
```

```json
"containerEnv": { "DISABLE_AUTOUPDATER": "1" }
```

**Outgoing traffic.** By default the container has full internet access, so the agent can send code and the token out. You can limit this with a firewall, for example based on [`init-firewall.sh`](https://github.com/anthropics/claude-code/blob/main/.devcontainer/init-firewall.sh) from the Claude Code repository. A firewall in the container needs the `NET_ADMIN` and `NET_RAW` capabilities, and a user with `sudo` can remove it. The [documentation](https://code.claude.com/docs/en/network-config#network-access-requirements) lists the addresses it needs, plus the package registries of your project.

**Main branch.** flow asks for approval before a merge, but it does not guard the remote repository. Turn on protection of the main branch on GitHub (Settings > Rules or Branches): require a pull request and forbid force pushes. Do not put SSH keys or a GitHub token into the container.

**Token.** `flow login` saves a one-year token from `claude setup-token` in the macOS keychain, or on Linux in a file with 0600 permissions. It reaches the container only through stdin, and flow logs show asterisks instead. While the agent works, the token is in the environment of the `claude` process, so the agent can read it. If you suspect a leak, revoke it in your account settings on claude.ai, create a new one with `claude setup-token` and run `flow login`. Deleting the token from the computer does not revoke it.

**Costs.** flow uses only the subscription and stops the phase when Claude reports another way of logging in. After the limit is used up, Claude Code can use paid usage credits if you have them turned on. You can check and turn them off in [Settings > Usage](https://claude.ai/settings/usage).

## Tests

```sh
go test ./...
```

Trials in a real container are off by default. They use a fake Claude and remove only the containers and images they created:

```sh
FLOW_E2E=1 go test -run TestE2E ./internal/devcontainer ./internal/cli
```
