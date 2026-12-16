// Builds the page into dist/ for the Go app to embed: the bundled script, the
// styles, and the VS Code extension's dashboard scripts and styles, which run
// unchanged inside the app's frames. --watch rebuilds on change; --test also
// bundles the tests into out-test/ for node --test.

import * as esbuild from "esbuild";
import { watch as watchFiles } from "node:fs";
import { cp, mkdir, readdir, rm } from "node:fs/promises";
import { fileURLToPath } from "node:url";

const here = (p) => fileURLToPath(new URL(p, import.meta.url));
const watch = process.argv.includes("--watch");
const test = process.argv.includes("--test");

const dist = here("./dist/");
const vscodeMedia = here("../../editors/vscode/media/");
const inter = here("./node_modules/@fontsource-variable/inter/");

async function copyStatic() {
  await mkdir(here("./dist/vs/"), { recursive: true });
  await cp(here("./public/portraits/"), here("./dist/portraits/"), { recursive: true });
  for (const f of ["index.html", "app.css", "theme.css"]) {
    await cp(here(`./public/${f}`), `${dist}${f}`);
  }
  for (const f of ["shim.js", "frame.css"]) {
    await cp(here(`./public/vs/${f}`), `${dist}vs/${f}`);
  }
  // The extension's dashboard: markup comes from its html.ts (bundled into
  // app.js); these scripts and styles run inside the frames.
  for (const f of ["crew.css", "run.js", "team.js", "mentions.js", "builder.js"]) {
    await cp(`${vscodeMedia}${f}`, `${dist}vs/${f}`);
  }
  // Inter (SIL Open Font License), Latin, variable weight; its license goes
  // with it.
  await mkdir(here("./dist/fonts/"), { recursive: true });
  await cp(`${inter}files/inter-latin-wght-normal.woff2`, `${dist}fonts/inter-latin-wght.woff2`);
  await cp(`${inter}LICENSE`, `${dist}fonts/OFL.txt`);
}

const options = {
  entryPoints: [here("./src/main.ts")],
  bundle: true,
  format: "iife",
  target: ["es2022", "safari15"],
  outfile: `${dist}app.js`,
  sourcemap: watch ? "inline" : false,
  minify: !watch,
  legalComments: "none",
  logLevel: "info",
};

await rm(dist, { recursive: true, force: true });
await mkdir(dist, { recursive: true });
await copyStatic();
// Keep the folder non-empty in git checkouts, which the Go embed needs.
await cp(here("./public/.gitkeep"), `${dist}.gitkeep`);

if (watch) {
  const ctx = await esbuild.context(options);
  await ctx.watch();
  // Styles and pages are copied, not bundled: copy them again on change.
  let pending;
  for (const dir of [here("./public/"), vscodeMedia]) {
    watchFiles(dir, { recursive: true }, () => {
      clearTimeout(pending);
      pending = setTimeout(() => copyStatic().catch((err) => console.error(err)), 100);
    });
  }
  console.log("watching for changes…");
} else {
  await esbuild.build(options);
}

if (test) {
  const files = (await readdir(here("./test/"))).filter((f) => f.endsWith(".test.ts")).map((f) => here(`./test/${f}`));
  await rm(here("./out-test/"), { recursive: true, force: true });
  await esbuild.build({
    entryPoints: files,
    bundle: true,
    platform: "node",
    format: "esm",
    target: "node20",
    outdir: here("./out-test/"),
    outExtension: { ".js": ".mjs" },
    logLevel: "warning",
  });
}
