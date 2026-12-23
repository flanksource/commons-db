import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const optional = ["recordstore/parquet", "recordstore/duckdb"];

export function selection(files) {
  const changed = dir => files.some(file => file.startsWith(dir + "/"));
  const formats = optional.filter(changed);
  const valkey = changed("lease/redis");
  const ignore = dirs => dirs.map(dir => "--ignore ./" + dir).join(" ");
  return {
    formats,
    modules: [".", "recordstore", "tracing", "cmd/query", "git/comments", ...formats].join(" "),
    valkey,
    testSparse: ["/*", ...optional.map(dir => "!/" + dir + "/")],
    testIgnore: valkey ? "" : ignore(["lease/redis"]),
    lintIgnore: ignore([...optional, "lease/redis"].filter(dir => !changed(dir))),
  };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const git = (...args) => execFileSync("git", args, { encoding: "utf8" });
  let base = process.argv[2];
  if (base === "release") {
    // Root release tags include the alignment commit and sit off main.
    base = git("tag", "--sort=-version:refname", "--list", "v*")
      .split("\n").find(tag => /^v\d+\.\d+\.\d+$/.test(tag));
    if (!base) throw new Error("No previous root release tag");
  }
  if (!base) throw new Error("Missing comparison base");
  const files = /^0+$/.test(base)
    ? git("ls-files", "-z")
    : git("diff", "--name-only", "--no-renames", "-z", base, "HEAD", "--",
        ...optional, "lease/redis");
  const result = selection(files.split("\0"));
  for (const [name, value] of Object.entries(result)) {
    console.log(name + "=" + (Array.isArray(value) ? JSON.stringify(value) : value));
  }
}
