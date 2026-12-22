#!/usr/bin/env bash
# Runs the "Install the glassops command" step of both reusable workflows with git and docker
# stubbed. Checks the default image rule and the wrapper the step writes.
#   scripts/release/test-workflows.sh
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
mkdir -p "$work/bin"

# git stub: ls-remote prints the canned tags and records the URL, anything else fails.
cat > "$work/bin/git" <<'STUB'
#!/usr/bin/env bash
if [ "$1" = "ls-remote" ]; then
  echo "$3" > "$FAKE_GIT_URL"
  if [ "${FAKE_LS_EXIT:-0}" != 0 ]; then exit "$FAKE_LS_EXIT"; fi
  cat "$FAKE_LS_REMOTE"
fi
echo "unexpected git call: $*" >&2
exit 99
STUB
cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$FAKE_DOCKER_LOG"
STUB
chmod +x "$work/bin/git" "$work/bin/docker"

sha=1111111111111111111111111111111111111111
other=2222222222222222222222222222222222222222

fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }

# step <workflow> <input-image> <ls-remote file>: runs the install step, sets $code, $image.
step() {
  local wf="$1" input="$2" tags="$3"
  rm -rf "$work/runner" "$work/env" "$work/path"; mkdir -p "$work/runner"
  : > "$work/env"; : > "$work/path"
  "$py" -X utf8 "$here/extract-run.py" "$root/.github/workflows/$wf" "Install the glassops command" > "$work/step.sh" || { bad "$wf: no install step"; return 1; }
  env -i PATH="$work/bin:$PATH" HOME="$work" \
    RUNNER_TEMP="$work/runner" GITHUB_ENV="$work/env" GITHUB_PATH="$work/path" \
    GITHUB_SERVER_URL=https://github.com INPUT_IMAGE="$input" WORKFLOW_SHA="$sha" \
    FAKE_LS_EXIT="${FAKE_LS_EXIT:-0}" FAKE_LS_REMOTE="$tags" FAKE_GIT_URL="$work/url" FAKE_DOCKER_LOG="$work/docker.log" \
    bash -eo pipefail "$work/step.sh" > "$work/stdout" 2>&1
  code=$?
  image="$(sed -n 's/^GLASSOPS_IMAGE=//p' "$work/env")"
}

# Annotated tags list the tag object and then the commit with ^{}. Lightweight tags list the commit.
printf '%s\n' \
  "$sha	refs/tags/v1" \
  "$sha	refs/tags/v1.2.3" \
  "$other	refs/tags/v1.2.2" \
  "$other	refs/tags/v0.4.0" > "$work/light"
printf '%s\n' \
  "aaaa000000000000000000000000000000000000	refs/tags/v1" \
  "$sha	refs/tags/v1^{}" \
  "bbbb000000000000000000000000000000000000	refs/tags/v1.2.3" \
  "$sha	refs/tags/v1.2.3^{}" > "$work/annotated"
printf '%s\n' \
  "$sha	refs/tags/v2.0.0-rc1" \
  "$sha	refs/tags/v2.0.0" \
  "$sha	refs/tags/v2" > "$work/final-over-rc"
printf '%s\n' "$sha	refs/tags/v2.0.0-rc1" > "$work/rc-only"
printf '%s\n' "$sha	refs/tags/v1" "$sha	refs/tags/glassops/deployed/prod" > "$work/major-only"
printf '%s\n' "$other	refs/tags/v1.2.3" > "$work/elsewhere"
: > "$work/none"

