import test from "node:test";
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { Sand } from "./sand.js";
import { Letters, glyphShape } from "./letters.js";
const { glyphs } = JSON.parse(
  await readFile(new URL("./assets/geist-serif-glyphs.json", import.meta.url)),
);
test("the real lowercase glyph outlines preserve their counters", () => {
  for (const char of ["e", "o", "p"])
    assert.ok(glyphShape(glyphs[char]).some((s) => s.holes.length > 0));
});
test("physical letters land, leave impressions, and move under strong raking", async () => {
  const sand = new Sand(),
    volume = sand.volume(),
    letters = await Letters.create(sand, glyphs);
  try {
    assert.equal(letters.items.map((i) => i.char).join(""), "ZenLoop");
    for (let n = 0; n < 480; n++) {
      for (let i = 0; i < 7; i++) if (n >= i * 14) letters.release(i);
      letters.step(1 / 60);
      sand.settle();
    }
    for (const item of letters.items) {
      const p = item.body.translation(),
        v = item.body.linvel();
      assert.ok(p.z > 2 && p.z < 10, `${item.char} rests at ${p.z}`);
      assert.ok(
        Math.hypot(v.x, v.y, v.z) < 0.3,
        `${item.char} settles: ${JSON.stringify(v)}`,
      );
      assert.ok(
        Math.abs(p.x - item.target.x) < 5 && Math.abs(p.y - item.target.y) < 5,
        `${item.char} readable landing`,
      );
    }
    assert.ok(
      sand.bed.some((h) => h < 5.8),
      "impact depresses the surface",
    );
    const o = letters.items[4],
      center = { ...o.body.translation() };
    // A vertical ray through the counter must miss the letter's solid colliders.
    for (let n = 0; n < o.body.numColliders(); n++)
      assert.equal(o.body.collider(n).containsPoint(center), false);
    const first = letters.items[0],
      before = { ...first.body.translation() };
    for (let n = 0; n < 12; n++) {
      const a = { x: before.x - 8 + n, y: before.y },
        b = { x: a.x + 3, y: a.y };
      letters.rake(a, b, 1 / 60);
      letters.step(1 / 60);
      sand.settle();
    }
    const after = first.body.translation();
    assert.ok(
      Math.hypot(after.x - before.x, after.y - before.y) > 0.1,
      "strong stroke nudges the solid letter",
    );
    assert.ok(Math.abs(sand.volume() - volume) < 1e-6);
    assert.ok(sand.bed.every((h) => Number.isFinite(h) && h >= 0));
  } finally {
    letters.dispose();
  }
});
