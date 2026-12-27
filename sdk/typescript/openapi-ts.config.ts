import { defineConfig } from '@hey-api/openapi-ts';

type Schema = Record<string, any>;

/**
 * Leaves out the variant for "every other type" of a union. The contract has it
 * because a provider with the same format can send types that Polaris does not
 * know. In TypeScript its `type` would be any string, and then comparing the
 * `type` of a value would not select the variant that belongs to it.
 */
function dropOpenVariants(node: unknown, schemas: Record<string, Schema>): void {
  if (typeof node !== 'object' || node === null) return;
  const schema = node as Schema;
  if (Array.isArray(schema.anyOf)) {
    schema.anyOf = schema.anyOf.filter((variant: Schema) => {
      const target = variant.$ref ? schemas[variant.$ref.split('/').pop()] : variant;
      return !target?.properties?.type?.not;
    });
  }
  Object.values(schema).forEach((child) => dropOpenVariants(child, schemas));
}

// Generates only the types of the contract. The client itself is written by hand,
// because it has to read event streams and needs no dependencies.
export default defineConfig({
  input: '../../spec/openapi/polaris.v1.yaml',
  output: {
    path: process.env.POLARIS_GENERATED_DIR ?? 'src/generated',
    postProcess: [],
  },
  parser: {
    patch: {
      input: (spec) => {
        const { schemas = {} } = (spec as Schema).components;
        dropOpenVariants(schemas, schemas);
      },
    },
  },
  plugins: ['@hey-api/typescript'],
});
