// Fails the image build when the installed Salesforce CLI does not hold the dependencies its
// npm-shrinkwrap.json pins. npm 12 ignores that file on a global install and resolves every
// range afresh, so an image built with it held a newer @salesforce/core than the pinned sf was
// released with. That core makes JWT logins DPoP bound, and exec steps that called sf api
// request rest after one could fail (v1.6.1 to v1.7.0). This check keeps the image equal to
// the sf release it names.
//
// It also checks the sf plugins the images install. Those resolve their own dependencies at
// build time under SF_DATA_DIR, so the images commit the tree each install produced under
// docker/sf-plugins/ and pass that file here as the lockfile to compare against.
//
//   node check-sf-lockfile.js <package root> [lockfile path]
//
// The lockfile defaults to <package root>/npm-shrinkwrap.json.
"use strict";

const fs = require("fs");
const path = require("path");

const root = process.argv[2];
if (!root) {
  console.error("usage: node check-sf-lockfile.js <package root> [lockfile path]");
  process.exit(2);
}

const lockPath = process.argv[3] || path.join(root, "npm-shrinkwrap.json");
let lock;
try {
  lock = JSON.parse(fs.readFileSync(lockPath, "utf8"));
} catch (e) {
  console.error(`check-sf-lockfile: cannot read ${lockPath}: ${e.message}`);
  process.exit(2);
}

const problems = [];
let checked = 0;
for (const [key, entry] of Object.entries(lock.packages || {})) {
  // "" is sf itself. Dev dependencies and entries the lockfile marks extraneous are never
  // installed, and a link has no version.
  if (!key || entry.dev || entry.extraneous || entry.link) continue;
  let installed;
  try {
    installed = JSON.parse(fs.readFileSync(path.join(root, key, "package.json"), "utf8")).version;
  } catch {
    // An optional dependency for another platform is left out on purpose.
    if (!entry.optional && !entry.devOptional && !entry.peer) {
      problems.push(`${key}: not installed, the lockfile pins ${entry.version}`);
    }
    continue;
  }
  checked++;
  if (installed !== entry.version) {
    problems.push(`${key}: ${installed} installed, the lockfile pins ${entry.version}`);
  }
}

if (checked === 0) {
  console.error("check-sf-lockfile: the lockfile lists no installed package, so nothing was checked");
  process.exit(1);
}
if (problems.length > 0) {
  console.error(`check-sf-lockfile: ${problems.length} of the installed dependencies differ from the lockfile:`);
  for (const p of problems.slice(0, 40)) console.error(`  ${p}`);
  if (problems.length > 40) console.error(`  and ${problems.length - 40} more`);
  process.exit(1);
}
console.log(`check-sf-lockfile: all ${checked} installed dependencies match ${path.basename(lockPath)}`);
