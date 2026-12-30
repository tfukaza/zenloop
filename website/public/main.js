const canvas = document.querySelector("canvas");
const reduced = matchMedia("(prefers-reduced-motion: reduce)");

function fallback(error) {
  console.warn("Sand scene unavailable:", error);
  canvas.classList.add("fallback");
}

try {
  const [{ Sand, StrokeQueue }, { GardenRenderer }] = await Promise.all([
    import("./sand.js"),
    import("./renderer.js"),
  ]);
  const sand = new Sand(),
    input = new StrokeQueue(),
    view = new GardenRenderer(canvas, sand);
  const ringCount = 10, delay = 0.28, duration = 1.5;
  const introEnd = (ringCount - 1) * delay + duration;
  let time = 0,
    previous = 0,
    accumulator = 0,
    slowFrames = 0,
    stopped = false,
    scriptedRake = true;
  const center = { x: sand.width / 2, y: sand.height / 2 };
  let keyboard = { ...center };
  function rakeIntro(old, t) {
    for (let ring = 0; ring < ringCount; ring++) {
      const r = 12 + ring * 15,
        start = ring * delay;
      const a = Math.max(0, Math.min(1, (old - start) / duration)),
        b = Math.max(0, Math.min(1, (t - start) / duration));
      if (b <= a) continue;
      const angle = (u) => (1 - Math.pow(1 - u, 3)) * Math.PI * 2;
      const steps = Math.ceil(((angle(b) - angle(a)) * r) / 0.65);
      for (let i = 1; i <= steps; i++) {
        const theta = angle(a) + ((angle(b) - angle(a)) * i) / steps;
        sand.tool(
          center.x + r * Math.cos(theta),
          center.y + r * Math.sin(theta),
          2.3,
        );
      }
    }
  }
  if (reduced.matches) {
    rakeIntro(0, introEnd);
    for (let i = 0; i < 60; i++) sand.settle();
    scriptedRake = false;
  }
  function step(dt) {
    const old = time;
    time += dt;
    if (scriptedRake && old < introEnd) rakeIntro(old, time);
    input.consume(dt, (a, b, duration) => sand.stroke(a, b, 2.3, duration));
    sand.settle(dt);
  }
  function frame(now) {
    if (stopped) return;
    const elapsed = previous ? Math.min((now - previous) / 1000, 0.08) : 0;
    previous = now;
    if (!document.hidden) {
      if (elapsed > 0.025) {
        if (++slowFrames > 90) {
          view.reduceQuality();
          slowFrames = 0;
        }
      } else slowFrames = Math.max(0, slowFrames - 1);
      accumulator += elapsed;
      let steps = 0;
      while (accumulator >= 1 / 60 && steps++ < 4) {
        step(1 / 60);
        accumulator -= 1 / 60;
      }
      if (steps > 4) accumulator = 0;
      view.render(time, reduced.matches);
    }
    requestAnimationFrame(frame);
  }
  requestAnimationFrame(frame);
  canvas.addEventListener("pointerdown", (e) => {
    if (e.button !== 0 || stopped) return;
    scriptedRake = false;
    input.begin(view.point(e.clientX, e.clientY), e.timeStamp);
    canvas.setPointerCapture(e.pointerId);
    canvas.focus({ preventScroll: true });
  });
  canvas.addEventListener("pointermove", (e) => {
    for (const sample of e.getCoalescedEvents?.().length
      ? e.getCoalescedEvents()
      : [e])
      input.move(view.point(sample.clientX, sample.clientY), sample.timeStamp);
  });
  for (const name of ["pointerup", "pointercancel", "lostpointercapture"])
    canvas.addEventListener(name, () => input.end());
  canvas.addEventListener("keydown", (e) => {
    const moves = {
      ArrowLeft: [-3, 0],
      ArrowRight: [3, 0],
      ArrowUp: [0, 3],
      ArrowDown: [0, -3],
    };
    if (!moves[e.key] || stopped) return;
    e.preventDefault();
    scriptedRake = false;
    const [dx, dy] = moves[e.key],
      next = {
        x: Math.max(0, Math.min(sand.width - 1, keyboard.x + dx)),
        y: Math.max(0, Math.min(sand.height - 1, keyboard.y + dy)),
      };
    input.segments.push({ a: keyboard, b: next, duration: 0.06, used: 0 });
    keyboard = next;
  });
  new ResizeObserver(() => {
    view.resize();
    input.clear();
  }).observe(canvas);
  document.addEventListener("visibilitychange", () => {
    previous = 0;
    accumulator = 0;
    input.clear();
  });
  reduced.addEventListener("change", () => {
    if (reduced.matches) {
      sand.px.fill(0);
      sand.py.fill(0);
      scriptedRake = false;
    }
  });
  canvas.addEventListener("webglcontextlost", (e) => {
    e.preventDefault();
    stopped = true;
    input.clear();
    fallback("Graphics context lost");
  });
  // Expose diagnostics and deterministic stepping for local browser checks.
  if (new URLSearchParams(location.search).has("debug"))
    window.gardenDebug = {
      sand,
      view,
      input,
      step,
      snapshot: () => ({
        time,
        volume: sand.volume(),
        drawCalls: view.renderer.info.render.calls,
      }),
    };
} catch (error) {
  fallback(error);
}
