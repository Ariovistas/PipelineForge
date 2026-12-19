import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The build goes into the Go package so `go build` embeds the operator
// workspace in the single pfctl binary (internal/api/ui). `npm run dev`
// serves on 127.0.0.1:5173 and proxies a running `pfctl serve` on :8059;
// open http://127.0.0.1:5173/#token=<the token serve printed>.
const target = "http://127.0.0.1:8059";
export default defineConfig({
  plugins: [react()],
  base: "/",
  build: { outDir: "../internal/api/ui", emptyOutDir: true, sourcemap: false, chunkSizeWarningLimit: 600 },
  server: {
    host: "127.0.0.1",
    port: 5173,
    proxy: { "/v1": target, "/metrics": target, "/previews": target, "/staging": target, "/healthz": target },
  },
  test: { environment: "node", include: ["src/**/*.test.ts"] },
} as never);
