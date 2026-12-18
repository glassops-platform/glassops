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
// Some sf releases ship no npm-shrinkwrap.json. They carry their dependency tree inside the
// package instead (bundleDependencies), so npm installs that tree as it is. For those, the
// installed tree is compared with the tree in the unpacked package, and every dependency must
// be inside the package, so npm resolved nothing at install time.
//
//   node check-sf-lockfile.js <package root> [lockfile path]
//   node check-sf-lockfile.js <package root> --bundled <unpacked package dir>
//   node check-sf-lockfile.js --integrity <tarball> <sha512-... integrity>
//
// The lockfile defaults to <package root>/npm-shrinkwrap.json. --integrity checks a downloaded
// package against the integrity value the Dockerfile pins, before anything installs it.
"use strict";

const crypto = require("crypto");
const fs = require("fs");
const path = require("path");

const usage =
  "usage: node check-sf-lockfile.js <package root> [lockfile path | --bundled <unpacked package dir>]\n" +
  "       node check-sf-lockfile.js --integrity <tarball> <sha512-... integrity>";

if (process.argv[2] === "--integrity") {
  const [file, want] = process.argv.slice(3);
  if (!file || !want) {
    console.error(usage);
    process.exit(2);
  }
  let got;
  try {
    got = "sha512-" + crypto.createHash("sha512").update(fs.readFileSync(file)).digest("base64");
  } catch (e) {
    console.error(`check-sf-lockfile: cannot read ${file}: ${e.message}`);
    process.exit(2);
  }
  if (got !== want) {
    console.error(`check-sf-lockfile: ${path.basename(file)} has integrity ${got}, the Dockerfile pins ${want}`);
    process.exit(1);
  }
  console.log(`check-sf-lockfile: ${path.basename(file)} matches the pinned integrity`);
  process.exit(0);
}

const root = process.argv[2];
if (!root) {
  console.error(usage);
  process.exit(2);
}

if (process.argv[3] === "--bundled") {
  const ref = process.argv[4];
  if (!ref) {
    console.error(usage);
    process.exit(2);
  }
  process.exit(checkBundled(root, ref));
}

function readJSON(file) {
  return JSON.parse(fs.readFileSync(file, "utf8"));
}

// tree lists every package under dir/node_modules, nested ones included, as a map of its path
// relative to dir to its version. A symbolic link is recorded as "link".
function tree(dir) {
  const out = new Map();
  const walk = (nm, rel) => {
    let entries;
    try {
      entries = fs.readdirSync(nm, { withFileTypes: true });
    } catch {
      return;
    }
    for (const e of entries) {
      if (e.name.startsWith(".")) continue;
      if (e.name.startsWith("@") && e.isDirectory()) {
        for (const s of fs.readdirSync(path.join(nm, e.name), { withFileTypes: true })) {
          visit(path.join(nm, e.name, s.name), `${rel}node_modules/${e.name}/${s.name}`, s);
        }
      } else {
        visit(path.join(nm, e.name), `${rel}node_modules/${e.name}`, e);
      }
    }
  };
  const visit = (pkgDir, rel, dirent) => {
    if (dirent.isSymbolicLink()) {
      out.set(rel, "link");
      return;
    }
    if (!dirent.isDirectory()) return;
    try {
      out.set(rel, readJSON(path.join(pkgDir, "package.json")).version);
    } catch {
      out.set(rel, "no package.json");
    }
    walk(path.join(pkgDir, "node_modules"), `${rel}/`);
  };
  walk(path.join(dir, "node_modules"), "");
  return out;
}

function checkBundled(root, ref) {
  let pkg, refPkg;
  try {
    pkg = readJSON(path.join(root, "package.json"));
    refPkg = readJSON(path.join(ref, "package.json"));
  } catch (e) {
    console.error(`check-sf-lockfile: ${e.message}`);
    return 2;
  }
  const problems = [];
  if (pkg.name !== refPkg.name || pkg.version !== refPkg.version) {
    problems.push(`installed ${pkg.name}@${pkg.version}, the package is ${refPkg.name}@${refPkg.version}`);
  }
  const bundled = new Set(pkg.bundleDependencies || pkg.bundledDependencies || []);
  if (bundled.size === 0) {
    console.error(`check-sf-lockfile: ${pkg.name}@${pkg.version} has neither npm-shrinkwrap.json nor bundled dependencies, so nothing pins its tree`);
    return 1;
  }
  const want = tree(ref);
  const got = tree(root);
  // A dependency outside bundleDependencies is still pinned when the package carries it.
  for (const name of Object.keys(pkg.dependencies || {})) {
    if (!bundled.has(name) && !want.has(`node_modules/${name}`)) {
      problems.push(`${name}: not inside the package, so npm resolved it at install time`);
    }
  }
  for (const [rel, v] of want) {
    if (!got.has(rel)) problems.push(`${rel}: in the package (${v}), not installed`);
    else if (got.get(rel) !== v) problems.push(`${rel}: ${got.get(rel)} installed, the package holds ${v}`);
  }
  for (const [rel, v] of got) {
    if (!want.has(rel)) problems.push(`${rel}: ${v} installed, not in the package`);
  }
  if (want.size === 0) {
    console.error("check-sf-lockfile: the package holds no node_modules, so nothing was checked");
    return 1;
  }
  if (problems.length > 0) {
    console.error(`check-sf-lockfile: ${problems.length} differences between the installed tree and the package:`);
    for (const p of problems.slice(0, 40)) console.error(`  ${p}`);
    if (problems.length > 40) console.error(`  and ${problems.length - 40} more`);
    return 1;
  }
  console.log(`check-sf-lockfile: all ${want.size} installed packages match the bundled tree of ${pkg.name}@${pkg.version}`);
  return 0;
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
