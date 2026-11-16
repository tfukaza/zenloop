import test from "node:test";
import assert from "node:assert/strict";
import { Sand, StrokeQueue } from "./sand.js";

const momentum = (s) =>
  s.px.reduce((a, v) => a + Math.abs(v), 0) +
  s.py.reduce((a, v) => a + Math.abs(v), 0);
test("fast continuous strokes move sand along the bed and conserve its volume", () => {
  const s = new Sand(),
    before = s.volume();
  s.stroke({ x: 30, y: 80 }, { x: 350, y: 80 }, 2.3, 0.15);
  for (let x = 30; x <= 350; x++) assert.ok(s.bed[80 * s.width + x] < 6);
  const motion = momentum(s);
  assert.ok(motion > 100);
  const heights = s.bed.slice();
  s.settle();
  assert.notDeepEqual(s.bed, heights);
  for (let i = 0; i < 240; i++) s.settle();
  assert.ok(momentum(s) < motion * 0.001);
  assert.ok(Math.abs(s.volume() - before) < 1e-6);
  assert.ok(s.bed.every((h) => Number.isFinite(h) && h >= 0));
});
test("speed and direction control the imparted momentum", () => {
  const slow = new Sand(),
    fast = new Sand();
  slow.stroke({ x: 50, y: 60 }, { x: 110, y: 60 }, 2.3, 3);
  fast.stroke({ x: 50, y: 60 }, { x: 110, y: 60 }, 2.3, 0.3);
  assert.ok(momentum(fast) > momentum(slow) * 4);
  assert.ok(fast.px.reduce((a, b) => a + b, 0) > 0);
  assert.ok(fast.py.every((v) => v === 0));
});
test("timestamped input has the same travel and velocity at different event rates", () => {
  function run(count) {
    const q = new StrokeQueue(),
      calls = [];
    q.begin({ x: 0, y: 20 }, 0);
    for (let i = 1; i <= count; i++)
      q.move({ x: (i / count) * 60, y: 20 }, (i / count) * 600);
    for (let i = 0; i < 40; i++)
      q.consume(1 / 60, (a, b, dt) =>
        calls.push({ distance: b.x - a.x, speed: (b.x - a.x) / dt }),
      );
    return calls;
  }
  for (const count of [6, 60]) {
    const calls = run(count);
    assert.ok(Math.abs(calls.reduce((n, c) => n + c.distance, 0) - 60) < 1e-7);
    assert.ok(calls.every((c) => Math.abs(c.speed - 100) < 1e-6));
  }
  const q = new StrokeQueue();
  q.begin({ x: 0, y: 0 }, 0);
  q.move({ x: 100, y: 0 }, 500);
  assert.equal(q.segments.length, 0);
});
test("edge strokes, contacts, and obstructed deposition keep all sand in the bed", () => {
  const s = new Sand(),
    before = s.volume();
  s.stroke({ x: 0, y: 0 }, { x: 383, y: 255 }, 2.3, 0.1);
  for (let y = 100; y < 110; y++)
    for (let x = 100; x < 110; x++)
      s.ceilings[y * s.width + x] = s.bed[y * s.width + x];
  const amount = 0.8;
  s.bed[0] -= amount;
  s.deposit(105, 105, amount);
  s.impact(30, 30, 0.7, 1, 40, 10);
  for (let i = 0; i < 90; i++) s.settle();
  assert.ok(Math.abs(s.volume() - before) < 1e-6);
  assert.ok(s.bed.every((h) => h >= 0 && Number.isFinite(h)));
});