for wf in glassops-pr.yml glassops-deploy.yml; do
  echo "== $wf"
  step "$wf" "" "$work/light"
  [ "$code" = 0 ] && [ "$image" = "ghcr.io/glassops-platform/glassops:v1.2.3" ] && ok "lightweight tags -> v1.2.3" || bad "lightweight: code=$code image=$image"
  [ "$(cat "$work/url")" = "https://github.com/glassops-platform/glassops.git" ] && ok "looks tags up in the public repo" || bad "ls-remote url: $(cat "$work/url")"

  step "$wf" "" "$work/annotated"
  [ "$code" = 0 ] && [ "$image" = "ghcr.io/glassops-platform/glassops:v1.2.3" ] && ok "annotated tags -> v1.2.3" || bad "annotated: code=$code image=$image"

  step "$wf" "" "$work/final-over-rc"
  [ "$image" = "ghcr.io/glassops-platform/glassops:v2.0.0" ] && ok "a final release wins over a prerelease on the same commit" || bad "final over rc: $image"

  step "$wf" "" "$work/rc-only"
  [ "$image" = "ghcr.io/glassops-platform/glassops:v2.0.0-rc1" ] && ok "a prerelease tag is used when it is the only one" || bad "rc only: $image"

  for case in major-only elsewhere none; do
    step "$wf" "" "$work/$case"
    if [ "$code" != 0 ] && [ -z "$image" ] && grep -q "::error::" "$work/stdout"; then ok "$case -> error, no image"; else bad "$case: code=$code image=$image"; fi
  done

  FAKE_LS_EXIT=1 step "$wf" "" "$work/light"
  [ "$code" != 0 ] && [ -z "$image" ] && ok "git failure -> error, no image" || bad "git failure: code=$code image=$image"

  step "$wf" "ghcr.io/glassops-platform/glassops@sha256:abc" "$work/none"
  [ "$code" = 0 ] && [ "$image" = "ghcr.io/glassops-platform/glassops@sha256:abc" ] && ok "the image input wins and needs no lookup" || bad "input: code=$code image=$image"

  # The wrapper.
  step "$wf" "example.com/g:1" "$work/none"
  wrapper="$work/runner/glassops-bin/glassops"
  [ -x "$wrapper" ] && ok "writes an executable wrapper" || { bad "no wrapper"; continue; }
  if grep -qF '\n' "$wrapper"; then bad "wrapper holds a literal backslash-n"; else ok "no literal backslash-n in the wrapper"; fi
  mkdir -p "$work/ws"
  env -i PATH="$work/bin:$PATH" HOME="$work" GITHUB_WORKSPACE="$work/ws" GITHUB_OUTPUT="$work/o" \
    GLASSOPS_IMAGE="example.com/g:1" GLASSOPS_PASS_ENV="GLASSOPS_PERMIT_KEY EXTRA_NAME" \
    FAKE_DOCKER_LOG="$work/docker.log" bash "$wrapper" report --x > /dev/null 2>&1
  for n in GITHUB_ACTIONS GITHUB_REPOSITORY GITHUB_SHA GITHUB_REF GITHUB_EVENT_NAME GITHUB_ACTOR GITHUB_TRIGGERING_ACTOR \
    GITHUB_RUN_ID GITHUB_RUN_ATTEMPT GITHUB_BASE_REF GITHUB_API_URL GITHUB_SERVER_URL GITHUB_TOKEN SF_JWT_KEY SF_CLIENT_ID SF_USERNAME \
    SF_DEVHUB_ORG_ID SF_PROD_USERNAME SF_PROD_ORG_ID GLASSOPS_PERMIT_KEY EXTRA_NAME GITHUB_OUTPUT; do
    awk -v v="$n" 'prev=="-e" && $0==v {f=1} {prev=$0} END {exit !f}' "$work/docker.log" || bad "wrapper does not pass $n"
  done
  stray="$(awk 'prev=="-e" && $0 !~ /^(GITHUB_|SF_|GLASSOPS_PERMIT_KEY$|EXTRA_NAME$)/ {print} {prev=$0}' "$work/docker.log")"
  [ -z "$stray" ] && ok "wrapper passes the expected names and no stray one" || bad "stray -e: $stray"
  tail -3 "$work/docker.log" | tr '\n' ' ' | grep -q "example.com/g:1 report --x" && ok "wrapper runs the image with the arguments" || bad "wrapper tail: $(tail -3 "$work/docker.log" | tr '\n' ' ')"
  grep -q "^GLASSOPS_TEST_LEVEL$" "$work/docker.log" && bad "passes GLASSOPS_TEST_LEVEL that was not set" || ok "no test level, none passed"
  grep -q "^GLASSOPS_TEST_LEVEL" "$work/env" && bad "install step exports a test level that was not set" || ok "empty test-level input is not exported"
  step "$wf" "example.com/g:1" "$work/none"
  rm -rf "$work/env2"; : > "$work/env2"
  env -i PATH="$work/bin:$PATH" HOME="$work" RUNNER_TEMP="$work/runner" GITHUB_ENV="$work/env2" GITHUB_PATH="$work/path" \
    GITHUB_SERVER_URL=https://github.com INPUT_IMAGE="example.com/g:1" INPUT_TEST_LEVEL=RunRelevantTests WORKFLOW_SHA="$sha" \
    bash -eo pipefail "$work/step.sh" > /dev/null 2>&1
  grep -qx "GLASSOPS_TEST_LEVEL=RunRelevantTests" "$work/env2" && ok "test-level input is exported to the job env" || bad "test-level export: $(cat "$work/env2")"
  env -i PATH="$work/bin:$PATH" HOME="$work" GITHUB_WORKSPACE="$work/ws" GLASSOPS_IMAGE="example.com/g:1" \
    GLASSOPS_TEST_LEVEL=RunRelevantTests FAKE_DOCKER_LOG="$work/docker.log" bash "$wrapper" gate > /dev/null 2>&1
  awk 'prev=="-e" && $0=="GLASSOPS_TEST_LEVEL" {f=1} {prev=$0} END {exit !f}' "$work/docker.log" && ok "wrapper passes GLASSOPS_TEST_LEVEL when set" || bad "wrapper test level"
  grep -q "^GITHUB_STEP_SUMMARY$" "$work/docker.log" && bad "passes GITHUB_STEP_SUMMARY that was not set" || ok "unset CI files are not mounted"
  grep -q "^GITHUB_EVENT_PATH$" "$work/docker.log" && bad "passes GITHUB_EVENT_PATH that was not set" || ok "no event file, none passed"
  echo '{}' > "$work/event.json"
  env -i PATH="$work/bin:$PATH" HOME="$work" GITHUB_WORKSPACE="$work/ws" GITHUB_EVENT_PATH="$work/event.json" \
    GLASSOPS_IMAGE="example.com/g:1" FAKE_DOCKER_LOG="$work/docker.log" bash "$wrapper" report > /dev/null 2>&1
  awk -v v="$work/event.json:$work/event.json:ro" 'prev=="-v" && $0==v {f=1} {prev=$0} END {exit !f}' "$work/docker.log" \
    && grep -q "^GITHUB_EVENT_PATH$" "$work/docker.log" && ok "wrapper mounts the event file read only" || bad "wrapper event file mount"
