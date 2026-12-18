#!/bin/sh
# The prior policy end-to-end run. It needs no outside system and deploys nothing.
#
#   sh scripts/e2e/prior-policy-e2e.sh [path to glassops]
#
# Case A: the first commit has policy.prior_policy: true and a blackout over today for the prod
# tier, and the deployed tag glassops/deployed/prod points at it. The second commit removes the
# blackout and changes an app file. plan then gate must deny with exit 1, the PERMIT must hold a
# failed prior.blackout check, and gate.prior_policy must be evaluated.
# Case B: the same two commits without prior_policy. gate must allow with exit 0, and
# gate.prior_policy must be off. It exits 0 only when every expectation held. Needs sh, git,
# base64, head and node on the PATH, which the glassops image has.
set -eu

GLASSOPS=${1:-glassops}
SCRIPTS=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT INT TERM

TARGET=$WORK/target
mkdir -p "$TARGET"
echo prior-e2e-prod > "$TARGET/.target-id"
EXEC_E2E_SCRIPTS=$SCRIPTS
EXEC_E2E_TARGET_DIR=$TARGET
EXEC_E2E_PROD_ID=prior-e2e-prod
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

# The blackout covers yesterday to tomorrow in UTC, so it covers now whatever the time zone.
FROM=$(node -e 'console.log(new Date(Date.now() - 864e5).toISOString().slice(0, 10))')
TO=$(node -e 'console.log(new Date(Date.now() + 864e5).toISOString().slice(0, 10))')

# fact prints one fact of a result file as JSON.
fact() {
  node -e 'const r = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")); console.log(JSON.stringify((r.facts || {})[process.argv[2]]))' "$1" "$2"
}

# check_outcome prints the outcome of the PERMIT check named $2, or none.
check_outcome() {
  node -e 'const p = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")); const c = (p.checks || []).find((x) => x.rule === process.argv[2]); console.log(c ? c.outcome : "none")' "$1" "$2"
}

# write_config writes glassops.yaml in the repository. $1 is the policy lines to add.
write_config() {
  {
    cat <<'YAML'
version: 1
provider: exec
exec:
  paths: [app]
  describe: sh "$EXEC_E2E_SCRIPTS/exec-describe.sh"
  deploy: "false"
targets:
  prod:
    id: $EXEC_E2E_PROD_ID
    tier: prod
policy:
YAML
    printf '%s' "$1"
    # A policy block needs at least one key, and permit_ttl keeps the PERMIT short.
    echo "  permit_ttl: 30m"
  } > glassops.yaml
}

# run_case builds a repository, tags the first commit as deployed, changes the policy and an app
# file in the second commit, then runs plan and gate. $1 is the case name, $2 the policy lines of
# the first commit, $3 the policy lines of the second, $4 the wanted gate exit code.
run_case() {
  name=$1
  first=$2
  second=$3
  want=$4
  repo=$WORK/$name
  mkdir -p "$repo/app"
  (
    cd "$repo"
    git init -q -b main
    git config user.email prior-e2e@example.invalid
    git config user.name prior-e2e
    git config core.autocrlf false
    echo .glassops/ > .gitignore
    echo one > app/a.txt
    write_config "$first"
    git add -A
    git commit -q -m one
    git tag -a -m deployed glassops/deployed/prod HEAD
    echo two > app/a.txt
    write_config "$second"
    git add -A
    git commit -q -m two
  )
  set +e
  "$GLASSOPS" plan --dir "$repo" --ci local --from HEAD~1 --to HEAD > "$WORK/$name-plan.txt" 2>&1
  got=$?
  set -e
  if [ "$got" -eq 0 ]; then
    pass "$name: plan (exit 0)"
  else
    fail "$name: plan exit $got"
    cat "$WORK/$name-plan.txt" >&2
  fi
  set +e
  "$GLASSOPS" gate --dir "$repo" --ci local --target prod > "$WORK/$name-gate.txt" 2>&1
  got=$?
  set -e
  if [ "$got" -eq "$want" ]; then
    pass "$name: gate (exit $got)"
  else
    fail "$name: gate exit $got, want $want"
    cat "$WORK/$name-gate.txt" >&2
  fi
  PERMIT=$repo/.glassops/permit.json
  GATE=$repo/.glassops/results/gate.json
  prior=$(fact "$GATE" gate.prior_policy)
  case $name in
    deny)
      if [ "$prior" = '"evaluated"' ]; then
        pass "$name: gate.prior_policy = $prior"
      else
        fail "$name: gate.prior_policy = $prior, want \"evaluated\""
      fi
      if [ "$(check_outcome "$PERMIT" prior.blackout)" = fail ]; then
        pass "$name: the PERMIT holds a failed prior.blackout check"
      else
        fail "$name: no failed prior.blackout check in the PERMIT"
      fi
      if [ "$(node -e 'console.log(JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")).allow)' "$PERMIT")" = false ]; then
        pass "$name: the PERMIT denies"
      else
        fail "$name: the PERMIT does not deny"
      fi
      ;;
    allow)
      if [ "$prior" = '"off"' ]; then
        pass "$name: gate.prior_policy = $prior"
      else
        fail "$name: gate.prior_policy = $prior, want \"off\""
      fi
      if [ "$(check_outcome "$PERMIT" prior.blackout)" = none ]; then
        pass "$name: no prior check in the PERMIT"
      else
        fail "$name: the PERMIT has a prior.blackout check"
      fi
      ;;
  esac
}

BLACKOUT="  blackouts:
    - from: \"$FROM\"
      to: \"$TO\"
      tiers: [prod]
"
run_case deny "  prior_policy: true
$BLACKOUT" "  prior_policy: true
" 1
run_case allow "$BLACKOUT" "" 0

if [ "$failures" -ne 0 ]; then
  echo "prior policy e2e: $failures failed" >&2
  exit 1
fi
echo "prior policy e2e: all passed"
