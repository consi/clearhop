// The heights of the objects are a grid with cells of 2 m or more. This makes outlines of buildings and crowns of trees from it.

export type Pt = [number, number];

export const BUILDING = 4; // land cover class
const LOWEST = 200; // cm, a lower object is not a building or a tree

/**
 * A tile never knows its neighbours, but objects cross the edges. So Shaper joins the heights of a tile and the tiles around it, and
 * all functions here work on such a window. The same object gives the same shape in each tile that it touches, so no edge is visible.
 */

/** Building is one roof: its outlines in m from the north-west corner of the tile (the outer one first), and its height in m. */
export interface Building { rings: Pt[][]; height: number; axis?: number }

/** trace returns the borders of the cells with the given label. The points are in the middle of the cell sides, so slanted walls have small steps. */
function trace(label: Int32Array, n: number, id: number, box: [number, number, number, number]): Pt[][] {
  const [x0, y0, x1, y1] = box, is = (x: number, y: number) => x >= 0 && y >= 0 && x < n && y < n && label[y * n + x] === id;
  // Each side of a cell on the border is a step. The cell is on the right side of it.
  const next = new Map<number, number[]>(), w = n + 1;
  const add = (ax: number, ay: number, bx: number, by: number) => {
    const k = ay * w + ax, l = next.get(k);
    if (l) l.push(by * w + bx);
    else next.set(k, [by * w + bx]);
  };
  for (let y = y0; y <= y1; y++) {
    for (let x = x0; x <= x1; x++) {
      if (!is(x, y)) continue;
      if (!is(x, y - 1)) add(x, y, x + 1, y);
      if (!is(x + 1, y)) add(x + 1, y, x + 1, y + 1);
      if (!is(x, y + 1)) add(x + 1, y + 1, x, y + 1);
      if (!is(x - 1, y)) add(x, y + 1, x, y);
    }
  }
  const rings: Pt[][] = [];
  for (const [start] of next) {
    while (next.get(start)?.length) {
      const ring: Pt[] = [];
      let at = start, dx = 0, dy = 0;
      do {
        const l = next.get(at)!;
        // Where two cells touch at a corner, turn right, so the parts stay separate.
        let pick = 0;
        if (l.length > 1) pick = Math.max(0, l.findIndex((to) => (to % w) - (at % w) === -dy && Math.floor(to / w) - Math.floor(at / w) === dx));
        const to = l.splice(pick, 1)[0], ax = at % w, ay = Math.floor(at / w), bx = to % w, by = Math.floor(to / w);
        [dx, dy] = [bx - ax, by - ay];
        ring.push([(ax + bx) / 2, (ay + by) / 2]);
        at = to;
      } while (at !== start && next.get(at)?.length);
      if (ring.length > 3) rings.push(ring);
    }
  }
  return rings;
}

export function area(p: Pt[]): number {
  let s = 0;
  for (let i = 0; i < p.length; i++) {
    const a = p[i], b = p[(i + 1) % p.length];
    s += a[0] * b[1] - b[0] * a[1];
  }
  return s / 2;
}

/** simplify removes the points of a ring that are nearer than the limit to the line between the points that stay. */
export function simplify(p: Pt[], limit: number): Pt[] {
  let a = 0, b = 0, most = -1;
  for (let i = 0; i < p.length; i++) {
    const d = Math.hypot(p[i][0] - p[0][0], p[i][1] - p[0][1]);
    if (d > most) [most, b] = [d, i];
  }
  for (let i = 0, far = -1; i < p.length; i++) { // two points with a large distance are probably corners
    const d = Math.hypot(p[i][0] - p[b][0], p[i][1] - p[b][1]);
    if (d > far) [far, a] = [d, i];
  }
  const keep = new Uint8Array(p.length);
  keep[a] = keep[b] = 1;
  const work: Pt[] = [[a, b], [b, a + p.length]];
  if (b < a) [work[0], work[1]] = [[b, a], [a, b + p.length]];
  while (work.length) {
    const [i, j] = work.pop()!, u = p[i % p.length], v = p[j % p.length], len = Math.hypot(v[0] - u[0], v[1] - u[1]) || 1;
    let worst = limit, at = -1;
    for (let k = i + 1; k < j; k++) {
      const q = p[k % p.length], d = Math.abs((v[0] - u[0]) * (q[1] - u[1]) - (v[1] - u[1]) * (q[0] - u[0])) / len;
      if (d > worst) [worst, at] = [d, k];
    }
    if (at < 0) continue;
    keep[at % p.length] = 1;
    work.push([i, at], [at, j]);
  }
  return p.filter((_, i) => keep[i]);
}

