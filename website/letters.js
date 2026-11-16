import * as THREE from "./vendor/three.module.js";
import RAPIER from "./vendor/rapier.mjs";
import { GRAVITY } from "./sand.js";
export const LETTER_DEPTH = 1.2;

export function glyphShape(glyph, size = 25) {
  const path = new THREE.ShapePath();
  for (const c of glyph.commands) {
    if (c.type === "M") path.moveTo(c.x * size, -c.y * size);
    if (c.type === "L") path.lineTo(c.x * size, -c.y * size);
    if (c.type === "Q")
      path.quadraticCurveTo(c.x1 * size, -c.y1 * size, c.x * size, -c.y * size);
    if (c.type === "C")
      path.bezierCurveTo(
        c.x1 * size,
        -c.y1 * size,
        c.x2 * size,
        -c.y2 * size,
        c.x * size,
        -c.y * size,
      );
    if (c.type === "Z") path.currentPath.closePath();
  }
  return path.toShapes(false);
}
function sampleTriangle(a, b, c, samples) {
  const area =
    Math.abs((b.x - a.x) * (c.y - a.y) - (b.y - a.y) * (c.x - a.x)) / 2;
  if (area < 1e-7) return;
  const edges = [
    a.distanceToSquared(b),
    b.distanceToSquared(c),
    c.distanceToSquared(a),
  ];
  const longest = Math.max(...edges);
  if (longest > 2.25) {
    if (edges[0] === longest) {
      const m = a.clone().lerp(b, 0.5);
      sampleTriangle(a, m, c, samples);
      sampleTriangle(m, b, c, samples);
    } else if (edges[1] === longest) {
      const m = b.clone().lerp(c, 0.5);
      sampleTriangle(a, b, m, samples);
      sampleTriangle(a, m, c, samples);
    } else {
      const m = c.clone().lerp(a, 0.5);
      sampleTriangle(a, b, m, samples);
      sampleTriangle(m, b, c, samples);
    }
  } else
    samples.push({
      point: a
        .clone()
        .add(b)
        .add(c)
        .multiplyScalar(1 / 3),
      area,
    });
}

