import assert from 'node:assert/strict';
import { test } from 'node:test';
import { area, buildings, CROWN, crownScale, shape, trees, type Cells, type Pt } from './shapes.ts';

const n = 160, cell = 2, apron = 16;
type Field = (x: number, y: number) => number;
/** value is a cell of the window: the height times 2, and 1 for a building in the land cover of 4 m. */
function value(building: Field, tree: Field, x: number, y: number): number {
  const a = Math.floor(x / 4) * 4, b = Math.floor(y / 4) * 4, on = [1, 3].some((i) => [1, 3].some((j) => building(a + i, b + j) > 0));
  return (Math.round(Math.max(building(x, y), tree(x, y))) * 2) | (on ? 1 : 0);
}
function grid(building: Field, tree: Field = () => 0) {
  const at = (i: number) => (i - apron + 0.5) * cell;
  return Uint16Array.from({ length: n * n }, (_, i) => value(building, tree, at(i % n), at(Math.floor(i / n))));
}

test('a turned house has four square corners and the correct size', () => {
  for (const angle of [0, 0.3, 0.7, 1.2]) {
    const c = Math.cos(angle), s = Math.sin(angle), long = 40, short = 16;
    const v = grid((x, y) => {
      const u = (x - 120) * c + (y - 130) * s, w = (y - 130) * c - (x - 120) * s;
      return Math.abs(u) < long / 2 && Math.abs(w) < short / 2 ? 900 : 0;
    });
    const { list } = buildings(v, n, cell, apron);
    assert.equal(list.length, 1);
    const p = list[0].rings[0];
    assert.equal(p.length, 4, `corners at ${angle}: ${p.length}`);
    assert.ok(Math.abs(Math.abs(area(p)) / (long * short) - 1) < 0.15, `area ${area(p)}`);
    for (let i = 0; i < 4; i++) {
      const [a, b, d] = [p[i], p[(i + 1) % 4], p[(i + 2) % 4]], dot = (b[0] - a[0]) * (d[0] - b[0]) + (b[1] - a[1]) * (d[1] - b[1]);
      assert.ok(Math.abs(dot) < 1e-6 * Math.abs(area(p)));
    }
    assert.equal(list[0].height, 9);
  }
});

test('a yard is a hole, and trees are not buildings', () => {
  const v = grid(
    (x, y) => (Math.max(Math.abs(x - 100), Math.abs(y - 100)) < 30 && Math.max(Math.abs(x - 100), Math.abs(y - 100)) > 14 ? 1200 : 0),
    (x, y) => Math.max(0, 1500 - 300 * Math.hypot(x - 201, y - 61)),
  );
  const { list, used } = buildings(v, n, cell, apron);
  assert.equal(list.length, 1);
  assert.equal(list[0].rings.length, 2);
  const t = trees(v, n, cell, apron, used, 32);
  assert.equal(t.length, CROWN);
  assert.ok(Math.hypot(t[0] / 32 - 201, t[1] / 32 - 61) < 2 && t[2] > 32);
});

test('all masks give finite outlines', () => {
  let seed = 1;
  const next = () => ((seed = (seed * 48271) % 2147483647) / 2147483647);
  for (let k = 0; k < 40; k++) {
    const m = 60, v = Uint16Array.from({ length: m * m }, () => (next() < k / 40 ? 400 + 4000 * next() : 0));
    const { list, used } = buildings(v, m, 2, 8);
    for (const b of list) for (const r of b.rings) assert.ok(r.length > 2 && r.every((p: Pt) => Number.isFinite(p[0]) && Number.isFinite(p[1])));
    trees(v, m, 2, 8, used, 32);
  }
});

