import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    setupFiles: ["./test/setup.ts", "@testing-library/jest-dom"],
    globalSetup: "test/global",
  },
});
