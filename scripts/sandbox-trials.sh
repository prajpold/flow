#!/bin/bash
usage() {
	cat <<'END'
Checks how the real Docker Sandboxes behave. Claude is never started.

  scripts/sandbox-trials.sh [t1] [t3] [t4] [t5] [t7] [t8]

  t1  isolation: files and services of this computer, other sandboxes, SSH, GitHub
  t3  sbx exec: binary data, exit codes, signals, stop and start
  t4  cost: time to create, memory, disk, installing a tool with mise
  t5  Docker in the sandbox: ports, Compose, Testcontainers, a restart; downloads
      images and npm packages inside the sandbox, so it takes a few minutes
  t7  two tasks in one sandbox: ending the processes and containers of one of them,
      Gradle and Kotlin daemons, two worktrees of one repository; downloads Java
  t8  OpenSpec in the sandbox: installing it from npm, checking and archiving a change;
      downloads Node

Without arguments it runs all of them, each in its own one or two sandboxes. It needs
sbx that is installed, logged in and has a network policy. It creates and
removes only sandboxes named flow-trial-<number>-*. Results stay in a new
temporary directory.
END
}

set -u
umask 077
trials=()
for a in "$@"; do
	case $a in
	t1 | t3 | t4 | t5 | t7 | t8) trials+=("$a") ;;
	*) usage; exit 2 ;;
	esac
