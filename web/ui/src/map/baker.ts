import { CROWN, crownScale, type Shapes } from './shapes.ts';

// The graphics processor draws the shapes of a tile one time into a texture. Then a frame needs only one more texture for each
// tile. Red is the part of a roof, green the part of a crown, and blue the light: 128 = no change, below it a shadow.

const flatVertex = `#version 300 es
layout(location=0) in vec3 a;
uniform float u_metres;
out float light;
void main() { light = a.z / 255.0; gl_Position = vec4(a.xy / u_metres * 2.0 - 1.0, 0, 1); }`;
const flatFragment = `#version 300 es
precision mediump float;
in float light;
uniform float u_roof, u_light;
out vec4 color;
void main() { color = vec4(u_roof, 0, light + u_light, 1); }`;

const crownVertex = `#version 300 es
layout(location=0) in ivec4 a;
uniform float u_metres, u_scale, u_shade, u_pixel;
out vec2 v;
flat out float r, tone;
void main() {
  vec2 corner = vec2(gl_VertexID & 1, gl_VertexID >> 1) * 2.0 - 1.0;
  float high = float(a.w >> 2) / 10.0;
  r = float(a.z) / u_scale / u_pixel;
  tone = float(a.w & 3) * 8.0 / 255.0;
  v = corner * (r + 1.0);
  vec2 at = vec2(a.xy) / u_scale + u_shade * min(5.0, high * 0.16) + v * u_pixel;
  gl_Position = vec4(at / u_metres * 2.0 - 1.0, 0, 1);
}`;
const crownFragment = `#version 300 es
precision highp float;
in vec2 v;
flat in float r, tone;
uniform float u_shade;
out vec4 color;
void main() {
  float a = clamp(r + 0.5 - length(v), 0.0, 1.0);
  if (a <= 0.0) discard;
  if (u_shade > 0.0) color = vec4(1, 1, (128.0 - 48.0 * a) / 255.0, 1); // the smallest value stays
  else color = vec4(0, 1, max(76.0, 172.0 - 62.0 * length(v / r + 0.35)) / 255.0 + tone, a);
}`;

const canopyVertex = `#version 300 es
uniform float u_size;
out vec2 v;
void main() {
  vec2 c = vec2(gl_VertexID & 1, gl_VertexID >> 1);
  v = (c * (u_size - 2.0) + 1.0) / u_size;
  gl_Position = vec4(c * 2.0 - 1.0, 0, 1);
}`;
const canopyFragment = `#version 300 es
precision mediump float;
in vec2 v;
uniform sampler2D u_canopy;
out vec4 color;
void main() { color = vec4(0, 1, 100.0 / 255.0, smoothstep(0.35, 0.6, texture(u_canopy, v).r)); }`;

interface Program { p: WebGLProgram; at: Record<string, WebGLUniformLocation | null> }

/** Baker draws shapes into textures. The first row of a texture is the north edge, as in the other textures of a tile. */
export class Baker {
  private flat: Program;
  private crown: Program;
  private canopy: Program;
  private points: WebGLVertexArrayObject;
  private instances: WebGLVertexArrayObject;
  private buffer: WebGLBuffer;
  private draw: WebGLFramebuffer;
  private out: WebGLFramebuffer;
  private color: WebGLRenderbuffer;
  private stencil: WebGLRenderbuffer;
  private size = 0;

