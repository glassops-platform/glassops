#!/bin/sh
# Logs in to the Dev Hub by JWT with the image's own sf, then calls the API the two ways an
# exec step's command does: sf data query, which goes through jsforce, and sf api request rest,
# which sends the access token itself. Runs inside the image (entrypoint sh). Needs SF_JWT_KEY
# (PEM text), SF_CLIENT_ID and SF_USERNAME. It only reads, and it does not revoke the token,
# because a JWT login can share its session with other logins of the same user.
#
# Images v1.6.1 to v1.7.0 held a newer @salesforce/core than their pinned sf, and with it a JWT
# login came out DPoP bound. An exec step that called sf api request rest after such a login
# could fail with "Session expired or invalid", and the revoke of the step's bare token answered
# HTTP 400. This script fails when the login is DPoP bound or when a call fails.
#
# It prints the versions, the login's token type and the outcome of each call, never the key,
# the token or the username.
set -eu
: "${SF_JWT_KEY:?SF_JWT_KEY is not set}"
: "${SF_CLIENT_ID:?SF_CLIENT_ID is not set}"
: "${SF_USERNAME:?SF_USERNAME is not set}"
umask 077

HOME=$(mktemp -d)
export HOME
trap 'rm -rf "$HOME"' EXIT INT TERM

CORE=$(npm root -g)/@salesforce/cli/node_modules/@salesforce/core/package.json
echo "sf-jwt-api: node $(node --version), $(sf --version 2>/dev/null | head -1), @salesforce/core $(node -p "require('$CORE').version")"

printf '%s\n' "$SF_JWT_KEY" > "$HOME/jwt.key"
if ! sf org login jwt --username "$SF_USERNAME" --client-id "$SF_CLIENT_ID" \
  --jwt-key-file "$HOME/jwt.key" --instance-url https://login.salesforce.com \
  --alias hub --json > "$HOME/login.json" 2> "$HOME/login.err"; then
  echo "sf-jwt-api: the JWT login failed" >&2
  exit 1
fi

# The auth file keeps tokenType readable. A core that knows DPoP writes DPoP or Bearer, an older
# one writes nothing, which means Bearer.
TYPE=$(node -e '
const fs = require("fs"), path = require("path");
const dir = path.join(process.env.HOME, ".sfdx");
let t = "";
for (const f of fs.readdirSync(dir)) {
  if (!f.endsWith(".json") || f === "alias.json" || f === "key.json") continue;
  try { const j = JSON.parse(fs.readFileSync(path.join(dir, f), "utf8")); if (j.tokenType) t = j.tokenType; } catch {}
}
process.stdout.write(t || "not set (Bearer)");
')
echo "sf-jwt-api: token type $TYPE"

# Reads sf output on stdin. Prints one line and exits 0 when the call worked.
check() {
  # The ${} below is JavaScript, not shell.
  # shellcheck disable=SC2016
  node -e '
let s = "";
process.stdin.on("data", (d) => (s += d)).on("end", () => {
  const what = process.argv[1];
  const brace = s.indexOf("{"), bracket = s.indexOf("[");
  const start = bracket >= 0 && (brace < 0 || bracket < brace) ? bracket : brace;
  let j;
  try { j = JSON.parse(s.slice(start)); } catch { console.log(`fail ${what}: no JSON in the output`); process.exit(1); }
  const o = Array.isArray(j) ? j[0] : j;
  if (o && o.errorCode) { console.log(`fail ${what}: ${o.errorCode}: ${o.message}`); process.exit(1); }
  if (o && "status" in o && "result" in o) {
    if (o.status !== 0) { console.log(`fail ${what}: sf status ${o.status}: ${o.name || ""}`); process.exit(1); }
    console.log(`pass ${what}`);
    return;
  }
  if (o && o.DailyApiRequests) { console.log(`pass ${what}`); return; }
  if (o && o.hasErrors === false && Array.isArray(o.results) && o.results.every((r) => r.statusCode === 200)) {
    console.log(`pass ${what}`);
    return;
  }
  console.log(`fail ${what}: an answer that is neither the limits nor a batch without errors`);
  process.exit(1);
});
' "$1"
}

failed=0
sf data query --query "SELECT Id FROM Organization" --target-org hub --json 2> /dev/null | check "sf data query" || failed=1
sf api request rest /services/data/v62.0/limits --target-org hub 2> /dev/null | check "sf api request rest GET" || failed=1
# A POST that only reads: a composite batch with one GET in it.
sf api request rest /services/data/v62.0/composite/batch --method POST \
  --body '{"batchRequests":[{"method":"GET","url":"v62.0/limits"}]}' --target-org hub 2> /dev/null \
  | check "sf api request rest POST" || failed=1

# An exec step hands its session to a command that may send the bare access token, as
# sf api request rest does, and GlassOps revokes the bare token after the step. Both need a
# Bearer login, so the image's sf must not make a JWT login DPoP bound.
if [ "$TYPE" = "DPoP" ]; then
  echo "fail token type: the JWT login is DPoP bound, and exec steps need a Bearer login"
  failed=1
else
  echo "pass token type"
fi
exit "$failed"
