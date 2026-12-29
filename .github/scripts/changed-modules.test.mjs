import assert from "node:assert/strict";
import test from "node:test";
import { selection } from "./changed-modules.mjs";

test("only matching directories select optional jobs and tags", () => {
  const core = ". plugin recordstore tracing cmd/query git/comments";
  for (const [files, formats, valkey] of [
    [["recordstore/parquetfile/test.go", "lease/redis.md"], [], false],
    [["lease/redis/redis.go"], [], true],
    [["recordstore/duckdb/parquet/test.go"], ["recordstore/duckdb"], false],
    [["recordstore/parquet/go.mod"], ["recordstore/parquet"], false],
    [["curl/client.go"], ["curl", "cmd/fcurl"], false],
    [["cmd/fcurl/main.go"], ["curl", "cmd/fcurl"], false],
    [["cmd/fcurl/www/assets/dist/index.html"], [], false],
    [["recordstore/duckdb/go.sum", "recordstore/parquet/a.go", "lease/redis/internal/a.go"],
      ["recordstore/parquet", "recordstore/duckdb"], true],
  ]) {
    const result = selection(files);
    assert.deepEqual(result.formats, formats);
    assert.equal(result.modules, [core, ...formats].join(" "));
    assert.equal(result.valkey, valkey);
    assert.equal(result.testIgnore.includes("./lease/redis"), !valkey);
    for (const dir of ["recordstore/parquet", "recordstore/duckdb", "curl", "cmd/fcurl"]) {
      assert.ok(result.testSparse.includes("!/" + dir + "/"));
      assert.equal(result.lintIgnore.includes(dir), !formats.includes(dir));
    }
  }
});
