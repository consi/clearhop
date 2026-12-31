import { Baker } from './baker.ts';
import { APRON, SIZE } from './codec.ts';
import type { Shapes } from './shapes.ts';
import type { Camera } from './camera.ts';
import { Coverage, type SectorView } from './coverage.ts';
import { paintOf } from './palette.ts';
import { rgb, type Layers, type Theme } from './themes.ts';
import type { Decoded } from './types.ts';

const usualPaint = paintOf('classes', []);

const vertex = `#version 300 es
uniform vec4 u_place; // west, north, width, height on the screen, -1 to 1
out vec2 v; // cells from the north-west corner
void main() {
  vec2 p = vec2(gl_VertexID & 1, gl_VertexID >> 1);
  v = p * 256.0;
  gl_Position = vec4(u_place.xy + p * u_place.zw, 0.0, 1.0);
}`;

const fragment = `#version 300 es
precision highp float;
precision highp usampler2D;
in vec2 v;
out vec4 color;
uniform sampler2D u_terrain, u_objects, u_ramp, u_shapes;
uniform usampler2D u_cover, u_quality;
uniform vec4 u_cover_color[8];
uniform vec3 u_tree0, u_tree1, u_building, u_shadow, u_light, u_contour_color;
uniform vec4 u_size;   // texels: objects, cover, quality; 0 = no data. Then the strength of the cover colours.
uniform vec2 u_range;  // height of the start of the ramp, 1 / length
uniform bool u_shaped;
uniform float u_base, u_relief, u_local, u_interval, u_pixel, u_fade, u_canopy;

vec4 tint(int c) { return u_cover_color[c & 7]; }

void main() {
  vec4 t = texture(u_terrain, (v + 1.0) / 258.0);
  float data = smoothstep(0.4, 0.6, t.a);
  if (data == 0.0) discard;
  float h = u_base + t.r;
  float at = u_local > 0.5 ? (h - u_range.x) * u_range.y : sqrt(max(0.0, (h + 5.0) / 2505.0));
  vec3 c = texture(u_ramp, vec2(clamp(at, 0.002, 0.998), 0.5)).rgb;

  // The four nearest cells of the land cover, mixed, so the edges have no steps.
  float building = 0.0, open_ground = 0.0;
  if (u_size.y > 0.0) {
    vec2 q = v * (u_size.y - 2.0) / 256.0 + 0.5;
    ivec2 i = ivec2(floor(q));
    vec2 f = smoothstep(0.15, 0.85, fract(q));
    vec4 w = vec4((1.0 - f.x) * (1.0 - f.y), f.x * (1.0 - f.y), (1.0 - f.x) * f.y, f.x * f.y);
    vec4 mixed = vec4(0.0);
    for (int k = 0; k < 4; k++) {
      int g = int(texelFetch(u_cover, i + ivec2(k & 1, k >> 1), 0).r);
      vec4 p = tint(g);
      mixed += vec4(p.rgb * p.a, p.a) * w[k];
      if (g == 4 || g == 5) building += w[k];
      if (g == 6) open_ground += w[k];
    }
    mixed *= u_size.w;
    c = c * (1.0 - mixed.a) + mixed.rgb;
  }
  vec2 slope = t.gb;
  float light = 0.0, crown = 0.0;
  if (u_shaped) { // outlines of roofs and crowns
    vec3 s = texture(u_shapes, v / 256.0).rgb;
    float high = texture(u_objects, (v * (u_size.x - 2.0) / 256.0 + 1.0) / u_size.x).r;
    c = mix(c, mix(u_tree0, u_tree1, clamp(high / 28.0, 0.0, 1.0)), s.g * 0.92);
    c = mix(c, u_building, s.r * 0.96);
    // Trees stand on the slopes, so the light on the ground stays visible on them. Roofs are flat, and get only a part of it.
    slope *= 1.0 - 0.65 * s.r;
    crown = s.g;
    light = s.b * 2.0 - 1.004;
    light *= 1.0 - s.g * smoothstep(0.6, 3.0, u_pixel) * 0.55; // small crowns must not cover the relief
  } else
  if (u_size.x > 0.0) {
    vec3 o = texture(u_objects, (v * (u_size.x - 2.0) / 256.0 + 1.0) / u_size.x).rgb;
    float there = smoothstep(1.0, 3.0, o.r) * (1.0 - open_ground);
    vec3 tree = mix(u_tree0, u_tree1, clamp(o.r / 28.0, 0.0, 1.0));
    c = mix(c, mix(tree, u_building, smoothstep(0.4, 0.6, building)), there * mix(0.75, 0.92, building));
    slope += clamp(o.gb, -1.5, 1.5) * u_canopy * mix(0.55, 1.0, building);
  }

  if (u_relief > 0.0) {
    // Light from the north-west, with a weaker light from the west and the north, so ridges in all directions are visible.
    vec3 n = normalize(vec3(-slope * u_relief, 1.0));
    float s = 0.62 * dot(n, vec3(-0.5, -0.5, 0.7071)) + 0.2 * dot(n, vec3(-0.7071, 0.0, 0.7071)) + 0.18 * dot(n, vec3(0.0, -0.7071, 0.7071));
    float d = (s - 0.7071) / 0.7071;
    c = d < 0.0 ? mix(c, c * u_shadow * 1.4, clamp(-d * 1.15, 0.0, 0.9 - 0.15 * crown)) : mix(c, u_light, clamp(d * 1.1, 0.0, 0.6) * (1.0 - 0.45 * crown)); // green stays green
  }

  if (light < 0.0) c = mix(c, c * u_shadow * 1.6, min(1.0, -light * 1.35));
  else c = mix(c, u_light, light * 0.62);

  if (u_interval > 0.0) {
    float steep = length(t.gb) * u_pixel; // height difference in one pixel
    float k = h / u_interval;
    float away = abs(fract(k + 0.5) - 0.5) * u_interval / max(steep, 1e-5);
    float major = step(4.5, mod(floor(k + 0.5) + 0.25, 5.0)) + step(mod(floor(k + 0.5) + 0.25, 5.0), 0.5);
    float width = mix(0.55, 1.1, major);
    float line = (1.0 - smoothstep(width - 0.5, width + 0.6, away)) * mix(0.45, 0.75, major) * smoothstep(0.0005, 0.003, length(t.gb)) * smoothstep(0.7, 0.25, steep / u_interval);
    c = mix(c, u_contour_color, line);
  }

  if (u_size.z > 0.0) {
    float code = float(texelFetch(u_quality, ivec2(v * u_size.z / 256.0), 0).r);
    float e = clamp((code / 16.0 - 3.5) / 5.0, 0.0, 1.0); // 11 cm to 3.6 m, logarithmic
    vec3 p = e < 0.5 ? mix(vec3(0.10, 0.55, 0.56), vec3(0.95, 0.80, 0.40), e * 2.0) : mix(vec3(0.95, 0.80, 0.40), vec3(0.75, 0.20, 0.38), e * 2.0 - 1.0);
    c = mix(c, p, 0.55);
  }
  color = vec4(c, 1.0) * data * u_fade;
}`;

