import type { Camera } from './camera.ts';
import { classes, type Paint } from './palette.ts';
import { EXCESS_UNIT, type Patch } from './types.ts';

/** An antenna from the server. The cuts have the loss for each degree in dB. */
export interface Antenna { name: string; peak: number; width: number; elevation: number; h: Float32Array; v: Float32Array }

/** cutOf reads a cut from a message: numbers of 16 bits in steps of 0.01 dB, or bytes in steps of 0.2 dB from versions before 0.0.5. */
export function cutOf(text: string): Float32Array {
  const b = Uint8Array.from(atob(text), (c) => c.charCodeAt(0));
  return b.length === 720 ? Float32Array.from({ length: 360 }, (_, i) => (b[2 * i] | (b[2 * i + 1] << 8)) * 0.01) : Float32Array.from(b, (v) => v * 0.2);
}

/** All values that the browser applies to the path loss. A change of them needs no new calculation. */
export interface SectorView {
  id: string;
  /** names the path loss: sectors with the same site, height and radius share it */
  key: string;
  e: number;
  n: number;
  azimuth: number;
  tilt: number;
  skew: number;
  antenna: Antenna;
  /** power + gains - losses - threshold: the margin for a path without loss, in the weaker direction, dB */
  budget: number;
  /** receiver threshold, dBm */
  threshold: number;
  /** signal-to-noise ratio that the threshold includes, dB */
  snr: number;
  /** the distance in m at which a path without obstacles has no margin any more; there is no link behind it */
  reach?: number;
  /** the client receives this more than the weaker direction has, dB */
  extra: number;
  /** draw the edge of its circle */
  edge: boolean;
}

/** offset changes a margin to the value of a scale. The signal and its ratio to the noise are at the client. */
const offset = (s: SectorView, mode: Paint['mode']) => (mode === 'signal' ? s.extra + s.threshold : mode === 'snr' ? s.extra + s.snr : 0);

/** Probe has the values of the best sector at one place. */
export interface Probe { id: string; margin: number; signal: number; snr: number }

interface Layer { west: number; north: number; step: number; width: number; height: number; data: Uint16Array; texture?: WebGLTexture; dirty: [number, number]; rows: number }

const layer = (p: Patch): Layer => ({ west: p.west, north: p.north, step: p.step, width: p.width, height: p.height, data: new Uint16Array(2 * p.width * p.height), dirty: [p.height, 0], rows: 0 });
function put(l: Layer, p: Patch) {
  l.rows += p.rows;
  l.data.set(p.data, 2 * p.width * p.first);
  l.dirty = [Math.min(l.dirty[0], p.first), Math.max(l.dirty[1], p.first + p.rows)];
}

export { EXCESS_UNIT };
const EXCESS_START = -40;
/** elevation returns the degrees above the horizontal for a value in a map. See angleCode in web/cover.go. */
export const elevation = (v: number) => ((v - 512) * Math.abs(v - 512) * 90) / (511 * 511);

/** The shader draws this number of sectors on the same mast at one time. */
const MOST_SECTORS = 8;
const vertex = `#version 300 es
uniform vec4 u_place;
uniform vec4 u_ground; // west, north, width, height in m from the site
out vec2 v;
void main() {
  vec2 p = vec2(gl_VertexID & 1, gl_VertexID >> 1);
  v = u_ground.xy + p * u_ground.zw;
  gl_Position = vec4(u_place.xy + p * u_place.zw, 0.0, 1.0);
}`;