test('objects on the edge of tiles are equal in all tiles', () => {
  let seed = 7;
  const next = () => ((seed = (seed * 48271) % 2147483647) / 2147483647);
  for (const level of [0, 1, 2]) {
    const size = 256 * 2 ** level, step = 2 ** Math.max(1, level), core = size / step;
    // Houses with trees between them on 2 x 2 tiles, also on the edges. The origin is the corner in the middle.
    const houses = Array.from({ length: 49 }, (_, i) => ({ x: (i % 7 - 3) * 70, y: (Math.floor(i / 7) - 3) * 70, a: next() * 1.5, u: 8 + 12 * next(), w: 5 + 8 * next(), h: 400 + 1200 * next() }));
    const building: Field = (x, y) => houses.find((b) => Math.abs((x - b.x) * Math.cos(b.a) + (y - b.y) * Math.sin(b.a)) < b.u && Math.abs((y - b.y) * Math.cos(b.a) - (x - b.x) * Math.sin(b.a)) < b.w)?.h ?? 0;
    const noise = Array.from({ length: 64 * 64 }, next), tree: Field = (x, y) => { const q = noise[(Math.floor(y / step) & 63) * 64 + (Math.floor(x / step) & 63)]; return q > 0.4 && houses.every((b) => Math.hypot(x - b.x, y - b.y) > 32) ? q * 2500 : 0; };
    const all = new Map<string, Cells>();
    for (const [x, y] of [[4, 5], [5, 5], [4, 4], [5, 4]]) { // the row 5 is north of the row 4
      const west = (x - 5) * size, north = (4 - y) * size;
      all.set(`${x}/${y}`, { level, x, y, data: Uint16Array.from({ length: core * core }, (_, i) => value(building, tree, west + (i % core + 0.5) * step, north + (Math.floor(i / core) + 0.5) * step)) });
    }
    const made = [...all.values()].map((t) => ({ west: (t.x - 5) * size, north: (4 - t.y) * size, s: shape(t, (x, y) => all.get(`${x}/${y}`)) }));
    const k = crownScale(level);
    let shared = 0;
    for (const p of made) {
      for (const q of made) {
        if (p === q) continue;
        // each crown and each roof corner of p that is inside q must be in the list of q, with the same size and light
        const crowns = new Set<string>(), points = q.s.roofs.data, corners = new Set<string>();
        for (let i = 0; i < q.s.crowns.length; i += CROWN) crowns.add([Math.round(q.s.crowns[i] / 4 + (q.west * k) / 4), Math.round(q.s.crowns[i + 1] / 4 + (q.north * k) / 4), q.s.crowns[i + 2], q.s.crowns[i + 3]].join());
        for (let i = 0; i < points.length; i += 3) for (const a of [-1, 0, 1]) for (const b of [-1, 0, 1]) corners.add([Math.round((points[i] + q.west) * 10) + a, Math.round((points[i + 1] + q.north) * 10) + b, Math.round(points[i + 2])].join());
        const inside = (x: number, y: number) => x > q.west && x < q.west + size && y > q.north && y < q.north + size;
        for (let i = 0; i < p.s.crowns.length; i += CROWN) {
          const x = p.s.crowns[i] / k + p.west, y = p.s.crowns[i + 1] / k + p.north;
          if (!inside(x, y)) continue;
          shared++;
          const near = [-1, 0, 1].some((a) => [-1, 0, 1].some((b) => crowns.has([Math.round((x * k) / 4) + a, Math.round((y * k) / 4) + b, p.s.crowns[i + 2], p.s.crowns[i + 3]].join())));
          assert.ok(near, `crown at ${x} ${y}, level ${level}`);
        }
        const r = p.s.roofs.data;
        for (let i = 0; i < r.length; i += 3) {
          const x = r[i] + p.west, y = r[i + 1] + p.north;
          if (!inside(x, y)) continue;
          shared++;
          assert.ok(corners.has([Math.round(x * 10), Math.round(y * 10), Math.round(r[i + 2])].join()), `wall at ${x} ${y}, level ${level}`);
        }
      }
    }
    assert.ok(shared > 50, `${shared} shared objects`);
  }
});