done

# deploy must not push the tag itself, because the step after it does. The value reaches the
# container only when GLASSOPS_PASS_ENV names it too.
echo "== glassops-deploy.yml leaves the tag push to its own step"
wf="$root/.github/workflows/glassops-deploy.yml"
grep -Eq "^ +GLASSOPS_PUSH_TAG: 'false'" "$wf" && ok "sets GLASSOPS_PUSH_TAG to false" || bad "GLASSOPS_PUSH_TAG is not false"
grep -Eq "^ +GLASSOPS_PASS_ENV:.* GLASSOPS_PUSH_TAG" "$wf" && ok "passes GLASSOPS_PUSH_TAG to the container" || bad "GLASSOPS_PUSH_TAG is not passed"

# The tag push step of glassops-deploy.yml, with real git and local repositories. ssh and curl are
# stubs: ssh records its arguments and serves the push from a second local repository, curl
# prints a meta response with two host keys.
echo "== glassops-deploy.yml tag push"
mkdir -p "$work/bin2"
cat > "$work/bin2/ssh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$FAKE_SSH_LOG"
key=""; prev=""
for a in "$@"; do [ "$prev" = "-i" ] && key="$a"; prev="$a"; done
[ -n "$key" ] && cp "$key" "$FAKE_SSH_LOG.key"
for a in "$@"; do case "$a" in UserKnownHostsFile=*) cp "${a#UserKnownHostsFile=}" "$FAKE_SSH_LOG.hosts" ;; esac; done
cmd="${*: -1}"
case "$cmd" in git-receive-pack*) exec git receive-pack "$FAKE_SSH_REPO" ;; esac
echo "unexpected ssh command: $cmd" >&2
exit 98
STUB
cat > "$work/bin2/curl" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$FAKE_CURL_LOG"
[ "${FAKE_CURL_EXIT:-0}" != 0 ] && exit "$FAKE_CURL_EXIT"
echo '{"ssh_keys":["ssh-ed25519 AAAAone","ecdsa-sha2-nistp256 AAAAtwo"]}'
STUB
chmod +x "$work/bin2/ssh" "$work/bin2/curl"
command -v jq >/dev/null 2>&1 || { bad "tag push tests need jq"; }
"$py" -X utf8 "$here/extract-run.py" "$root/.github/workflows/glassops-deploy.yml" "Push the deployed tag" > "$work/push.sh" \
  || bad "glassops-deploy.yml: no tag push step"

