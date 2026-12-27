import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [react()],
  server: { host: "127.0.0.1", port: 5173, strictPort: true, allowedHosts: ["127.0.0.1"],
    fs: { allow: [".", "../examples"] } },
  resolve: { dedupe: ["react", "react-dom", "monaco-editor", "@tanstack/react-query"] },
  build: { outDir: "assets/dist", emptyOutDir: true },
});