/** The textures of one tile. */
export interface Textures {
  terrain?: WebGLTexture;
  objects?: WebGLTexture;
  /** roofs and crowns as a picture, see Baker, and its size in pixels */
  shapes?: WebGLTexture;
  shapeSize: number;
  cover?: WebGLTexture;
  quality?: WebGLTexture;
  objectSize: number;
  coverSize: number;
  qualitySize: number;
  base: number;
}

export interface Placed { level: number; x: number; y: number; textures: Textures; fade: number }

export class Renderer {
  readonly gl: WebGL2RenderingContext;
  private program!: WebGLProgram;
  private quad!: WebGLVertexArrayObject;
  private baker: Baker | undefined;
  readonly coverage = new Coverage();
  private at: Record<string, WebGLUniformLocation | null> = {};
  private ramp!: WebGLTexture;
  private none!: WebGLTexture;
  private theme: Theme | undefined;
  /** all that the last picture depends on; empty = draw the next one in any case */
  private last: unknown[] = [];

  constructor(private canvas: HTMLCanvasElement, found: () => void) {
    const gl = canvas.getContext('webgl2', { alpha: false, antialias: false, depth: false, stencil: false, powerPreference: 'high-performance', desynchronized: true });
    if (!gl) throw new Error('This browser does not have WebGL 2. Use a newer browser, or switch on the hardware acceleration.');
    this.gl = gl;
    canvas.addEventListener('webglcontextlost', (e) => e.preventDefault()); // so the browser gives it back
    canvas.addEventListener('webglcontextrestored', () => {
      this.setup();
      this.coverage.lost();
      found();
    });
    this.setup();
  }

