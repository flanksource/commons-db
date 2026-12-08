import path from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig, type ConfigEnv } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

// The Go server (query serve) runs on :8080 by default. In `vite` dev mode the
// API is proxied there; in production the built dist/ is embedded and served by
// the Go binary, so requests are same-origin.
const apiTarget = process.env.QUERY_API_URL || "http://localhost:8080";
const configDir = path.dirname(fileURLToPath(import.meta.url));

// Development serving and builds resolve the sibling checkout. Production
// builds resolve the published package pinned in package.json.
const clickyUI = path.resolve(
  configDir,
  "../../../../clicky-ui/packages/ui",
);
const clickyUISource = path.resolve(clickyUI, "src");

export function clickyUIDevAliases(command: ConfigEnv["command"], mode: ConfigEnv["mode"]) {
  if ((command !== "serve" && command !== "build") || mode !== "development") return [];
  return [
    {
      find: "@flanksource/clicky-ui/styles.css",
      replacement: path.resolve(clickyUISource, "styles/full.css"),
    },
    {
      find: "@flanksource/clicky-ui/monaco/schema",
      replacement: path.resolve(clickyUISource, "monaco-schema.ts"),
    },
    ...[
      "ai",
      "chat",
      "clicky",
      "components",
      "connections",
      "data",
      "devtools",
      "hooks",
      "icons",
      "jotai",
      "mdx-editor",
      "monaco",
      "profiles",
      "rpc",
      "utils",
    ].map((entrypoint) => ({
      find: `@flanksource/clicky-ui/${entrypoint}`,
      replacement: path.resolve(clickyUISource, `${entrypoint}.ts`),
    })),
    {
      find: "@flanksource/clicky-ui",
      replacement: path.resolve(clickyUISource, "index.ts"),
    },
  ];
}

export default defineConfig(({ command, mode }) => ({
  // A built app resolves its assets against the <base> the server rewrites to
  // its mount path (www.Handler), so the same build serves at / or under a
  // host's prefix; the dev server serves it at /.
  base: command === "build" ? "./" : "/",
  plugins: [react(), tailwindcss()],
  test: {
    // Resolve Clicky UI's bundler-style imports through Vite in Node tests too.
    server: { deps: { inline: ["@flanksource/clicky-ui"] } },
  },
  resolve: {
    alias: clickyUIDevAliases(command, mode),
    dedupe: [
      "react",
      "react-dom",
      "react/jsx-runtime",
      "@tanstack/react-query",
      "monaco-editor",
    ],
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    sourcemap: true,
  },
  server: {
    fs: {
      allow: [configDir, clickyUI],
    },
    proxy: {
      "/api": { target: apiTarget, changeOrigin: true },
      "/health": { target: apiTarget, changeOrigin: true },
    },
  },
}));