// The antenna turns here, with the same formula as link.Mounted.
const fragment = `#version 300 es
precision highp float;
precision highp usampler2D;
in vec2 v; // m from the site: east, south
out vec4 color;
uniform usampler2D u_detail, u_older, u_fine, u_middle, u_coarse;
uniform sampler2D u_cuts;
uniform vec4 u_d, u_e, u_a, u_b, u_c; // for each map: west, north (m from the site, south is positive), 1 / step, width; 0 = no map
uniform vec4 u_sectors[${MOST_SECTORS}]; // for each sector of this mast: azimuth, tilt, skew in radians, budget
uniform int u_rows[${MOST_SECTORS}], u_count; // the first row of its antenna in u_cuts
uniform vec2 u_free; // free space loss at 1 km, dB, and gas loss, dB/km
uniform float u_low, u_steps, u_edge, u_radius, u_pixel;
uniform bool u_sure; // the first map is complete, so a place without a value in it has no data

// at returns the excess loss and the elevation in degrees, mixed from four places, and the part of them that has a value.
vec3 at(usampler2D map, vec4 m) {
  vec2 q = (v - m.xy) * m.z;
  ivec2 i = ivec2(floor(q));
  vec2 f = fract(q);
  vec3 s = vec3(0.0);
  for (int k = 0; k < 4; k++) {
    ivec2 d = ivec2(k & 1, k >> 1), p = i + d;
    if (p.x < 0 || p.y < 0 || p.x >= int(m.w) || p.y >= textureSize(map, 0).y) continue;
    uvec2 t = texelFetch(map, p, 0).rg;
    float w = (d.x == 1 ? f.x : 1.0 - f.x) * (d.y == 1 ? f.y : 1.0 - f.y);
    float y = (float(t.g) - 512.0) / 511.0;
    if (t.r > 0u) s += w * vec3(float(t.r), 90.0 * y * abs(y), 1.0); // the elevation is not linear, so first decode, then mix
  }
  return s;
}
float cut(int row, float angle) {
  float a = mod(degrees(angle), 360.0), i = floor(a);
  return mix(texelFetch(u_cuts, ivec2(int(i) % 360, row), 0).r, texelFetch(u_cuts, ivec2((int(i) + 1) % 360, row), 0).r, a - i);
}
void main() {
  float r = length(v);
  if (r > u_radius) discard;
  vec3 s = vec3(0.0);
  if (u_d.w > 0.0) s = at(u_detail, u_d);
  bool sure = false;
  if (u_sure) {
    vec2 q = (v - u_d.xy) * u_d.z;
    sure = q.x >= 0.0 && q.y >= 0.0 && q.x <= u_d.w - 1.0 && q.y <= float(textureSize(u_detail, 0).y - 1);
  }
  if (sure) { if (s.z < 0.4) s.z = 0.0; }
  else {
  if (s.z < 0.4 && u_e.w > 0.0) s = at(u_older, u_e);
  if (s.z < 0.4 && u_a.w > 0.0) s = at(u_fine, u_a);
  if (s.z < 0.4 && u_b.w > 0.0) s = at(u_middle, u_b);
  if (s.z < 0.4 && u_c.w > 0.0) s = at(u_coarse, u_c);
  }
  float ring = u_edge * (1.0 - smoothstep(0.0, 1.5, abs(u_radius - r) / u_pixel - 0.5)), value = 0.0;
  if (s.z > 0.0) {
    // The loss and the elevation are the same for all sectors of a mast.
    float km = max(r, 1.0) / 1000.0; // the distance is exact for each pixel, so the edges of the colours are smooth on open land
    float loss = u_free.x + 8.685889638 * log(km) + u_free.y * km + ${EXCESS_START}.0 + (s.x / s.z - 1.0) * ${EXCESS_UNIT}, el = radians(s.y / s.z);
    for (int k = 0; k < u_count; k++) {
      vec4 mount = u_sectors[k];
      float most = mount.w - loss;
      if (most < u_low) continue; // the antenna only takes from it, so most places need no trigonometry
      float az = atan(v.x, -v.y) - mount.x;
      vec3 d = vec3(cos(el) * cos(az), cos(el) * sin(az), sin(el));
      float ct = cos(mount.y), st = sin(mount.y), cs = cos(mount.z), ss = sin(mount.z);
      float forward = d.x * ct - d.z * st, up = d.x * st + d.z * ct;
      float right = d.y * cs - up * ss;
      up = up * cs + d.y * ss;
      float m = most - cut(u_rows[k], atan(right, forward)) - cut(u_rows[k] + 1, -asin(clamp(up, -1.0, 1.0)));
      if (m >= u_low) value = max(value, min(255.0, 1.0 + floor((m - u_low) * u_steps)) / 255.0);
    }
  }
  color = vec4(value, ring, 0.0, 1.0);
}`;

// All sectors go into one picture first, where the largest value stays. Then this gives it the colours.
const screen = `#version 300 es
void main() {
  gl_Position = vec4(vec2(gl_VertexID & 1, gl_VertexID >> 1) * 2.0 - 1.0, 0.0, 1.0);
}`;
const paint = `#version 300 es
precision highp float;
out vec4 color;
uniform sampler2D u_value, u_ramp;
uniform float u_opacity;
uniform vec3 u_ring;
void main() {
  vec2 t = texelFetch(u_value, ivec2(gl_FragCoord.xy), 0).rg;
  vec4 o = texelFetch(u_ramp, ivec2(int(t.r * 255.0 + 0.5), 0), 0);
  o.a *= u_opacity;
  o.rgb *= o.a;
  color = mix(o, vec4(u_ring, 1.0), t.g * 0.8);
}`;