export class Letters {
  static async create(sand, glyphs, scene) {
    await RAPIER.init();
    return new Letters(sand, glyphs, scene);
  }
  constructor(sand, glyphs, scene) {
    this.sand = sand;
    this.items = [];
    this.world = new RAPIER.World({ x: 0, y: 0, z: -GRAVITY });
    this.world.timestep = 1 / 120;
    const base = this.world.createRigidBody(RAPIER.RigidBodyDesc.fixed());
    this.world.createCollider(
      RAPIER.ColliderDesc.cuboid(
        sand.width / 2,
        sand.height / 2,
        0.5,
      ).setTranslation(sand.width / 2, sand.height / 2, -0.5),
      base,
    );
    for (const [x, y, hx, hy] of [
      [-1, sand.height / 2, 1, sand.height / 2],
      [sand.width + 1, sand.height / 2, 1, sand.height / 2],
      [sand.width / 2, -1, sand.width / 2, 1],
      [sand.width / 2, sand.height + 1, sand.width / 2, 1],
    ])
      this.world.createCollider(
        RAPIER.ColliderDesc.cuboid(hx, hy, 60).setTranslation(x, y, 55),
        base,
      );
    const size = 12,
      gap = 9,
      wordWidth =
        [..."ZenLoop"].reduce((n, c) => n + glyphs[c].advance * size + gap, 0) -
        gap;
    let cursor = (sand.width - wordWidth) / 2;
    const material = new THREE.MeshStandardMaterial({
      color: 0x354033,
      roughness: 0.82,
      metalness: 0,
    });
    for (const [index, char] of [..."ZenLoop"].entries()) {
      const shapes = glyphShape(glyphs[char], size),
        flat = new THREE.ShapeGeometry(shapes, 8);
      flat.computeBoundingBox();
      const center = flat.boundingBox.getCenter(new THREE.Vector3());
      flat.translate(-center.x, -center.y, 0);
      const geom = new THREE.ExtrudeGeometry(shapes, {
        depth: LETTER_DEPTH,
        bevelEnabled: true,
        bevelThickness: 0.03,
        bevelSize: 0.025,
        bevelSegments: 2,
        curveSegments: 8,
        steps: 1,
      });
      geom.translate(-center.x, -center.y, -LETTER_DEPTH / 2);
      const mesh = new THREE.Mesh(geom, material);
      mesh.castShadow = mesh.receiveShadow = true;
      mesh.visible = false;
      scene?.add(mesh);
      const body = this.world.createRigidBody(
        RAPIER.RigidBodyDesc.dynamic()
          .setLinearDamping(0.1)
          .setAngularDamping(0.8)
          .setCcdEnabled(true),
      );
      const positions = flat.attributes.position,
        indexes = flat.index.array,
        samples = [];
      let area = 0;
      for (let i = 0; i < indexes.length; i += 3) {
        const triangle = [0, 1, 2].map((j) =>
          new THREE.Vector3().fromBufferAttribute(positions, indexes[i + j]),
        );
        sampleTriangle(...triangle, samples);
        const verts = [];
        for (const z of [-LETTER_DEPTH / 2, LETTER_DEPTH / 2])
          for (const p of triangle) verts.push(p.x, p.y, z);
        const desc = RAPIER.ColliderDesc.convexHull(new Float32Array(verts));
        if (desc)
          this.world.createCollider(
            desc.setDensity(0.12).setFriction(0.85).setRestitution(0.06),
            body,
          );
      }
      for (const s of samples) area += s.area;
      body.setEnabled(false);
      const target = {
        x: cursor + center.x,
        y: sand.height / 2 - size * 0.355 + center.y,
        z: 6 + LETTER_DEPTH / 2 - 0.35,
      };
      const item = {
        char,
        index,
        mesh,
        body,
        samples,
        area,
        target,
        active: false,
        age: 0,
      };
      this.items.push(item);
      cursor += glyphs[char].advance * size + gap;
      flat.dispose();
    }
    this.point = new THREE.Vector3();
    this.rotation = new THREE.Quaternion();
  }
  release(index, settled = false) {
    const item = this.items[index];
    if (item.active) return;
    item.active = true;
    item.mesh.visible = true;
    item.body.setEnabled(true);
    const sign = index % 2 ? 1 : -1;
    item.body.setTranslation(
      { ...item.target, z: settled ? item.target.z : 19 + index * 0.35 },
      true,
    );
    item.body.setRotation(
      settled
        ? { x: 0, y: 0, z: 0, w: 1 }
        : new THREE.Quaternion().setFromEuler(
            new THREE.Euler(0.025 * sign, 0.035 * sign, 0.012 * sign),
          ),
      true,
    );
    item.body.setLinvel(
      settled ? { x: 0, y: 0, z: 0 } : { x: sign * 1.1, y: 0.6, z: -7 },
      true,
    );
    item.body.setAngvel(
      settled
        ? { x: 0, y: 0, z: 0 }
        : { x: -sign * 0.04, y: sign * 0.05, z: -sign * 0.015 },
      true,
    );
    this.sync();
  }
  releaseAllSettled() {
    for (let i = 0; i < this.items.length; i++) this.release(i, true);
  }
  sync() {
    for (const i of this.items)
      if (i.active) {
        i.mesh.position.copy(i.body.translation());
        i.mesh.quaternion.copy(i.body.rotation());
      }
  }
  sample(item, sample, side = -1) {
    this.rotation.copy(item.body.rotation());
    return this.point
      .copy(sample.point)
      .setZ((side * LETTER_DEPTH) / 2)
      .applyQuaternion(this.rotation)
      .add(item.body.translation());
  }
  refreshCeilings() {
    const sand = this.sand;
    sand.ceilings.fill(Infinity);
    for (const item of this.items)
      if (item.active)
        for (const sample of item.samples) {
          const point = this.sample(item, sample),
            k = sand.index(point.x, point.y);
          // A shallow compliant contact lets the letter visibly embed in the bed.
          if (point.z < sand.bed[k] + 0.7)
            sand.ceilings[k] = Math.min(
              sand.ceilings[k],
              Math.max(0, point.z + 0.4),
            );
        }
  }
  step(dt) {
    for (let sub = 0; sub < 2; sub++) {
      const step = dt / 2;
      this.world.timestep = step;
      for (const item of this.items)
        if (item.active) {
          const body = item.body;
          body.resetForces(false);
          body.resetTorques(false);
          const mass = body.mass();
          for (const sample of item.samples) {
            const point = this.sample(item, sample),
              surface = this.sand.heightAt(point.x, point.y),
              penetration = surface - point.z;
            if (penetration <= 0) continue;
            const v = body.velocityAtPoint(point),
              fraction = sample.area / item.area;
            const upward =
              Math.min(700, Math.max(0, penetration * 185 - v.z * 19)) *
              mass *
              fraction;
            const k = this.sand.index(point.x, point.y),
              bed = this.sand.bed[k];
            const flowX = this.sand.px[k] / Math.max(1, bed),
              flowY = this.sand.py[k] / Math.max(1, bed);
            body.addForceAtPoint(
              {
                x: (flowX * 0.25 - v.x) * mass * fraction * 9,
                y: (flowY * 0.25 - v.y) * mass * fraction * 9,
                z: upward,
              },
              point,
              true,
            );
            const speed = Math.hypot(v.x, v.y),
              energy = Math.max(0, -v.z) + speed * 0.25;
            if (penetration > 0.45 && energy > 2.5) {
              const depth = Math.min(0.12, penetration * 0.8 * step * energy);
              this.sand.impact(
                point.x,
                point.y,
                depth,
                sample.area,
                v.x,
                v.y,
              );
            }
          }
        }
      this.world.step();
    }
    this.refreshCeilings();
    this.sync();
  }
  rake(a, b, duration) {
    const dx = b.x - a.x,
      dy = b.y - a.y,
      length = Math.hypot(dx, dy);
    if (!length) return;
    const speed = Math.min(220, length / duration),
      ux = dx / length,
      uy = dy / length;
    if (speed < 35) return;
    for (const item of this.items)
      if (item.active) {
        let weight = 0,
          px = 0,
          py = 0,
          pz = 0;
        for (const s of item.samples) {
          const p = this.sample(item, s),
            t = Math.max(
              0,
              Math.min(
                1,
                ((p.x - a.x) * dx + (p.y - a.y) * dy) / (length * length),
              ),
            );
          if (Math.hypot(p.x - a.x - dx * t, p.y - a.y - dy * t) > 3 || p.z > 8)
            continue;
          weight += s.area;
          px += p.x * s.area;
          py += p.y * s.area;
          pz += p.z * s.area;
        }
        if (weight) {
          const impulse =
            item.body.mass() *
            Math.min(1, weight / item.area) *
            length *
            Math.min(2, (speed - 35) / 70) *
            0.85;
          item.body.applyImpulseAtPoint(
            { x: ux * impulse, y: uy * impulse, z: impulse * 0.08 },
            { x: px / weight, y: py / weight, z: pz / weight },
            true,
          );
        }
      }
  }
  dispose() {
    this.world.free();
  }
}
