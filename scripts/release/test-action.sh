#!/usr/bin/env bash
# Runs the script of action.yml with docker stubbed, and checks the docker command it builds.
#   scripts/release/test-action.sh
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
py=""
for cand in python3 python; do
  if "$cand" -c 'import sys' >/dev/null 2>&1; then py="$cand"; break; fi
done
[ -n "$py" ] || { echo "no working python3 or python" >&2; exit 2; }

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/ws"
"$py" -X utf8 "$here/extract-run.py" "$root/action.yml" run > "$work/action.sh" || exit 2

# The stub logs every call to calls.log, one line each, and the glassops run's arguments to
# docker.log, one per line. It answers image inspect and pull, and a seed run (the one with
# --entrypoint) writes a file into the folder mounted at /seed, as copying the data folder would.
cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_DOCKER_CALLS"
case "${1:-}" in
  image)
    if [ -n "${FAKE_NOT_LOCAL:-}" ] && [ ! -f "$FAKE_DOCKER_CALLS.pulled" ]; then exit 1; fi
    case "$*" in
      *'.Id'*) echo "sha256:${FAKE_IMAGE_ID:-abc123}" ;;
      *'.Config.Env'*)
        echo "PATH=/usr/bin"
        data="${FAKE_DATA_DIR-/usr/local/share/sf}"
        if [ -n "$data" ]; then echo "SF_DATA_DIR=$data"; fi ;;
    esac
    exit 0 ;;
  pull)
    touch "$FAKE_DOCKER_CALLS.pulled"
    exit 0 ;;
esac
seed=""
prev=""
for a in "$@"; do
  if [ "$a" = --entrypoint ]; then seed=1; fi
  if [ "$prev" = -v ]; then
    case "$a" in *:/seed) dir="${a%:/seed}" ;; esac
  fi
  prev="$a"
done
if [ -n "$seed" ]; then
  if [ -n "${FAKE_SEED_FAIL:-}" ]; then exit 1; fi
  echo '{}' > "$dir/package.json"
  exit 0
fi
printf '%s\n' "$@" > "$FAKE_DOCKER_LOG"
exit "${FAKE_DOCKER_EXIT:-0}"
STUB
chmod +x "$work/bin/docker"

fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }

# run_action <exit> VAR=value... : runs the script in a clean environment.
run_action() {
  local want_exit="$1"; shift
  : > "$work/out"; rm -f "$work/docker.log" "$work/calls.log" "$work/calls.log.pulled"
  env -i PATH="$work/bin:$PATH" HOME="$work" \
    GITHUB_WORKSPACE="$work/ws" GITHUB_OUTPUT="$work/out" GITHUB_STEP_SUMMARY="$work/summary" \
    FAKE_DOCKER_LOG="$work/docker.log" FAKE_DOCKER_EXIT="$want_exit" FAKE_DOCKER_CALLS="$work/calls.log" \
    INPUT_COMMAND="run pr" INPUT_IMAGE="" INPUT_ENV="" INPUT_TOKEN="" INPUT_WORKDIR="." INPUT_TEST_LEVEL="" ACTION_REF="v1" \
    "$@" bash "$work/action.sh" > "$work/stdout" 2>&1
  echo $? > "$work/code"
}
has() { grep -qxF -- "$1" "$work/docker.log"; }
has_pair() { # flag value: the value on the line after the flag
  awk -v f="$1" -v v="$2" 'prev==f && $0==v {found=1} {prev=$0} END {exit !found}' "$work/docker.log"
}

# 1. The names glassops reads are each passed as -e NAME, and nothing else is.
run_action 0
for n in GITHUB_ACTIONS GITHUB_REPOSITORY GITHUB_REF GITHUB_SHA GITHUB_EVENT_NAME GITHUB_ACTOR GITHUB_RUN_ID \
  GITHUB_RUN_ATTEMPT GITHUB_BASE_REF GITHUB_TRIGGERING_ACTOR GITHUB_API_URL GITHUB_SERVER_URL; do
  has_pair -e "$n" && ok "passes $n" || bad "does not pass $n"
done
stray="$(awk 'prev=="-e" && $0 !~ /^(GITHUB_(ACTIONS|REPOSITORY|REF|SHA|EVENT_NAME|ACTOR|RUN_ID|RUN_ATTEMPT|BASE_REF|TRIGGERING_ACTOR|API_URL|SERVER_URL|OUTPUT|STEP_SUMMARY|EVENT_PATH)|GLASSOPS_TEST_LEVEL)$/ {print} {prev=$0}' "$work/docker.log")"
[ -z "$stray" ] && ok "no stray -e name" || bad "stray -e name: $stray"
if grep -qF '\n' "$work/action.sh"; then bad "action.yml script holds a literal backslash-n"; else ok "no literal backslash-n in the script"; fi

