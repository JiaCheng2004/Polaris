// Prints the TypeScript examples of the README as one module, so that they can be compiled.
import { readFileSync } from 'node:fs';

const readme = readFileSync(new URL('../README.md', import.meta.url), 'utf8');
const examples = [...readme.matchAll(/^```ts\n(.*?)^```$/gms)].map((match) => match[1]);
if (examples.length === 0) throw new Error('The README has no TypeScript examples.');

const imports = [];
const bodies = examples.map((example) =>
  example.replace(/^import [^;]*;\n+/gm, (line) => {
    imports.push(line.trim());
    return '';
  }),
);

// The later examples use the client and the request of the first one, and values of an application.
console.log(`${imports.join('\n')}
declare const jobId: string;
declare const destination: { write(chunk: Uint8Array): Promise<void> };
${bodies[0]}
${bodies
  .slice(1)
  .map((body, index) => `export async function example${index + 2}() {\n${body}}`)
  .join('\n\n')}`);
