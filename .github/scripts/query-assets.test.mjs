import assert from 'node:assert/strict';
import { execFile, execFileSync } from 'node:child_process';
import { once } from 'node:events';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { assetKey, bundlePin } from './query-assets.mjs';

const www = 'cmd/query/www/';
const inputs = {
  [`${www}src/App.tsx`]: 'export default App',
  [`${www}pnpm-lock.yaml`]: 'lockfileVersion: 9.0',
  [`${www}embed.go`]: 'package www',
  [`${www}dist/index.html`]: '<title>Query</title>',
  'cmd/query/main.go': 'package main',
};
const toolchain = 'node v22.18.0';
const keyOf = (files, node = toolchain) => assetKey(Object.keys(files), (path) => files[path], node);

test('a release asset key changes only for frontend files and the toolchain', () => {
  const key = keyOf(inputs);
  assert.equal(keyOf({ ...inputs, 'cmd/query/main.go': 'package main\nfunc main() {}' }), key);
  assert.equal(keyOf({ ...inputs, [`${www}dist/index.html`]: 'new generated output' }), key);
  assert.equal(keyOf({ ...inputs, [`${www}embed.go`]: 'package www\n// changed handler' }), key);
  assert.notEqual(keyOf({ ...inputs, [`${www}src/App.tsx`]: 'export default NewApp' }), key);
  assert.notEqual(keyOf({ ...inputs, [`${www}pnpm-lock.yaml`]: 'changed dependency pin' }), key);
  assert.notEqual(keyOf({ ...inputs, [`${www}.env.production`]: 'VITE_PUBLIC_MODE=staging' }), key);
  assert.notEqual(keyOf(inputs, 'node v22.19.0'), key);
  assert.equal(keyOf(Object.fromEntries(Object.entries(inputs).reverse())), key);
});

test('a release pin requires the content-keyed version and a SHA-512 integrity', () => {
  const version = `0.0.0-assets.h${keyOf(inputs)}`;
  const integrity = `sha512-${Buffer.alloc(64, 0x12).toString('base64')}`;
  assert.deepEqual(bundlePin({ version, integrity }), { version, integrity });
  assert.throws(() => bundlePin({ version: 'latest', integrity }), /asset version/);
  assert.throws(() => bundlePin({ version, integrity: 'sha1-invalid' }), /integrity/);
});

test('a published asset version stages a release without running the frontend build', async (t) => {
  const scratch = fileURLToPath(new URL('../../.tmp/', import.meta.url));
  mkdirSync(scratch, { recursive: true });
  const checkout = mkdtempSync(join(scratch, 'query-assets-test-'));
  t.after(() => rmSync(checkout, { recursive: true, force: true }));
  const scripts = join(checkout, '.github/scripts');
  const webDir = join(checkout, www);
  mkdirSync(scripts, { recursive: true });
  mkdirSync(webDir, { recursive: true });
  for (const file of ['query-assets.mjs', 'query-assets-embed.go.tmpl']) {
    copyFileSync(new URL(file, import.meta.url), join(scripts, file));
  }
  const { packageManager } = JSON.parse(readFileSync(new URL(`../../${www}package.json`, import.meta.url), 'utf8'));
  writeFileSync(join(webDir, 'package.json'), JSON.stringify({ name: 'query-asset-test', packageManager }));
  execFileSync('git', ['init', '--quiet', checkout]);

  const script = join(scripts, 'query-assets.mjs');
  const env = {
    ...process.env,
    NPM_CONFIG_USERCONFIG: join(checkout, '.npmrc'),
    NPM_CONFIG_CACHE: join(checkout, 'npm-cache'),
    pnpm_config_store_dir: join(checkout, 'pnpm-store'),
    QUERY_ASSETS_CACHE: join(checkout, 'installed'),
    NODE_AUTH_TOKEN: 'local-registry-token',
  };
  const packedDir = join(checkout, 'package');
  const name = '@flanksource/commons-db-query-assets';
  const { stdout } = await promisify(execFile)(process.execPath, [script, 'key'], { env });
  const version = stdout.trim();
  const index = '<base href="/" /><title>Published query bundle</title>';
  mkdirSync(join(packedDir, 'dist'), { recursive: true });
  writeFileSync(join(packedDir, 'dist/index.html'), index);
  writeFileSync(join(packedDir, 'package.json'), JSON.stringify({ name, version, files: ['dist'] }));
  const [packed] = JSON.parse(execFileSync('npm', ['pack', '--json', '--ignore-scripts'], { cwd: packedDir, env, encoding: 'utf8' }));
  const archive = readFileSync(join(packedDir, packed.filename));
  const server = createServer((req, res) => {
    if (req.headers.authorization !== `Bearer ${env.NODE_AUTH_TOKEN}`) {
      res.writeHead(401, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ error: 'missing fixture registry credentials' }));
      return;
    }
    if (req.url === '/query-assets.tgz') {
      res.end(archive);
      return;
    }
    const tarball = `http://127.0.0.1:${server.address().port}/query-assets.tgz`;
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify({ name, 'dist-tags': { latest: version }, versions: {
      [version]: { name, version, dist: { tarball, integrity: packed.integrity, shasum: packed.shasum } },
    } }));
  });
  server.listen(0, '127.0.0.1');
  t.after(() => server.close());
  await once(server, 'listening');
  env.QUERY_ASSETS_REGISTRY = `http://127.0.0.1:${server.address().port}`;
  const release = await promisify(execFile)(process.execPath, [script, 'release'], { env });

  assert.match(release.stderr, /Reusing published query assets/);
  assert.equal(readFileSync(join(webDir, 'dist/index.html'), 'utf8'), index);
  assert.deepEqual(JSON.parse(readFileSync(join(webDir, 'assets-release.json'), 'utf8')), { version, integrity: packed.integrity });
  assert.match(readFileSync(join(webDir, 'embed_release.go'), 'utf8'), /\/\/go:embed dist/);
});