/** direction returns the main direction of the walls in radians, from 0 to 90 degrees, and how clear it is, from 0 to 1. */
export function direction(p: Pt[]): [number, number] {
  let x = 0, y = 0, sum = 0;
  for (let i = 0; i < p.length; i++) {
    const a = p[i], b = p[(i + 1) % p.length], dx = b[0] - a[0], dy = b[1] - a[1], l = Math.hypot(dx, dy), t = 4 * Math.atan2(dy, dx);
    x += l * l * Math.cos(t); // long walls are more exact
    y += l * l * Math.sin(t);
    sum += l * l;
  }
  return [(Math.atan2(y, x) / 4 + Math.PI / 2) % (Math.PI / 2), Math.hypot(x, y) / (sum || 1)];
}

/** plain removes the steps of a wall: short sides whose neighbours go in the same direction. */
function plain(p: Pt[], short: number): Pt[] {
  for (let again = true; again && p.length > 4; ) {
    again = false;
    let at = -1, least = short;
    for (let i = 0; i < p.length; i++) {
      const o = p[(i + p.length - 1) % p.length], a = p[i], b = p[(i + 1) % p.length], c = p[(i + 2) % p.length], l = Math.hypot(b[0] - a[0], b[1] - a[1]);
      const dx = a[0] - o[0], dy = a[1] - o[1], ex = c[0] - b[0], ey = c[1] - b[1];
      if (l < least && dx * ex + dy * ey > 0.9 * Math.hypot(dx, dy) * Math.hypot(ex, ey)) [at, least] = [i, l];
    }
    if (at < 0) break;
    // The two walls become one line through the middle of the step.
    const n = p.length, o = p[(at + n - 1) % n], a = p[at], b = p[(at + 1) % n], c = p[(at + 2) % n];
    const v = Math.hypot(a[0] - o[0], a[1] - o[1]), w = Math.hypot(c[0] - b[0], c[1] - b[1]), ux = (a[0] - o[0]) / v, uy = (a[1] - o[1]) / v;
    const off = (b[0] - a[0]) * -uy + (b[1] - a[1]) * ux, k = off * (w / (v + w)), m = -off * (v / (v + w));
    const before: Pt = [o[0] - uy * k, o[1] + ux * k], after: Pt = [c[0] - uy * m, c[1] + ux * m];
    p = p.map((q, i): Pt => (i === (at + n - 1) % n ? before : i === (at + 2) % n ? after : q)).filter((_, i) => i !== at && i !== (at + 1) % n);
    again = true;
  }
  return p;
}