  constructor(private gl: WebGL2RenderingContext) {
    const link = (vertex: string, fragment: string, names: string[]): Program => {
      const p = gl.createProgram()!;
      for (const [kind, text] of [[gl.VERTEX_SHADER, vertex], [gl.FRAGMENT_SHADER, fragment]] as const) {
        const s = gl.createShader(kind)!;
        gl.shaderSource(s, text);
        gl.compileShader(s);
        gl.attachShader(p, s);
      }
      gl.linkProgram(p);
      if (!gl.getProgramParameter(p, gl.LINK_STATUS) && !gl.isContextLost()) throw new Error(gl.getProgramInfoLog(p) ?? 'program');
      return { p, at: Object.fromEntries(names.map((n) => [n, gl.getUniformLocation(p, n)])) };
    };
    this.flat = link(flatVertex, flatFragment, ['u_metres', 'u_roof', 'u_light']);
    this.crown = link(crownVertex, crownFragment, ['u_metres', 'u_scale', 'u_shade', 'u_pixel']);
    this.canopy = link(canopyVertex, canopyFragment, ['u_size', 'u_canopy']);
    this.buffer = gl.createBuffer()!;
    gl.bindBuffer(gl.ARRAY_BUFFER, this.buffer);
    this.points = gl.createVertexArray()!;
    gl.bindVertexArray(this.points);
    gl.enableVertexAttribArray(0);
    gl.vertexAttribPointer(0, 3, gl.FLOAT, false, 0, 0);
    this.instances = gl.createVertexArray()!;
    gl.bindVertexArray(this.instances);
    gl.enableVertexAttribArray(0);
    gl.vertexAttribIPointer(0, CROWN, gl.SHORT, 0, 0);
    gl.vertexAttribDivisor(0, 1);
    this.draw = gl.createFramebuffer()!;
    this.out = gl.createFramebuffer()!;
    this.color = gl.createRenderbuffer()!;
    this.stencil = gl.createRenderbuffer()!;
  }

  /** target makes the buffers for a texture size. Four samples for each pixel make smooth walls. */
  private target(size: number) {
    if (size === this.size) return;
    this.size = size;
    const gl = this.gl, samples = size > 1024 ? 0 : 4;
    gl.bindFramebuffer(gl.FRAMEBUFFER, this.draw);
    gl.bindRenderbuffer(gl.RENDERBUFFER, this.color);
    gl.renderbufferStorageMultisample(gl.RENDERBUFFER, samples, gl.RGBA8, size, size);
    gl.framebufferRenderbuffer(gl.FRAMEBUFFER, gl.COLOR_ATTACHMENT0, gl.RENDERBUFFER, this.color);
    gl.bindRenderbuffer(gl.RENDERBUFFER, this.stencil);
    gl.renderbufferStorageMultisample(gl.RENDERBUFFER, samples, gl.DEPTH24_STENCIL8, size, size);
    gl.framebufferRenderbuffer(gl.FRAMEBUFFER, gl.DEPTH_STENCIL_ATTACHMENT, gl.RENDERBUFFER, this.stencil);
  }

