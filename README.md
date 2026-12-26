# flow

A terminal tool in Go that takes Claude Code through a plan, implementation, tests, review and fixes. flow runs on your computer, and the agent and the tests run in a separate Docker Sandbox for every task. Nothing reaches GitHub without human approval.

## Status

The whole path works from the full-screen interface (`flow tui`) and from single commands: plan, implementation, tests, review, fixes, human approval, merge and push. So far it has been checked only with a fake `sbx`, a fake `gh` and a fake Claude. The parts that depend on the real Docker Sandboxes come from its documentation and still need trials.

| Package | What it does |
|---|---|
| `internal/state` | `state.json`, task artifacts, locks, transition rules |
| `internal/config` | user and project configuration |
| `internal/auth` | login behind the `Provider` interface; the only implementation is the subscription |
| `internal/engine` | the state machine and the loop; `ports.go` describes what the engine needs from the sandbox, Git and Claude |
| `internal/github` | the list of repositories, through `gh` |
| `internal/gitx` | flow's own clones: fetch, import of agent commits, merge, push |
| `internal/repos` | known repositories and an overview of all tasks |
| `internal/sandbox` | Docker Sandboxes: every `sbx` call, the isolation checks and the agent's clone |
| `internal/tools` | tool versions in the sandbox, installed with mise |
| `internal/claude` | Claude Code calls, reading the event stream, prompts |
| `internal/host` | connects the engine to the real sandboxes, Git and Claude |
| `internal/cli` | commands, human confirmations, printing the state |
| `internal/tui` | the full-screen interface |
| `internal/termtext` | removes terminal control sequences from logs |

## Setup

