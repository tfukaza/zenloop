// Rebuild local browser dependencies and glyph outlines with npm ci && npm run assets.
import { copyFile, readFile, writeFile, mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
const require = createRequire(import.meta.url);
const opentype = require("opentype.js");
const root = new URL("../", import.meta.url);
for (const dir of ["vendor", "assets"])
  await mkdir(new URL(dir, root), { recursive: true });
for (const [source, destination] of [
  ["three/build/three.module.js", "three.module.js"],
  ["three/build/three.core.js", "three.core.js"],
  ["three/LICENSE", "three-LICENSE.txt"],
  ["@dimforge/rapier3d-compat/dist/rapier.mjs", "rapier.mjs"],
  ["@dimforge/rapier3d-compat/LICENSE", "rapier-LICENSE.txt"],
])
  await copyFile(
    new URL(`node_modules/${source}`, root),
    new URL(`vendor/${destination}`, root),
  );
const bytes = await readFile(new URL("assets/GeistSerif-Regular.ttf", root));
const font = opentype.parse(
  bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength),
);
const glyphs = {};
for (const letter of new Set("ZenLoop")) {
  const glyph = font.charToGlyph(letter);
  glyphs[letter] = {
    advance: glyph.advanceWidth / font.unitsPerEm,
    commands: glyph.getPath(0, 0, 1).commands,
  };
}
await writeFile(
  new URL("assets/geist-serif-glyphs.json", root),
  JSON.stringify({ family: "Geist Serif", glyphs }),
);
console.log("Vendored Three.js, Rapier, and Geist Serif glyph outlines.");
