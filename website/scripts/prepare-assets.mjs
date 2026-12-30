import { copyFile, mkdir } from "node:fs/promises";

const root = new URL("../", import.meta.url);
const vendor = new URL("public/vendor/", root);
await mkdir(vendor, { recursive: true });
for (const [source, destination] of [
  ["build/three.module.js", "three.module.js"],
  ["build/three.core.js", "three.core.js"],
  ["LICENSE", "three-LICENSE.txt"],
])
  await copyFile(
    new URL(`node_modules/three/${source}`, root),
    new URL(destination, vendor),
  );
