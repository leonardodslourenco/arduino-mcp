import { defineConfig, type Plugin } from "vite";
import { viteSingleFile } from "vite-plugin-singlefile";

function renameIndexToWorkbench(): Plugin {
  return {
    name: "rename-index-to-workbench",
    enforce: "post",
    generateBundle(_options, bundle) {
      const entry = bundle["index.html"];
      if (entry && entry.type === "asset") {
        entry.fileName = "workbench.html";
        bundle["workbench.html"] = entry;
        delete bundle["index.html"];
      }
    },
  };
}

export default defineConfig({
  base: "./",
  plugins: [viteSingleFile(), renameIndexToWorkbench()],
  build: {
    outDir: "../../internal/webui/dist",
    emptyOutDir: false,
    target: "es2022",
    minify: "esbuild",
    cssMinify: true,
    assetsInlineLimit: 100_000_000,
    rollupOptions: {
      input: "index.html",
    },
  },
});
