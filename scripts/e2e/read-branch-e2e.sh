#!/bin/sh
# The end-to-end run of a read PERMIT for the default branch, against a real org. Runs inside the
# glassops image (entrypoint sh), after read-org-setup.sh.
#
#   sh read-branch-e2e.sh TESTDATA
#
# TESTDATA is testdata/e2e. Needs SF_EPHEMERAL_ORG_ID, SF_EPHEMERAL_AUTH_URL (the inspector),
# SF_READER_AUTH_URL, E2E_READER (the reader's username), E2E_IDENTITY (the certificate identity
# this workflow gets) and the GitHub Actions variables, the two OIDC ones included.
#
# In a run on main that a push, a schedule or workflow_dispatch started, the read must work, and
# then be refused in another run and after the reader gains a write permission. In any other run,
# such as a pull request's, the PERMIT must deny on read_event while the login's proof still
# passes. Each signing writes one public Rekor entry, with the hash of the PERMIT and the
# certificate, which names the repository, workflow and commit.
set -eu

TESTDATA=${1:?usage: read-branch-e2e.sh TESTDATA}
: "${SF_EPHEMERAL_ORG_ID:?}" "${SF_EPHEMERAL_AUTH_URL:?}" "${SF_READER_AUTH_URL:?}" "${E2E_READER:?}"
: "${E2E_IDENTITY:?}" "${GITHUB_EVENT_NAME:?}" "${GITHUB_REF:?}" "${GITHUB_RUN_ID:?}" "${GITHUB_REPOSITORY:?}"

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT INT TERM
REPO=$WORK/repo
mkdir -p "$REPO"
cp "$TESTDATA/read.mjs" "$REPO/"
sed "s#E2E_IDENTITY#$E2E_IDENTITY#" "$TESTDATA/glassops-read.yaml" > "$REPO/glassops.yaml"
printf '.glassops/\n' > "$REPO/.gitignore"
cd "$REPO"
git init -q -b main
git -c user.name=e2e -c user.email=e2e@example.invalid add -A
git -c user.name=e2e -c user.email=e2e@example.invalid -c commit.gpgsign=false commit -q -m "read e2e"
# The commit is this test repository's, not the workflow's.
GITHUB_SHA=$(git rev-parse HEAD)
export GITHUB_SHA
# The request file is data. It is not committed.
printf '["/services/apexrest/e2e/export"]' > reads.json

failures=0
# step WANT WHAT ARGS... runs glassops and checks its exit code. The output stays in out.txt.
step() {
  want=$1
  what=$2
  shift 2
  set +e
  glassops "$@" > "$WORK/out.txt" 2>&1
  got=$?
  set -e
  if [ "$got" = "$want" ]; then
    echo "ok: $what (exit $got)"
  else
    echo "FAIL: $what: exit $got, want $want" >&2
    sed 's/^/    /' "$WORK/out.txt" >&2
    failures=$((failures + 1))
  fi
}
# holds WHAT FILE EXPRESSION checks a JSON file, named j. check(name) is the outcome of a check of
# a PERMIT or a result.
holds() {
  if node -e '
const [file, expr] = process.argv.slice(1);
const j = JSON.parse(require("fs").readFileSync(file, "utf8"));
const check = n => ((j.checks || []).find(c => (c.rule || c.name) === n) || {});
const out = n => check(n).outcome || check(n).status || "absent";
if (!new Function("j", "out", "return " + expr)(j, out)) {
  console.error((j.checks || []).map(c => "    " + (c.rule || c.name) + " " + (c.outcome || c.status) + " " + (c.detail || "")).join("\n"));
  process.exit(1);
}' "$2" "$3"; then
    echo "ok: $1"
  else
    echo "FAIL: $1" >&2
    failures=$((failures + 1))
  fi
}
finish() {
  if [ "$failures" -ne 0 ]; then
    echo "read e2e: $failures failed" >&2
    exit 1
  fi
  echo "read e2e: all passed"
  exit 0
}

PERMIT=.glassops/permit.json
PROOF='["guard","guard.inspector","read_only.objects","read_only.system","read_only.code","reserve"].every(n => out(n) === "pass")'
gate_read() { step "$1" "$2" gate --read notes --default-branch --param reads=reads.json; }