/** square turns the walls that are almost parallel to the main direction, so the corners have 90 degrees. */
export function square(p: Pt[], axis: number): Pt[] {
  interface Line { a: number; c: number; w: number; snap: boolean } // angle, distance from the origin, length
  const lines: Line[] = [];
  for (let i = 0; i < p.length; i++) {
    const a = p[i], b = p[(i + 1) % p.length], t = Math.atan2(b[1] - a[1], b[0] - a[0]), w = Math.hypot(b[0] - a[0], b[1] - a[1]);
    const turn = Math.round((t - axis) / (Math.PI / 2)), to = axis + (turn * Math.PI) / 2, snap = Math.abs(t - to) < 0.42, u = snap ? to : t;
    const x = (a[0] + b[0]) / 2, y = (a[1] + b[1]) / 2, c = y * Math.cos(u) - x * Math.sin(u), last = lines[lines.length - 1];
    if (last && snap && last.snap && Math.cos(last.a - u) > 0.99) { // the same wall
      last.c = (last.c * last.w + c * w) / (last.w + w);
      last.w += w;
    } else lines.push({ a: u, c, w, snap });
  }
  const f = lines[0], l = lines[lines.length - 1];
  if (lines.length > 3 && f.snap && l.snap && Math.cos(f.a - l.a) > 0.99) {
    f.c = (f.c * f.w + l.c * l.w) / (f.w + l.w);
    lines.pop();
  }
  const o: Pt[] = [];
  for (let i = 0; i < lines.length; i++) {
    const u = lines[i], v = lines[(i + 1) % lines.length], det = Math.sin(v.a - u.a);
    if (Math.abs(det) < 0.2) return p;
    o.push([(u.c * Math.cos(v.a) - v.c * Math.cos(u.a)) / det, (u.c * Math.sin(v.a) - v.c * Math.sin(u.a)) / det]);
  }
  const before = area(p), after = area(o);
  return o.length > 2 && after / before > 0.75 && after / before < 1.3 ? o : p;
}

/** frame returns the smallest rectangle around a ring with sides in the main direction, and its area. */
export function frame(p: Pt[], axis: number): { at: (u: number, w: number) => Pt; u: Pt; w: Pt; area: number } {
  const c = Math.cos(axis), s = Math.sin(axis), u: Pt = [Infinity, -Infinity], w: Pt = [Infinity, -Infinity];
  for (const [x, y] of p) {
    const a = x * c + y * s, b = y * c - x * s;
    u[0] = Math.min(u[0], a);
    u[1] = Math.max(u[1], a);
    w[0] = Math.min(w[0], b);
    w[1] = Math.max(w[1], b);
  }
  return { at: (a, b) => [a * c - b * s, a * s + b * c], u, w, area: (u[1] - u[0]) * (w[1] - w[0]) };
}

/** straighten gives a ring walls with 90 degrees between them. Most houses are a rectangle. */
function straighten(p: Pt[], axis: number): Pt[] {
  const f = frame(p, axis), size = Math.abs(area(p));
  if (size > 0.8 * f.area) { // the steps of the grid are outside the real walls and inside them
    const a = f.u[1] - f.u[0], b = f.w[1] - f.w[0], d = (a + b - Math.sqrt((a - b) ** 2 + 4 * size)) / 4;
    const r = [f.at(f.u[0] + d, f.w[0] + d), f.at(f.u[1] - d, f.w[0] + d), f.at(f.u[1] - d, f.w[1] - d), f.at(f.u[0] + d, f.w[1] - d)];
    return area(p) > 0 ? r : r.reverse();
  }
  return square(plain(square(p, axis), 1.7), axis);
}

/**
 * buildings finds the roofs. The window has n x n cells with the height in cm times 2, plus 1 for the land cover "building". The
 * tile starts after apron cells. The result has the buildings that touch the tile, and used marks the cells of all buildings.
 */
