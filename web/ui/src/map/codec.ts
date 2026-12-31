// The decoder for view tiles. ridgeline/view/FORMAT.md describes the format, and ridgeline/view/codec.go is the encoder.

const SLOTS = 4096;
const CONTEXTS = 32;
export const SIZE = 256;
export const APRON = 2;

// 64 tables, one after the other. An entry has the frequency << 20 | (slot - start) << 8 | symbol.
const models = new Uint32Array(2 * CONTEXTS * SLOTS);

export function loadModels(b: Uint8Array) {
  let at = 0;
  for (let k = 0; k < 2 * CONTEXTS; k++) {
    const t = models.subarray(k * SLOTS, (k + 1) * SLOTS);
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
  }
}

// The state of the entropy decoder. There is one stream at a time, so it does not need an object. The inner loop of fill keeps
// state and ip in local variables, because these ones cannot stay in registers.
let d: Uint8Array, state = 0, ip = 0, rp = 0, acc = 0, bits = 0;
const table = new Int32Array(CONTEXTS); // the start of the table of each context

function open(b: Uint8Array, at: number) {
  const use = (b[at] | (b[at + 1] << 8) | (b[at + 2] << 16) | (b[at + 3] << 24)) >>> 0;
  at += 4;
  for (let c = 0; c < CONTEXTS; c++) if ((use >>> c) & 1) table[c] = b[at++] * SLOTS;
  d = b;
  state = (b[at] | (b[at + 1] << 8) | (b[at + 2] << 16) | (b[at + 3] << 24)) >>> 0;
  ip = at + 4;
  rp = b.length - 1;
  acc = bits = 0;
}

/** raw completes a large symbol with bits from the end of the stream. */
function raw(u: number): number {
  const z = ((u - 16) >> 1) + 4, n = z - 1;
  while (bits < n) {
    acc |= d[rp--] << bits;
    bits += 8;
  }
  const r = acc & ((1 << n) - 1);
  acc >>>= n;
  bits -= n;
  return (1 << z) | ((u & 1) << (z - 1)) | r;
}

function next(c: number): number {
  const e = models[table[c] + (state & 4095)];
  state = (e >>> 20) * (state >>> 12) + ((e >>> 8) & 4095);
  if (state < 65536) {
    state = ((state << 16) | d[ip] | (d[ip + 1] << 8)) >>> 0;
    ip += 2;
  }
  let u = e & 255;
  if (u >= 16) u = raw(u);
  return (u >>> 1) ^ -(u & 1);
}

function close() {
  if (state !== 65536 || ip !== rp + 1) throw new Error('damaged tile');
}

const FAR = 9; // a larger residual gives the same context
const activity = Uint8Array.from({ length: 2 * FAR + 1 }, (_, a) => (a < 3 ? a : a < 5 ? 3 : a < 9 ? 4 : 5));

// The predictions of a row, and the sums of the residuals of the two neighbours. They need only cells that are ready before the
// row starts. So the loops for the predictions and for the entropy decoder are separate, and the compiler makes them fast.
let guess = new Int32Array(0), act = new Uint8Array(0);
let residuals = new Uint8Array(0);

/** down predicts each second cell of a row from the rows at the distance st. */
function down(v: Int32Array, res: Uint8Array, n: number, y: number, x: number, st: number) {
  const q = st * n, g = guess, a = act, edge = y < st || y + st >= n, cubic = y >= 3 * st && y + 3 * st < n;
  const p = edge && y < st ? q : -q, o = edge ? p : q; // at an edge, the only neighbour counts twice
  for (let i = y * n + x, k = 0; x < n; x += 2 * st, i += 2 * st, k++) {
    const sum = v[i + p] + v[i + o];
    g[k] = cubic ? (9 * sum - v[i - 3 * q] - v[i + 3 * q] + 8) >> 4 : sum >> 1;
    a[k] = res[i + p] + res[i + o];
  }
}

/** across predicts each second cell of a row from its neighbours in the row. With mix, it adds the predictions of down. */
function across(v: Int32Array, res: Uint8Array, n: number, y: number, x: number, st: number, mix: boolean) {
  const g = guess, a = act, far = 3 * st;
  for (let i = y * n + x, k = 0; x < n; x += 2 * st, i += 2 * st, k++) {
    const p = x < st ? st : -st, o = x + st >= n ? -st : st;
    const sum = v[i + p] + v[i + o], b = res[i + p] + res[i + o];
    const h = x >= far && x + far < n ? (9 * sum - v[i - far] - v[i + far] + 8) >> 4 : sum >> 1;
    g[k] = mix ? (g[k] + h) >> 1 : h;
    a[k] = mix && a[k] > b ? a[k] : b;
  }
}

/** fill reads the residuals of a row and adds them to the predictions. */
function fill(v: Int32Array, res: Uint8Array, n: number, y: number, x: number, st: number, from: Int32Array, q: number) {
  const b = d, g = guess, a = act, m = models;
  let s = state, p = ip;
  for (let i = y * n + x, k = 0; x < n; x += 2 * st, i += 2 * st, k++) {
    const e = m[from[a[k]] + (s & 4095)];
    s = (e >>> 20) * (s >>> 12) + ((e >>> 8) & 4095);
    if (s < 65536) {
      s = ((s << 16) | b[p] | (b[p + 1] << 8)) >>> 0;
      p += 2;
    }
    let u = e & 255;
    if (u >= 16) u = raw(u);
    const size = (u + 1) >>> 1; // the odd ones are negative
    res[i] = size < FAR ? size : FAR;
    v[i] = g[k] + (u & 1 ? -size : size) * q;
  }
  state = s;
  ip = p;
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
  const v = new Int32Array(n * n);
  if (residuals.length < n * n) [residuals, guess, act] = [new Uint8Array(n * n), new Int32Array(n), new Uint8Array(n)];
  const res = residuals;
  const from = new Int32Array(activity.length); // the start of the table for each sum of residuals
  const first = origin % 64;
  let last = 0;
  for (let y = first; y < n; y += 64) {
    if (y > first) last = v[(y - 64) * n + first];
    for (let x = first; x < n; x += 64) {
      last = v[y * n + x] = last + next(31) * q;
      res[y * n + x] = 0;
    }
  }
  for (let st = 32; st >= 1; st >>= 1) {
    const a0 = origin % (2 * st), b0 = (origin + st) % (2 * st);
    const g = (st === 1 ? 4 : st === 2 ? 3 : st === 4 ? 2 : st === 8 ? 1 : 0) * 6;
    for (let k = 0; k < from.length; k++) from[k] = table[g + activity[k]];
    for (let y = a0; y < n; y += 2 * st) {
      across(v, res, n, y, b0, st, false);
      fill(v, res, n, y, b0, st, from, q);
    }
    for (let y = b0; y < n; y += 2 * st) {
      down(v, res, n, y, a0, st);
      fill(v, res, n, y, a0, st, from, q);
      down(v, res, n, y, b0, st);
      across(v, res, n, y, b0, st, true);
      fill(v, res, n, y, b0, st, from, q);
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
