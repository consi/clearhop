// This worker decodes tiles and prepares the values for the graphics processor.
import modelData from '../../../../ridgeline/view/models.bin?inline';
import { APRON, decodeClasses, decodeSmooth, loadModels, readLength, SIZE } from './codec.ts';
import { BUILDING, type Cells } from './shapes.ts';
import { COVER, OBJECTS, QUALITY, SHAPE_LEVEL, TERRAIN, type Decoded } from './types.ts';

loadModels(Uint8Array.from(atob(modelData.slice(modelData.indexOf(',') + 1)), (c) => c.charCodeAt(0)));

// Half floats: tables for the sign and the exponent make this fast in browsers without Float16Array. The mantissa moves to the
// right by the value of shift, and the sum with the value of start is the result.
const word = new Float32Array(1), wordBits = new Int32Array(word.buffer);
const start = new Uint16Array(512), shift = new Uint8Array(512).fill(24);
for (let i = 0; i < 512; i++) {
  const sign = (i & 256) << 7, e = (i & 255) - 112;
  start[i] = sign | (e >= 31 ? 0x7bff : e > 0 ? e << 10 : e < -10 ? 0 : 0x800000 >> (14 - e));
  if (e < 31 && e >= -10) shift[i] = e > 0 ? 13 : 14 - e;
}
function half(v: number): number {
  word[0] = v;
  const b = wordBits[0], i = b >>> 23;
  return start[i] + ((b & 0x7fffff) >> shift[i]);
}

/** slopes writes height, slope to the east, slope to the south and the value last for each cell without the outer margin. */
function slopes(v: Int32Array, n: number, cell: number, base: number, last: number): Uint16Array {
  const w = n - 2, o = new Uint16Array(w * w * 4), k = 1 / (800 * cell); // cm -> m, and the weights 1 2 1 on both sides
  for (let y = 0, j = 0; y < w; y++) {
    // The sums and the differences of three columns. Each step to the east needs only one new column.
    let i = (y + 1) * n + 1, mid = v[i];
    let s0 = v[i - n - 1] + 2 * v[i - 1] + v[i + n - 1], s1 = v[i - n] + 2 * mid + v[i + n];
    let d0 = v[i + n - 1] - v[i - n - 1], d1 = v[i + n] - v[i - n];
    for (const end = j + 4 * w; j < end; j += 4) {
      i++;
      const a = v[i - n], b = v[i], c = v[i + n], s2 = a + 2 * b + c, d2 = c - a;
      o[j] = half(mid / 100 - base);
      o[j + 1] = half((s2 - s0) * k);
      o[j + 2] = half((d0 + 2 * d1 + d2) * k);
      o[j + 3] = last;
      mid = b;
      s0 = s1;
      s1 = s2;
      d0 = d1;
      d1 = d2;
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
      o.terrain = slopes(v, size, cell, o.base, ONE);
      if (mask) for (let y = 0, i = 3; y < size - 2; y++) for (let x = 0; x < size - 2; x++, i += 4) if (!has(x, y)) o.terrain[i] = 0;
    } else if (plane === OBJECTS) {
      o.objects = null;
      if (!n) continue;
      const l = Math.max(1, level), size = (SIZE >> (l - level)) + 2 * APRON, v = decodeSmooth(d, 0, size, APRON);
      for (let i = 0; i < v.length; i++) if (v[i] < 100) v[i] = 0; // the noise of the coding
      o.objects = slopes(v, size, 2 ** l, 0, 0);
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
      const n = o.objectSize - 2, v = (cells.data = new Uint16Array(n * n)), c = o.cover, w = n + 2 * APRON, fine = n > o.coverSize - 2 ? 1 : 0; // two cells for each cell of the land cover
      for (let y = 0, i = 0; y < n; y++) {
        const row = ((y >> fine) + 1) * o.coverSize + 1;
        for (let x = 0, j = (y + APRON) * w + APRON; x < n; x++, i++, j++) v[i] = (Math.min(32767, heights[j]) << 1) | (c[row + (x >> fine)] === BUILDING ? 1 : 0);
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