  /** bake draws a tile with size x size pixels. The caller must set the state of its own drawing again. */
  bake(s: Shapes, size: number): WebGLTexture {
    const gl = this.gl, metres = 256 * 2 ** s.level;
    this.target(size);
    gl.bindFramebuffer(gl.FRAMEBUFFER, this.draw);
    gl.viewport(0, 0, size, size);
    gl.clearColor(0, 0, 128 / 255, 1);
    gl.clearStencil(0);
    gl.clear(gl.COLOR_BUFFER_BIT | gl.STENCIL_BUFFER_BIT);
    gl.enable(gl.BLEND);
    const { data, shadows, areas, faces } = s.roofs, crowns = s.crowns.length / CROWN;
    gl.bindBuffer(gl.ARRAY_BUFFER, this.buffer);
    const flat = (roof: number, first: number, count: number) => {
      gl.uniform1f(this.flat.at.u_roof, roof);
      gl.drawArrays(gl.TRIANGLES, first, count);
    };
    const roofs = () => {
      gl.bufferData(gl.ARRAY_BUFFER, data, gl.STREAM_DRAW);
      gl.bindVertexArray(this.points);
      gl.useProgram(this.flat.p);
      gl.uniform1f(this.flat.at.u_metres, metres);
    };
    if (shadows) {
      roofs();
      gl.blendEquation(gl.MIN);
      flat(1, 0, shadows);
    }
    if (crowns) {
      gl.activeTexture(gl.TEXTURE7);
      const t = gl.createTexture()!;
      gl.bindTexture(gl.TEXTURE_2D, t);
      gl.texImage2D(gl.TEXTURE_2D, 0, gl.R8, s.canopySize, s.canopySize, 0, gl.RED, gl.UNSIGNED_BYTE, s.canopy);
      for (const [k, v] of [[gl.TEXTURE_MIN_FILTER, gl.LINEAR], [gl.TEXTURE_MAG_FILTER, gl.LINEAR], [gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE], [gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE]]) gl.texParameteri(gl.TEXTURE_2D, k, v);
      gl.bufferData(gl.ARRAY_BUFFER, s.crowns, gl.STREAM_DRAW);
      gl.bindVertexArray(this.instances);
      gl.useProgram(this.crown.p);
      gl.uniform1f(this.crown.at.u_metres, metres);
      gl.uniform1f(this.crown.at.u_scale, crownScale(s.level));
      gl.uniform1f(this.crown.at.u_pixel, metres / size);
      gl.uniform1f(this.crown.at.u_shade, 1);
      gl.blendEquation(gl.MIN);
      gl.drawArraysInstanced(gl.TRIANGLE_STRIP, 0, 4, crowns);
      // The crowns stand on a closed canopy, so a forest has no holes.
      gl.blendEquation(gl.FUNC_ADD);
      gl.blendFuncSeparate(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA, gl.ONE, gl.ONE);
      gl.bindVertexArray(null);
      gl.useProgram(this.canopy.p);
      gl.uniform1i(this.canopy.at.u_canopy, 7);
      gl.uniform1f(this.canopy.at.u_size, s.canopySize);
      gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
      gl.deleteTexture(t);
      gl.bindVertexArray(this.instances);
      gl.useProgram(this.crown.p);
      gl.uniform1f(this.crown.at.u_shade, 0);
      gl.drawArraysInstanced(gl.TRIANGLE_STRIP, 0, 4, crowns);
    }
    if (areas) {
      roofs();
      gl.disable(gl.BLEND);
      gl.enable(gl.STENCIL_TEST);
      // Each triangle turns the bit of its pixels, so yards and all other outlines are correct without a triangulation.
      gl.colorMask(false, false, false, false);
      gl.stencilFunc(gl.ALWAYS, 0, 1);
      gl.stencilOp(gl.KEEP, gl.KEEP, gl.INVERT);
      gl.stencilMask(1);
      gl.drawArrays(gl.TRIANGLES, shadows, areas);
      gl.colorMask(true, true, true, true);
      gl.stencilFunc(gl.EQUAL, 1, 1);
      gl.stencilOp(gl.KEEP, gl.KEEP, gl.KEEP);
      gl.uniform1f(this.flat.at.u_light, 142 / 255);
      flat(1, shadows, areas); // the stencil removes the parts outside
      gl.uniform1f(this.flat.at.u_light, 0);
      flat(1, shadows + areas, faces);
      gl.disable(gl.STENCIL_TEST);
    }
    const t = gl.createTexture()!;
    gl.activeTexture(gl.TEXTURE7);
    gl.bindTexture(gl.TEXTURE_2D, t);
    gl.texStorage2D(gl.TEXTURE_2D, 1, gl.RGBA8, size, size);
    for (const [k, v] of [[gl.TEXTURE_MIN_FILTER, gl.LINEAR], [gl.TEXTURE_MAG_FILTER, gl.LINEAR], [gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE], [gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE]]) gl.texParameteri(gl.TEXTURE_2D, k, v);
    gl.bindFramebuffer(gl.READ_FRAMEBUFFER, this.draw);
    gl.bindFramebuffer(gl.DRAW_FRAMEBUFFER, this.out);
    gl.framebufferTexture2D(gl.DRAW_FRAMEBUFFER, gl.COLOR_ATTACHMENT0, gl.TEXTURE_2D, t, 0);
    gl.blitFramebuffer(0, 0, size, size, 0, 0, size, size, gl.COLOR_BUFFER_BIT, gl.NEAREST);
    gl.bindFramebuffer(gl.FRAMEBUFFER, null);
    gl.enable(gl.BLEND);
    return t;
  }
}