You need a Mac with Apple silicon, Go 1.25 to build flow, git 2.38 or newer, [gh](https://cli.github.com) and [Docker Sandboxes](https://docs.docker.com/ai/sandboxes/) 0.55 or newer with a Docker account. Set these up once, flow never changes the settings of Docker Sandboxes itself:

```sh
brew install gh
brew trust docker/tap && brew install docker/tap/sbx
sbx login
sbx policy init balanced
sbx settings set ssh.agentForwardingEnabled false
sbx daemon restart
```

`sbx settings set telemetry.disabled true` also turns its usage statistics off.

```sh
go build -o flow ./cmd/flow
./flow login github
./flow doctor
./flow login
```

`flow doctor` checks everything flow needs and says what to fix. `flow login` opens Claude Code in a temporary sandbox, where you type `/login`, and then asks Claude one short question in a new sandbox to check that the login works. Commits get the author from your `git config --global` settings.

## Working

Commit `.flow/config.json` to the main branch of the repository and push it. Then:

```sh
flow plan "Add search by name" --repo owner/name
flow approve
flow review
flow done
flow merge
flow clean
```

`flow plan` takes the newest code from GitHub into flow's own clone. It does not look at your own copies of the repository and does not change them. The task gets a branch and a sandbox, the sandbox gets a clone without a remote, and commits come back to flow after every step. The branch name comes from the first words of the description or from `--branch`; when it is taken, also on GitHub, it gets the next number.

`flow replan "<notes>"` sends the plan back, `flow rework "<notes>"` the code, and `flow resume "<hint>"` resumes stopped work with a hint. `flow shell` opens a shell in the sandbox, and `--port 3000` publishes a port of the sandbox on 127.0.0.1 while the shell is open. After you change something there, `flow verify` commits it and repeats tests and review.

`flow merge` merges into the base branch and sends it to GitHub. `flow push` sends only the task branch and prints a link that opens a pull request. Both, and `flow done`, work only in an interactive terminal and ask first. On a merge conflict flow says what to run in `flow shell`.

A task can cover several repositories: `flow plan "..." --repo api --repo web`. The first one is the main one and sets `max_loops`. All of them get the same branch name, and the merge covers all of them.

When there are several unfinished tasks, choose one with `--task <name>`. `flow status --all` shows them all. The current directory never matters.

`flow clean` removes the sandbox after a merge, a push or `flow reset`, never on its own. It refuses when the sandbox has uncommitted changes. The branch in flow's clone and the task archive stay.

### Repositories

`flow repo list` shows the repositories of your GitHub account and the ones flow has already cloned. `flow plan --repo` clones a new one when it needs it, and `flow repo add owner/name` does it in advance. `flow repo remove` deletes flow's clone and the saved files.

Files ignored by Git, such as `.env`, are saved in flow once and copied to every sandbox of that repository. The agent can read them, so give it only test values:

```sh
flow files set --repo name .env < .env
```

### The interface

`flow tui` shows all tasks. You act in three places: the prompt, the plan and the code. Everything in between runs on its own, for several tasks at once.

| Keys | What they do |
|---|---|
| `j` `k`, `gg` `G`, `^d` `^u` | move |
| `l` or Enter, `h` or Esc | open, go back |
| `o` | new task; Tab switches between the prompt and the repositories |
| arrows, Space, letters | among the repositories: move, select, filter |
| `a` | approve the plan, or accept the code and merge it on GitHub after one question; code that changed after the last check has to pass tests and review again |
| `i`, `dd` | add or change a note on a line, delete it |
| `s` | send the plan or the code back with your notes |
| `J` `K` | next, previous file |
| `r`, `i` | retry stopped work, or retry it with a hint |
| `x`, `L` | interrupt the work, show its log |
| `?`, `q` | shortcuts, back or quit |

Work runs in the process that started it, so quitting interrupts it. flow asks first, saves the state, and `r` resumes the task later. Notes on lines are saved in the task at once.

### Configuration

`.flow/config.json` in the repository. flow reads it from the base branch on GitHub when the task starts and uses that copy until the end:

| Key | Meaning |
|---|---|
| `test_cmd` | the test command, required |
| `max_loops` | how many times the agent may fix the code in a round, 2 by default |
| `base_branch` | the branch to start from and merge into, by default the one set on GitHub |
| `tools` | tool versions installed with [mise](https://mise.jdx.dev), for example `{"node": "22", "java": "21"}` |
| `setup_cmd` | runs once before planning, for example `npm ci`; it must not change files tracked by Git |
| `allow_hosts` | extra addresses the sandbox may reach, for example `["repo.example.com:443"]` |
| `copy_files` | files saved with `flow files set` to copy to the sandbox, for example `[".env"]` |
| `critical_path_patterns` | files highlighted during your review |

`~/.config/flow/config.json` on your computer:

| Key | Meaning |
|---|---|
| `max_parallel_tasks` | how many tasks may work at once, 2 by default; the others wait in a queue |
| `sandbox` | limits of one sandbox, `{"memory": "4g", "cpus": 4}` by default |
| `editor_cmd` | the program for `flow edit-plan`, `["nvim"]` by default |
| `claude_extra_args` | extra arguments for Claude Code |
| `timeouts` | time limits: `setup`, `plan`, `implement`, `tests`, `review`, `fix` |

Exit codes: 0 success, 1 error or stopped work, 2 wrong usage, 3 another flow process is already working on the task, 130 interrupted by the user.

The plan, review, summaries and commit messages are always written in English, whatever the language of the task description.

## Security

The agent works without asking for permission to run commands, so the boundary is the sandbox: a separate virtual machine with its own Docker, without directories from your computer.

**Checks.** Before every step of the agent flow checks the version of `sbx`, that SSH agent forwarding is off, that the network policy blocks what it should, that `sbx` keeps no GitHub or Anthropic API keys, and that the sandbox has no directory from your computer. When a check fails, the work stops.

**GitHub.** Only flow talks to GitHub, through `gh`, and the login never enters a sandbox. flow asks before every merge and push, but it does not guard the repository itself. Turn on protection of the main branch (Settings > Rules or Branches) and forbid force pushes; when it requires a pull request, use `flow push` instead of `flow merge`.

**Agent code.** Everything the agent changed is only text for flow: it never runs hooks, tests or programs from the repository on your computer. Look at the critical files that flow lists before you accept the code, because you may run them later.

**Outgoing traffic.** The `balanced` policy lets the sandbox reach common package registries and the addresses from `allow_hosts` and `tools`. The agent can send the code of the task to any address it can reach.

**Login.** flow does not store the Claude login. Docker Sandboxes keep it and add it to requests outside the sandbox.

**Costs.** flow uses only the subscription and refuses settings that switch Claude Code to a paid API. After the limit is used up, Claude Code can use paid usage credits if you have them turned on. You can check and turn them off in [Settings > Usage](https://claude.ai/settings/usage).

## Tests

```sh
go test ./...
```

The tests use fake programs and temporary repositories only. `scripts/sandbox-trials.sh` checks the assumptions about the real Docker Sandboxes. It needs `sbx` that is installed and logged in, does not use Claude, and removes only the sandboxes it created. Give it the names of single trials, for example `t1`, to run only those.