export function buildings(v: Uint16Array, n: number, cell: number, apron: number): { list: Building[]; used: Uint8Array } {
  const used = new Uint8Array(n * n), list: Building[] = [], low = 2 * LOWEST;
  let last: number[] = []; // the cells of the last step
  for (let i = 0; i < n * n; i++) if (v[i] & 1 && v[i] >= low) last.push(i);
  if (!last.length) return { list, used };
  const label = new Int32Array(n * n);
  for (const i of last) label[i] = -1;
  // The land cover has cells of 4 m, so the edges come from the heights: a high cell beside a building belongs to it.
  for (let step = 0; step < (cell > 2 ? 1 : 2); step++) {
    const more: number[] = [];
    // Only the last new cells can add others. The cells around them get their label after the step, so a step is one cell wide.
    for (const j of last) {
      for (const i of [j - n, j - 1, j + 1, j + n]) {
        if (i >= n && i < n * n - n && !label[i] && v[i] >= low && v[i] > 0.55 * v[j] && v[i] < 1.5 * v[j]) more.push(i);
      }
    }
    for (const i of more) label[i] = -1;
    last = more;
  }
  let id = 0;
  for (let s = label.indexOf(-1); s >= 0; s = label.indexOf(-1, s + 1)) {
    id++;
    const cells = [s], box: [number, number, number, number] = [n, n, 0, 0];
    label[s] = id;
    for (let k = 0; k < cells.length; k++) { // the list grows until it has the complete building
      const i = cells[k], x = i % n, y = (i - x) / n;
      if (x < box[0]) box[0] = x;
      if (y < box[1]) box[1] = y;
      if (x > box[2]) box[2] = x;
      if (y > box[3]) box[3] = y;
      if (x > 0 && label[i - 1] === -1) { label[i - 1] = id; cells.push(i - 1); }
      if (x < n - 1 && label[i + 1] === -1) { label[i + 1] = id; cells.push(i + 1); }
      if (y > 0 && label[i - n] === -1) { label[i - n] = id; cells.push(i - n); }
      if (y < n - 1 && label[i + n] === -1) { label[i + n] = id; cells.push(i + n); }
    }
    if (cells.length * cell * cell < 20) continue;
    for (const i of cells) used[i] = 1;
    const reach = Math.ceil(SHADOW / cell) + 1; // the shadow goes to the south-east
    if (box[2] + reach < apron || box[3] + reach < apron || box[0] > n - apron || box[1] > n - apron) continue;
    const heights = new Uint16Array(cells.length);
    for (let k = 0; k < cells.length; k++) heights[k] = v[cells[k]] >> 1;
    heights.sort();
    const cut = box[0] === 0 || box[1] === 0 || box[2] === n - 1 || box[3] === n - 1;
    const rings = trace(label, n, id, box).map((r) => simplify(r, cell > 2 ? 0.7 : 0.95)).filter((r) => r.length > 2 && Math.abs(area(r)) > 3);
    if (!rings.length) continue;
    rings.sort((a, b) => Math.abs(area(b)) - Math.abs(area(a)));
    const [axis, clear] = direction(rings[0]), straight = !cut && clear > 0.45;
    list.push({ rings: rings.map((r) => (straight ? straighten(r, axis) : r).map(([x, y]): Pt => [(x - apron) * cell, (y - apron) * cell])), height: heights[heights.length >> 1] / 100, axis: straight ? axis : undefined });
  }
  return { list, used };
}

/** The numbers of a crown: x and y in m times scale, radius in m times scale, and the height in dm times 4 plus a tone from 0 to 2. */
export const CROWN = 4;
/** More than the radius of the largest crown and its shadow, m. */
const REACH = 13;