# push_case <key> <tag?>: fresh origin and ssh repositories and a checkout, then the step. Sets $code.
push_case() {
  local key="$1" tag="$2"
  rm -rf "$work/p"; mkdir -p "$work/p/runner"
  git init -q --bare "$work/p/origin.git"
  git init -q --bare "$work/p/ssh.git"
  git init -q "$work/p/ws"
  git -C "$work/p/ws" -c user.email=t@example.com -c user.name=t commit -q --allow-empty -m one
  git -C "$work/p/ws" remote add origin "$work/p/origin.git"
  [ "$tag" = yes ] && git -C "$work/p/ws" tag glassops/deployed/prod
  (cd "$work/p/ws" && env -i PATH="$work/bin2:$PATH" HOME="$work/p" RUNNER_TEMP="$work/p/runner" \
    GITHUB_WORKSPACE="$work/p/ws" GITHUB_SERVER_URL=https://github.com GITHUB_API_URL=https://api.github.com \
    GITHUB_REPOSITORY=acme/app GITHUB_TOKEN=tok TAG_PUSH_KEY="$key" FAKE_CURL_EXIT="${FAKE_CURL_EXIT:-0}" \
    FAKE_SSH_LOG="$work/p/ssh.log" FAKE_SSH_REPO="$work/p/ssh.git" FAKE_CURL_LOG="$work/p/curl.log" \
    bash -e "$work/push.sh" > "$work/p/stdout" 2>&1)
  code=$?
}
has_tag() { git --git-dir="$1" rev-parse -q --verify refs/tags/glassops/deployed/prod >/dev/null; }

push_case "" yes
[ "$code" = 0 ] && has_tag "$work/p/origin.git" && ! has_tag "$work/p/ssh.git" && [ ! -e "$work/p/ssh.log" ] \
  && ok "no key: pushes the tag to origin" || bad "no key: code=$code $(cat "$work/p/stdout")"

push_case "" no
[ "$code" = 0 ] && ! has_tag "$work/p/origin.git" && ok "no deployed tag: pushes nothing" || bad "no tag: code=$code"

push_case "KEYTEXT" yes
if [ "$code" = 0 ] && has_tag "$work/p/ssh.git" && ! has_tag "$work/p/origin.git"; then
  ok "key: pushes the tag over ssh, not to origin"
else
  bad "key: code=$code $(cat "$work/p/stdout")"
fi
grep -qx "git@github.com" "$work/p/ssh.log" && ok "key: pushes to git@github.com" || bad "key: ssh host $(tr '\n' ' ' < "$work/p/ssh.log")"
grep -q "acme/app.git" "$work/p/ssh.log" && ok "key: pushes to the run's repository" || bad "key: repo $(tail -1 "$work/p/ssh.log")"
grep -qx "IdentitiesOnly=yes" "$work/p/ssh.log" && grep -qx "StrictHostKeyChecking=yes" "$work/p/ssh.log" \
  && ok "key: ssh uses only the key and checks the host key" || bad "key: ssh options $(tr '\n' ' ' < "$work/p/ssh.log")"
[ "$(cat "$work/p/ssh.log.key" 2>/dev/null)" = "KEYTEXT" ] && ok "key: ssh gets the key from the secret" || bad "key: key file"
printf 'github.com ssh-ed25519 AAAAone\ngithub.com ecdsa-sha2-nistp256 AAAAtwo\n' | cmp -s - <(tr -d '\r' < "$work/p/ssh.log.hosts") \
  && ok "key: known hosts come from the meta endpoint" || bad "key: known hosts $(cat "$work/p/ssh.log.hosts" 2>/dev/null)"
grep -qx "https://api.github.com/meta" "$work/p/curl.log" && ok "key: reads the meta endpoint of the API" || bad "key: curl $(tr '\n' ' ' < "$work/p/curl.log")"
[ ! -e "$work/p/runner/glassops-tag-ssh" ] && ok "key: the key file is removed after the push" || bad "key: key file left behind"

FAKE_CURL_EXIT=22 push_case "KEYTEXT" yes
[ "$code" != 0 ] && ! has_tag "$work/p/ssh.git" && ! has_tag "$work/p/origin.git" \
  && ok "key, meta endpoint fails: the step fails and pushes nothing" || bad "meta failure: code=$code"

[ "$fail" = 0 ] && echo "ok: reusable workflow install and tag push steps" || echo "FAILED"
exit "$fail"
