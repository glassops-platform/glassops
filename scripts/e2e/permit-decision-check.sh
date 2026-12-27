#!/bin/sh
# Checks that a deploy PERMIT names the decision behind a coverage rule that really ran. Runs on
# the runner, needs node.
#
#   sh permit-decision-check.sh PERMIT REFERENCE
#
# Exits 0 only when the PERMIT is a deploy PERMIT that allows, its coverage_min check passed and
# carries REFERENCE, and a check with no configured reference carries none. A skipped
# coverage_min measured no Apex class, so it does not count. It lists every problem.
set -eu

PERMIT=${1:?usage: permit-decision-check.sh PERMIT REFERENCE}
REFERENCE=${2:?usage: permit-decision-check.sh PERMIT REFERENCE}

node -e '
const [file, ref] = process.argv.slice(1);
let p;
try { p = JSON.parse(require("fs").readFileSync(file, "utf8")); }
catch (e) { console.error("the PERMIT is missing or unreadable: " + e.message); process.exit(1); }
const problems = [];
const checks = p.checks || [];

// A deploy PERMIT has no kind. The operations, read and policy kinds name theirs.
if (p.kind) problems.push("kind is " + p.kind + ", expected a deploy PERMIT");
if (p.allow !== true) problems.push("allow is " + p.allow);

const cov = checks.filter(c => c.rule === "coverage_min");
if (cov.length !== 1 || cov[0].outcome !== "pass" || cov[0].decision !== ref) {
  problems.push("expected one coverage_min check that passed with decision " + ref + ", got " + JSON.stringify(cov));
}
const plan = checks.find(c => c.rule === "plan_not_empty");
if (!plan || "decision" in plan) problems.push("expected plan_not_empty with no decision, got " + JSON.stringify(plan || null));

if (problems.length) {
  console.error("unexpected PERMIT:\n  - " + problems.join("\n  - "));
  process.exit(1);
}
console.log("deploy PERMIT " + p.id + " names " + ref + " on coverage_min: " + cov[0].detail);
' "$PERMIT" "$REFERENCE"
