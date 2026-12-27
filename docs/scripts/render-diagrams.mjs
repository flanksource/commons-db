// Renders every diagram template in diagrams/ whose first line is `// @live`
// to public/diagrams/<name>.html with `facet html`. Shared helpers (night.tsx,
// kit.tsx, ...) carry no marker and are skipped. Pass file names to render a
// subset, and --force to re-render templates whose inputs have not changed.
//
// A template is re-rendered only when its source, a local helper it imports
// (transitively), or the facet CLI version changed since its HTML was written.
// The digests live in public/diagrams/.render-cache.json beside the output.
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { basename, dirname, join, resolve } from 'node:path';

const dir = 'diagrams';
const out = 'public/diagrams';
const cachePath = join(out, '.render-cache.json');
const args = process.argv.slice(2);
const force = args.includes('--force');
const requested = args.filter((arg) => arg !== '--force').map((name) => basename(name, '.tsx'));

const templates = readdirSync(dir)
  .filter((file) => file.endsWith('.tsx'))
  .filter((file) => readFileSync(join(dir, file), 'utf8').startsWith('// @live'))
  .filter((file) => requested.length === 0 || requested.includes(basename(file, '.tsx')))
  .map((file) => join(dir, file));

const unknown = requested.filter((name) => !templates.some((file) => basename(file, '.tsx') === name));
if (unknown.length > 0) throw new Error(`no // @live diagram named ${unknown.join(', ')} in ${dir}/`);
if (templates.length === 0) throw new Error(`no // @live diagrams in ${dir}/`);

const facetVersion = JSON.parse(readFileSync('node_modules/@flanksource/facet-cli/package.json', 'utf8')).version;

// localImports follows relative imports so a change to a shared helper
// invalidates every template that uses it.
function localImports(file, seen = new Set()) {
  if (seen.has(file)) return seen;
  seen.add(file);
  for (const [, spec] of readFileSync(file, 'utf8').matchAll(/from\s+['"](\.{1,2}\/[^'"]+)['"]/g)) {
    const base = resolve(dirname(file), spec);
    const target = ['', '.tsx', '.ts'].map((ext) => base + ext).find((path) => existsSync(path) && path.match(/\.tsx?$/));
    if (!target) throw new Error(`${file} imports ${spec}, which is not a .ts or .tsx file`);
    localImports(target, seen);
  }
  return seen;
}

function digest(template) {
  const hash = createHash('sha256').update(facetVersion);
  for (const file of [...localImports(resolve(template))].sort()) hash.update(file).update(readFileSync(file));
  return hash.digest('hex');
}

const cache = existsSync(cachePath) ? JSON.parse(readFileSync(cachePath, 'utf8')) : {};
const digests = Object.fromEntries(templates.map((file) => [basename(file, '.tsx'), digest(file)]));
const stale = templates.filter((file) => {
  const name = basename(file, '.tsx');
  return force || cache[name] !== digests[name] || !existsSync(join(out, `${name}.html`));
});

if (stale.length === 0) {
  console.log(`diagrams: ${templates.length} up to date`);
} else {
  console.log(`diagrams: rendering ${stale.length} of ${templates.length}`);
  execFileSync('facet', ['html', ...stale, '--live', '--inline', '-o', out], { stdio: 'inherit' });
  for (const file of stale) cache[basename(file, '.tsx')] = digests[basename(file, '.tsx')];
  writeFileSync(cachePath, JSON.stringify(cache, null, 2) + '\n');
}