/** Detail is a map of a part of the circle. */
interface Detail extends Layer {
  /** the step that the browser asked for; the server can select a larger one */
  asked: number;
  /** a larger number is a later use */
  used: number;
}
const full = (l: Layer) => l.rows >= l.height;
/** The places of all finished detail maps. Each one needs 4 bytes in the memory and 4 bytes in the graphics processor. */
const MOST_PLACES = 6e6;
/** The step of a map can be larger than the useful one by this factor, as in web/cover.go. */
export const STEP_ROUND = 1.42;

/** Grid has the maps of the path loss around one site. */
class Grid {
  layers: (Layer | undefined)[] = [];
  /** maps with more places in a part of the circle, the last used one first. Only the first one can be incomplete. */
  details: Detail[] = [];
  private detailId = 0;
  private id = 0;
  radius = 0;
  /** the loss on a free path: at 1 km in dB, and of the gas in dB/km */
  free = 0;
  gas = 0;

  add(gl: WebGL2RenderingContext, p: Patch, radius: number, asked: number) {
    [this.free, this.gas] = [p.free, p.gas];
    if (p.pass === 3) return this.addDetail(gl, p, asked);
    if (p.id !== this.id) {
      this.clear(gl);
      this.id = p.id;
      this.radius = radius;
    }
    put((this.layers[p.pass] ??= layer(p)), p);
  }
  private addDetail(gl: WebGL2RenderingContext, p: Patch, asked: number) {
    if (p.id < this.detailId) return; // late rows of a calculation that stopped
    if (p.id > this.detailId) {
      this.dropPart(gl);
      this.details.unshift({ ...layer(p), asked, used: 0 });
      this.detailId = p.id;
    }
    const l = this.details[0];
    if (l && !full(l)) put(l, p);
  }
  /** dropPart removes an incomplete detail map. */
  private dropPart(gl: WebGL2RenderingContext) {
    if (this.details[0] && !full(this.details[0])) this.release(gl, this.details.shift());
  }
  /** use puts a finished detail map first, so it is on the screen. */
  use(gl: WebGL2RenderingContext, l: Detail) {
    if (l === this.details[0]) return;
    this.dropPart(gl);
    this.details = [l, ...this.details.filter((x) => x !== l)];
  }
  drop(gl: WebGL2RenderingContext, l: Detail) {
    this.release(gl, l);
    this.details = this.details.filter((x) => x !== l);
  }
  private release(gl: WebGL2RenderingContext, l?: Layer) {
    if (l?.texture) gl.deleteTexture(l.texture);
  }
  clear(gl: WebGL2RenderingContext) {
    for (const l of [...this.layers, ...this.details]) this.release(gl, l);
    this.layers = [];
    this.details = [];
    this.id = 0;
  }
  /** lost forgets the textures after the graphics processor lost them. */
  lost() {
    for (const l of [...this.layers, ...this.details]) {
      if (l) {
        l.texture = undefined;
        l.dirty = [0, l.height];
      }
    }
  }
  /** known returns the coarse, the middle and the fine map. A coarser map than a complete one has no more data, only larger places. */
  known(): (Layer | undefined)[] {
    const best = this.layers.findLastIndex((x) => x && full(x));
    return [0, 1, 2].map((i) => (i >= best ? this.layers[i] : undefined));
  }
  /** value mixes the excess loss and the elevation in degrees of the four places around a point, as the shader does. */
  value(e: number, n: number): [number, number] | undefined {
    const inside = (l: Layer) => e >= l.west && n <= l.north && e <= l.west + (l.width - 1) * l.step && n >= l.north - (l.height - 1) * l.step;
    const l = this.details.find((l) => full(l) && inside(l)) ?? this.complete();
    if (!l) return;
    const x = (e - l.west) / l.step, y = (l.north - n) / l.step, i = Math.floor(x), j = Math.floor(y);
    let loss = 0, angle = 0, sum = 0;
    for (let k = 0; k < 4; k++) {
      const p = i + (k & 1), q = j + (k >> 1), w = (k & 1 ? x - i : 1 - x + i) * (k >> 1 ? y - j : 1 - y + j), at = 2 * (q * l.width + p);
      if (p < 0 || q < 0 || p >= l.width || q >= l.height || !l.data[at]) continue;
      loss += w * l.data[at];
      angle += w * elevation(l.data[at + 1]);
      sum += w;
    }
    return sum >= 0.4 ? [loss / sum, angle / sum] : undefined;
  }
  /** whole returns the best map of a circle around the site: a detail map if it has all of it, because the usual map can be rough. */
  whole(e: number, n: number, r: number): Layer | undefined {
    return this.details.find((l) => full(l) && l.west <= e - r + l.step && l.north >= n + r - l.step && l.west + l.width * l.step >= e + r && l.north - l.height * l.step <= n - r) ?? this.complete();
  }
  /** complete returns the finest map that has all rows. */
  complete() {
    return this.layers.findLast((x) => x && full(x));
  }
}

