import path from "node:path";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

// Two projects. Pure code tests (*.test.ts) run in plain Node. Component tests
// (*.test.tsx) run in jsdom with the fake backend from src/test.
export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: { "@": path.resolve(import.meta.dirname, "src") },
  },
  test: {
    projects: [
      {
        extends: true,
        test: { name: "unit", environment: "node", include: ["src/**/*.test.ts"] },
      },
      {
        extends: true,
        test: {
          name: "components",
          environment: "jsdom",
          include: ["src/**/*.test.tsx"],
          setupFiles: ["./src/test/setup.ts"],
          restoreMocks: true,
        },
      },
    ],
    coverage: {
      provider: "v8",
      include: ["src/**/*.{ts,tsx}"],
      exclude: [
        "src/gen/**",
        "src/components/ui/**",
        "src/test/**",
        "src/**/*.test.*",
        "src/main.tsx",
      ],
      reporter: ["text-summary", "html", "lcov"],
      reportsDirectory: "./coverage",
    },
  },
});
