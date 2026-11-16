const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));
export const GRAVITY = 65;

// Heights are the sole sand-volume state. px/py carry
// horizontal momentum; ceilings describe the occupied parts of solid letters.
export class Sand {
  constructor(width = 384, height = 256, seed = 73) {
    this.width = width;
    this.height = height;
    this.initialSeed = seed;
    this.bed = new Float64Array(width * height);
    this.px = new Float64Array(width * height);
    this.py = new Float64Array(width * height);
    this.ceilings = new Float64Array(width * height);
    this.reset();
  }
  random() {
    this.seed = (Math.imul(this.seed, 1664525) + 1013904223) >>> 0;
    return this.seed / 4294967296;
  }
  reset() {
    this.seed = this.initialSeed;
    this.tick = 0;
    this.bed.fill(6);
    this.px.fill(0);
    this.py.fill(0);
    this.ceilings.fill(Infinity);
  }
  volume() {
    return this.bed.reduce((a, b) => a + b, 0);
  }
  index(x, y) {
    return (
      Math.round(clamp(y, 0, this.height - 1)) * this.width +
      Math.round(clamp(x, 0, this.width - 1))
    );
  }
  heightAt(x, y) {
    return this.bed[this.index(x, y)];
  }
  // Spread deposits spatially, honoring solid footprints. A wider search is
  // only needed when the entire initial footprint is obstructed.
  deposit(x, y, volume, radius = 1.4, vx = 0, vy = 0) {
    let remaining = volume;
    for (
      let attempt = 0;
      attempt < 5 && remaining > 1e-10;
      attempt++, radius *= 2
    ) {
      const cells = [];
      let weights = 0;
      for (
        let j = Math.max(0, Math.floor(y - radius));
        j <= Math.min(this.height - 1, Math.ceil(y + radius));
        j++
      )
        for (
          let i = Math.max(0, Math.floor(x - radius));
          i <= Math.min(this.width - 1, Math.ceil(x + radius));
          i++
        ) {
          const d = Math.hypot(i - x, j - y),
            k = j * this.width + i;
          if (d > radius || this.bed[k] >= this.ceilings[k]) continue;
          const weight = Math.max(0.01, 1 - d / radius);
          cells.push([k, weight]);
          weights += weight;
        }
      const share = remaining;
      for (const [k, weight] of cells) {
        const amount = Math.min(
          (share * weight) / weights,
          this.ceilings[k] - this.bed[k],
        );
        this.bed[k] += amount;
        this.px[k] += amount * vx;
        this.py[k] += amount * vy;
        remaining -= amount;
      }
    }
    // Never silently lose volume, even in an artificially fully blocked bed.
    if (remaining > 1e-10) {
      let k = this.ceilings.findIndex(
        (cap, i) => cap - this.bed[i] >= remaining,
      );
      if (k < 0) k = this.index(x, y);
      this.bed[k] += remaining;
    }
  }
  tool(x, y, r = 2.3, motion = { x: 0, y: 0 }) {
    let removed = 0,
      weight = 0;
    const banks = [];
    const speed = Math.min(220, Math.hypot(motion.x, motion.y));
    const norm = Math.hypot(motion.x, motion.y) || 1,
      ux = motion.x / norm,
      uy = motion.y / norm;
    for (
      let j = Math.max(0, Math.floor(y - r * 2));
      j <= Math.min(this.height - 1, Math.ceil(y + r * 2));
      j++
    )
      for (
        let i = Math.max(0, Math.floor(x - r * 2));
        i <= Math.min(this.width - 1, Math.ceil(x + r * 2));
        i++
      ) {
        const d = Math.hypot(i - x, j - y),
          k = j * this.width + i;
        if (d < r) {
          if (Number.isFinite(this.ceilings[k])) continue;
          const cap = Math.max(0, 6 - Math.sqrt(r * r - d * d));
          if (this.bed[k] > cap) {
            removed += this.bed[k] - cap;
            this.bed[k] = cap;
            this.px[k] = this.py[k] = 0;
          }
        } else if (d < 2 * r && this.bed[k] < this.ceilings[k]) {
          const forward = ((i - x) * ux + (j - y) * uy) / d;
          const w = (2 * r - d) * (1 + (Math.max(0, forward) * speed) / 80);
          banks.push([k, w]);
          weight += w;
        }
      }
    if (!removed) return;
    let remaining = removed;
    for (const [k, w] of banks) {
      const amount = Math.min(
        (removed * w) / weight,
        this.ceilings[k] - this.bed[k],
      );
      this.bed[k] += amount;
      remaining -= amount;
      this.px[k] += amount * ux * speed * 0.28;
      this.py[k] += amount * uy * speed * 0.28;
    }
    if (remaining > 1e-10) this.deposit(x, y, remaining, r * 3);
  }
  stroke(a, b, r = 2.3, duration = 1 / 60) {
    const dx = b.x - a.x,
      dy = b.y - a.y,
      length = Math.hypot(dx, dy);
    if (!length) return;
    const speed = Math.min(220, length / Math.max(1 / 1000, duration));
    const motion = { x: (dx / length) * speed, y: (dy / length) * speed };
    const steps = Math.max(1, Math.ceil(length / 0.65));
    for (let i = 1; i <= steps; i++) {
      const t = i / steps;
      this.tool(a.x + dx * t, a.y + dy * t, r, motion);
    }
  }
  // An energetic rigid-body contact excavates real volume and passes its
  // impulse to that volume. Quiet resting contacts do not keep excavating.
  impact(x, y, depth, area, vx, vy) {
    const k = this.index(x, y),
      amount = Math.min(this.bed[k], Math.max(0, depth) * area);
    if (!amount) return;
    this.bed[k] -= amount;
    this.deposit(x, y, amount, 3.5, vx * 0.2, vy * 0.2);
  }
  transfer(a, b, dt) {
    const delta = this.bed[a] - this.bed[b],
      excess = Math.abs(delta) - 0.57735;
    if (excess <= 0) return;
    const from = delta > 0 ? a : b,
      to = delta > 0 ? b : a;
    const amount = Math.min(
      this.bed[from],
      excess * Math.min(0.24, dt * 12),
      Math.max(0, this.ceilings[to] - this.bed[to]),
    );
    this.bed[from] -= amount;
    this.bed[to] += amount;
  }
  transport(k, to, amount) {
    if (to < 0 || to >= this.bed.length || amount <= 0) return;
    amount = Math.min(
      amount,
      this.bed[k] * 0.25,
      Math.max(0, this.ceilings[to] - this.bed[to]),
    );
    const fraction = amount / Math.max(0.001, this.bed[k]);
    const mx = this.px[k] * fraction,
      my = this.py[k] * fraction;
    this.bed[k] -= amount;
    this.bed[to] += amount;
    this.px[k] -= mx;
    this.py[k] -= my;
    this.px[to] += mx;
    this.py[to] += my;
  }
  settle(dt = 1 / 60) {
    const w = this.width,
      h = this.height,
      reverse = ++this.tick % 2,
      decay = Math.exp(-dt * 11);
    for (let n = 0; n < w * h; n++) {
      const k = reverse ? w * h - 1 - n : n,
        x = k % w,
        y = Math.floor(k / w);
      if (x + 1 < w) this.transfer(k, k + 1, dt);
      if (y + 1 < h) this.transfer(k, k + w, dt);
      const mx = this.px[k],
        my = this.py[k];
      if (Math.abs(mx) > 0.01 && (mx > 0 ? x + 1 < w : x > 0))
        this.transport(k, k + Math.sign(mx), Math.abs(mx) * dt * 0.4);
      if (Math.abs(my) > 0.01 && (my > 0 ? y + 1 < h : y > 0))
        this.transport(k, k + Math.sign(my) * w, Math.abs(my) * dt * 0.4);
      this.px[k] *= decay;
      this.py[k] *= decay;
    }
  }
}