allowed=false
case "$GITHUB_EVENT_NAME" in
  push | schedule | workflow_dispatch) [ "$GITHUB_REF" = refs/heads/main ] && allowed=true ;;
esac

if [ "$allowed" != true ]; then
  gate_read 1 "gate denies a $GITHUB_EVENT_NAME run on $GITHUB_REF"
  holds "the org proves the login read only, and the run is what is refused" "$PERMIT" \
    "j.allow === false && $PROOF && (out('read_event') === 'fail' || out('default_branch') === 'fail')"
  step 2 "op refuses the denied PERMIT" op notes
  finish
fi

gate_read 0 "gate allows a $GITHUB_EVENT_NAME run on main"
holds "the PERMIT is for this run on main, with the login's proof" "$PERMIT" \
  "j.allow && j.kind === 'read' && !j.pull_request && j.default_branch.name === 'main' && j.default_branch.event === '$GITHUB_EVENT_NAME' && j.run.id === '$GITHUB_RUN_ID' && $PROOF && j.read_only.code.length === 1"
step 0 "permit verify" permit verify --target drill --default-branch

ID=$GITHUB_RUN_ID
GITHUB_RUN_ID=1
step 2 "op refuses the PERMIT in another run" op notes --results-dir "$WORK/other-run"
GITHUB_RUN_ID=$ID

step 0 "op reads the org as the reader" op notes
RESULTS=.glassops/results
holds "the read returned the org's record" "$RESULTS/op.notes.out/results.json" \
  "JSON.stringify(j) === '{\"/services/apexrest/e2e/export\":[\"first note\"]}'"
holds "the statement is for the default branch" "$RESULTS/op.notes.results.json" \
  "j.schema === 'glassops.op-results/v2' && j.default_branch.commit === '$GITHUB_SHA' && j.run.id === '$GITHUB_RUN_ID' && j.files.length === 1"
step 0 "verify-results" evidence verify-results "$RESULTS/op.notes.results.json" --permit "$PERMIT" --default-branch
step 1 "verify-results refuses it for a pull request" evidence verify-results "$RESULTS/op.notes.results.json" --pr 1
GITHUB_RUN_ID=1
step 1 "verify-results refuses it in another run" evidence verify-results "$RESULTS/op.notes.results.json" --default-branch
GITHUB_RUN_ID=$ID
step 0 "evidence pack" evidence pack --run r1
holds "the pack holds the statement" .glassops/evidence/r1/index.json \
  "j.read.default_branch.name === 'main' && j.files.some(f => f.kind === 'read-results')"

# An ordinary operation with the same login. A least-privilege login cannot read the org's own
# record, so gate --ops guards it through its inspector.
step 0 "gate --ops with the read-only login" gate --ops ping --permit "$WORK/ops.json"
holds "both logins passed the guard" "$WORK/ops.json" "j.allow && out('guard') === 'pass' && out('guard.inspector') === 'pass'"
step 0 "op with the read-only login" op ping --permit "$WORK/ops.json" --results-dir "$WORK/ping"

# A new PERMIT, then the reader gains Edit on the object before op runs.
gate_read 0 "gate allows a second read"
HOME=$WORK/home
export HOME
mkdir -p "$HOME"
printf '%s\n' "$SF_EPHEMERAL_AUTH_URL" > "$HOME/admin-url"
chmod 600 "$HOME/admin-url"
sf org login sfdx-url --sfdx-url-file "$HOME/admin-url" --alias admin --json > /dev/null 2>&1
sf org assign permset --target-org admin --on-behalf-of "$E2E_READER" --name E2E_Writer --json > /dev/null 2>&1
step 2 "op refuses a login that gained a write permission" op notes --results-dir "$WORK/writer"
holds "it stopped on the object permissions, before the command" "$WORK/writer/op.notes.json" \
  "out('read_only.objects') === 'error'"
gate_read 1 "gate denies a login that can write"
holds "the deny names the object permissions" "$PERMIT" "!j.allow && out('read_only.objects') === 'fail'"
finish
