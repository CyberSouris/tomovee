// Orchestrates the Cypress e2e runs.
//
//   mocked: build the SPA, serve dist with `vite preview`, run the mocked
//           rendering specs (e2e/mocked) against it, then tear the server down.
//   smoke:  launch the real `tomovee serve` binary against a generated fixture
//           config on a free port, run the full-stack smoke spec
//           (e2e/smoke) against it, then tear the server down.
//
// The smoke mode needs a built binary; point TOMOVEE_BIN at one or run
// `make build` first (default: bin/tomovee at the repository root).

import { spawn } from 'node:child_process';
import { cpSync, existsSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { fileURLToPath } from 'node:url';
import { createServer } from 'node:net';
import { setTimeout as sleep } from 'node:timers/promises';
import path from 'node:path';

const here = path.resolve(path.dirname(fileURLToPath(import.meta.url))); // internal/webui/e2e
const webui = path.resolve(here, '..'); // internal/webui
const repo = path.resolve(here, '..', '..', '..'); // repository root
const testdata = path.join(repo, 'testdata'); // committed sample files

const fail = (message) => {
  console.error(message);
  process.exit(1);
};

const run = (command, args, options = {}) => {
  return new Promise((resolve, reject) => {
    const child = spawn(command, args, { stdio: 'inherit', ...options });
    child.on('error', reject);
    child.on('close', (code) => resolve(code ?? 1));
  });
};

// spawn_server launches a long-lived server in its own process group so it can
// be torn down together with any children it spawned. The vite CLI is spawned
// directly (not through the npm wrapper) so the group leader is the server
// process itself.
function spawn_server(command, args, options = {}) {
  return spawn(command, args, { stdio: 'inherit', detached: true, ...options });
}

async function stop_server(child) {
  if (!child || child.pid === undefined) return;
  const group = -child.pid;
  const exited = new Promise((resolve) => child.once('exit', resolve));
  try {
    process.kill(group, 'SIGTERM');
  } catch {
    return;
  }
  const done = await Promise.race([exited.then(() => true), sleep(1500).then(() => false)]);
  if (!done) {
    try {
      process.kill(group, 'SIGKILL');
    } catch {
      // already gone
    }
    await exited;
  }
}

// Cypress 16 deprecates its bundled Electron browser. Prefer a real browser
// when one is installed (CI images ship Chrome), while falling back to Electron
// on machines that have none. E2E_BROWSER can override the choice.
const browser_candidates = [
  ['chrome', ['google-chrome', 'google-chrome-stable']],
  ['chromium', ['chromium', 'chromium-browser']],
  ['firefox', ['firefox']],
];

async function detect_browser() {
  if (process.env.E2E_BROWSER) return process.env.E2E_BROWSER;
  for (const [name, binaries] of browser_candidates) {
    for (const binary of binaries) {
      const available = await new Promise((resolve) => {
        const probe = spawn(binary, ['--version'], { stdio: 'ignore' });
        probe.on('error', () => resolve(false));
        probe.on('close', (code) => resolve(code === 0));
      });
      if (available) return name;
    }
  }
  return null;
}

async function cypress_run(spec, base_url) {
  const browser = await detect_browser();
  const args = ['--no-install', 'cypress', 'run'];
  if (browser) args.push('--browser', browser);
  args.push('--spec', spec, '--config', `baseUrl=${base_url}`);
  return run('npx', args, { cwd: webui });
}

const node_bin = process.execPath;
const vite_cli = path.join(webui, 'node_modules', 'vite', 'bin', 'vite.js');

async function wait_http(url, timeout_ms) {
  const deadline = Date.now() + timeout_ms;
  while (Date.now() < deadline) {
    try {
      const response = await fetch(url);
      if (response.ok) return;
    } catch {
      // not up yet
    }
    await sleep(200);
  }
  fail(`timed out waiting for ${url}`);
}

// The smoke fixture is built by copying the committed sample files in testdata/,
// never by generating them, so a run cannot invent a different catalog than the
// one the specs assert on. Each copy lands in a per-run temporary directory
// because the importer writes its index database next to the exports and the
// scan writes beside the media; the repository must stay clean.
function copy_fixture(source, destination) {
  if (!existsSync(source)) fail(`missing committed test data at ${source}`);
  cpSync(source, destination, { recursive: true });
}

async function free_port() {
  return new Promise((resolve, reject) => {
    const server = createServer();
    server.on('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(() => resolve(port));
    });
  });
}