  private setup() {
    const gl = this.gl;
    this.theme = undefined;
    this.forget();
    const p = gl.createProgram()!;
    for (const [kind, text] of [[gl.VERTEX_SHADER, vertex], [gl.FRAGMENT_SHADER, fragment]] as const) {
      const s = gl.createShader(kind)!;
      gl.shaderSource(s, text);
      gl.compileShader(s);
      gl.attachShader(p, s);
      if (!gl.getShaderParameter(s, gl.COMPILE_STATUS) && !gl.isContextLost()) throw new Error(gl.getShaderInfoLog(s) ?? 'shader');
    }
    gl.linkProgram(p);
    if (!gl.getProgramParameter(p, gl.LINK_STATUS) && !gl.isContextLost()) throw new Error(gl.getProgramInfoLog(p) ?? 'program');
    this.program = p;
    gl.useProgram(p);
    this.at = {};
    const n = gl.getProgramParameter(p, gl.ACTIVE_UNIFORMS) as number;
    for (let i = 0; i < n; i++) {
      const name = gl.getActiveUniform(p, i)!.name;
      this.at[name.replace('[0]', '')] = gl.getUniformLocation(p, name);
    }
    ['u_terrain', 'u_objects', 'u_cover', 'u_quality', 'u_ramp', 'u_shapes'].forEach((name, i) => gl.uniform1i(this.at[name], i));
    this.baker = undefined;
    this.quad = gl.createVertexArray()!;
    gl.bindVertexArray(this.quad);
    gl.enable(gl.BLEND);
    gl.blendFunc(gl.ONE, gl.ONE_MINUS_SRC_ALPHA);
    gl.pixelStorei(gl.UNPACK_ALIGNMENT, 1);
    this.ramp = gl.createTexture();
    this.none = this.texture(gl.R8UI, 1, gl.RED_INTEGER, gl.UNSIGNED_BYTE, new Uint8Array(1), gl.NEAREST);
  }