/** pathLoss is the complete loss between isotropic antennas in dB, from the excess loss in the map. X and Y are m from the site. */
function pathLoss(g: { free: number; gas: number }, loss: number, x: number, y: number): number {
  const km = Math.max(1, Math.hypot(x, y)) / 1000;
  return g.free + 20 * Math.log10(km) + g.gas * km + EXCESS_START + (loss - 1) * EXCESS_UNIT;
}

/**
 * marginOf returns the function for the margin of a sector at a place: x and y are m to the east and to the north, and the loss is
 * the excess loss as in the map, and the angle is the elevation in degrees. It is the same formula as in the shader.
 */
function marginOf(s: SectorView, g: { free: number; gas: number }): (loss: number, angle: number, x: number, y: number) => number {
  const rad = Math.PI / 180;
  const ct = Math.cos(s.tilt * rad), st = Math.sin(s.tilt * rad), cs = Math.cos(s.skew * rad), ss = Math.sin(s.skew * rad);
  const cut = (c: Float32Array, angle: number) => {
    const a = (angle / rad + 720) % 360, i = Math.floor(a);
    return c[i % 360] + (c[(i + 1) % 360] - c[i % 360]) * (a - i);
  };
  return (loss, angle, x, y) => {
    const el = angle * rad, az = Math.atan2(x, y) - s.azimuth * rad, ce = Math.cos(el);
    const dx = ce * Math.cos(az), dy = ce * Math.sin(az), dz = Math.sin(el);
    const forward = dx * ct - dz * st, up = dx * st + dz * ct, right = dy * cs - up * ss, top = up * cs + dy * ss;
    return s.budget - pathLoss(g, loss, x, y) - (cut(s.antenna.h, Math.atan2(right, forward)) + cut(s.antenna.v, -Math.asin(Math.max(-1, Math.min(1, top)))));
  };
}

/** Homes has the buildings around the sites of a plan: for each cell its middle and the number of buildings. */
export interface Homes { e: Float64Array; n: Float64Array; count: Uint16Array }

/** homesOf reads the cells of a message, see homesResult in web/homes.go. */
export async function homesOf(m: { cell: number; cells: string }): Promise<Homes> {
  const z = Uint8Array.from(atob(m.cells), (c) => c.charCodeAt(0));
  const b = new Uint8Array(await new Response(new Blob([z]).stream().pipeThrough(new DecompressionStream('deflate-raw'))).arrayBuffer());
  const e: number[] = [], n: number[] = [], count: number[] = [];
  let at = 0, cell = 0;
  const next = () => {
    let v = 0, k = 1, c;
    do {
      c = b[at++];
      v += (c & 127) * k;
      k *= 128;
    } while (c > 127);
    return v;
  };
  while (at < b.length) {
    cell += next();
    count.push(next());
    const row = Math.floor(cell / 2 ** 20);
    e.push((cell - row * 2 ** 20 + 0.5) * m.cell);
    n.push((row + 0.5) * m.cell);
  }
  return { e: Float64Array.from(e), n: Float64Array.from(n), count: Uint16Array.from(count) };
}

/** Coverage keeps the path loss of all sites and draws the margin of the best sector over the terrain. */
export class Coverage {
  private grids = new Map<string, Grid>();
  private shown = new Map<string, string>(); // for each sector the grid on the screen; it stays until a new one has its first rows
  private calls = new Map<number, { key: string; radius: number; asked: number }>(); // the calculations whose rows are welcome
  private program?: WebGLProgram;
  private painter?: WebGLProgram;
  private at: Record<string, WebGLUniformLocation | null> = {};
  private paintAt: Record<string, WebGLUniformLocation | null> = {};
  /** the cuts of all antennas on the screen, two rows for each */
  private cuts?: { texture: WebGLTexture; antennas: Antenna[] };
  private ramp?: { texture: WebGLTexture; data: Uint8Array };
  private target?: { texture: WebGLTexture; frame: WebGLFramebuffer; width: number; height: number };
  private none?: WebGLTexture; // for the maps that a sector does not have
  private clock = 0;
  /** grows with each change of the maps, so the renderer knows when its picture is old */
  changes = 0;
  /** the noise of the last map */
  noise = 0;
  private noises = new Map<string, number>();
  /** noiseOf returns the receiver threshold of a map for 1 MHz and a signal-to-noise ratio of 0 dB. */
  noiseOf(key: string): number {
    return this.noises.get(key) ?? this.noise;
  }