async function run_mocked() {
  console.log('Building the SPA…');
  const build = await run('npm', ['run', 'build'], { cwd: webui });
  if (build !== 0) fail('vite build failed');

  const port = 4173;
  const preview = spawn_server(
    node_bin,
    [vite_cli, 'preview', '--host', '127.0.0.1', '--port', String(port), '--strictPort'],
    { cwd: webui });
  try {
    await wait_http(`http://127.0.0.1:${port}/`, 30000);
    console.log(`Serving built SPA at http://127.0.0.1:${port}`);
    const code = await cypress_run('e2e/mocked/**/*.cy.js', `http://127.0.0.1:${port}`);
    if (code !== 0) process.exitCode = code;
  } finally {
    await stop_server(preview);
  }
}

async function run_smoke() {
  const binary = process.env.TOMOVEE_BIN || path.join(repo, 'bin', 'tomovee');
  if (!existsSync(binary)) {
    fail(`no tomovee binary at ${binary} — set TOMOVEE_BIN or run \`make build\` first`);
  }

  const port = await free_port();
  const tmp = mkdtempSync(path.join(tmpdir(), 'tomovee-e2e-'));
  // The media dir is an empty library; the fixtures are copied in below.
  const media = mkdtempSync(path.join(tmpdir(), 'tomovee-media-'));
  // A second, deliberately empty library the settings spec can delete without
  // touching the catalog the correction specs rely on.
  const archive = mkdtempSync(path.join(tmpdir(), 'tomovee-archive-'));
  const datasets = mkdtempSync(path.join(tmpdir(), 'tomovee-datasets-'));
  copy_fixture(path.join(testdata, 'media'), media);
  copy_fixture(path.join(testdata, 'imdb'), datasets);
  const config_path = path.join(tmp, 'config.yaml');
  writeFileSync(config_path, [
    `listen: "127.0.0.1:${port}"`,
    `database_path: "${path.join(tmp, 'tomovee.db')}"`,
    `poster_cache_dir: "${path.join(tmp, 'posters')}"`,
    'watch_enabled: false',
    // The fixture videos are 706 bytes each, far under the 50 MB default,
    // which would drop them before they ever reach the catalog.
    'scan:',
    '  min_file_size_mb: 0',
    `imdb_datasets_path: "${datasets}"`,
    'libraries:',
    `  Movies: "${media}"`,
    `  Archive: "${archive}"`,
    '',
  ].join('\n'));

  console.log(`Launching ${binary} on 127.0.0.1:${port}…`);
  const server = spawn_server(binary, ['serve', '--config', config_path, '--log-level', 'warn']);
  try {
    await wait_http(`http://127.0.0.1:${port}/api/v1/settings`, 30000);
    console.log(`tomovee serve is up at http://127.0.0.1:${port}`);
    const code = await cypress_run('e2e/smoke/**/*.cy.js', `http://127.0.0.1:${port}`);
    if (code !== 0) process.exitCode = code;
  } finally {
    await stop_server(server);
    for (const dir of [tmp, media, archive, datasets]) {
      rmSync(dir, { recursive: true, force: true });
    }
  }
}

const mode = process.argv[2];
switch (mode) {
  case 'mocked':
    await run_mocked();
    break;
  case 'smoke':
    await run_smoke();
    break;
  default:
    fail('usage: node e2e/run.mjs <mocked|smoke>');
}