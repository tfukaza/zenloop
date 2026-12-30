export class Sand {
  constructor(width = 384, height = 256) {
    this.width = width;
    this.height = height;
    this.bed = new Float64Array(width * height);
    this.px = new Float64Array(width * height);
    this.py = new Float64Array(width * height);
    this.tick = 0;
    this.bed.fill(6);
  }
  volume() {
    return this.bed.reduce((a, b) => a + b, 0);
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
          const cap = Math.max(0, 6 - Math.sqrt(r * r - d * d));
          if (this.bed[k] > cap) {
            removed += this.bed[k] - cap;
            this.bed[k] = cap;
            this.px[k] = this.py[k] = 0;
          }
        } else if (d < 2 * r) {
          const forward = ((i - x) * ux + (j - y) * uy) / d;
          const w = (2 * r - d) * (1 + (Math.max(0, forward) * speed) / 80);
          banks.push([k, w]);
          weight += w;
        }
      }
    if (!removed) return;
    for (const [k, w] of banks) {
      const amount = (removed * w) / weight;
      this.bed[k] += amount;
      this.px[k] += amount * ux * speed * 0.28;
      this.py[k] += amount * uy * speed * 0.28;
    }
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
  transfer(a, b, dt) {
    const delta = this.bed[a] - this.bed[b],
      excess = Math.abs(delta) - 0.57735;
    if (excess <= 0) return;
    const from = delta > 0 ? a : b,
      to = delta > 0 ? b : a;
    const amount = Math.min(
      this.bed[from],
      excess * Math.min(0.24, dt * 12),
    );
    this.bed[from] -= amount;
    this.bed[to] += amount;
  }
  transport(k, to, amount) {
    if (to < 0 || to >= this.bed.length || amount <= 0) return;
    amount = Math.min(
      amount,
      this.bed[k] * 0.25,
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