  /** expect names a calculation whose rows are welcome. The old map stays until the first of them arrives. */
  expect(id: number, key: string, radius: number, asked = 0) {
    if (this.calls.size > 50) this.calls.delete(this.calls.keys().next().value!);
    this.calls.set(id, { key, radius, asked });
  }

  /**
   * recall looks for a finished detail map that has all places of a window with a step that is fine enough for the useful one, and shows it. So a
   * zoom or a movement back to an earlier view needs no calculation.
   */
  recall(gl: WebGL2RenderingContext, key: string, west: number, south: number, east: number, north: number, step: number): boolean {
    const g = this.grids.get(key);
    // The server limits the number of places, so its step can be larger than the step of the question. To ask again does not help.
    const l = g?.details.find((l) => full(l) && Math.min(l.step / STEP_ROUND, l.asked) <= step * 1.001 &&
      l.west <= west + l.step && l.north >= north - l.step && l.west + l.width * l.step >= east && l.north - l.height * l.step <= south);
    if (!l) return false;
    if (l !== g!.details[0]) this.changes++;
    g!.use(gl, l);
    l.used = ++this.clock;
    return true;
  }
  /** trim removes the detail maps that were not in use for the longest time. The first one of each site stays. */
  private trim(gl: WebGL2RenderingContext, g: Grid) {
    const first = g.details[0];
    if (!first || !full(first) || first.used) return;
    first.used = ++this.clock;
    const all = [...this.grids.values()].flatMap((g) => g.details.map((l, i) => ({ g, l, i })));
    let places = all.reduce((a, { l }) => a + l.width * l.height, 0);
    for (const { g, l, i } of all.sort((a, b) => a.l.used - b.l.used)) {
      if (places <= MOST_PLACES) break;
      if (!i) continue;
      g.drop(gl, l);
      places -= l.width * l.height;
    }
  }

  add(gl: WebGL2RenderingContext, p: Patch): boolean {
    const c = this.calls.get(p.id);
    if (!c) return false;
    let g = this.grids.get(c.key);
    if (!g) {
      if (p.pass === 3) return false;
      this.grids.set(c.key, (g = new Grid()));
    }
    this.changes++;
    g.add(gl, p, c.radius, c.asked);
    if (p.pass === 3) this.trim(gl, g);
    if (p.pass !== 3) this.noises.set(c.key, (this.noise = p.noise));
    return true;
  }

  /** keep removes the maps that no sector needs. */
  keep(gl: WebGL2RenderingContext, list: { id: string; key: string }[]) {
    const ids = new Set(list.map((s) => s.id)), used = new Set(list.map((s) => s.key));
    for (const [id, key] of this.shown) {
      if (ids.has(id)) used.add(key);
      else this.shown.delete(id);
    }
    for (const [id, c] of this.calls) if (!used.has(c.key)) this.calls.delete(id);
    for (const [key, g] of this.grids) {
      if (used.has(key)) continue;
      this.changes++;
      g.clear(gl);
      this.grids.delete(key);
      this.noises.delete(key);
    }
  }
  clear(gl: WebGL2RenderingContext) {
    this.keep(gl, []);
    this.dropTarget(gl);
  }
  /** dropTarget gives the picture of all sectors back. It is as large as the screen. */
  private dropTarget(gl: WebGL2RenderingContext) {
    if (!this.target) return;
    gl.deleteTexture(this.target.texture);
    gl.deleteFramebuffer(this.target.frame);
    this.target = undefined;
  }
  lost() {
    this.program = this.painter = this.target = this.ramp = this.cuts = this.none = undefined;
    for (const g of this.grids.values()) g.lost();
  }

  private grid(s: SectorView): Grid | undefined {
    const g = this.grids.get(s.key);
    if (g?.layers.some(Boolean)) {
      this.shown.set(s.id, s.key);
      return g;
    }
    return this.grids.get(this.shown.get(s.id) ?? '');
  }

