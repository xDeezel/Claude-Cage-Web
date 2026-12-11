import { defineConfig } from "vite";

export default defineConfig({
  publicDir: false,
  build: {
    outDir: "../_output/web-client",
    emptyOutDir: true,
    rolldownOptions: { input: { app: "web-app.html", login: "web-login.html" } },
  },
});