  private texture(inner: number, n: number, format: number, type: number, data: ArrayBufferView, filter: number): WebGLTexture {
    const gl = this.gl, t = gl.createTexture()!;
    gl.activeTexture(gl.TEXTURE7);
    gl.bindTexture(gl.TEXTURE_2D, t);
    gl.texStorage2D(gl.TEXTURE_2D, 1, inner, n, n);
    gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, 0, n, n, format, type, data);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, filter);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, filter);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    return t;
  }

  /** upload puts the new planes into the textures of a tile. */
  upload(o: Textures, d: Decoded) {
    const gl = this.gl;
    const change = (name: 'terrain' | 'objects' | 'cover' | 'quality', make: () => WebGLTexture) => {
      if (d[name] === undefined) return;
      if (o[name]) gl.deleteTexture(o[name]!);
      o[name] = d[name] ? make() : undefined;
    };
    change('terrain', () => this.texture(gl.RGBA16F, SIZE + 2 * APRON - 2, gl.RGBA, gl.HALF_FLOAT, d.terrain!, gl.LINEAR));
    change('objects', () => this.texture(gl.RGBA16F, d.objectSize, gl.RGBA, gl.HALF_FLOAT, d.objects!, gl.LINEAR));
    change('cover', () => this.texture(gl.R8UI, d.coverSize, gl.RED_INTEGER, gl.UNSIGNED_BYTE, d.cover!, gl.NEAREST));
    change('quality', () => this.texture(gl.R8UI, d.qualitySize, gl.RED_INTEGER, gl.UNSIGNED_BYTE, d.quality!, gl.NEAREST));
    if (d.terrain) o.base = d.base;
    if (d.objects) o.objectSize = d.objectSize;
    if (d.cover) o.coverSize = d.coverSize;
    if (d.quality) o.qualitySize = d.qualitySize;
  }
  /** bake draws the shapes of a tile again, with a number of pixels for its side. */
  bake(o: Textures, s: Shapes, size: number) {
    if (o.shapes) this.gl.deleteTexture(o.shapes);
    this.baker ??= new Baker(this.gl);
    o.shapes = this.baker.bake(s, size);
    o.shapeSize = size;
    this.gl.bindVertexArray(this.quad);
    this.gl.blendEquation(this.gl.FUNC_ADD);
    this.gl.blendFunc(this.gl.ONE, this.gl.ONE_MINUS_SRC_ALPHA);
  }
  /** strip removes the picture of the shapes. */
  strip(o: Textures) {
    if (o.shapes) this.gl.deleteTexture(o.shapes);
    o.shapes = undefined;
    o.shapeSize = 0;
  }
  release(o: Textures) {
    for (const t of [o.terrain, o.objects, o.shapes, o.cover, o.quality]) if (t) this.gl.deleteTexture(t);
  }

  /** forget makes sure that the next draw paints, because the canvas lost its picture or someone wants to read it. */
  forget() {
    this.last = [];
  }

  private setTheme(t: Theme) {
    if (t === this.theme) return;
    this.theme = t;
    const gl = this.gl, b = new Uint8Array(1024 * 4);
    for (let i = 0; i < 1024; i++) {
      const u = i / 1023, h = t.local ? u * 100 : u * u * 2505 - 5;
      let k = t.ramp.findIndex(([m]) => m >= h);
      if (k < 0) k = t.ramp.length - 1;
      k = Math.max(1, k);
      const [h0, c0] = t.ramp[k - 1], [h1, c1] = t.ramp[k], f = Math.min(1, Math.max(0, (h - h0) / (h1 - h0)));
      const a = rgb(c0), z = rgb(c1);
      for (let j = 0; j < 3; j++) b[4 * i + j] = 255 * (a[j] + (z[j] - a[j]) * f);
      b[4 * i + 3] = 255;
    }
    gl.activeTexture(gl.TEXTURE4);
    gl.bindTexture(gl.TEXTURE_2D, this.ramp);
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA8, 1024, 1, 0, gl.RGBA, gl.UNSIGNED_BYTE, b);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.uniform4fv(this.at.u_cover_color, t.cover.flatMap(([c, a]) => [...rgb(c), a]));
    gl.uniform3fv(this.at.u_tree0, rgb(t.trees[0]));
    gl.uniform3fv(this.at.u_tree1, rgb(t.trees[1]));
    gl.uniform3fv(this.at.u_building, rgb(t.building));
    gl.uniform3fv(this.at.u_shadow, rgb(t.shadow));
    gl.uniform3fv(this.at.u_light, rgb(t.light));
    gl.uniform3fv(this.at.u_contour_color, rgb(t.contour));
    gl.uniform1f(this.at.u_local, t.local ? 1 : 0);
  }

  draw(cam: Camera, ratio: number, tiles: Placed[], theme: Theme, layers: Layers, strength: number, range: [number, number], sectors: SectorView[] = [], opacity = 1, scale = usualPaint) {
    const gl = this.gl;
    if (gl.isContextLost()) return;
    // The points and the lines are on another canvas. While only they change, the browser keeps this picture.
    const now: unknown[] = [cam.e, cam.n, cam.scale, cam.width, cam.height, ratio, theme, layers, strength, range[0], range[1], opacity, scale, this.coverage.changes, sectors.length && sectors];
    for (const { textures: x, fade } of tiles) now.push(x.terrain, x.objects, x.shapes, x.cover, x.quality, fade); // new planes are always new textures
    if (now.length === this.last.length && now.every((v, i) => v === this.last[i])) return;
    this.last = now;
    gl.useProgram(this.program);
    gl.activeTexture(gl.TEXTURE4);
    gl.bindTexture(gl.TEXTURE_2D, this.ramp);
    this.setTheme(theme);
    gl.viewport(0, 0, this.canvas.width, this.canvas.height);
    const [r, g, b] = rgb(theme.empty);
    gl.clearColor(r, g, b, 1);
    gl.clear(gl.COLOR_BUFFER_BIT);
    // The country is flat, so the relief grows when the cells become larger.
    const pixel = cam.scale / ratio;
    gl.uniform1f(this.at.u_relief, layers.relief ? strength * 1.5 * Math.max(1, cam.scale / 1.5) ** 0.42 : 0);
    gl.uniform1f(this.at.u_canopy, 0.55 / Math.max(1, cam.scale / 1.5) ** 0.3);
    gl.uniform1f(this.at.u_interval, layers.contours ? interval(cam.scale) : 0);
    gl.uniform1f(this.at.u_pixel, pixel);
    gl.uniform2f(this.at.u_range, range[0], 1 / Math.max(1, range[1] - range[0]));
    const bind = (unit: number, t: WebGLTexture) => {
      gl.activeTexture(gl.TEXTURE0 + unit);
      gl.bindTexture(gl.TEXTURE_2D, t);
    };
    for (const t of tiles) {
      const x = t.textures, size = SIZE * 2 ** t.level;
      if (!x.terrain) continue;
      const [left, top] = cam.toScreen(t.x * size - 0.5, (t.y + 1) * size - 0.5), [right, bottom] = cam.toScreen((t.x + 1) * size - 0.5, t.y * size - 0.5);
      // Whole pixels, and the same formula for the edge of both tiles, so there is no gap between them.
      const px = (q: number) => Math.round(q * ratio);
      const x0 = px(left), y0 = px(top), x1 = px(right), y1 = px(bottom);
      const w = this.canvas.width, h = this.canvas.height;
      gl.uniform4f(this.at.u_place, (2 * x0) / w - 1, 1 - (2 * y0) / h, (2 * (x1 - x0)) / w, (-2 * (y1 - y0)) / h);
      const o = layers.objects && x.objects, c = (layers.cover || layers.objects) && x.cover, q = layers.quality && x.quality;
      gl.uniform4f(this.at.u_size, o ? x.objectSize : 0, c ? x.coverSize : 0, q ? x.qualitySize : 0, layers.cover ? 1 : 0);
      gl.uniform1f(this.at.u_base, x.base);
      gl.uniform1f(this.at.u_fade, t.fade);
      bind(0, x.terrain);
      bind(1, o || x.terrain);
      gl.uniform1i(this.at.u_shaped, o && x.shapes ? 1 : 0);
      bind(5, (o && x.shapes) || x.terrain);
      bind(2, c || this.none);
      bind(3, q || this.none);
      gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
    }
    if (sectors.length) this.coverage.draw(gl, cam, ratio, sectors, opacity, scale);
  }
}

/** interval is the height between contour lines for a scale. */
export function interval(scale: number): number {
  for (const [s, i] of [[1.2, 1], [4, 2], [10, 5], [30, 10], [90, 20], [260, 50], [700, 100]]) if (scale <= s) return i;
  return 200;
}
