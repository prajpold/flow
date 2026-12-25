# flow

A terminal tool in Go that takes Claude Code through a plan, implementation, tests, review and fixes in a Dev Container. Nothing reaches the main branch without human approval.

## Status

The whole path works from the full-screen interface (`flow tui`) and from single commands: plan, implementation, tests, review, fixes, human approval and merge. It has been checked with a fake Claude in a real container, also with two repositories at once, but not with the real Claude yet.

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
| `internal/tui` | the full-screen interface |
| `internal/termtext` | removes terminal control sequences from logs |

## Running

You need Go 1.25, git 2.38, Docker and the [devcontainer CLI](https://github.com/devcontainers/cli) 0.87 (`npm install -g @devcontainers/cli`), each in this version or newer. The project container must have Claude Code 2.1.259 or newer.

```sh
go build -o flow ./cmd/flow
./flow --help
```

### The interface

`flow tui` works from any directory and shows tasks from all known repositories. A repository becomes known after `flow trust`. You act in three places: the prompt, the plan and the code. Everything in between runs on its own, for several tasks at once.

| Keys | What they do |
|---|---|
| `j` `k`, `gg` `G`, `^d` `^u` | move |
| `l` or Enter, `h` or Esc | open, go back |
| `o` | new task; Tab switches between the prompt and the repositories, Space selects |
| `a` | approve the plan, or accept the code and merge it after one question |
| `i`, `dd` | add or change a note on a line, delete it |
| `s` | send the plan or the code back with your notes |
| `J` `K` | next, previous file |
| `r`, `i` | retry stopped work, or retry it with a hint |
| `x`, `L` | interrupt the work, show its log |
| `?`, `q` | shortcuts, back or quit |

Work runs in the process that started it, so quitting interrupts it. flow asks first, saves the state, and `r` resumes the task later. Notes on lines are saved in the task at once.

### Single commands

Commit `.flow/config.json` and `.devcontainer/devcontainer.json` to the main branch and run `flow trust` there. Then:

```sh
flow plan "Add search by name"
flow approve
flow review
flow done
flow merge
flow clean
```

`flow replan "<notes>"` sends the plan back, `flow rework "<notes>"` the code, and `flow resume "<hint>"` resumes stopped work with a hint.

`flow plan` starts from the local main branch, without a fetch, and creates a branch and a worktree in `~/worktrees/<task>/<repository>`. Uncommitted changes in your own directory stay there and do not enter the task. The branch name comes from the first words of the description or from `--branch`; when it is taken, it gets the next number. `flow plan --here` works on the current branch of the current directory instead.

A task can cover several repositories: `flow plan "..." --repo api --repo web`. The first one is the main one, its Dev Container and `max_loops` are used. All of them get the same branch name, and the merge covers all of them.

All repositories share one container, so it needs the tools of all of them. Only the main repository needs a `devcontainer.json`. flow adds Features to it from `container_features` of every repository and from `devcontainer.json` of the others. When two of them set the same Feature differently, the main repository wins, then `container_features`, and `flow plan` shows a note. Local Features of the other repositories are skipped. Versions pinned in `devcontainer-lock.json` are kept.

Commands work on the task whose worktree you are in. Elsewhere in the repository they take its only unfinished task, or the one given with `--task <name>`. `--repo <path>` points to another directory. `flow status --all` shows tasks from all known repositories and works from any directory.

`flow clean` removes the container, the worktree and the agent's repository after a merge or `flow reset`, never on its own. It refuses when the worktree has uncommitted changes; files ignored by Git are deleted with the worktree. The branch, the task archive and the Docker image stay.

### Configuration

`.flow/config.json` in the repository:

| Key | Meaning |
|---|---|
| `test_cmd` | the test command, required |
| `max_loops` | how many times the agent may fix the code in a round, 2 by default |
| `base_branch` | the main branch, by default the one from origin, `main` or `master` |
| `critical_path_patterns` | files highlighted during your review |
| `container_features` | extra [Dev Container Features](https://containers.dev/features) from a registry, for example `{"ghcr.io/devcontainers/features/node:1": {"version": "22"}}` |
| `copy_files` | files ignored by Git to copy from the main directory to a new worktree, for example `[".env"]`; the agent can read them |

`~/.config/flow/config.json` on your computer, among others:

| Key | Meaning |
|---|---|
| `worktree_root` | where new worktrees are created, `~/worktrees` by default |
| `max_parallel_tasks` | how many tasks may work at once, 2 by default; the others wait in a queue |
| `editor_cmd`, `review_cmd` | programs for the plan and for the code review |
| `timeouts` | time limits: `up`, `plan`, `implement`, `tests`, `review`, `fix` |

Exit codes: 0 success, 1 error or stopped work, 2 wrong usage, 3 another flow process is already working on the task or in its directory, 130 interrupted by the user.

The plan, review, summaries and commit messages are always written in English, whatever the language of the task description.

## Security

The agent works in the container without asking for permission to run commands, so the boundary is the container and whatever you let into it.

`flow up` refuses a configuration that gives the host to the agent: `privileged`, the Docker socket, the whole home directory, `initializeCommand`, Docker Compose, separate mounts of parts of the project directory, host devices, the network or processes of the host, and capabilities such as `SYS_ADMIN`. It also checks what the Features and the image ask for, before the start and again in the running container. The deliberate exception is `"allow_unsafe_container": true` in `~/.config/flow/config.json`; it turns off all these refusals at once. Even then the container does not get the flow directories or the real `.git`, unless you let the whole home directory in.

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
