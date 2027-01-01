/// <reference types="vitest/config" />
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// In development, run `gitwatch --dev`: it serves this page and the API on one port.
export default defineConfig({
  plugins: [tailwindcss(), react()],
  server: { host: "127.0.0.1", port: 5174, strictPort: true, allowedHosts: ["127.0.0.1"] },
  resolve: { dedupe: ["react", "react-dom"] },
  build: { outDir: "assets/dist", emptyOutDir: true },
  test: { environment: "jsdom", server: { deps: { inline: ["@flanksource/clicky-ui"] } } },
});
