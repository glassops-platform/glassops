#!/bin/sh
# Prepares a scratch org for read-branch-e2e.sh: deploys testdata/e2e/read-org, adds one record
# and creates the read-only user. Runs inside the glassops image (entrypoint sh).
#
#   sh read-org-setup.sh PROJECT OUTDIR
#
# Needs SF_EPHEMERAL_AUTH_URL, the scratch org admin's sfdx auth URL. Writes OUTDIR/reader-auth-url
# (mode 0600) and OUTDIR/reader-username. It prints nothing secret.
set -eu
umask 077

PROJECT=${1:?usage: read-org-setup.sh PROJECT OUTDIR}
OUTDIR=${2:?usage: read-org-setup.sh PROJECT OUTDIR}
: "${SF_EPHEMERAL_AUTH_URL:?SF_EPHEMERAL_AUTH_URL is not set}"

HOME=$(mktemp -d)
export HOME
cleanup() {
  rc=$?
  if [ -n "${OUT_OWNER:-}" ]; then
    chown -R "$OUT_OWNER" "$OUTDIR" 2>/dev/null || true
  fi
  rm -rf "$HOME"
  exit "$rc"
}
trap cleanup EXIT INT TERM
mkdir -p "$OUTDIR"
cp -R "$PROJECT/." "$HOME/project"
cd "$HOME/project"

# run WHAT ARGS... runs sf with --json. A failure prints the error name and the message with
# anything that looks like a username, an Id or a URL masked.
run() {
  what=$1
  shift
  if ! sf "$@" --json > "$HOME/out.json" 2> "$HOME/err.txt"; then
    echo "read-org-setup: $what failed" >&2
    node -e '
const fs = require("fs");
for (const f of process.argv.slice(1)) {
  try {
    const j = JSON.parse(fs.readFileSync(f, "utf8"));
    const mask = s => String(s || "").replace(/[^\s"]+@[^\s"]+/g, "<user>").replace(/\b00[A-Za-z0-9]{13,16}\b/g, "<id>").replace(/https?:\S+/g, "<url>").slice(0, 600);
    console.error("  " + (j.name || j.code || "unknown") + ": " + mask(j.message));
    const failures = j.result && j.result.details && j.result.details.componentFailures;
    for (const c of [].concat(failures || [])) console.error("  " + c.fullName + ": " + mask(c.problem));
    break;
  } catch (e) {}
}' "$HOME/out.json" "$HOME/err.txt"
    exit 1
  fi
}

printf '%s\n' "$SF_EPHEMERAL_AUTH_URL" > "$HOME/admin-url"
run "the admin login" org login sfdx-url --sfdx-url-file "$HOME/admin-url" --alias admin
run "the deploy" project deploy start --target-org admin --source-dir force-app --ignore-conflicts
run "the record" data create record --target-org admin --sobject E2E_Note__c --values "Name='first note'"

READER="e2e-reader-$(node -e 'process.stdout.write(require("crypto").randomBytes(6).toString("hex"))')@example.invalid"
run "the reader user" org create user --target-org admin --definition-file user.json --set-alias reader "Username=$READER"
run "the reader's license" org assign permsetlicense --target-org admin --on-behalf-of "$READER" --name SalesforceAPIIntegrationPsl
run "the reader's permission set" org assign permset --target-org admin --on-behalf-of "$READER" --name E2E_Reader

run "the reader's login" org auth show-sfdx-auth-url --target-org "$READER" --no-prompt
node -e '
const fs = require("fs");
const url = String((JSON.parse(fs.readFileSync(process.argv[1], "utf8")).result || {}).sfdxAuthUrl || "");
if (!/^force:\/\/[^\s]+@[^\s]+$/.test(url)) { console.error("read-org-setup: sf gave no auth URL for the reader"); process.exit(1); }
fs.writeFileSync(process.argv[2], url + "\n", { mode: 0o600 });
' "$HOME/out.json" "$OUTDIR/reader-auth-url"
printf '%s\n' "$READER" > "$OUTDIR/reader-username"
echo "read-org-setup: the org has the test project, a record and a read-only user"
