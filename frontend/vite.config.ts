import path from "node:path";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The backend port comes from the mise daemon (BACKEND_PORT), unique per worktree.
const backend = `http://127.0.0.1:${process.env.BACKEND_PORT ?? "8080"}`;

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: { "@": path.resolve(import.meta.dirname, "src") },
  },
  server: {
    proxy: {
      "/wabkp.v1.": backend,
      "/files": backend,
    },
  },
});