/** trees puts a crown on each highest place of the objects that are not buildings. The low ones come first. It removes the buildings from v. */
export function trees(v: Uint16Array, n: number, cell: number, apron: number, used: Uint8Array, scale: number, east = 0, south = 0): Int16Array {
  const low = 2 * LOWEST, edge = Math.min(apron - 2, Math.ceil(REACH / cell)), from = apron - edge, to = n - from;
  for (let i = 0; i < n * n; i++) if (used[i]) v[i] = 0;
  const at: number[] = [];
  for (let y = from; y < to; y++) {
    for (let x = from, i = y * n + x; x < to; x++, i++) {
      if (v[i] < low) continue;
      // The last bit is not a part of the height. A cell of the same height counts only if it is in the west or in the north.
      const a = v[i] & ~1, b = a + 1;
      if (a > v[i - 1] && b >= v[i + 1] && a > v[i - n] && b >= v[i + n] && a > v[i - n - 1] && a > v[i - n + 1] && b >= v[i + n - 1] && b >= v[i + n + 1]) at.push((a / 2) * n * n + i);
    }
  }
  const sorted = Float64Array.from(at).sort(), o = new Int16Array(at.length * CROWN); // the height comes first, then the place
  for (let k = 0; k < sorted.length; k++) {
    const i = sorted[k] % (n * n), x = i % n, y = (i - x) / n, a = v[i] >> 1;
    // The place moves to the side with the higher neighbours, so the crowns are not on a grid.
    const dx = ((v[i + 1] >> 1) - (v[i - 1] >> 1)) / (2 * a), dy = ((v[i + n] >> 1) - (v[i - n] >> 1)) / (2 * a), r = Math.min(5, Math.max(1.5, 1.1 + a / 700)) * Math.max(1, cell / 2.6);
    const gx = x - apron + east, gy = y - apron + south; // the tone must be equal in all tiles, so it comes from the place in the country
    o[k * CROWN] = (x - apron + 0.5 + dx) * cell * scale;
    o[k * CROWN + 1] = (y - apron + 0.5 + dy) * cell * scale;
    o[k * CROWN + 2] = r * scale;
    o[k * CROWN + 3] = (Math.min(800, Math.round(a / 10)) << 2) | (((gx * 7 + gy * 13) % 3 + 3) % 3);
  }
  return o;
}

/** The light comes from the north-west, as in the relief. */
const LIGHT = -Math.PI * 0.75;
const SHADOW = 12;

/** The triangles of the buildings: x and y in m, and the light from 0 to 255, where 128 is no change. */
export interface Roofs {
  data: Float32Array;
  /** the numbers of points: shadows on the ground, then the areas (a point is in a roof if an odd number of triangles covers it), then faces and edges */
  shadows: number;
  areas: number;
  faces: number;
}

export function roofs(list: Building[], thin: number): Roofs {
  const shadows: number[] = [], areas: number[] = [], faces: number[] = [];
  const quad = (o: number[], a: Pt, b: Pt, c: Pt, d: Pt, light: number) => o.push(a[0], a[1], light, b[0], b[1], light, c[0], c[1], light, a[0], a[1], light, c[0], c[1], light, d[0], d[1], light);
  for (const b of list) {
    const s = Math.min(SHADOW, b.height * 0.45) * Math.SQRT1_2, outer = b.rings[0];
    for (const r of b.rings) {
      for (let i = 0; i < r.length; i++) {
        const p = r[i], q = r[(i + 1) % r.length];
        quad(shadows, p, q, [q[0] + s, q[1] + s], [p[0] + s, p[1] + s], 62);
        if (i && i < r.length - 1) areas.push(r[0][0], r[0][1], 0, p[0], p[1], 0, q[0], q[1], 0);
      }
    }
    const lit = (a: number) => 134 + 58 * Math.cos(a - LIGHT);
    if (b.axis !== undefined) {
      const f = frame(outer, b.axis), at = f.at, [u0, u1] = f.u, [w0, w1] = f.w, du = u1 - u0, dw = w1 - w0, short = Math.min(du, dw);
      if (b.rings.length === 1 && Math.abs(area(outer)) > 0.82 * f.area && short > 4 && short < 17 && b.height < 16) { // two sides and a ridge on the long axis
        const um = (u0 + u1) / 2, wm = (w0 + w1) / 2;
        if (du >= dw) {
          quad(faces, at(u0, w0), at(u1, w0), at(u1, wm), at(u0, wm), lit(b.axis - Math.PI / 2));
          quad(faces, at(u0, wm), at(u1, wm), at(u1, w1), at(u0, w1), lit(b.axis + Math.PI / 2));
        } else {
          quad(faces, at(u0, w0), at(um, w0), at(um, w1), at(u0, w1), lit(b.axis + Math.PI));
          quad(faces, at(um, w0), at(u1, w0), at(u1, w1), at(um, w1), lit(b.axis));
        }
        continue;
      }
    }
    const wide = Math.max(Math.min(1.1, Math.sqrt(Math.abs(area(outer))) / 8), thin); // a flat roof with an edge
    for (const r of b.rings) {
      const turn = area(r) > 0 ? -1 : 1;
      for (let i = 0; i < r.length; i++) {
        const p = r[i], q = r[(i + 1) % r.length], l = Math.hypot(q[0] - p[0], q[1] - p[1]) || 1, x = (-(q[1] - p[1]) / l) * wide, y = ((q[0] - p[0]) / l) * wide;
        const a = Math.atan2(q[1] - p[1], q[0] - p[0]) + (turn * Math.PI) / 2;
        quad(faces, [p[0] + x, p[1] + y], [q[0] + x, q[1] + y], [q[0] - x, q[1] - y], [p[0] - x, p[1] - y], 138 + 80 * Math.cos(a - LIGHT) * (r === outer ? 1 : -1));
      }
    }
  }
  const data = new Float32Array(shadows.length + areas.length + faces.length);
  data.set(shadows);
  data.set(areas, shadows.length);
  data.set(faces, shadows.length + areas.length);
  return { data, shadows: shadows.length / 3, areas: areas.length / 3, faces: faces.length / 3 };
}

