// The decoder for view tiles. ridgeline/view/FORMAT.md describes the format, and ridgeline/view/codec.go is the encoder.

const SLOTS = 4096;
const CONTEXTS = 32;
export const SIZE = 256;
export const APRON = 2;

// 64 tables. An entry has the frequency << 20 | (slot - start) << 8 | symbol.
let models: Uint32Array[] = [];

export function loadModels(b: Uint8Array) {
  let at = 0;
  models = [];
  for (let k = 0; k < 2 * CONTEXTS; k++) {
    const t = new Uint32Array(SLOTS);
    let slot = 0;
    const n = b[at++];
    for (let s = 0; s < n; s++) {
      let f = 0, shift = 0, c: number;
      do {
        c = b[at++];
        f |= (c & 127) << shift;
        shift += 7;
      } while (c > 127);
      for (let q = 0; q < f; q++) t[slot++] = ((f << 20) | (q << 8) | s) >>> 0;
    }
    if (n > 0 && slot !== SLOTS) throw new Error('bad probability tables');
    models.push(t);
  }
}

// The state of the entropy decoder. There is one stream at a time, so it does not need an object.
let d: Uint8Array, state = 0, ip = 0, rp = 0, acc = 0, bits = 0;
const table: Uint32Array[] = new Array(CONTEXTS);

function open(b: Uint8Array, at: number) {
  const use = (b[at] | (b[at + 1] << 8) | (b[at + 2] << 16) | (b[at + 3] << 24)) >>> 0;
  at += 4;
  for (let c = 0; c < CONTEXTS; c++) if ((use >>> c) & 1) table[c] = models[b[at++]];
  d = b;
  state = (b[at] | (b[at + 1] << 8) | (b[at + 2] << 16) | (b[at + 3] << 24)) >>> 0;
  ip = at + 4;
  rp = b.length - 1;
  acc = bits = 0;
}

function next(c: number): number {
  const e = table[c][state & 4095];
  state = (e >>> 20) * (state >>> 12) + ((e >>> 8) & 4095);
  if (state < 65536) {
    state = ((state << 16) | d[ip] | (d[ip + 1] << 8)) >>> 0;
    ip += 2;
  }
  let u = e & 255;
  if (u >= 16) {
    const z = ((u - 16) >> 1) + 4, n = z - 1;
    while (bits < n) {
      acc |= d[rp--] << bits;
      bits += 8;
    }
    const raw = acc & ((1 << n) - 1);
    acc >>>= n;
    bits -= n;
    u = (1 << z) | ((u & 1) << (z - 1)) | raw;
  }
  return (u >>> 1) ^ -(u & 1);
}

function close() {
  if (state !== 65536 || ip !== rp + 1) throw new Error('damaged tile');
}

const abs = (x: number) => (x < 0 ? -x : x);
const activity = (a: number) => (a < 3 ? a : a < 5 ? 3 : a < 9 ? 4 : 5);

let guess = 0, act = 0;

// between predicts a cell from its neighbours at the distance st on one axis.
function between(v: Int32Array, res: Int32Array, i: number, c: number, st: number, n: number, stride: number) {
  const q = st * stride;
  if (c < st) {
    guess = v[i + q];
    act = 2 * abs(res[i + q]);
  } else if (c + st >= n) {
    guess = v[i - q];
    act = 2 * abs(res[i - q]);
  } else {
    guess = v[i - q] + v[i + q];
    act = abs(res[i - q]) + abs(res[i + q]);
    guess = c >= 3 * st && c + 3 * st < n ? (9 * guess - v[i - 3 * q] - v[i + 3 * q] + 8) >> 4 : guess >> 1;
  }
}

// decodeSmooth returns n x n heights in cm.
export function decodeSmooth(b: Uint8Array, at: number, n: number, origin: number): Int32Array {
  let limit = 0, shift = 0, c: number;
  do {
    c = b[at++];
    limit |= (c & 127) << shift;
    shift += 7;
  } while (c > 127);
  const q = 2 * limit + 1;
  open(b, at);
  const v = new Int32Array(n * n), res = new Int32Array(n * n);
  const first = origin % 64;
  let last = 0;
  for (let y = first; y < n; y += 64) {
    if (y > first) last = v[(y - 64) * n + first];
    for (let x = first; x < n; x += 64) last = v[y * n + x] = last + next(31) * q;
  }
  for (let st = 32; st >= 1; st >>= 1) {
    const a0 = origin % (2 * st), b0 = (origin + st) % (2 * st);
    const g = (st === 1 ? 4 : st === 2 ? 3 : st === 4 ? 2 : st === 8 ? 1 : 0) * 6;
    for (let y = a0; y < n; y += 2 * st) {
      for (let x = b0, i = y * n + b0; x < n; x += 2 * st, i += 2 * st) {
        between(v, res, i, x, st, n, 1);
        const k = next(g + activity(act));
        res[i] = k;
        v[i] = guess + k * q;
      }
    }
    for (let y = b0; y < n; y += 2 * st) {
      for (let x = a0, i = y * n + a0; x < n; x += 2 * st, i += 2 * st) {
        between(v, res, i, y, st, n, n);
        const k = next(g + activity(act));
        res[i] = k;
        v[i] = guess + k * q;
      }
      for (let x = b0, i = y * n + b0; x < n; x += 2 * st, i += 2 * st) {
        between(v, res, i, y, st, n, n);
        const p = guess, s = act;
        between(v, res, i, x, st, n, 1);
        const k = next(g + activity(act > s ? act : s));
        res[i] = k;
        v[i] = ((p + guess) >> 1) + k * q;
      }
    }
  }
  close();
  return v;
}

// decodeClasses returns n x n values without an order.
export function decodeClasses(b: Uint8Array, at: number, n: number): Uint8Array {
  open(b, at);
  const v = new Uint8Array(n * n);
  for (let y = 0, i = 0; y < n; y++) {
    for (let x = 0; x < n; x++, i++) {
      let p = 0, q = 0, c = 0;
      if (y === 0) {
        if (x > 0) {
          p = q = v[i - 1];
          c = 1;
        }
      } else if (x === 0) {
        p = q = v[i - n];
        c = 2;
        if (n > 1 && p !== v[i - n + 1]) {
          q = v[i - n + 1];
          c = 3;
        }
      } else {
        const w = v[i - 1], a = v[i - n], nw = v[i - n - 1], ne = x + 1 < n ? v[i - n + 1] : a;
        c = a !== ne ? 5 : 4;
        p = w;
        if (w === a) {
          q = ne;
          if (nw !== w) c += 2;
        } else if (nw === w) {
          p = a;
          q = w;
          c += 4;
        } else {
          q = a;
          c += nw === a ? 6 : 8;
        }
      }
      const k = next(c), u = k >= 0 ? 2 * k : -2 * k - 1;
      v[i] = u === 0 ? p : u === 1 ? q : u - 2;
    }
  }
  close();
  return v;
}

export function readLength(b: Uint8Array, at: number): [number, number] {
  let v = 0, k = 1, c: number;
  do {
    c = b[at++];
    v += (c & 127) * k;
    k *= 128;
  } while (c > 127);
  return [v, at];
}
