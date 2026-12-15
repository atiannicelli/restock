// Bundles api/portal.openapi.yaml (with its manifest refs) and generates src/api/schema.d.ts from it.
import { mkdir, writeFile } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { bundle, createConfig } from '@redocly/openapi-core';
import openapiTS, { astToString } from 'openapi-typescript';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const contract = resolve(root, '../api/portal.openapi.yaml');
const bundled = resolve(root, 'build/portal.openapi.json');
const typesOut = resolve(root, 'src/api/schema.d.ts');

const config = await createConfig({});
const { bundle: result, problems } = await bundle({ ref: contract, config, dereference: false });
const errors = problems.filter((p) => p.severity === 'error');
if (errors.length) {
  for (const p of errors) console.error(p.message);
  process.exit(1);
}
await mkdir(dirname(bundled), { recursive: true });
await writeFile(bundled, JSON.stringify(result.parsed, null, 2) + '\n');

const ast = await openapiTS(result.parsed, { alphabetize: false, exportType: true, defaultNonNullable: false });
const header =
  '// Generated from api/portal.openapi.yaml by scripts/gen-api.mjs. Do not edit; run `npm run gen:api`.\n\n';
await writeFile(typesOut, header + astToString(ast));
console.log(`wrote ${bundled} and ${typesOut}`);
