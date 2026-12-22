#!/bin/sh
# The agent evidence end-to-end run. It needs no outside system and deploys nothing.
#
#   sh scripts/e2e/agent-evidence-e2e.sh [path to glassops]
#
# It builds a repository whose deployed tag is two commits back. The older commit names a coding
# tool in a trailer and the newer one does not. With policy.agents.evidence on, gate --ci local
# must allow, the PERMIT must verify and hold provenance that shows one agent commit of two, with
# the evidence incomplete because only GitHub can resolve accounts. A changed provenance must
# break the signature, and evidence rollup must count the PERMIT. With the setting off, the
# PERMIT must hold no provenance. It exits 0 only when every expectation held. Needs sh, git,
# base64, head and node on the PATH, which the glassops image has.
set -eu

GLASSOPS=${1:-glassops}
SCRIPTS=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT INT TERM
REPO=$WORK/repo
mkdir -p "$REPO/app" "$WORK/target"
echo agent-e2e-prod > "$WORK/target/.target-id"
EXEC_E2E_SCRIPTS=$SCRIPTS
EXEC_E2E_TARGET_DIR=$WORK/target
EXEC_E2E_PROD_ID=agent-e2e-prod
GLASSOPS_PERMIT_KEY=$(head -c 32 /dev/urandom | base64 | tr -d '\n')
export EXEC_E2E_SCRIPTS EXEC_E2E_TARGET_DIR EXEC_E2E_PROD_ID GLASSOPS_PERMIT_KEY

failures=0
fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}
pass() {
  echo "ok: $*"
}

# expect runs glassops with the wanted exit code. $1 is the code, $2 the name, the rest the arguments.
expect() {
  want=$1
  name=$2
  shift 2
  set +e
  "$GLASSOPS" "$@" > "$WORK/out.txt" 2>&1
  got=$?
  set -e
  if [ "$got" -eq "$want" ]; then
    pass "$name (exit $got)"
  else
    fail "$name: exit $got, want $want"
    cat "$WORK/out.txt" >&2
  fi
}

# provenance prints the PERMIT's provenance as JSON with sorted keys, or none.
provenance() {
  node -e 'const p = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")).provenance; console.log(p ? JSON.stringify(p, Object.keys(p).sort()) : "none")' "$1"
}

write_config() {
  cat > "$REPO/glassops.yaml" <<YAML
version: 1
provider: exec
exec:
  paths: [app]
  describe: sh "\$EXEC_E2E_SCRIPTS/exec-describe.sh"
  deploy: "false"
targets:
  prod:
    id: \$EXEC_E2E_PROD_ID
    tier: prod
policy:
  agents:
    evidence: $1
YAML
}

git_repo() {
  git -C "$REPO" "$@"
}

PERMIT=$REPO/.glassops/permit.json
git_repo init -q -b main
git_repo config user.email agent-e2e@example.invalid
git_repo config user.name agent-e2e
git_repo config core.autocrlf false
echo .glassops/ > "$REPO/.gitignore"
echo one > "$REPO/app/a.txt"
write_config true
git_repo add -A
git_repo commit -q -m one
git_repo tag -a -m deployed glassops/deployed/prod HEAD
echo two > "$REPO/app/a.txt"
git_repo commit -q -a -m "two" -m "Co-Authored-By: Claude <noreply@anthropic.com>"
echo three > "$REPO/app/a.txt"
git_repo commit -q -a -m "three" -m "The text Co-Authored-By: Claude <noreply@anthropic.com> in a sentence is not a trailer."

expect 0 "plan" plan --dir "$REPO" --ci local --from HEAD~2 --to HEAD
expect 0 "gate with evidence on" gate --dir "$REPO" --ci local --target prod
got=$(provenance "$PERMIT")
want='{"agent_authored":true,"commits":1,"commits_scanned":2,"evidence":"incomplete","identities":["Claude <noreply@anthropic.com>"],"pull_requests":[],"reasons":["ci_not_supported"],"sources":["commit_trailer"]}'
if [ "$got" = "$want" ]; then
  pass "the PERMIT holds the provenance"
else
  fail "provenance $got, want $want"
fi
expect 0 "permit verify" permit verify --dir "$REPO" --ci local --target prod
mkdir -p "$WORK/packs"
cp "$PERMIT" "$WORK/packs/permit.json"
expect 0 "evidence rollup" evidence rollup "$WORK/packs"
if grep -q "source commit_trailer  *1" "$WORK/out.txt"; then
  pass "the rollup counts the agent"
else
  fail "the rollup does not count the agent"
  cat "$WORK/out.txt" >&2
fi
node -e 'const fs = require("fs"); const p = JSON.parse(fs.readFileSync(process.argv[1], "utf8")); p.provenance.agent_authored = false; fs.writeFileSync(process.argv[1], JSON.stringify(p))' "$PERMIT"
expect 1 "permit verify after the provenance was changed" permit verify --dir "$REPO" --ci local --target prod

write_config false
git_repo commit -q -a -m "evidence off"
expect 0 "plan with evidence off" plan --dir "$REPO" --ci local --from HEAD~3 --to HEAD
expect 0 "gate with evidence off" gate --dir "$REPO" --ci local --target prod
if [ "$(provenance "$PERMIT")" = none ] && ! grep -q "agent_\|agent\.evidence" "$PERMIT"; then
  pass "with evidence off the PERMIT says nothing about agents"
else
  fail "with evidence off the PERMIT holds $(provenance "$PERMIT")"
fi

if [ "$failures" -ne 0 ]; then
  echo "agent evidence e2e: $failures failed" >&2
  exit 1
fi
echo "agent evidence e2e: all passed"
