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
# gate.prior_policy must be off.
# Case C (policy move): the deployed tag points at a commit whose policy has a coverage_min rule
# no exec deploy can meet. A second commit changes only the config and drops the rule. plan marks
# the empty plan, gate issues a policy PERMIT, and deploy moves the tag to it with no provider
# call (exec.deploy is the command false, so a provider call would fail). A third commit then
# changes an app file and the config, and gate judges it by the looser policy at the moved tag,
# with gate.prior_policy_commit the policy commit. With the tag put back, the old rule denies it.
# It exits 0 only when every expectation held. Needs sh, git, base64, head and node on the PATH,
# which the glassops image has.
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

# json_field prints a top level field of a JSON file as JSON.
json_field() {
  node -e 'const r = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")); console.log(JSON.stringify(r[process.argv[2]]))' "$1" "$2"
}

# expect_exit runs the rest of the arguments and fails unless it exits with $2, named $1.
expect_exit() {
  label=$1
  want=$2
  shift 2
  set +e
  "$@" > "$WORK/last.txt" 2>&1
  got=$?
  set -e
  if [ "$got" -eq "$want" ]; then
    pass "$label (exit $got)"
  else
    fail "$label: exit $got, want $want"
    cat "$WORK/last.txt" >&2
  fi
}

# expect_equal fails unless $2 equals $3, naming the check $1.
expect_equal() {
  if [ "$2" = "$3" ]; then
    pass "$1 = $2"
  else
    fail "$1 = $2, want $3"
  fi
}

# run_move_case is case C. The repository has a bare origin, because deploy pushes the tag.
run_move_case() {
  repo=$WORK/move
  origin=$WORK/move-origin.git
  git init -q --bare "$origin"
  mkdir -p "$repo/app"
  RULE="  prior_policy: true
  rules:
    coverage_min: 80
"
  (
    cd "$repo"
    git init -q -b main
    git config user.email prior-e2e@example.invalid
    git config user.name prior-e2e
    git config core.autocrlf false
    git remote add origin "$origin"
    echo .glassops/ > .gitignore
    echo one > app/a.txt
    write_config "$RULE"
    git add -A
    git commit -q -m one
    git tag glassops/deployed/prod HEAD
    git push -q origin glassops/deployed/prod
    # The policy commit only drops the rule.
    write_config "  prior_policy: true
"
    git add -A
    git commit -q -m policy-only
  )
  FIRST=$(git -C "$repo" rev-parse HEAD~1)
  POLICY=$(git -C "$repo" rev-parse HEAD)
  expect_exit "move: plan" 0 "$GLASSOPS" plan --dir "$repo" --ci local --target prod
  expect_equal "move: plan.policy_only" "$(json_field "$repo/.glassops/plan.json" policy_only)" true
  expect_exit "move: gate" 0 "$GLASSOPS" gate --dir "$repo" --ci local --target prod
  expect_equal "move: PERMIT kind" "$(json_field "$repo/.glassops/permit.json" kind)" '"policy"'
  expect_equal "move: gate.kind" "$(fact "$repo/.glassops/results/gate.json" gate.kind)" '"policy"'
  expect_equal "move: policy.move check" "$(check_outcome "$repo/.glassops/permit.json" policy.move)" pass
  expect_equal "move: plan_not_empty check" "$(check_outcome "$repo/.glassops/permit.json" plan_not_empty)" skipped
  expect_exit "move: deploy" 0 "$GLASSOPS" deploy --dir "$repo" --ci local --target prod
  expect_equal "move: deploy.policy_move" "$(fact "$repo/.glassops/results/deploy.json" deploy.policy_move)" true
  expect_equal "move: local tag" "$(git -C "$repo" rev-parse glassops/deployed/prod)" "$POLICY"
  expect_equal "move: remote tag" "$(git -C "$repo" ls-remote origin refs/tags/glassops/deployed/prod | cut -f1)" "$POLICY"
  expect_exit "move: verify skips" 0 "$GLASSOPS" verify --dir "$repo" --ci local --target prod

  # The next deploy changes app code and the config, and is judged by the policy at the moved tag.
  (
    cd "$repo"
    echo two > app/a.txt
    write_config "  prior_policy: true
  blackouts:
    - from: \"2099-01-01\"
      to: \"2099-01-02\"
      tiers: [prod]
"
    git add -A
    git commit -q -m metadata
  )
  expect_exit "move: plan of the metadata change" 0 "$GLASSOPS" plan --dir "$repo" --ci local --target prod
  expect_exit "move: gate of the metadata change" 0 "$GLASSOPS" gate --dir "$repo" --ci local --target prod
  expect_equal "move: gate.prior_policy_commit" "$(fact "$repo/.glassops/results/gate.json" gate.prior_policy_commit)" "\"$POLICY\""
  expect_equal "move: second PERMIT kind" "$(json_field "$repo/.glassops/permit.json" kind)" undefined
  # With the tag put back, the old rule judges it and denies.
  git -C "$repo" tag -f glassops/deployed/prod "$FIRST" > /dev/null
  expect_exit "move: gate under the old rule" 1 "$GLASSOPS" gate --dir "$repo" --ci local --target prod
  expect_equal "move: prior.coverage_min check" "$(check_outcome "$repo/.glassops/permit.json" prior.coverage_min)" fail
}
run_move_case

if [ "$failures" -ne 0 ]; then
  echo "prior policy e2e: $failures failed" >&2
  exit 1
fi
echo "prior policy e2e: all passed"
