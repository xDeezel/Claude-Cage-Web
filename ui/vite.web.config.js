import { readFileSync, readdirSync } from "node:fs";
import { defineConfig } from "vite";

export default defineConfig({
  publicDir: false,
  plugins: [{
    name: "novnc-source-and-notices",
    generateBundle() {
      const emitTree = (directory, prefix) => {
        for (const entry of readdirSync(directory, { withFileTypes: true })) {
          const path = new URL(entry.name + (entry.isDirectory() ? "/" : ""), directory);
          const fileName = prefix + entry.name;
          if (entry.isDirectory()) emitTree(path, fileName + "/");
          else if (entry.isFile()) this.emitFile({ type: "asset", fileName, source: readFileSync(path) });
        }
      };
      emitTree(new URL(".generated/novnc/", import.meta.url), "licenses/novnc-source/");
    },
  }],
  build: {
    outDir: "../_output/web-client",
    emptyOutDir: true,
    rolldownOptions: { input: { app: "web-app.html", login: "web-login.html", browser: "web-browser.html", desktop: "web-desktop.html" } },
  },
});