  draw(gl: WebGL2RenderingContext, cam: Camera, ratio: number, list: SectorView[], opacity: number, scale: Paint) {
    const masts: { s: SectorView; g: Grid; sectors: SectorView[] }[] = [];
    for (const s of list) {
      const g = this.grid(s);
      if (!g) continue;
      const m = masts.find((m) => m.g === g && m.s.e === s.e && m.s.n === s.n && m.sectors.length < MOST_SECTORS);
      if (m) m.sectors.push(s);
      else masts.push({ s, g, sectors: [s] });
    }
    const todo = masts.flatMap(({ s, g, sectors }) => {
      const r = g.radius + 2 * cam.scale, [x, y] = cam.toScreen(s.e - r, s.n + r), w = (2 * r) / cam.scale;
      return x < cam.width && y < cam.height && x + w > 0 && y + w > 0 ? [{ s, g, sectors, r, x, y, w }] : [];
    });
    if (!todo.length) return;
    const width = gl.drawingBufferWidth, height = gl.drawingBufferHeight;
    if (!this.program) {
      this.program = this.build(gl, vertex, fragment, this.at);
      ['u_detail', 'u_older', 'u_fine', 'u_middle', 'u_coarse', 'u_cuts'].forEach((name, i) => gl.uniform1i(this.at[name], i));
      this.painter = this.build(gl, screen, paint, this.paintAt);
      gl.uniform1i(this.paintAt.u_value, 0);
      gl.uniform1i(this.paintAt.u_ramp, 1);
      gl.uniform3f(this.paintAt.u_ring, 0.82, 0.25, 0.49);
    }
    if (this.target?.width !== width || this.target.height !== height) {
      this.dropTarget(gl);
      this.target = { texture: this.texture(gl, gl.RG8, width, height), frame: gl.createFramebuffer()!, width, height };
      gl.bindFramebuffer(gl.FRAMEBUFFER, this.target.frame);
      gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.COLOR_ATTACHMENT0, gl.TEXTURE_2D, this.target.texture, 0);
    }
    gl.bindFramebuffer(gl.FRAMEBUFFER, this.target.frame);
    gl.clearColor(0, 0, 0, 0);
    gl.clear(gl.COLOR_BUFFER_BIT);
    gl.useProgram(this.program);
    gl.blendEquation(gl.MAX);
    const antennas = [...new Set(list.map((s) => s.antenna))];
    gl.activeTexture(gl.TEXTURE5);
    if (this.cuts && antennas.length === this.cuts.antennas.length && antennas.every((a, i) => a === this.cuts!.antennas[i])) gl.bindTexture(gl.TEXTURE_2D, this.cuts.texture);
    else {
      if (this.cuts) gl.deleteTexture(this.cuts.texture);
      const b = new Float32Array(720 * antennas.length);
      antennas.forEach((a, i) => {
        b.set(a.h, 720 * i);
        b.set(a.v, 720 * i + 360);
      });
      this.cuts = { texture: this.texture(gl, gl.R32F, 360, 2 * antennas.length), antennas };
      gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, 0, 360, 2 * antennas.length, gl.RED, gl.FLOAT, b);
    }
    const rad = Math.PI / 180;
    for (const { s, g, sectors, r, x, y, w } of todo) {
      // The next detail map is only visible until the first one is complete.
      const [detail, older] = g.details, [coarse, middle, fine] = g.known();
      gl.uniform1i(this.at.u_sure, detail && full(detail) ? 1 : 0);
      [detail, detail && !full(detail) ? older : undefined, fine, middle, coarse].forEach((l, i) => {
        gl.activeTexture(gl.TEXTURE0 + i);
        if (l) {
          if (!l.texture) l.texture = this.texture(gl, gl.RG16UI, l.width, l.height);
          else gl.bindTexture(gl.TEXTURE_2D, l.texture);
          const [a, b] = l.dirty;
          if (b > a) gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, a, l.width, b - a, gl.RG_INTEGER, gl.UNSIGNED_SHORT, l.data, 2 * a * l.width);
          l.dirty = [l.height, 0];
        } else gl.bindTexture(gl.TEXTURE_2D, (this.none ??= this.texture(gl, gl.RG16UI, 1, 1)));
        gl.uniform4f(this.at[['u_d', 'u_e', 'u_a', 'u_b', 'u_c'][i]], l ? l.west - s.e : 0, l ? s.n - l.north : 0, l ? 1 / l.step : 0, l?.width ?? 0);
      });
      gl.uniform4f(this.at.u_place, (2 * x) / cam.width - 1, 1 - (2 * y) / cam.height, (2 * w) / cam.width, (-2 * w) / cam.height);
      gl.uniform4f(this.at.u_ground, -r, -r, 2 * r, 2 * r);
      gl.uniform4fv(this.at.u_sectors, sectors.flatMap((s) => [s.azimuth * rad, s.tilt * rad, s.skew * rad, s.budget + offset(s, scale.mode)]));
      gl.uniform1iv(this.at.u_rows, sectors.map((s) => 2 * antennas.indexOf(s.antenna)));
      gl.uniform1i(this.at.u_count, sectors.length);
      gl.uniform2f(this.at.u_free, g.free, g.gas);
      gl.uniform1f(this.at.u_low, scale.low);
      gl.uniform1f(this.at.u_steps, scale.steps);
      gl.uniform1f(this.at.u_edge, sectors.some((s) => s.edge) ? 1 : 0);
      gl.uniform1f(this.at.u_radius, g.radius);
      gl.uniform1f(this.at.u_pixel, cam.scale / ratio);
      gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
    }
    gl.blendEquation(gl.FUNC_ADD);
    gl.bindFramebuffer(gl.FRAMEBUFFER, null);
    gl.useProgram(this.painter!);
    gl.activeTexture(gl.TEXTURE0);
    gl.bindTexture(gl.TEXTURE_2D, this.target.texture);
    gl.activeTexture(gl.TEXTURE1);
    if (this.ramp) gl.bindTexture(gl.TEXTURE_2D, this.ramp.texture);
    else this.ramp = { texture: this.texture(gl, gl.RGBA8, 256, 1), data: new Uint8Array() };
    if (this.ramp.data !== scale.ramp) {
      gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, 0, 256, 1, gl.RGBA, gl.UNSIGNED_BYTE, scale.ramp);
      this.ramp.data = scale.ramp;
    }
    gl.uniform1f(this.paintAt.u_opacity, opacity);
    // Only the part with the circles. One more pixel on each side, because the edges are not whole pixels.
    const kx = width / cam.width, ky = height / cam.height;
    const left = Math.floor(Math.min(...todo.map((t) => t.x)) * kx) - 1, right = Math.ceil(Math.max(...todo.map((t) => t.x + t.w)) * kx) + 1;
    const top = Math.floor(Math.min(...todo.map((t) => t.y)) * ky) - 1, bottom = Math.ceil(Math.max(...todo.map((t) => t.y + t.w)) * ky) + 1;
    gl.enable(gl.SCISSOR_TEST);
    gl.scissor(left, height - bottom, right - left, bottom - top);
    gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
    gl.disable(gl.SCISSOR_TEST);
  }

  /** probe reads the values at a place, from the sector with the largest value of the scale. */
  probe(list: SectorView[], mode: Paint['mode'], e: number, n: number): Probe | undefined {
    let best: Probe | undefined, most = -Infinity;
    for (const s of list) {
      const g = this.grid(s), x = e - s.e, y = n - s.n;
      if (!g || x * x + y * y > g.radius * g.radius) continue;
      const v = g.value(e, n);
      if (!v) continue;
      const margin = marginOf(s, g)(v[0], v[1], x, y);
      if (margin + offset(s, mode) <= most) continue;
      most = margin + offset(s, mode);
      best = { id: s.id, margin, signal: margin + offset(s, 'signal'), snr: margin + offset(s, 'snr') };
    }
    return best;
  }

  /**
   * reached counts the buildings in cells with a link to one of the sectors. It works for some ms at a time and then waits, so the map
   * moves without a stop. It gives nothing if a map is missing or the caller does not need the result any more.
   */
  async reached(list: SectorView[], homes: Homes, wanted: () => boolean): Promise<number | undefined> {
    const work = list.map((s) => ({ s, g: this.grid(s) }));
    if (work.some((w) => !w.g?.complete())) return;
    const all = work.map(({ s, g }) => ({ s, g: g!, margin: marginOf(s, g!) }));
    let sum = 0, end = performance.now() + 3;
    for (let i = 0; i < homes.count.length; i++) {
      const e = homes.e[i], n = homes.n[i];
      for (const { s, g, margin } of all) {
        const x = e - s.e, y = n - s.n;
        if (x * x + y * y > g.radius * g.radius) continue;
        const v = g.value(e, n);
        if (v && margin(v[0], v[1], x, y) >= 0) {
          sum += homes.count[i];
          break;
        }
      }
      if (i % 64 === 63 && performance.now() > end) {
        await new Promise((done) => setTimeout(done));
        if (!wanted()) return;
        end = performance.now() + 3;
      }
    }
    return sum;
  }

  /** shares calculates the part of the area in reach of the sectors for each class of the best one, and this area in km². The classes have one more value: places without data. */
  shares(list: SectorView[]): { parts: number[]; area: number } | undefined {
    const work: { e: number; n: number; r: number; l: Layer; free: number; gas: number; sectors: { budget: number; margin: ReturnType<typeof marginOf> }[] }[] = [];
    let sum = 0;
    for (const s of list) {
      const g = this.grid(s), r = Math.min(g?.radius ?? 0, s.reach ?? Infinity), l = g?.whole(s.e, s.n, r);
      if (!g || !l) continue;
      sum += r * r;
      // Sectors on the same mast read the same places of the same map.
      let w = work.find((w) => w.l === l && w.e === s.e && w.n === s.n && w.r === r);
      if (!w) work.push((w = { e: s.e, n: s.n, r, l, free: g.free, gas: g.gas, sectors: [] }));
      w.sectors.push({ budget: s.budget, margin: marginOf(s, g) });
    }
    if (!work.length) return;
    // approximately 50000 places for all sectors together, so the time does not depend on their number
    const step = Math.max(1, Math.sqrt((Math.PI * sum) / 50000));
    const count = [0, 0, 0, 0], enough = classes[0].from;
    let places = 0;
    for (const [first, { e, n, r }] of work.entries()) {
      for (let j = Math.ceil((n - r) / step); j * step <= n + r; j++) {
        place: for (let i = Math.ceil((e - r) / step); i * step <= e + r; i++) {
          let best = -Infinity;
          for (let q = 0; q < work.length; q++) {
            const w = work[q], x = i * step - w.e, y = j * step - w.n, inside = x * x + y * y <= w.r * w.r;
            if (q < first ? inside : q === first && !inside) continue place; // an earlier circle counted this place, or it is in a corner
            if (!inside) continue;
            const l = w.l, c = Math.round((i * step - l.west) / l.step), d = Math.round((l.north - j * step) / l.step);
            const k = 2 * (d * l.width + c), a = c >= 0 && d >= 0 && c < l.width && d < l.height ? l.data[k] : 0;
            if (!a) continue;
            best = Math.max(best, -1000);
            const loss = pathLoss(w, a, x, y);
            for (const { budget, margin } of w.sectors) {
              const most = budget - loss; // without the loss of the antenna
              if (best < enough && most >= 0 && most > best) best = Math.max(best, margin(a, elevation(l.data[k + 1]), x, y));
            }
          }
          places++;
          if (best === -Infinity) count[3]++;
          else {
            const c = classes.findIndex((q) => best >= q.from);
            if (c >= 0) count[c]++;
          }
        }
      }
    }
    return { parts: count.map((c) => c / Math.max(1, places)), area: (places * step * step) / 1e6 };
  }

  private texture(gl: WebGL2RenderingContext, kind: number, w: number, h: number): WebGLTexture {
    const t = gl.createTexture()!;
    gl.bindTexture(gl.TEXTURE_2D, t);
    gl.texStorage2D(gl.TEXTURE_2D, 1, kind, w, h);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.NEAREST);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.NEAREST);
    return t;
  }

  private build(gl: WebGL2RenderingContext, corners: string, points: string, at: Record<string, WebGLUniformLocation | null>): WebGLProgram {
    const p = gl.createProgram()!;
    for (const [kind, text] of [[gl.VERTEX_SHADER, corners], [gl.FRAGMENT_SHADER, points]] as const) {
      const s = gl.createShader(kind)!;
      gl.shaderSource(s, text);
      gl.compileShader(s);
      gl.attachShader(p, s);
      if (!gl.getShaderParameter(s, gl.COMPILE_STATUS) && !gl.isContextLost()) throw new Error(gl.getShaderInfoLog(s) ?? 'shader');
    }
    gl.linkProgram(p);
    gl.useProgram(p);
    const n = gl.getProgramParameter(p, gl.ACTIVE_UNIFORMS) as number;
    for (let i = 0; i < n; i++) {
      const name = gl.getActiveUniform(p, i)!.name;
      at[name.replace('[0]', '')] = gl.getUniformLocation(p, name);
    }
    return p;
  }
}
