// SPDX-FileCopyrightText: 2024-2026 Polaris Contributors
// SPDX-License-Identifier: Apache-2.0

import { readFile, writeFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';

const directory = process.env.POLARIS_GENERATED_DIR
  ? pathToFileURL(`${process.env.POLARIS_GENERATED_DIR}/`)
  : new URL('../src/generated/', import.meta.url);
const typesURL = new URL('types.gen.ts', directory);
const indexURL = new URL('index.ts', directory);

const types = await readFile(typesURL, 'utf8');
const clientOptionsBlock = /^export type ClientOptions = \{[\s\S]*?^\};\n\n/m;
const blocks = types.match(new RegExp(clientOptionsBlock.source, 'gm')) ?? [];
if (blocks.length !== 1) {
  throw new Error(`expected one generated ClientOptions block, found ${blocks.length}`);
}

const index = await readFile(indexURL, 'utf8');
const indexReferences = index.match(/\bClientOptions\b/g) ?? [];
if (indexReferences.length !== 1) {
  throw new Error(`expected one generated ClientOptions index export, found ${indexReferences.length}`);
}

await writeFile(typesURL, types.replace(clientOptionsBlock, ''), 'utf8');
await writeFile(indexURL, index.replace(/\bClientOptions,\s*/, ''), 'utf8');
