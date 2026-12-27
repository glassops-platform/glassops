// The command of the read end-to-end run. It makes the calls listed in the request file as the
// read-only user and writes the answers to the output file, or only counts them for "-".
import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";

const [requestFile, outFile] = process.argv.slice(2);
const results = {};
for (const path of JSON.parse(readFileSync(requestFile, "utf8"))) {
  const out = execFileSync("sf", ["api", "request", "rest", path, "--target-org", "glassops-target"], { encoding: "utf8" });
  results[path] = JSON.parse(out);
}
if (outFile !== "-") writeFileSync(outFile, JSON.stringify(results));
console.log(`${Object.keys(results).length} call(s) answered`);
