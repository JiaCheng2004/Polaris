// @vitest-environment node
import { readFile } from "node:fs/promises";
import { build, createServer, type Rolldown } from "vite";
import { describe, expect, it } from "vitest";

const inlineScript = /<script(?![^>]*\ssrc=)[^>]*>/;

describe("content security policy", () => {
  it("forbids inline scripts, and the built page has none", async () => {
    const { output } = (await build({ logLevel: "silent", build: { write: false } })) as Rolldown.RolldownOutput;
    const page = output.find((file) => file.fileName === "index.html") as Rolldown.OutputAsset;
    expect(page.source).toContain("script-src 'self';");
    expect(page.source).not.toMatch(inlineScript);
  });

  it("allows the inline script of the development server", async () => {
    const server = await createServer({ logLevel: "silent", server: { middlewareMode: true, ws: false } });
    try {
      const page = await server.transformIndexHtml("/", await readFile("index.html", "utf8"));
      expect(page).toMatch(inlineScript);
      expect(page).toContain("script-src 'self' 'unsafe-inline';");
    } finally {
      await server.close();
    }
  });
});
