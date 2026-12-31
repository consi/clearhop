import assert from 'node:assert/strict';
import test from 'node:test';
import { deflateRawSync } from 'node:zlib';
import { CoverRows } from './rows.ts';

interface Map { id: number; pass: number; west: number; step: number; width: number; height: number; first: number; base?: number; basePass?: number; unit?: number }
/** message makes a message as the server does. The place at x and y (in m to the east and to the south) has the value of f. */
function message(m: Map, rows: number, f: (x: number, y: number) => number, skip: (x: number, y: number) => boolean = () => false) {
  const b = new Uint8Array(75), v = new DataView(b.buffer), values: number[] = [];
  b[0] = 3;
  v.setUint32(1, m.id, true);
  b[5] = m.pass;
  [m.west, 0, m.step, -100, 100, 0.01, m.unit ?? 0.02].forEach((x, i) => v.setFloat64(6 + 8 * i, x, true));
  [m.width, m.height, m.first, rows].forEach((x, i) => v.setUint16(62 + 2 * i, x, true));
  v.setUint32(70, m.base ?? 0, true);
  b[74] = m.basePass ?? 0;
  for (const k of [0, 1]) {
    for (let j = m.first; j < m.first + rows; j++) {
      for (let i = 0, last = 0; i < m.width; i++) {
        const x = m.west + i * m.step, y = j * m.step, z = f(x, y) + k;
        if (!skip(x, y)) values.push(z >= last ? 2 * (z - last) : 2 * (last - z) - 1);
        last = z;
      }
    }
  }
  const n = values.length / 2, planes = [0, 1].flatMap((k) => [8, 0].flatMap((shift) => values.slice(k * n, (k + 1) * n).map((d) => (d >> shift) & 255)));
  return new Uint8Array([...b, ...deflateRawSync(Uint8Array.from(planes))]);
}
const value = (x: number, y: number) => 1 + ((x * 701 + y * 1301) % 9000);

async function check(r: CoverRows, m: Map, rows: number, skip?: (x: number, y: number) => boolean) {
  const p = await r.read(message(m, rows, value, skip));
  for (let j = 0, i = 0; j < rows; j++) for (let x = 0; x < m.width; x++, i += 2) {
    const z = value(m.west + x * m.step, (m.first + j) * m.step);
    assert.deepEqual([p.data[i], p.data[i + 1]], [(z - 1) * Math.round((m.unit ?? 0.02) / 0.02) + 1, z + 1]);
  }
}

test('a detail map copies the places of the one before', async () => {
  const r = new CoverRows(), old = { id: 1, pass: 3, west: 100, step: 2, width: 20, height: 12, first: 0 };
  await check(r, old, 5); // the map stops after 5 rows, so its last y is 8
  await check(r, { ...old, id: 2, west: 110, base: 1, basePass: 3 }, 12, (x, y) => x <= 138 && y <= 8);
  // a zoom: half the step, and each second place is there
  await check(r, { ...old, id: 3, west: 120, step: 1, base: 2, basePass: 3 }, 12, (x, y) => x % 2 === 0 && y % 2 === 0);
  // a coarser map
  await check(r, { ...old, id: 4, west: 112, step: 4, width: 8, height: 4, base: 2, basePass: 3 }, 4, () => true);
});

test('each pass uses the one before', async () => {
  const r = new CoverRows(), m = { id: 9, pass: 0, west: 0, step: 8, width: 5, height: 5, first: 0 };
  await check(r, m, 5);
  await check(r, { ...m, pass: 1, step: 2, width: 17, height: 17, base: 9 }, 17, (x, y) => x % 8 === 0 && y % 8 === 0);
});

test('five maps can be a base', async () => {
  const r = new CoverRows(), m = { id: 1, pass: 3, west: 0, step: 1, width: 4, height: 2, first: 0 };
  for (let id = 1; id < 6; id++) await check(r, { ...m, id }, 2);
  await check(r, { ...m, id: 6, base: 1, basePass: 3 }, 2, () => true);
  await assert.rejects(check(r, { ...m, id: 7, base: 1, basePass: 3 }, 2, () => true));
});

test('a map with a larger step of the loss, and a base with the same step', async () => {
  const r = new CoverRows(), m = { id: 1, pass: 3, west: 0, step: 2, width: 6, height: 3, first: 0, unit: 0.1 };
  await check(r, m, 3);
  await check(r, { ...m, id: 2, west: 4, base: 1, basePass: 3 }, 3, (x) => x <= 10);
});
