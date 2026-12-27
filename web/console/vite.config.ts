import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vitest/config";

// React's development script is inline. The policy in index.html forbids that.
const allowInlineScripts: Plugin = {
  name: "allow-inline-scripts-in-development",
  apply: "serve",
  transformIndexHtml: (html) => html.replace("script-src 'self'", "script-src 'self' 'unsafe-inline'"),
};

// The gateway's address is entered in the browser, so the build does not need it.
export default defineConfig({
  plugins: [react(), allowInlineScripts],
  // The TypeScript SDK is compiled from its source, which tsconfig.json points to.
  resolve: { tsconfigPaths: true },
  server: {
    port: 5173,
    fs: { allow: [".", "../../sdk/typescript/src"] },
  },
  test: { globals: true, environment: "jsdom", unstubGlobals: true, restoreMocks: true },
});
