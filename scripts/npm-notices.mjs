// Prints the licence texts of every package the LiveKit browser client
// bundles (the production dependency tree in node_modules), for the
// image's third-party notices. A package without a licence file needs its
// texts in licenses/npm/<name>/, or the build fails, so a new dependency
// can't slip in unnoticed. Run from the folder with node_modules.
import { execFileSync } from "node:child_process";
import { readdirSync, readFileSync, existsSync } from "node:fs";
import { join } from "node:path";

const overrides = process.argv[2] || "licenses/npm";
const isLicence = (f) => /^(licen[cs]e|notice|copying)/i.test(f);
const dirs = execFileSync("npm", ["ls", "--omit=dev", "--all", "--parseable"], { encoding: "utf8" })
  .trim().split("\n").slice(1); // the first line is the root project
const seen = new Set();
const out = [];
let missing = 0;
for (const dir of dirs) {
  const pkg = JSON.parse(readFileSync(join(dir, "package.json"), "utf8"));
  const id = `${pkg.name}@${pkg.version}`;
  if (seen.has(id)) continue;
  seen.add(id);
  const licence = pkg.license || JSON.stringify(pkg.licenses || "unknown");
  let files = readdirSync(dir).filter(isLicence).map((f) => join(dir, f));
  const extra = join(overrides, pkg.name);
  if (files.length === 0 && existsSync(extra)) {
    files = readdirSync(extra).filter(isLicence).map((f) => join(extra, f));
  }
  if (files.length === 0) {
    console.error(`no licence text for ${id} (${licence}): add it to ${extra}/`);
    missing++;
    continue;
  }
  out.push("=".repeat(78), `${id} (${licence})`, "=".repeat(78));
  for (const f of files.sort()) out.push(readFileSync(f, "utf8").trimEnd(), "");
}
if (missing) process.exit(1);
process.stdout.write(out.join("\n") + "\n");