# 2. Mounts, working directory and the command.
has_pair -v "$work/ws:/work" && ok "mounts the workspace" || bad "workspace mount"
has_pair -w "/work/." && ok "working directory" || bad "working directory"
has_pair -e GITHUB_OUTPUT && has_pair -v "$work/out:$work/out" && ok "mounts GITHUB_OUTPUT at its runner path" || bad "GITHUB_OUTPUT mount"
tail -2 "$work/docker.log" | tr '\n' ' ' | grep -q "run pr" && ok "ends with the command" || bad "command order"
has_pair -e GITHUB_EVENT_PATH && bad "passes GITHUB_EVENT_PATH that was not set" || ok "no event file, none passed"
echo '{}' > "$work/event.json"
run_action 0 "GITHUB_EVENT_PATH=$work/event.json"
has_pair -e GITHUB_EVENT_PATH && has_pair -v "$work/event.json:$work/event.json:ro" && ok "mounts the event file read only at its runner path" || bad "event file mount"
run_action 0 "GITHUB_EVENT_PATH=$work/missing.json"
has_pair -e GITHUB_EVENT_PATH && bad "passes an event file that does not exist" || ok "missing event file, none passed"

# 3. Image choice from the action ref.
image_for() { run_action 0 "ACTION_REF=$1" ${2:+"INPUT_IMAGE=$2"}; grep -E '^ghcr.io|^[a-z./-]+:[A-Za-z0-9.-]+$' "$work/docker.log" | head -1; }
[ "$(image_for v1)" = "ghcr.io/glassops-platform/glassops:v1" ] && ok "v1 -> :v1" || bad "v1 -> $(image_for v1)"
[ "$(image_for v1.2.3)" = "ghcr.io/glassops-platform/glassops:v1.2.3" ] && ok "v1.2.3 -> :v1.2.3" || bad "v1.2.3"
[ "$(image_for v1.0.0-rc1)" = "ghcr.io/glassops-platform/glassops:v1.0.0-rc1" ] && ok "prerelease ref keeps its tag" || bad "prerelease ref"
[ "$(image_for main)" = "ghcr.io/glassops-platform/glassops:latest" ] && ok "branch -> :latest" || bad "branch"
[ "$(image_for 0123456789abcdef0123456789abcdef01234567)" = "ghcr.io/glassops-platform/glassops:latest" ] && ok "sha -> :latest" || bad "sha"
[ "$(image_for v1 example.com/x/y:z)" = "example.com/x/y:z" ] && ok "explicit image wins" || bad "explicit image"

# 4. The token, extra env names and the exit code.
run_action 0 INPUT_TOKEN=secret-value "INPUT_ENV=$(printf 'SF_JWT_KEY\n  SF_CLIENT_ID  \n\n')"
has_pair -e GITHUB_TOKEN && ok "passes GITHUB_TOKEN by name" || bad "no GITHUB_TOKEN"
has_pair -e SF_JWT_KEY && has_pair -e SF_CLIENT_ID && ok "passes the env input names" || bad "env input names"
grep -q "secret-value" "$work/docker.log" && bad "the token value reached the docker command line" || ok "token value is not on the command line"
run_action 0
has_pair -e GITHUB_TOKEN && bad "GITHUB_TOKEN passed without a token" || ok "no token, none passed"
has_pair -e GLASSOPS_TEST_LEVEL && bad "GLASSOPS_TEST_LEVEL passed without a test-level input" || ok "no test level, none passed"
run_action 0 INPUT_TEST_LEVEL=RunRelevantTests
has_pair -e GLASSOPS_TEST_LEVEL && ok "passes GLASSOPS_TEST_LEVEL by name" || bad "no GLASSOPS_TEST_LEVEL"
grep -q "RunRelevantTests" "$work/docker.log" && bad "the test level value reached the docker command line" || ok "test level value is not on the command line"
run_action 1
[ "$(cat "$work/code")" = 1 ] && grep -qx 'exit-code=1' "$work/out" && ok "exit code 1 propagates and is an output" || bad "exit code 1"
run_action 2
[ "$(cat "$work/code")" = 2 ] && grep -qx 'exit-code=2' "$work/out" && ok "exit code 2 propagates" || bad "exit code 2"
run_action 0 "INPUT_COMMAND=gate --target prod"
tail -3 "$work/docker.log" | tr '\n' ' ' | grep -q "gate --target prod" && ok "splits the command on spaces" || bad "command split"

