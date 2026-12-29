# flow

A terminal tool in Go that takes Claude Code through a plan, implementation, tests, review and fixes. flow runs on your computer, and the agents and the tests run in one Docker Sandbox, where every task has its own Git worktree. Nothing reaches GitHub without human approval.

## Status

The whole path works from the full-screen interface (`flow tui`) and from single commands: plan, implementation, tests, review, fixes, human approval, merge and push. The tests use a fake `sbx`, a fake `gh` and a fake Claude. Two tasks at once on one repository, and two tasks that change the same requirement, were also checked in a real Docker Sandbox with a fake Claude, and so were a window and a daemon killed during the work and during a merge. A whole task with the real Claude has not been checked yet.

| Package | What it does |
|---|---|
| `internal/state` | `state.json`, task artifacts, locks, transition rules |
| `internal/config` | user and project configuration |
| `internal/auth` | login behind the `Provider` interface; the only implementation is the subscription |
| `internal/engine` | the state machine and the loop; `ports.go` describes what the engine needs from the sandbox, Git and Claude |
| `internal/github` | the list of repositories, through `gh` |
| `internal/gitx` | flow's own clones: fetch, import of agent commits, merge, push |
| `internal/repos` | known repositories and an overview of all tasks |
| `internal/sandbox` | Docker Sandboxes: every `sbx` call, the isolation checks, the processes and the worktrees of tasks |
| `internal/tools` | tool versions in the sandbox, installed with mise |
| `internal/claude` | Claude Code calls, reading the event stream, prompts |
| `internal/host` | connects the engine to the real sandboxes, Git and Claude |
| `internal/daemon` | the background process: runs all work, computes the state of every task, answers clients |
| `internal/client` | connects commands and windows to the daemon and starts it when needed |
| `internal/api` | the messages between the daemon and its clients |
| `internal/sock` | the Unix socket, open only to your user |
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

`flow doctor` checks everything flow needs and says what to fix. `flow login` opens Claude Code in the sandbox, where you type `/login`, and then asks Claude one short question to check that the login works. Commits get the author from your `git config --global` settings.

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

`flow plan` takes the newest code from GitHub into flow's own clone. It does not look at your own copies of the repository and does not change them. The task gets a branch and a worktree in the sandbox, in a repository without a remote, and commits come back to flow after every step.

flow divides a plan of five or more steps into tracks: groups of steps that later could be carried out at the same time. Tracks that change the same file, carry out the same requirement or need each other are joined. The last page of the plan review shows the tracks and what each of them does, and `flow show-plan` prints them. `flow plan --max-tracks <n>` sets the limit for one task, and `flow replan --max-tracks <n>` without comments divides the same plan again without asking Claude. For now one agent still carries out the whole plan, whatever the number of tracks. A plan of more than 20 steps or 40 files gets a warning that proposes separate tasks.

Claude Haiku first reads the description and gives the task a short English title, shown in `flow tui` and `flow status`, and a branch name, which also names the directory of the worktree. `--branch` sets your own branch name. When the name is taken, also on GitHub, it gets the next number. This call has no tools and uses little of the subscription limit. When it fails or takes longer than 90 seconds, or when the sandbox does not exist yet, flow uses the first words of the description instead and goes on.

`flow show-plan` prints the plan with the code it refers to, and `--json` prints the data. `flow replan "<notes>"` sends the plan back, `flow rework "<notes>"` the code, and `flow resume "<hint>"` resumes stopped work with a hint. `flow shell` opens a shell in the sandbox, and `--port 3000` publishes a port of the sandbox on 127.0.0.1 while the shell is open. After you change something there, `flow verify` commits it and repeats tests and review.

`flow merge` merges into the base branch and sends it to GitHub. `flow push` sends only the task branch and prints a link that opens a pull request. Both, and `flow done`, work only in an interactive terminal and ask first. On a merge conflict flow says what to run in `flow shell`.

A task can cover several repositories: `flow plan "..." --repo api --repo web`. The first one is the main one and sets `max_loops`. All of them get the same branch name, and the merge covers all of them.

When there are several unfinished tasks, choose one with `--task <name>`. `flow status --all` shows them all. The current directory never matters.

`flow clean` removes the task from the sandbox after a merge, a push or `flow reset`, never on its own: its worktree, processes, containers and volumes. It refuses when the task has uncommitted changes. The branch in flow's clone and the task archive stay.

### The background process

The work runs in a background process of flow, the daemon, not in the terminal. The first command starts it, and it ends on its own when it has had no work and no windows for 10 minutes. You can close the window or the terminal at any time: the tasks go on, and the next `flow tui` shows them. `Ctrl+C` in a command that shows progress ends only that view, and `flow cancel` stops the task. Several windows and commands can work side by side and show the same state.

`flow daemon status` shows its version, windows and work, and `flow daemon stop` stops it after a question. Work interrupted that way, or by a crash, waits for `flow resume` or `r`. flow never repeats an interrupted merge on its own. After you build a new version of flow, the next command replaces the daemon as soon as it is idle. Its log is in `~/.local/share/flow/daemon.log`.