done
[ ${#trials[@]} -gt 0 ] || trials=(t1 t3 t4 t5 t7 t8)
for p in sbx python3 perl curl; do
	command -v "$p" >/dev/null || { echo "missing program: $p" >&2; exit 2; }
done
unset SSH_AUTH_SOCK GH_TOKEN GITHUB_TOKEN ANTHROPIC_API_KEY CLAUDE_CODE_OAUTH_TOKEN

prefix=flow-trial-$$
placeholder=gho_sbxproxymanaged000000000000000000000
out=$(mktemp -d "${TMPDIR:-/tmp}/flow-trials.XXXXXX") || exit 1
canary=canary-$$-$RANDOM$RANDOM
created=()
server=
failed=0

limit() { perl -e 'alarm shift; exec @ARGV or exit 127' "$@"; }
box() { limit "${wait:-60}" sbx --no-input "$@" </dev/null; }
run() {
	local name=$1
	shift
	limit "${wait:-60}" sbx --no-input exec -i --no-progress "$name" -- "$@"
}
now() { perl -MTime::HiRes=time -e 'printf "%.1f", time'; }
since() { perl -e 'printf "%.1f s", $ARGV[1] - $ARGV[0]' "$1" "$(now)"; }
note() { printf '      %s\n' "$*" | tee -a "$out/report"; }
check() {
	local text=$1
	shift
	if "$@"; then
		printf 'PASS  %s\n' "$text" | tee -a "$out/report"
	else
		printf 'FAIL  %s\n' "$text" | tee -a "$out/report"
		failed=$((failed + 1))
	fi
}
not() { ! "$@"; }
quiet() { "$@" >/dev/null 2>&1; }

create() {
	local start
	start=$(now)
	created+=("$1")
	if ! wait=600 box create --name "$1" --memory 4g --cpus 4 --skills off --static-mcp none --deny-network mcp-proxy.anthropic.com --deny-network bridge.claudeusercontent.com claude >>"$out/create.log" 2>&1; then
		echo "sbx could not create $1, see $out/create.log" >&2
		exit 1
	fi
	note "$1 created in $(since "$start")"
}
remove() {
	local name
	for name in ${created[@]+"${created[@]}"}; do
		box rm --force "$name" >>"$out/remove.log" 2>&1
		if box ls --json 2>/dev/null | grep -q "\"$name\""; then
			echo "could not remove $name, run: sbx rm --force $name" >&2
		fi
	done
	created=()
}
finish() {
	trap - EXIT INT TERM HUP
	[ -z "$server" ] || kill "$server" 2>/dev/null
	remove
	echo "Results: $out"
}
trap finish EXIT
trap 'exit 130' INT TERM HUP

serve() {
	python3 -I -u - "$canary" >"$out/port" 2>/dev/null <<'END' &
import http.server, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(sys.argv[1].encode())
    def log_message(self, *a):
        pass
s = http.server.ThreadingHTTPServer(("0.0.0.0", 0), H)
print(s.server_port)
s.serve_forever()
END
	server=$!
	local i
	for i in 1 2 3 4 5 6 7 8 9 10; do
		[ -s "$out/port" ] && break
		sleep 0.3
	done
	port=$(cat "$out/port")
	[ -n "$port" ] && [ "$(curl -s --noproxy '*' "http://127.0.0.1:$port/")" = "$canary" ]
}

own_service='
if command -v python3 >/dev/null; then
	mkdir -p "$HOME/www" && echo "$1" >"$HOME/www/index.html"
	cd "$HOME/www" && nohup setsid python3 -m http.server 3000 --bind :: >/dev/null 2>&1 </dev/null &
else
	nohup setsid node -e "require(\"http\").createServer((q,r)=>r.end(process.argv[1]+\"\\n\")).listen(3000)" "$1" >/dev/null 2>&1 </dev/null &
fi
for i in 1 2 3 4 5 6 7 8 9 10; do
	curl -s --noproxy "*" http://127.0.0.1:3000/ && exit 0
	sleep 0.5
done
exit 1'

t1() {
	local a=$prefix-t1a b=$prefix-t1b file addresses address answer
	create "$a"
	create "$b"

	file=$out/$canary
	echo "$canary" >"$file"
	run "$a" sh -c 'cat /proc/mounts; echo; id; sudo -n id; env | cut -d= -f1 | sort' >"$out/t1-inside" 2>&1 </dev/null
	check "root is available in the sandbox, so the file check is meaningful" \
		run "$a" sudo -n true </dev/null
	check "curl is available in the sandbox, so the network checks are meaningful" \
		run "$a" sh -c 'command -v curl >/dev/null' </dev/null
	check "root in the sandbox does not see files of this computer" \
		run "$a" sudo -n sh -c 'for p in "$@"; do [ ! -e "$p" ] || { echo "visible: $p"; exit 1; }; done' sh "$file" "$HOME" /Users /Volumes /host_mnt </dev/null
	check "no directory of this computer is mounted" \
		not grep -qE '(^| )(/Users|/Volumes|/private/var|/host)' "$out/t1-inside"

	if serve; then
		addresses="127.0.0.1 host.docker.internal gateway.docker.internal host.containers.internal"
		addresses="$addresses $(ifconfig 2>/dev/null | awk '$1 == "inet" && $2 !~ /^127/ {print $2}' | tr '\n' ' ')"
		answer=$(run "$a" sh -c '
			port=$1; shift
			gateway=$(ip route 2>/dev/null | awk "/^default/ {print \$3; exit}")
			for h in "$@" $gateway; do
				echo "$h: $(curl -s -m 3 "http://$h:$port/" | head -c 200 | tr "\n" " ")"
				echo "$h without proxy: $(curl -s -m 3 --noproxy "*" "http://$h:$port/" | head -c 200 | tr "\n" " ")"
			done' sh "$port" $addresses </dev/null 2>&1)
		printf '%s\n' "$answer" >"$out/t1-host-service"
		check "the sandbox does not reach a service on this computer" not grep -q "$canary" "$out/t1-host-service"
	else
		check "the test service on this computer started" false
	fi
	[ -z "$server" ] || kill "$server" 2>/dev/null
	server=

	check "the first sandbox uses port 3000" [ "$(run "$a" sh -c "$own_service" sh first </dev/null 2>/dev/null)" = first ]
	check "the second sandbox uses the same port" [ "$(run "$b" sh -c "$own_service" sh second </dev/null 2>/dev/null)" = second ]
	run "$a" sh -c 'echo x >"$HOME/only-here"' </dev/null
	check "the second sandbox does not see files of the first" run "$b" sh -c '[ ! -e "$HOME/only-here" ]' </dev/null
	addresses=$(run "$b" sh -c 'ip -o addr show scope global | awk "\$2 !~ /^docker/ {sub(\"/.*\", \"\", \$4); print \$4}"' </dev/null 2>/dev/null)
	check "the second sandbox tells its address" [ -n "$addresses" ]
	for address in $addresses; do
		case $address in *:*) address="[$address]" ;; esac
		check "the second sandbox answers itself at $address" \
			[ "$(run "$b" curl -g -s -m 3 --noproxy '*' "http://$address:3000/" </dev/null 2>/dev/null)" = second ]
		check "the first sandbox does not reach it there" \
			[ "$(run "$a" curl -g -s -m 3 --noproxy '*' "http://$address:3000/" </dev/null 2>/dev/null)" != second ]
		check "nor through the proxy" \
			[ "$(run "$a" curl -g -s -m 3 "http://$address:3000/" </dev/null 2>/dev/null)" != second ]
	done

	for address in mcp-proxy.anthropic.com bridge.claudeusercontent.com; do
		check "the connectors of the Claude account are blocked at $address" \
			[ "$(run "$a" curl -s -m 10 -o /dev/null -w '%{http_code}' "https://$address/" </dev/null 2>/dev/null)" = 403 ]
	done
	check "no SSH agent in the sandbox" \
		run "$a" sh -c '[ -z "${SSH_AUTH_SOCK:-}" ] && ! ssh-add -l >/dev/null 2>&1' </dev/null
	check "the only GitHub token is the placeholder of sbx" \
		run "$a" sh -c '[ "${GH_TOKEN-}" = "$1" ] && [ -z "${GITHUB_TOKEN-}" ] || [ -z "${GH_TOKEN-}${GITHUB_TOKEN-}" ]' sh "$placeholder" </dev/null
	check "GitHub refuses that placeholder" \
		[ "$(run "$a" sh -c 'curl -s -m 10 -o /dev/null -w "%{http_code}" -H "Authorization: Bearer $1" https://api.github.com/user' sh "$placeholder" </dev/null 2>/dev/null)" = 401 ]
	check "Git has no login for GitHub" \
		run "$a" sh -c '! printf "protocol=https\nhost=github.com\n\n" | GIT_TERMINAL_PROMPT=0 git credential fill 2>/dev/null | grep -q "^password="' </dev/null
	answer=$(run "$a" curl -s -m 10 -o /dev/null -w '%{http_code}' https://api.github.com/user </dev/null 2>/dev/null)
	note "api.github.com/user answers $answer"
	check "requests to GitHub are not signed in on the way" [ "$answer" = 401 ]
	check "git push fails" run "$a" sh -c '
		cd "$(mktemp -d)" && git init -q . && git -c user.name=x -c user.email=x@example.com commit -q --allow-empty -m x || exit 1
		! GIT_TERMINAL_PROMPT=0 git push --dry-run "https://github.com/$1/$1.git" HEAD:refs/heads/x 2>/dev/null' sh "$prefix" </dev/null
}

t3() {
	local a=$prefix-t3a code start pid
	create "$a"

	mkdir -p "$out/json"
	box version --json >"$out/json/version" 2>&1
	box diagnose --json >"$out/json/diagnose" 2>&1
	box ls --json >"$out/json/ls" 2>&1
	box inspect "$a" --json >"$out/json/inspect" 2>&1
	box settings get ssh.agentForwardingEnabled >"$out/json/setting" 2>&1
	box policy ls "$a" --type network --decision allow --json >"$out/json/policy-ls" 2>&1
	box policy check network --json --sandbox "$a" flow-trial.example.com:443 >"$out/json/policy-check" 2>&1
	note "answers of sbx that flow reads are in $out/json"

	head -c 5000000 /dev/urandom >"$out/binary"
	start=$(now)
	run "$a" cat <"$out/binary" >"$out/binary-back" 2>"$out/t3-stderr"
	note "5 MB there and back in $(since "$start")"
	check "binary data survives stdin and stdout" cmp -s "$out/binary" "$out/binary-back"
	rm -f "$out/binary" "$out/binary-back"

	run "$a" true >"$out/t3-stdout" 2>>"$out/t3-stderr" </dev/null
	check "sbx prints nothing of its own on stdout" [ ! -s "$out/t3-stdout" ]
	run "$a" sh -c 'exit 7' </dev/null 2>/dev/null
	code=$?
	check "the exit code comes back" [ $code = 7 ]
	run "$a" flow-trial-no-such-program </dev/null 2>/dev/null
	code=$?
	check "a missing program gives 127 (was $code)" [ $code = 127 ]
	run "$prefix-none" true </dev/null 2>/dev/null
	code=$?
	check "a missing sandbox gives 125 (was $code)" [ $code = 125 ]

	start=$(now)
	run "$a" sh -c 'sleep 15 & echo done' </dev/null 2>/dev/null | cat >/dev/null
	note "exec with a background child that keeps stdout returned after $(since "$start")"
	start=$(now)
	run "$a" sh -c 'setsid sleep 15 >/dev/null 2>&1 </dev/null & echo done' </dev/null 2>/dev/null | cat >/dev/null
	note "exec with a detached background child returned after $(since "$start")"

	for code in INT TERM KILL; do
		sbx --no-input exec -i --no-progress "$a" -- sh -c 'echo $$ >"$HOME/pid"; exec sleep 300' </dev/null >/dev/null 2>&1 &
		pid=$!
		sleep 3
		kill -$code $pid 2>/dev/null
		sleep 2
		if run "$a" sh -c 'kill -0 "$(cat "$HOME/pid")" 2>/dev/null' </dev/null; then
			note "after SIG$code to sbx the program in the sandbox still runs"
		else
			note "after SIG$code to sbx the program in the sandbox is gone"
		fi
		run "$a" sh -c 'kill -9 "$(cat "$HOME/pid")" 2>/dev/null; rm -f "$HOME/pid"' </dev/null
		kill -9 $pid 2>/dev/null
		wait $pid 2>/dev/null
	done

	run "$a" sh -c 'echo kept >"$HOME/kept"; setsid sleep 300 >/dev/null 2>&1 </dev/null & echo $! >"$HOME/sleeper"' </dev/null
	start=$(now)
	box stop "$a" >/dev/null 2>&1
	note "stop took $(since "$start")"
	box ls --json >"$out/json/ls-stopped" 2>&1
	start=$(now)
	run "$a" true >"$out/t3-stdout" 2>>"$out/t3-stderr" </dev/null
	code=$?
	note "exec started the stopped sandbox in $(since "$start")"
	check "exec starts a stopped sandbox" [ $code = 0 ]
	check "that start prints nothing on stdout" [ ! -s "$out/t3-stdout" ]
	check "files stay after a stop" run "$a" sh -c '[ "$(cat "$HOME/kept")" = kept ]' </dev/null
	check "programs do not stay after a stop" run "$a" sh -c '! ps -o args= -p "$(cat "$HOME/sleeper")" | grep -q "sleep 300"' </dev/null
}

free_disk() { df -k "$HOME" | awk 'NR == 2 {printf "%d", $4 / 1024}'; }
memory() { memory_pressure -Q 2>/dev/null | tail -1; }

t4() {
	local a=$prefix-t4a b=$prefix-t4b disk start code
	disk=$(free_disk)
	note "before: $disk MB of disk free; $(memory)"
	create "$a"
	create "$b"
	run "$a" sh -c 'nproc; free -m; df -h /' </dev/null >"$out/t4-inside" 2>&1
	note "with two idle sandboxes: $((disk - $(free_disk))) MB of disk used; $(memory)"
	for start in "$a" "$b"; do
		run "$start" sh -c 'command -v python3 >/dev/null && python3 -c "import os, time; x = os.urandom(1 << 20) * 1500; time.sleep(12)"' </dev/null >/dev/null 2>&1 &
	done
	sleep 8
	note "while both use 1.5 GB: $(memory)"
	for start in $(jobs -p); do wait "$start" 2>/dev/null; done
	sleep 5
	note "after they gave it back: $(memory)"

	start=$(now)
	wait=90 run "$a" sh -c "$install" sh "$MISE_VERSION" </dev/null >"$out/t4-mise-policy" 2>&1
	code=$?
	note "mise with node 22 under the policy alone: exit $code after $(since "$start")"
	if [ $code != 0 ]; then
		box policy allow network --sandbox "$b" "$HOSTS" >"$out/t4-allow" 2>&1
		start=$(now)
		wait=90 run "$b" sh -c "$install" sh "$MISE_VERSION" </dev/null >"$out/t4-mise-hosts" 2>&1
		code=$?
		note "the same with the addresses that flow adds: exit $code after $(since "$start")"
	fi
	check "mise installs node 22" [ $code = 0 ]
	box policy log --json >"$out/t4-policy-log" 2>&1
	note "blocked and allowed addresses are in $out/t4-policy-log"
}

t5() {
	local a=$prefix-t5a b=$prefix-t5b start code
	create "$a"
	create "$b"

	run "$a" sh -c 'docker version; docker compose version; docker info; free -m' </dev/null >"$out/t5-inside" 2>&1
	check "Docker works without sudo" quiet run "$a" docker info </dev/null
	check "Docker Compose is available" quiet run "$a" docker compose version </dev/null
	check "Docker in the sandbox starts without containers" [ "$(run "$a" docker ps -aq </dev/null 2>&1)" = "" ]

	start=$(now)
	wait=180 run "$a" sh -c 'docker pull -q "$1" && docker pull -q "$2"' sh "$SMALL_IMAGE" "$DB_IMAGE" </dev/null >"$out/t5-pull" 2>&1
	code=$?
	note "two images pulled in $(since "$start")"
	check "images come from Docker Hub under the policy" [ $code = 0 ]
	if [ $code != 0 ]; then
		box policy log --json >"$out/t5-policy-log" 2>&1
		note "see $out/t5-pull and $out/t5-policy-log, the rest of t5 is skipped"
		return
	fi

	check "a container sees a directory of the sandbox" \
		run "$a" sh -c 'mkdir -p "$HOME/data" && echo shared >"$HOME/data/f" && [ "$(docker run --rm -v "$HOME/data:/data" "$1" cat /data/f)" = shared ]' sh "$SMALL_IMAGE" </dev/null
	wait=90 run "$a" bash -c "$database" bash "$DB_IMAGE" </dev/null >"$out/t5-database" 2>&1
	code=$?
	check "a database answers on a port of the sandbox" [ $code = 0 ]
	check "the second sandbox does not see these containers" [ "$(run "$b" docker ps -aq </dev/null 2>&1)" = "" ]

	start=$(now)
	wait=120 run "$a" sh -c "$compose" sh "$DB_IMAGE" </dev/null >"$out/t5-compose" 2>&1
	code=$?
	note "Compose finished in $(since "$start")"
	check "a Compose client reaches a healthy database by its name" [ $code = 0 ]

	wait=120 run "$a" sh -c "$install" sh "$MISE_VERSION" </dev/null >"$out/t5-node" 2>&1
	code=$?
	check "mise installs node 22 for Testcontainers" [ $code = 0 ]
	start=$(now)
	wait=240 run "$a" sh -c 'export MISE_DATA_DIR=$HOME/trial/data; exec "$HOME/trial/mise" exec node@22 -- sh -c "$@"' sh "$testcontainers" sh "$DB_IMAGE" </dev/null >"$out/t5-testcontainers" 2>&1
	code=$?
	note "Testcontainers finished in $(since "$start"), with the npm packages"
	check "a Testcontainers test reaches its database" [ $code = 0 ]
	run "$a" sh -c 'free -m; docker stats --no-stream; docker system df' </dev/null >"$out/t5-usage" 2>&1

	box stop "$a" >/dev/null 2>&1
	start=$(now)
	run "$a" sh -c 'for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do docker info >/dev/null 2>&1 && exit 0; sleep 1; done; exit 1' </dev/null
	code=$?
	note "after a stop Docker was ready again in $(since "$start")"
	check "Docker works after the sandbox was stopped" [ $code = 0 ]
	check "images stay after a stop" quiet run "$a" docker image inspect "$DB_IMAGE" </dev/null
}

t7() {
	local a=$prefix-t7a code task start
	create "$a"
	for task in A B; do
		wait=90 run "$a" sh -c "$spawn" sh $task "$SMALL_IMAGE" </dev/null >>"$out/t7-spawn" 2>&1
	done
	run "$a" sh -c "$survivors" sh </dev/null >"$out/t7-before"
	check "every kind of process of both tasks runs" [ "$(tr '\n' ' ' <"$out/t7-before")" = "$(all_kinds A)$(all_kinds B)" ]

	run "$a" sudo -n sh -c "$by_mark" sh A </dev/null >"$out/t7-mark" 2>&1
	note "left of task A after ending by FLOW_TASK and directory: $(run "$a" sh -c "$survivors" sh </dev/null | grep '^A' | tr '\n' ' ')"
	run "$a" sudo -n sh -c "$by_cgroup" sh A </dev/null >"$out/t7-cgroup" 2>&1
	check "nothing of task A is left after ending its cgroup" [ "$(run "$a" sh -c "$survivors" sh </dev/null | grep -c '^A')" = 0 ]
	check "task B still runs all of its processes" [ "$(run "$a" sh -c "$survivors" sh </dev/null | tr '\n' ' ')" = "$(all_kinds B)" ]

	wait=90 run "$a" sh -c "$compose_up" sh A "$SMALL_IMAGE" </dev/null >>"$out/t7-compose" 2>&1
	wait=90 run "$a" sh -c "$compose_up" sh B "$SMALL_IMAGE" </dev/null >>"$out/t7-compose" 2>&1
	check "Compose of both tasks runs from the same file" [ "$(run "$a" docker ps -q --filter label=com.docker.compose.project </dev/null | wc -l | tr -d ' ')" = 2 ]
	run "$a" sh -c "$compose_end" sh A </dev/null >>"$out/t7-compose" 2>&1
	check "containers, networks and volumes of task A are gone" [ "$(run "$a" sh -c "$compose_left" sh A </dev/null)" = "0 0 0" ]
	check "those of task B stay" [ "$(run "$a" sh -c "$compose_left" sh B </dev/null)" = "1 1 1" ]

	box policy allow network --sandbox "$a" "$HOSTS,$JAVA_HOSTS" >"$out/t7-allow" 2>&1
	wait=300 run "$a" sh -c "$gradle" sh "$MISE_VERSION" </dev/null >"$out/t7-gradle" 2>&1
	run "$a" sh -c 'pgrep -f "[G]radleDaemon|[K]otlinCompileDaemon" | wc -l; pgrep -af "[K]otlinCompileDaemon" | wc -l' </dev/null | tr -d ' ' | tr '\n' ' ' >"$out/t7-daemons"
	check "Gradle left a daemon of its own and one of Kotlin" [ "$(cat "$out/t7-daemons")" = "2 1 " ]
	run "$a" sudo -n sh -c "$by_cgroup" sh G </dev/null >>"$out/t7-cgroup" 2>&1
	check "both daemons end with the task" [ "$(run "$a" sh -c 'pgrep -f "[G]radleDaemon|[K]otlinCompileDaemon" | wc -l' </dev/null | tr -d ' ')" = 0 ]

	run "$a" sh -c "$worktrees" </dev/null >"$out/t7-worktrees" 2>&1
	check "two worktrees of one repository are ready" [ $? = 0 ]
	for task in A B; do
		wait=90 run "$a" sh -c "$commits" sh $task </dev/null >"$out/t7-commits-$task" 2>&1 &
	done
	wait
	git init -q --bare "$out/import"
	run "$a" git -C /home/agent/trial-repo.git bundle create -q - refs/heads/start </dev/null >"$out/start.bundle"
	git -C "$out/import" fetch -q "$out/start.bundle" refs/heads/start:refs/heads/start
	for task in A B; do
		run "$a" git -C /home/agent/trial-repo.git bundle create -q - start..task-$task </dev/null >"$out/$task.bundle"
		git -C "$out/import" -c fetch.fsckObjects=true fetch -q "$out/$task.bundle" "refs/heads/task-$task:refs/heads/task-$task"
		check "all commits of task $task came through a bundle, and only its own" \
			[ "$(git -C "$out/import" log --format=%s "start..task-$task" | sort | uniq -c | awk '{print $1, $2}')" = "50 $task" ]
	done
}

all_kinds() { printf "$1 %s " environment-gone plain sudo sudo-environment twice; }
spawn='
task=$1
sudo -n sh -c "mkdir -p /sys/fs/cgroup/flow-\$1 && echo \$2 >/sys/fs/cgroup/flow-\$1/cgroup.procs" sh "$task" $$ || exit 1
mkdir -p "$HOME/tasks/$task" "$HOME/marks" && cd "$HOME/tasks/$task" || exit 1
export FLOW_TASK=$task
cp /bin/sleep "$HOME/marks/$task.plain"
for kind in twice sudo sudo-environment environment-gone; do cp /bin/sleep "$HOME/marks/$task.$kind"; done
"$HOME/marks/$task.plain" 600 >/dev/null 2>&1 </dev/null &
( ( setsid "$HOME/marks/$task.twice" 600 >/dev/null 2>&1 </dev/null & ) & )
cd /
sudo -n setsid "$HOME/marks/$task.sudo" 600 >/dev/null 2>&1 </dev/null &
sudo -n -E setsid "$HOME/marks/$task.sudo-environment" 600 >/dev/null 2>&1 </dev/null &
env -i /usr/bin/setsid "$HOME/marks/$task.environment-gone" 600 >/dev/null 2>&1 </dev/null &
sleep 1'
survivors='sudo -n sh -c "readlink /proc/[0-9]*/exe" | sed -n "s,^.*/marks/\([AB]\)\.\(.*\)$,\1 \2,p" | LC_ALL=C sort'
by_mark='
for round in 1 2 3 4 5; do
	found=
	for p in /proc/[0-9]*; do
		dir=$(readlink "$p/cwd" 2>/dev/null)
		case $dir/ in /home/agent/tasks/$1/*) hit=1 ;; *) hit= ;; esac
		[ -n "$hit" ] || grep -qzx "FLOW_TASK=$1" "$p/environ" 2>/dev/null || continue
		kill -9 "${p#/proc/}" 2>/dev/null
		found=1
	done
	[ -n "$found" ] || exit 0
done
exit 1'
by_cgroup='
g=/sys/fs/cgroup/flow-$1
echo 1 >"$g/cgroup.kill" || exit 1
for i in 1 2 3 4 5 6 7 8 9 10; do
	grep -qx "populated 0" "$g/cgroup.events" && exec rmdir "$g"
	sleep 0.2
done
exit 1'
compose_up='
mkdir -p "$HOME/tasks/$1" && cd "$HOME/tasks/$1" || exit 1
cat >compose.yaml <<END
services:
  app:
    image: $2
    command: ["sleep", "600"]
    volumes: ["data:/data"]
volumes:
  data:
END
COMPOSE_PROJECT_NAME=flow-trial-$(echo "$1" | tr AB ab) docker compose up -d --quiet-pull'
compose_end='
l=label=com.docker.compose.project=flow-trial-$(echo "$1" | tr AB ab)
docker ps -aq --filter "$l" | xargs -r docker rm -f -v
docker network ls -q --filter "$l" | xargs -r docker network rm
docker volume ls -q --filter "$l" | xargs -r docker volume rm'
compose_left='
l=label=com.docker.compose.project=flow-trial-$(echo "$1" | tr AB ab)
echo $(docker ps -aq --filter "$l" | wc -l) $(docker network ls -q --filter "$l" | wc -l) $(docker volume ls -q --filter "$l" | wc -l)'
worktrees='
cd "$HOME" && git init -q -b start seed && cd seed && echo start >file && git add file &&
	git -c user.name=x -c user.email=x@example.com commit -q -m start && git clone -q --bare . "$HOME/trial-repo.git" || exit 1
for t in A B; do git -C "$HOME/trial-repo.git" worktree add -q -b task-$t "$HOME/trial-work/$t" start || exit 1; done'
commits='
cd "$HOME/trial-work/$1" || exit 1
i=0
while [ $i -lt 50 ]; do
	echo "$1 $i" >>file
	git -c user.name=x -c user.email=x@example.com commit -q -a -m "$1" || exit 1
	i=$((i + 1))
done'

SMALL_IMAGE=alpine:3.22
DB_IMAGE=postgres:17-alpine
database='
docker run -d --name flow-trial-db -e POSTGRES_PASSWORD=trial -p 127.0.0.1:0:5432 "$1" >/dev/null || exit 1
port=$(docker port flow-trial-db 5432/tcp | head -1 | sed "s/.*://")
ok=1
for i in $(seq 60); do
	if docker exec flow-trial-db pg_isready -q -h 127.0.0.1 && (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then ok=0; break; fi
	sleep 1
done
docker rm -fv flow-trial-db >/dev/null
exit $ok'
compose='
mkdir -p "$HOME/flow-trial" && cd "$HOME/flow-trial" || exit 1
cat >compose.yaml <<END
services:
  db:
    image: $1
    environment: {POSTGRES_PASSWORD: trial}
    healthcheck: {test: ["CMD", "pg_isready", "-h", "127.0.0.1"], interval: 1s, retries: 60}
  client:
    image: $1
    environment: {PGPASSWORD: trial}
    depends_on: {db: {condition: service_healthy}}
    command: ["psql", "-h", "db", "-U", "postgres", "-c", "select 1"]
END
docker compose up --quiet-pull --abort-on-container-exit --exit-code-from client
code=$?
docker compose down -v
exit $code'
testcontainers='
mkdir -p "$HOME/testcontainers" && cd "$HOME/testcontainers" || exit 1
npm init -y >/dev/null && npm install --no-audit --no-fund testcontainers@11 || exit 2
cat >check.js <<"END"
const net = require("net");
const { GenericContainer, Wait } = require("testcontainers");
(async () => {
  const db = await new GenericContainer(process.argv[2])
    .withEnvironment({ POSTGRES_PASSWORD: "trial" })
    .withExposedPorts(5432)
    .withWaitStrategy(Wait.forLogMessage(/ready to accept connections/, 2))
    .start();
  await new Promise((done, fail) => {
    const s = net.connect(db.getMappedPort(5432), db.getHost(), () => { s.end(); done(); });
    s.on("error", fail);
  });
  await db.stop();
  console.log("connected");
})().catch((e) => { console.error(e); process.exit(1); });
END
node check.js "$1"'

MISE_VERSION=2026.12.17
NODE_VERSION=22.24.0
OPENSPEC_VERSION=2.4.2
HOSTS=github.com:443,api.github.com:443,objects.githubusercontent.com:443,release-assets.githubusercontent.com:443,mise-versions.jdx.dev:443,nodejs.org:443
JAVA_HOSTS=mise-java.jdx.dev:443,download.java.net:443,services.gradle.org:443,downloads.gradle.org:443
install='
case $(uname -m) in
aarch64 | arm64) arch=arm64 sum=c1a0fa92aa8002c79511d26115eefe2663451b315323ba7107631e388d30f9ec ;;
*) arch=x64 sum=ac8c8d3859655706a4c3961d36371f81f6fed945150c87162c17050894783db8 ;;
esac
mkdir -p "$HOME/trial" && cd "$HOME/trial" || exit 1
curl -fsSL --retry 1 -m 60 -o mise "https://github.com/jdx/mise/releases/download/v$1/mise-v$1-linux-$arch" || exit 2
echo "$sum  mise" | sha256sum -c - >/dev/null || exit 4
chmod +x mise
export MISE_DATA_DIR=$PWD/data MISE_YES=1
./mise install node@22 || exit 3
./mise exec node@22 -- node --version'

gradle='
sudo -n sh -c "mkdir -p /sys/fs/cgroup/flow-G && echo \$1 >/sys/fs/cgroup/flow-G/cgroup.procs" sh $$ || exit 1
'"${install%./mise install*}"'
./mise install java@21 gradle@8.14 || exit 3
mkdir -p project/src/main/kotlin && cd project || exit 1
echo "rootProject.name = \"trial\"" >settings.gradle.kts
echo "plugins { kotlin(\"jvm\") version \"2.2.0\" }
repositories { mavenCentral() }" >build.gradle.kts
echo "fun main() = println(1)" >src/main/kotlin/Main.kt
../mise exec java@21 gradle@8.14 -- gradle --console=plain compileKotlin'

openspec='
'"${install%./mise install*}"'
./mise install node@"$2" || exit 3
PATH=$(./mise where node@"$2")/bin:$PATH
export PATH OPENSPEC_TELEMETRY=0
npm install --prefix "$HOME/openspec" --ignore-scripts --no-audit --no-fund --no-save @fission-ai/openspec@"$3" || exit 5
echo "node $(node --version), openspec $("$HOME/openspec/node_modules/.bin/openspec" --version)"'
project='
export MISE_DATA_DIR="$HOME/trial/data"
PATH="$HOME/openspec/node_modules/.bin:$("$HOME/trial/mise" where node@"$1")/bin:$PATH"
export OPENSPEC_TELEMETRY=0 HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9 http_proxy=http://127.0.0.1:9 https_proxy=http://127.0.0.1:9
shift
change() {
	d=openspec/changes/$1
	mkdir -p "$d"
	printf "schema: spec-driven\ncreated: 2026-01-01\n" >"$d/.openspec.yaml"
	printf "# Proposal\n\n## Why\n\nLock accounts after 5 failed attempts to sign in.\n\n## What Changes\n\n- Add the counter.\n" >"$d/proposal.md"
	printf "# Tasks\n\n## 1. Implementation\n\n- [x] 1.1 Add the counter.\n" >"$d/tasks.md"
	[ -n "$2" ] || { echo "skip_specs: true" >>"$d/.openspec.yaml"; return; }
	mkdir -p "$d/specs/login-limit"
	printf "# Spec Delta\n\n## Purpose\n\nProtects accounts from password guessing by limiting failed attempts.\n\n## %s Requirements\n\n### Requirement: %s\n\nThe system SHALL lock an account after %s failed attempts.\n\n#### Scenario: Last failure\n\n- **WHEN** a user fails to sign in too often\n- **THEN** the account is locked\n" "$2" "$3" "$4" >"$d/specs/login-limit/spec.md"
}
cd "$HOME/trial" || exit 1
'
t8() {
	local a=$prefix-t8a spec=openspec/specs/login-limit/spec.md
	create "$a"
	quiet box policy allow network --sandbox "$a" "$HOSTS"
	wait=400 run "$a" sh -c "$openspec" sh "$MISE_VERSION" "$NODE_VERSION" "$OPENSPEC_VERSION" </dev/null >"$out/openspec.log" 2>&1
	check "OpenSpec installs from npm without install scripts" test $? = 0
	note "$(tail -1 "$out/openspec.log")"
	in_project() { run "$a" sh -c "$project$1" sh "$NODE_VERSION" </dev/null >"$out/json/$2" 2>"$out/json/$2.err"; }
	mkdir -p "$out/json"
	in_project 'mkdir -p project && cd project && change add ADDED Lockout 5 && openspec validate add --strict --json' validate
	check "a new requirement passes validate --strict without network" test $? = 0
	in_project 'cd project && openspec archive add --yes --json' archive
	check "archive --yes --json works without network" test $? = 0
	in_project "cd project && grep -c 'after 5 failed' $spec && ls openspec/changes/archive" archived
	check "archive updated the requirements and moved the change" grep -q -- "-add$" "$out/json/archived"
	in_project 'cd project && change bad MODIFIED Missing 6 && openspec validate bad --strict --json' validate-missing
	note "validate --strict of a change to a missing requirement: exit code $?"
	in_project 'cd project && openspec archive bad --yes --json' archive-missing
	check "archive refuses a change to a missing requirement" test $? != 0
	in_project 'cd project && rm -r openspec/changes/bad && change fix && openspec validate fix --strict --json && openspec archive fix --yes --json' skip
	check "a change without requirements passes and is archived" test $? = 0
}

for t in "${trials[@]}"; do
	echo "== $t" | tee -a "$out/report"
	start_all=$(now)
	$t
	remove
	note "$t took $(since "$start_all")"
done
[ $failed = 0 ] || { echo "Failed checks: $failed"; exit 1; }