# 5. Plugins that setup installs are kept for later steps in the job, under RUNNER_TEMP.
rt="$work/runner-temp"
mkdir -p "$rt"
kept="$rt/glassops-sf/abc123"
run_action 0 "RUNNER_TEMP=$rt" "INPUT_COMMAND=doctor"
[ "$(wc -l < "$work/calls.log")" = 1 ] && ok "no setup and nothing kept: only the glassops run" || bad "extra docker calls: $(cat "$work/calls.log")"
has_pair -v "$kept:/usr/local/share/sf" && bad "mounted a folder that does not exist" || ok "nothing kept, nothing mounted"
run_action 0 "INPUT_COMMAND=setup"
[ "$(wc -l < "$work/calls.log")" = 1 ] && ok "no RUNNER_TEMP: setup keeps nothing" || bad "no RUNNER_TEMP: $(cat "$work/calls.log")"

run_action 0 "RUNNER_TEMP=$rt" "INPUT_COMMAND=setup"
[ -f "$kept/package.json" ] && [ ! -e "$kept.new" ] && ok "setup copies the image's data folder" || bad "setup copy: $(ls -a "$rt/glassops-sf" 2>&1)"
grep -q -- "--entrypoint sh -v $kept.new:/seed ghcr.io/glassops-platform/glassops:v1 -c" "$work/calls.log" && ok "the copy runs the same image" || bad "copy call: $(cat "$work/calls.log")"
has_pair -v "$kept:/usr/local/share/sf" && ok "setup mounts the copy over SF_DATA_DIR" || bad "setup mount"
tail -1 "$work/docker.log" | grep -qx setup && ok "setup still runs as the command" || bad "setup command"

run_action 0 "RUNNER_TEMP=$rt" "INPUT_COMMAND=op heartbeat"
has_pair -v "$kept:/usr/local/share/sf" && ok "a later step mounts the copy" || bad "later step mount"
grep -q -- "--entrypoint" "$work/calls.log" && bad "a later step copied again" || ok "a later step does not copy again"
run_action 0 "RUNNER_TEMP=$rt" "INPUT_COMMAND=setup"
grep -q -- "--entrypoint" "$work/calls.log" && bad "a second setup copied again" || ok "a second setup reuses the copy"
has_pair -v "$kept:/usr/local/share/sf" && ok "a second setup mounts the copy" || bad "second setup mount"

run_action 0 "RUNNER_TEMP=$rt" "INPUT_COMMAND=doctor" FAKE_IMAGE_ID=def456
grep -q ":/usr/local/share/sf" "$work/docker.log" && bad "another image mounted the copy" || ok "another image does not mount the copy"
[ ! -e "$rt/glassops-sf/def456" ] && ok "a step that is not setup copies nothing" || bad "copied for another image"

run_action 0 "RUNNER_TEMP=$rt" "INPUT_COMMAND=doctor" FAKE_NOT_LOCAL=1
grep -q "^pull -q ghcr.io/glassops-platform/glassops:v1$" "$work/calls.log" && ok "pulls an image that is not local before reading its Id" || bad "no pull: $(cat "$work/calls.log")"
has_pair -v "$kept:/usr/local/share/sf" && ok "mounts after the pull" || bad "mount after pull"

rt2="$work/runner-temp-2"; mkdir -p "$rt2"
run_action 0 "RUNNER_TEMP=$rt2" "INPUT_COMMAND=setup" FAKE_DATA_DIR=
grep -q "sets no SF_DATA_DIR" "$work/stdout" && ok "warns when the image sets no SF_DATA_DIR" || bad "no data dir warning"
[ ! -e "$rt2/glassops-sf/abc123" ] && ! grep -q ":/seed" "$work/calls.log" && ok "copies nothing without SF_DATA_DIR" || bad "copied without SF_DATA_DIR"

rt3="$work/runner-temp-3"; mkdir -p "$rt3"
run_action 0 "RUNNER_TEMP=$rt3" "INPUT_COMMAND=setup" FAKE_SEED_FAIL=1
grep -q "Could not copy" "$work/stdout" && ok "warns when the copy fails" || bad "no copy failure warning"
[ ! -e "$rt3/glassops-sf/abc123" ] && ! grep -q ":/usr/local/share/sf" "$work/docker.log" && ok "a failed copy is not kept or mounted" || bad "failed copy kept"
[ "$(cat "$work/code")" = 0 ] && ok "setup still runs after a failed copy" || bad "failed copy exit $(cat "$work/code")"

[ "$fail" = 0 ] && echo "ok: action.yml script" || echo "FAILED"
exit "$fail"