/** Shapes has all that the graphics processor needs for the objects of a tile. */
export interface Shapes {
  level: number;
  x: number;
  y: number;
  roofs: Roofs;
  crowns: Int16Array;
  /** the cells below the crowns with one more cell on each side; 255 = trees */
  canopy: Uint8Array;
  canopySize: number;
}

/** crownScale is the number of steps in a metre for the positions of the crowns. */
export const crownScale = (level: number) => 2 ** (6 - level);

/** Cells are the heights and buildings of one tile, see buildings; nothing if it has no objects. */
export interface Cells { level: number; x: number; y: number; data?: Uint16Array }

const EDGE = 128; // m around the tile. A building up to this size is complete in the window of each tile that it touches.

/** shape makes the shapes of a tile. The function get returns the tiles around it. */
export function shape(t: Cells, get: (x: number, y: number) => Cells | undefined): Shapes {
  const cell = 2 ** Math.max(1, t.level), core = (256 * 2 ** t.level) / cell, apron = EDGE / cell, n = core + 2 * apron, v = new Uint16Array(n * n);
  for (let dy = -1; dy <= 1; dy++) {
    for (let dx = -1; dx <= 1; dx++) {
      const d = (dx || dy ? get(t.x + dx, t.y - dy) : t)?.data; // rows go to the south
      if (!d) continue;
      const x0 = dx < 0 ? core - apron : 0, w = dx ? apron : core, y0 = dy < 0 ? core - apron : 0, h = dy ? apron : core;
      const px = dx < 0 ? 0 : dx ? apron + core : apron, py = dy < 0 ? 0 : dy ? apron + core : apron;
      for (let y = 0; y < h; y++) v.set(d.subarray((y0 + y) * core + x0, (y0 + y) * core + x0 + w), (py + y) * n + px);
    }
  }
  const { list, used } = buildings(v, n, cell, apron), crowns = trees(v, n, cell, apron, used, crownScale(t.level), t.x * core, -t.y * core);
  const m = core + 2, canopy = new Uint8Array(m * m);
  for (let y = 0, j = 0; y < m; y++) {
    for (let i = (y + apron - 1) * n + apron - 1, end = i + m; i < end; i++, j++) if (v[i] >= 2 * LOWEST) canopy[j] = 255; // trees removed the buildings
  }
  return { level: t.level, x: t.x, y: t.y, roofs: roofs(list, 2 ** t.level * 0.6), crowns, canopy, canopySize: m };
}