Commands talk to the daemon over a Unix socket in `~/.local/share/flow`, which only your user can open. The daemon does not listen on the network, and the sandbox cannot reach the socket. After the Mac restarts, the daemon starts with the next command, not at login.

### The plan

flow is for work you can already describe: the plan writes your description down as steps, evidence from the code, tests and changed requirements. Choices that you did not make are listed under Questions and decisions.

The plan is an [OpenSpec](https://github.com/Fission-AI/OpenSpec) change. After you approve it, flow commits it to the task branch in `openspec/changes/<name>/`. The agent carries it out with the OpenSpec skills and may only mark tasks as done: flow restores everything else. When something is unclear, the agent leaves the task open, the work stops with its question, and `flow resume "<answer>"` continues it. After a review with the verdict PASS flow archives the change, which updates the requirements in `openspec/specs/`. The merge brings both to the base branch. Two tasks that change the same requirement end in a merge conflict in its spec file. You resolve it in `flow shell`, like a conflict in the code, and run `flow verify`.

The repository does not need OpenSpec before. flow installs its own version in the sandbox, uses `context` and `rules` from `openspec/config.yaml`, and refuses projects that keep changes in a separate store. It does not run lifecycle actions for creating and archiving changes, and says so in the log.

### The sandbox

All tasks share one sandbox named `flow`. The first `flow plan` or `flow login` creates it, and it stops when no task works. `flow sandbox status` shows its resources and tasks, and `flow sandbox stop` stops it by hand.

`flow sandbox reset` creates it again and rebuilds every task from flow's own clones. Use it after a change of its size in the configuration, or when something in it broke. It refuses when a task has work that flow did not import, and `--force` drops that work. Packages installed by hand and Docker data are lost.

What keeps tasks apart:

- Every task has its own worktree, temporary directory, Claude settings and process group. The group may use at most 75% of the memory of the sandbox, and interrupting a task ends only its own processes.
- Every task has 100 ports. The first one is in `FLOW_PORT`, so let the tests use it instead of a fixed number.
- `COMPOSE_PROJECT_NAME` differs for every task, so Docker Compose does not mix up their containers. Do not set `container_name`.
- Tasks whose repositories list the same port in `fixed_ports` do not work at the same time.

### Repositories

`flow repo list` shows the repositories of your GitHub account and the ones flow has already cloned. `flow plan --repo` clones a new one when it needs it, and `flow repo add owner/name` does it in advance. `flow repo remove` deletes flow's clone, the copy in the sandbox and the saved files.

Files ignored by Git, such as `.env`, are saved in flow once and copied to every task of that repository. The agent can read them, so give it only test values:

```sh
flow files set --repo name .env < .env
```

### The interface

`flow tui` shows all tasks. You act in three places: the prompt, the plan and the code. Everything in between runs on its own, for several tasks at once.

The review of the code follows the plan: a page for every step with the files it names, then the tests, the requirements in `openspec/`, the files outside the plan, and a summary. A file named by several steps is on the page of the first one, and critical files come first with `!`. The remarks of the automatic review are under their lines in blue, below your own comments, and the summary lists all of them. After you send comments back, the agent replies to each one: done, partly done or not done. The reply is under your comment, and the summary lists the ones that are not done. It is what the agent says, not a proof.

You can review the plan and the code in parts. `m` marks a page as seen and opens the next one you have not seen. flow remembers the seen pages, the place where you stopped and a comment you did not finish, also after the window, the daemon or the computer closes, and opening the task brings you back to the same line. A seen page stays seen after the agent works on the task again, as long as its content is the same; a page that changed says so and counts as not seen. When a task comes back to you, the review shows only the pages you have not seen in this version, and on a changed page of the code only the difference from the version you saw. A file shows its whole diff when flow cannot compare the two versions, for example after the base branch was merged in. `f` shows all pages with the whole diff, and `f` again goes back to the changes. In the plan the changed points say so. The summary lists the pages you have not seen, and you can approve or accept without seeing all of them.

The top bar counts the tasks, each of them once: `blocked` waits for you, `working` has an agent or tests running, `idle` waits in the queue or was stopped by you, `done` is finished. The bottom bar shows the worktree. It has a place for the 5-hour and 7-day limits of Claude, which stays empty for now, because flow does not read them yet.

| Keys | What they do |
|---|---|
| `j` `k`, `gg` `G`, `^j` `^k` or `^d` `^u` | move down and up, to the first and last, by half a page |
| `l` or Enter, `h` or Esc | open, go back |
| `o` | new task; Tab switches between the prompt and the repositories |
| `b` `w` `i` `d`, `a` | on the list: only blocked, working, idle or done tasks, the same key again or `a` shows all |
| `/` | search the list by name, repository, branch and status; Enter keeps the result, Esc clears it |
| Space Space | find a task from any screen; Tab changes the state, Enter opens the task |
| Space `d` | back to the list from any screen |
| arrows, Space, letters | among the repositories: move, select, filter |
| `h` `l` | in the plan and the code: previous, next page; `gg` and `G` open the first and the last one |
| `^h` `^l` or Tab, also Esc and Enter | in the plan and the code: go to the left side with the points or files, or to the right side with the code. In a window below 112 columns the review of the code shows only the changes, with the step above them |
| `^e` `^y` | in the plan and the code: scroll by one line |
| `a` | in the summary of the plan: approve it after one question; in the summary of the code: accept it and merge it on GitHub after one question; code that changed after the last check has to pass tests and review again |
| `i`, `dd` | add or change a comment on the selected place, delete it: a part of the plan, a line of its code, a scenario, a changed line or a whole file |
| `s` | in the summary of the plan or the code: send it back with all your comments, or write a general one when there are none; Enter on a comment goes to its place |
| `m` | in the plan and the code: mark the page as seen and go to the next one not seen; on a seen page take the mark back |
| `f` | after the agent worked again: show all pages with the whole diff, or only what changed since you saw it |
| `]c` `[c` | next, previous change in the code |
| `x`, `r` | stop the work, resume it |
| `i` | on a stuck task: resume it with a hint |
| `X` | on the list: delete the task after one question; its worktree and uncommitted changes disappear, the branch stays |
| `L` | show the log of the work |
| `?`, `q` | shortcuts, back or close the window |
| `Ctrl+C` | close the window from any screen |

Closing the window does not stop the work. When the connection to the daemon breaks, the window says so and connects again; a comment written in the meantime stays in its field until it is saved. Comments are saved in the task at once and wait there until you send them. The text you are typing is saved every few seconds as not finished: it is never sent by itself, `i` on its place continues it, and Esc or `dd` drops it. A comment sent earlier stays next to the part of the plan it concerns.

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
| `fixed_ports` | ports the tests always use, for example `[5432]` |
| `copy_files` | files saved with `flow files set` to copy to the worktree, for example `[".env"]` |
| `critical_path_patterns` | files highlighted during your review |

`~/.config/flow/config.json` on your computer:

| Key | Meaning |
|---|---|
| `max_parallel_agents` | how many agents may work at once, 2 by default; other tasks wait in a queue. The old name `max_parallel_tasks` still works |
| `max_tracks_per_task` | the most tracks a plan is divided into, from 1 to 12, 4 by default |
| `sandbox` | size of the sandbox, `{"memory": "8g", "cpus": 6, "disk": "30g", "docker_disk": "15g"}` by default; a change needs `flow sandbox reset` |
| `claude_extra_args` | extra arguments for Claude Code |
| `timeouts` | time limits: `setup`, `plan`, `implement`, `tests`, `review`, `fix`, for example `{"plan": "45m"}`; planning has 30 minutes by default |

Exit codes: 0 success, 1 error or stopped work, 2 wrong usage, 3 another flow process is already working on the task, 130 the task was stopped or interrupted, or `Ctrl+C` ended only the view.

The plan, review, summaries and commit messages are always written in English, whatever the language of the task description.

## Security

The agent works without asking for permission to run commands, so the boundary is the sandbox: a separate virtual machine with its own Docker, without directories from your computer. It does not separate tasks from each other: an agent can read and change the files of other tasks and repositories in the sandbox. Before every step flow checks that the task branch is where it left it and stops when it finds commits it did not import.

**Checks.** Before every step of the agent flow checks the version of `sbx`, that SSH agent forwarding is off, that the network policy blocks what it should, that `sbx` keeps no GitHub or Anthropic API keys, that the sandbox has no directory from your computer, and that it cannot reach the connectors of your Claude account. The agent gets a fixed list of tools and no MCP servers, also none from `.mcp.json` of the project; flow stops when Claude reports anything else. When a check fails, the work stops.

**GitHub.** Only flow talks to GitHub, through `gh`, and the login never enters a sandbox. flow asks before every merge and push, but it does not guard the repository itself. Turn on protection of the main branch (Settings > Rules or Branches) and forbid force pushes; when it requires a pull request, use `flow push` instead of `flow merge`.

**Agent code.** Everything the agent changed is only text for flow: it never runs hooks, tests or programs from the repository on your computer. Look at the critical files that flow lists before you accept the code, because you may run them later.

**Outgoing traffic.** The `balanced` policy lets the sandbox reach common package registries and the addresses from `allow_hosts` and `tools`. The agent can send the code of the task to any address it can reach.

**Login.** Docker Sandboxes keep the Claude login and add it to requests outside the sandbox. The sandbox and flow's copy of the Claude settings have only placeholders.

**Costs.** flow uses only the subscription and refuses settings that switch Claude Code to a paid API. After the limit is used up, Claude Code can use paid usage credits if you have them turned on. You can check and turn them off in [Settings > Usage](https://claude.ai/settings/usage).

## Tests

```sh
go test ./...
```

The tests use fake programs and temporary repositories only. `scripts/sandbox-trials.sh` checks the assumptions about the real Docker Sandboxes. It needs `sbx` that is installed and logged in, does not use Claude, and removes only the sandboxes it created. Give it the names of single trials, for example `t1`, to run only those.
