#!/usr/bin/env node

import { createHash } from 'node:crypto';
import { mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { dirname, isAbsolute, join, resolve } from 'node:path';

function fail(message) {
  process.stderr.write(`npm-notices: ${message}\n`);
  process.exit(1);
}

function parseArgs(argv) {
  const values = new Map();
  for (let index = 0; index < argv.length; index += 2) {
    const flag = argv[index];
    const value = argv[index + 1];
    if (!flag?.startsWith('--') || value === undefined) {
      fail('usage: npm-notices.mjs --project DIR --output FILE --label NAME');
    }
    values.set(flag, value);
  }
  for (const required of ['--project', '--output', '--label']) {
    if (!values.get(required)?.trim()) {
      fail(`missing ${required}`);
    }
  }
  return {
    project: resolve(values.get('--project')),
    output: isAbsolute(values.get('--output'))
      ? values.get('--output')
      : resolve(values.get('--output')),
    label: values.get('--label').trim(),
  };
}

function normalizedText(value) {
  return value.replace(/^\uFEFF/, '').replace(/\r\n?/g, '\n').trimEnd();
}

function repositoryURL(repository) {
  if (typeof repository === 'string') return repository;
  if (repository && typeof repository.url === 'string') return repository.url;
  return '';
}

const { project, output, label } = parseArgs(process.argv.slice(2));
const automaticallyApprovedLicenses = new Set([
  '0BSD',
  'Apache-2.0',
  'BSD-2-Clause',
  'BSD-3-Clause',
  'BlueOak-1.0.0',
  'CC0-1.0',
  'ISC',
  'MIT',
]);
const lockPath = join(project, 'package-lock.json');
let lock;
try {
  lock = JSON.parse(readFileSync(lockPath, 'utf8'));
} catch (error) {
  fail(`cannot read ${lockPath}: ${error.message}`);
}
if (lock.lockfileVersion !== 3 || !lock.packages || typeof lock.packages !== 'object') {
  fail(`${lockPath} must be an npm lockfileVersion 3 package lock`);
}

const dependencies = [];
const documents = new Map();
const packagePaths = Object.keys(lock.packages)
  .filter((packagePath) => packagePath.startsWith('node_modules/'))
  .sort((left, right) => left.localeCompare(right));

for (const packagePath of packagePaths) {
  const locked = lock.packages[packagePath];
  if (locked.dev === true || locked.link === true) continue;

  const installedPath = join(project, packagePath);
  let manifest;
  try {
    manifest = JSON.parse(readFileSync(join(installedPath, 'package.json'), 'utf8'));
  } catch (error) {
    if (locked.optional === true) continue;
    fail(`production dependency ${packagePath} is not installed: ${error.message}`);
  }

  const name = manifest.name;
  const version = manifest.version;
  const license = manifest.license ?? locked.license;
  if (!name || !version || !license) {
    fail(`production dependency ${packagePath} lacks name, version, or license metadata`);
  }
  if (!automaticallyApprovedLicenses.has(String(license))) {
    fail(`${name}@${version} uses ${license}, which requires explicit distribution-policy review`);
  }
  if (locked.version && locked.version !== version) {
    fail(`${name} is installed at ${version}, but package-lock.json requires ${locked.version}`);
  }

  const candidates = readdirSync(installedPath, { withFileTypes: true })
    .filter((entry) => entry.isFile() && /^(licen[cs]e|copying|notice)(?:[._-].*)?$/i.test(entry.name))
    .map((entry) => entry.name)
    .sort((left, right) => left.localeCompare(right));
  if (candidates.length === 0) {
    fail(`${name}@${version} has no distributable license or notice file`);
  }

  const packageID = `${name}@${version}`;
  dependencies.push({
    id: packageID,
    license: String(license),
    repository: repositoryURL(manifest.repository),
  });
  for (const filename of candidates) {
    const content = normalizedText(readFileSync(join(installedPath, filename), 'utf8'));
    if (!content) fail(`${packageID}/${filename} is empty`);
    const digest = createHash('sha256').update(content).digest('hex');
    const existing = documents.get(digest) ?? { content, packages: [] };
    existing.packages.push(`${packageID}/${filename}`);
    documents.set(digest, existing);
  }
}

dependencies.sort((left, right) => left.id.localeCompare(right.id));
const lines = [
  `${label} third-party notices`,
  '='.repeat(`${label} third-party notices`.length),
  '',
  'This file is generated from the exact npm package lock. It inventories only',
  'production dependencies whose code is distributed with this artifact; build-',
  'time and test-only packages are intentionally excluded.',
  '',
  'Dependency inventory',
  '--------------------',
];
if (dependencies.length === 0) {
  lines.push('', 'No third-party runtime dependencies are bundled in this package.');
} else {
  for (const dependency of dependencies) {
    const repository = dependency.repository ? ` | ${dependency.repository}` : '';
    lines.push(`${dependency.id} | ${dependency.license}${repository}`);
  }
  lines.push('', 'License and notice texts', '------------------------');
  const orderedDocuments = [...documents.entries()].sort(([left], [right]) => left.localeCompare(right));
  for (const [, document] of orderedDocuments) {
    document.packages.sort((left, right) => left.localeCompare(right));
    lines.push('', `Applies to: ${document.packages.join(', ')}`, '', document.content);
  }
}

mkdirSync(dirname(output), { recursive: true });
writeFileSync(output, `${lines.join('\n')}\n`, 'utf8');
