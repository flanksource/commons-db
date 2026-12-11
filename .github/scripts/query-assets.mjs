import { execFileSync, spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../../', import.meta.url));
const web = 'cmd/query/www/';
const webDir = join(root, web);
const pinFile = `${web}assets-release.json`;
const packageName = '@flanksource/commons-db-query-assets';
const registry = process.env.QUERY_ASSETS_REGISTRY || 'https://npm.pkg.github.com';
const pnpm = process.env.PNPM || 'pnpm';
const registryArgs = ['--registry', registry, `--${packageName.split('/')[0]}:registry=${registry}`];

function registryEnv(client) {
  const { NODE_AUTH_TOKEN } = process.env;
  if (!NODE_AUTH_TOKEN) return process.env;
  const { host, pathname } = new URL(registry);
  const prefix = `//${host}${pathname.replace(/\/?$/, '/')}`;
  return { ...process.env, [`${client}_config_${prefix}:_authToken`]: NODE_AUTH_TOKEN };
}

export function assetKey(paths, read, toolchain) {
  const files = paths.filter((path) => path.startsWith(web) && !path.startsWith(`${web}dist/`) &&
    !path.endsWith('.go') && path !== pinFile).sort();
  const hash = createHash('sha256').update(JSON.stringify(['query-assets-v1', toolchain, 'production']));
  for (const file of files) {
    hash.update(JSON.stringify([file, createHash('sha256').update(read(file)).digest('hex')]));
  }
  return hash.digest('hex');
}

export function bundlePin({ version, integrity }) {
  if (!/^0\.0\.0-assets\.h[0-9a-f]{64}$/.test(version)) throw new Error(`invalid query asset version: ${version}`);
  if (!/^sha512-[A-Za-z0-9+/]{86}==$/.test(integrity)) throw new Error('invalid query asset integrity');
  return { version, integrity };
}

function output(command, args, cwd = root) {
  return execFileSync(command, args, { cwd, encoding: 'utf8' }).trimEnd();
}

function run(command, args, cwd, env = process.env) {
  execFileSync(command, args, { cwd, env, stdio: ['ignore', 2, 2] });
}

function queryAssetKey(manager, extraPaths = []) {
  const files = output('git', ['ls-files', '-z', '--cached', '--others', '--exclude-standard', '--', web]);
  const toolchain = `${process.version} ${process.platform}/${process.arch} pnpm ${output(manager[0], [...manager.slice(1), '--version'], webDir)}`;
  const paths = [...new Set([...files.split('\0'), ...extraPaths].filter((path) => path && existsSync(join(root, path))))];
  return assetKey(paths, (path) => readFileSync(join(root, path)), toolchain);
}

function releaseVersion() {
  return `0.0.0-assets.h${queryAssetKey([pnpm])}`;
}

function registryPin(version) {
  const result = spawnSync('npm', ['view', `${packageName}@${version}`, 'dist.integrity', '--json', '--prefer-online', ...registryArgs], {
    cwd: root, env: registryEnv('npm'), encoding: 'utf8',
  });
  if (result.error) throw result.error;
  if (result.status === 0 && !result.stdout.trim()) return null;
  const value = JSON.parse(result.stdout || '{}');
  if (result.status === 0) return bundlePin({ version, integrity: value });
  if (value.error?.code === 'E404') return null;
  throw new Error(`query asset registry lookup for ${version} failed (${value.error?.code ?? result.status}): ${value.error?.summary ?? result.stderr.trim()}`);
}

function openBundle(dir) {
  const index = readFileSync(join(dir, 'index.html'), 'utf8');
  if (!index.includes('<base href="/" />')) throw new Error(`query assets in ${dir} are missing the mountable base tag`);
  return dir;
}

function installedBundle(installDir) {
  return openBundle(join(installDir, 'node_modules', packageName, 'dist'));
}

function fetchBundle(pin) {
  const cache = resolve(process.env.QUERY_ASSETS_CACHE || join(dirname(output(pnpm, ['store', 'path'], webDir)), 'query-assets'));
  const target = join(cache, pin.version);
  if (existsSync(target)) {
    const cached = bundlePin(JSON.parse(readFileSync(join(target, 'assets-release.json'), 'utf8')));
    if (cached.integrity !== pin.integrity) throw new Error(`query asset cache integrity mismatch for ${pin.version}`);
    return installedBundle(target);
  }
  mkdirSync(cache, { recursive: true });
  const temporary = mkdtempSync(join(cache, '.install-'));
  try {
    const { packageManager } = JSON.parse(readFileSync(join(webDir, 'package.json'), 'utf8'));
    writeFileSync(join(temporary, 'package.json'), JSON.stringify({ private: true, packageManager, dependencies: { [packageName]: pin.version } }));
    writeFileSync(join(temporary, 'pnpm-workspace.yaml'), `minimumReleaseAgeExclude:\n  - '${packageName}'\n`);
    run(pnpm, ['install', '--lockfile-only', '--ignore-scripts', ...registryArgs], temporary, registryEnv('pnpm'));
    // This isolated project has exactly one pinned dependency. pnpm checks this
    // locked tarball integrity when materializing the install.
    const lock = readFileSync(join(temporary, 'pnpm-lock.yaml'), 'utf8');
    if (!lock.includes(`integrity: ${pin.integrity}`)) throw new Error(`registry integrity differs from the release pin for ${pin.version}`);
    run(pnpm, ['install', '--frozen-lockfile', '--ignore-scripts', ...registryArgs], temporary, registryEnv('pnpm'));
    installedBundle(temporary);
    writeFileSync(join(temporary, 'assets-release.json'), JSON.stringify(pin));
    try {
      renameSync(temporary, target);
    } catch (error) {
      if (error.code !== 'EEXIST' && error.code !== 'ENOTEMPTY') throw error;
      const winner = bundlePin(JSON.parse(readFileSync(join(target, 'assets-release.json'), 'utf8')));
      if (winner.integrity !== pin.integrity) throw new Error(`concurrent query asset install differs from the release pin for ${pin.version}`);
    }
    return installedBundle(target);
  } finally {
    rmSync(temporary, { recursive: true, force: true });
  }
}

function publishBundle(version, dir) {
  const temporary = mkdtempSync(join(root, '.tmp', 'query-assets-'));
  try {
    cpSync(openBundle(dir), join(temporary, 'dist'), { recursive: true });
    writeFileSync(join(temporary, 'package.json'), JSON.stringify({
      name: packageName, version, files: ['dist'],
      repository: 'https://github.com/flanksource/commons-db',
      publishConfig: { access: 'restricted', registry },
    }));
    const [packed] = JSON.parse(output('npm', ['pack', '--json', '--ignore-scripts'], temporary));
    const pin = bundlePin({ version, integrity: packed.integrity });
    run('npm', ['publish', join(temporary, packed.filename), '--ignore-scripts', ...registryArgs], temporary, registryEnv('npm'));
    return pin;
  } finally {
    rmSync(temporary, { recursive: true, force: true });
  }
}

function prepareRelease() {
  const version = releaseVersion();
  const dist = join(webDir, 'dist');
  const pinPath = join(root, pinFile);
  const provider = join(webDir, 'embed_release.go');
  if ([dist, pinPath, provider].some(existsSync)) throw new Error('prepare query assets from a clean release checkout');
  let pin = registryPin(version);
  if (pin) {
    console.error(`Reusing published query assets ${version}`);
    cpSync(fetchBundle(pin), dist, { recursive: true });
  } else {
    console.error(`Building query assets ${version}`);
    const buildEnv = { ...process.env };
    delete buildEnv.NODE_AUTH_TOKEN;
    run(pnpm, ['install', '--frozen-lockfile'], webDir, buildEnv);
    run(pnpm, ['build', '--mode', 'production'], webDir, buildEnv);
    mkdirSync(join(root, '.tmp'), { recursive: true });
    pin = publishBundle(version, dist);
  }
  writeFileSync(pinPath, `${JSON.stringify(pin, null, 2)}\n`, { flag: 'wx' });
  writeFileSync(provider, readFileSync(new URL('./query-assets-embed.go.tmpl', import.meta.url)), { flag: 'wx' });
}

function pinFromRef(ref) {
  if (ref !== 'HEAD' && !/^cmd\/query\/v[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?$/.test(ref)) {
    throw new Error(`expected HEAD or a cmd/query release tag, got ${ref}`);
  }
  const revision = ref === 'HEAD' ? ref : `refs/tags/${ref}`;
  try {
    return bundlePin(JSON.parse(output('git', ['show', `${revision}:${pinFile}`])));
  } catch (error) {
    throw new Error(`read query asset pin from ${ref}: ${error.message}. Use a release with an asset pin or build the UI locally.`);
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [command, ref = 'HEAD'] = process.argv.slice(2);
  if (command === 'key') console.log(releaseVersion());
  else if (command === 'local-key') console.log(queryAssetKey(process.env.PNPM ? [pnpm] : ['corepack', 'pnpm'],
    ['.env', '.env.local', '.env.production', '.env.production.local'].map((path) => `${web}${path}`)));
  else if (command === 'release') prepareRelease();
  else if (command === 'fetch') console.log(fetchBundle(pinFromRef(ref)));
  else throw new Error('expected query-assets command: key, release, or fetch');
}