// Input segments retain their durations. Consuming them on the physics clock
// makes energy independent of display refresh and pointer-event batching.
export class StrokeQueue {
  constructor() {
    this.segments = [];
    this.last = null;
  }
  begin(point, time) {
    this.last = { ...point, time };
  }
  move(point, time) {
    if (!this.last) return;
    const elapsed = (time - this.last.time) / 1000;
    if (elapsed > 0 && elapsed < 0.2)
      this.segments.push({
        a: this.last,
        b: point,
        duration: Math.max(1 / 1000, elapsed),
        used: 0,
      });
    this.last = { ...point, time };
  }
  end() {
    this.last = null;
  }
  clear() {
    this.segments.length = 0;
    this.end();
  }
  consume(dt, stroke) {
    let remaining = dt;
    while (remaining > 1e-8 && this.segments.length) {
      const s = this.segments[0],
        part = Math.min(remaining, s.duration - s.used);
      const at = (t) => ({
        x: s.a.x + (s.b.x - s.a.x) * t,
        y: s.a.y + (s.b.y - s.a.y) * t,
      });
      stroke(at(s.used / s.duration), at((s.used + part) / s.duration), part);
      s.used += part;
      remaining -= part;
      if (s.used >= s.duration - 1e-8) this.segments.shift();
    }
  }
}
