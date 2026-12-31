// This worker decodes tiles and prepares the values for the graphics processor.
import modelData from '../../../../ridgeline/view/models.bin?inline';
import { APRON, decodeClasses, decodeSmooth, loadModels, readLength, SIZE } from './codec.ts';
import { BUILDING, type Cells } from './shapes.ts';
import { COVER, OBJECTS, QUALITY, SHAPE_LEVEL, TERRAIN, type Decoded } from './types.ts';

loadModels(Uint8Array.from(atob(modelData.slice(modelData.indexOf(',') + 1)), (c) => c.charCodeAt(0)));

// Half floats: a table for the exponent makes this fast in browsers without Float16Array.
const word = new Float32Array(1), wordBits = new Int32Array(word.buffer);
function half(v: number): number {
  word[0] = v;
  const b = wordBits[0], sign = (b >> 16) & 0x8000, e = ((b >> 23) & 255) - 112;
  if (e <= 0) return e < -10 ? sign : sign | (((b & 0x7fffff) | 0x800000) >> (14 - e));
  if (e >= 31) return sign | 0x7bff;
  return sign | (e << 10) | ((b >> 13) & 0x3ff);
}

/** slopes writes height, slope to the east, slope to the south and one more value for each cell without the outer margin. */
function slopes(v: Int32Array, n: number, cell: number, base: number, extra: (x: number, y: number) => number): Uint16Array {
  const w = n - 2, o = new Uint16Array(w * w * 4), k = 1 / (800 * cell); // cm -> m, and the weights 1 2 1 on both sides
  for (let y = 0, j = 0; y < w; y++) {
    for (let x = 0, i = (y + 1) * n + 1; x < w; x++, i++, j += 4) {
      const a = v[i - n - 1], b = v[i - n], c = v[i - n + 1], d = v[i - 1], f = v[i + 1], g = v[i + n - 1], h = v[i + n], m = v[i + n + 1];
      o[j] = half(v[i] / 100 - base);
      o[j + 1] = half((c + 2 * f + m - a - 2 * d - g) * k);
      o[j + 2] = half((g + 2 * h + m - a - 2 * b - c) * k);
      o[j + 3] = extra(x, y);
    }
  }
  return o;
}

const ONE = half(1);
let shaper: MessagePort | undefined; // to shape.worker.ts

function decode(b: Uint8Array): Decoded {
  const level = b[1], cell = 2 ** level;
  const o: Decoded = { planes: b[0], level, x: b[2] | (b[3] << 8), y: b[4] | (b[5] << 8), partial: b[6] === 1, failed: b[6] === 2, base: 0, low: 0, high: 0, objectSize: 0, coverSize: 0, qualitySize: 0 };
  let at = 7, heights: Int32Array | undefined;
  for (let p = 0; p < 4; p++) {
    const plane = 1 << p;
    if (!(o.planes & plane)) continue;
    const [n, k] = readLength(b, at);
    at = k + n;
    const d = b.subarray(k, at);
    if (plane === TERRAIN) {
      o.terrain = null;
      if (!n) continue;
      const [m, start] = readLength(d, 0);
      const size = SIZE + 2 * APRON, v = decodeSmooth(d, start + m, size, APRON);
      const shift = Math.max(0, 3 - level), side = SIZE >> shift;
      const mask = m ? decodeClasses(d.subarray(0, start + m), start, side) : undefined;
      let low = Infinity, high = -Infinity;
      const has = (x: number, y: number) => !mask || mask[(Math.min(255, Math.max(0, y - 1)) >> shift) * side + (Math.min(255, Math.max(0, x - 1)) >> shift)] !== 0;
      for (let y = 0; y < SIZE; y += 4) {
        for (let x = 0; x < SIZE; x += 4) {
          if (!has(x + 1, y + 1)) continue;
          const h = v[(y + 2) * size + x + 2];
          low = Math.min(low, h);
          high = Math.max(high, h);
        }
      }
      if (low > high) low = high = v[0];
      o.low = low / 100;
      o.high = high / 100;
      o.base = Math.round((o.low + o.high) / 2);
      o.terrain = slopes(v, size, cell, o.base, mask ? (x, y) => (has(x, y) ? ONE : 0) : () => ONE);
    } else if (plane === OBJECTS) {
      o.objects = null;
      if (!n) continue;
      const l = Math.max(1, level), size = (SIZE >> (l - level)) + 2 * APRON, v = decodeSmooth(d, 0, size, APRON);
      for (let i = 0; i < v.length; i++) if (v[i] < 100) v[i] = 0; // the noise of the coding
      o.objects = slopes(v, size, 2 ** l, 0, () => 0);
      o.objectSize = size - 2;
      heights = v;
    } else if (plane === COVER) {
      o.cover = null;
      if (!n) continue;
      o.coverSize = (SIZE >> Math.max(0, 2 - level)) + 2;
      o.cover = decodeClasses(d, 0, o.coverSize);
    } else if (plane === QUALITY) {
      o.quality = null;
      if (!n) continue;
      o.qualitySize = SIZE >> Math.max(0, 6 - level);
      o.quality = decodeClasses(d, 0, o.qualitySize);
    }
  }
  if (level <= SHAPE_LEVEL && o.objects !== undefined && o.cover !== undefined) {
    const cells: Cells = { level, x: o.x, y: o.y };
    if (heights && o.cover) { // the height of each cell and its land cover, without the margins
      const n = o.objectSize - 2, v = (cells.data = new Uint16Array(n * n)), c = o.cover, w = n + 2 * APRON, each = (o.coverSize - 2) / n;
      for (let y = 0, i = 0; y < n; y++) {
        const row = (Math.floor(y * each) + 1) * o.coverSize + 1;
        for (let x = 0, j = (y + APRON) * w + APRON; x < n; x++, i++, j++) v[i] = (Math.min(32767, heights[j]) << 1) | (c[row + Math.floor(x * each)] === BUILDING ? 1 : 0);
      }
    }
    shaper?.postMessage(cells, cells.data ? [cells.data.buffer] : []);
  }
  return o;
}

self.onmessage = (e: MessageEvent<[MessagePort, MessagePort]>) => {
  shaper = e.data[1];
  e.data[0].onmessage = (m: MessageEvent<Uint8Array>) => {
    let o: Decoded;
    try {
      o = decode(m.data);
    } catch (err) {
      console.error('tile', m.data.slice(0, 7), err);
      const b = m.data;
      o = { planes: b[0], level: b[1], x: b[2] | (b[3] << 8), y: b[4] | (b[5] << 8), partial: false, failed: true, base: 0, low: 0, high: 0, objectSize: 0, coverSize: 0, qualitySize: 0 };
    }
    const move = [o.terrain, o.objects, o.cover, o.quality].filter((v) => !!v).map((v) => v!.buffer as ArrayBuffer);
    (self as unknown as Worker).postMessage(o, move);
  };
};
