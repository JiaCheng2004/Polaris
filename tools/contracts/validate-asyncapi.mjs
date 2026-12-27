import { Parser, fromFile } from "@asyncapi/parser";
import process from "node:process";

const contractPath = process.argv[2];
if (!contractPath) {
  console.error("usage: node validate-asyncapi.mjs <contract>");
  process.exit(2);
}

const parser = new Parser();
let result;
try {
  result = await fromFile(parser, contractPath).parse();
} catch (error) {
  console.error(`AsyncAPI parser failed: ${error instanceof Error ? error.message : String(error)}`);
  process.exit(1);
}

const diagnostics = [...result.diagnostics].sort((left, right) => {
  const leftPath = left.path?.join("/") ?? "";
  const rightPath = right.path?.join("/") ?? "";
  return leftPath.localeCompare(rightPath) || String(left.code ?? "").localeCompare(String(right.code ?? ""));
});

for (const diagnostic of diagnostics) {
  const path = diagnostic.path?.length ? `/${diagnostic.path.join("/")}` : "/";
  console.error(`${diagnostic.severity} ${diagnostic.code} ${path}: ${diagnostic.message}`);
}

if (!result.document || diagnostics.length > 0) {
  console.error(`AsyncAPI validation failed with ${diagnostics.length} diagnostic(s).`);
  process.exit(1);
}

console.log(`AsyncAPI contract is valid: ${contractPath}`);
