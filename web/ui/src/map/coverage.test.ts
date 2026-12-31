import assert from 'node:assert/strict';
import test from 'node:test';
import { Coverage, cutOf, homesOf, elevation, EXCESS_UNIT, type SectorView } from './coverage.ts';
import type { Patch } from './types.ts';

const gl = { deleteTexture() {} } as unknown as WebGL2RenderingContext;

function setup() {
  const c = new Coverage();
  let id = 0;
  const patch = (pass: number, west: number, north: number, step: number, size: number, rows = size): Patch =>
    ({ id, pass, west, north, step, noise: 0, free: 0, gas: 0, width: size, height: size, first: 0, rows, data: new Uint16Array(2 * size * rows) }) as Patch;
  const base = () => {
    c.expect(++id, 'a', 5000);
    c.add(gl, patch(2, 0, 10000, 20, 500));
  };
  const detail = (west: number, north: number, step: number, size: number, asked = step, rows = size) => {
    c.expect(++id, 'a', 0, asked);
    c.add(gl, patch(3, west, north, step, size, rows));
  };
  base();
  return { c, base, detail };
}

test('a zoom out and in again finds both detail maps', () => {
  const { c, detail } = setup();
  detail(1000, 9000, 10, 400);
  detail(2000, 8000, 2.5, 400);
  assert.ok(c.recall(gl, 'a', 1100, 5100, 4900, 8900, 10));
  assert.ok(c.recall(gl, 'a', 2100, 7100, 2900, 7900, 2.5));
  assert.ok(!c.recall(gl, 'a', 1100, 5100, 4900, 8900, 2.5), 'the wide map is too coarse');
  assert.ok(!c.recall(gl, 'a', 0, 5100, 4900, 8900, 10), 'the window is larger than the map');
});

test('a map with the limit of the server is not asked for again', () => {
  const { c, detail } = setup();
  detail(1000, 9000, 10, 400, 6);
  assert.ok(c.recall(gl, 'a', 1100, 5100, 4900, 8900, 6));
  assert.ok(!c.recall(gl, 'a', 1100, 5100, 4900, 8900, 5));
});

test('an incomplete map is not used, and it does not remove the others', () => {
  const { c, detail } = setup();
  detail(1000, 9000, 10, 400);
  detail(2000, 8000, 2.5, 400, 2.5, 100);
  assert.ok(!c.recall(gl, 'a', 2100, 7100, 2900, 7900, 2.5));
  assert.ok(c.recall(gl, 'a', 1100, 5100, 4900, 8900, 10));
});

test('a new path loss removes the detail maps', () => {
  const { c, base, detail } = setup();
  detail(1000, 9000, 10, 400);
  base();
  assert.ok(!c.recall(gl, 'a', 1100, 5100, 4900, 8900, 10));
});

test('the memory has a limit, and the last used maps stay', () => {
  const { c, detail } = setup();
  detail(0, 10000, 10, 500);
  for (let i = 0; i < 30; i++) {
    detail(20000 + i * 1000, 10000, 1, 500);
    assert.ok(c.recall(gl, 'a', 100, 5100, 4900, 9900, 10));
  }
  assert.ok(!c.recall(gl, 'a', 20100, 9600, 20400, 9900, 1), 'the oldest one is gone');
  assert.ok(c.recall(gl, 'a', 49100, 9600, 49400, 9900, 1));
});

/** a sector in the centre of the maps of setup, and a complete map with a loss in dB at 1 km; below 0 = no value */
function flat(c: Coverage, id: number, pass: number, step: number, loss: (i: number) => number) {
  const size = 10000 / step + 1, data = new Uint16Array(2 * size * size);
  for (let i = 0; i < size * size; i++) data.set([loss(i) < 0 ? 0 : 1 + Math.round((loss(i) + 40) / EXCESS_UNIT), 512], 2 * i);
  if (pass === 0) c.expect(id, 'a', 5000);
  c.add(gl, { id, pass, west: 0, north: 10000, step, noise: 0, free: 0, gas: 0, width: size, height: size, first: 0, rows: size, data } as Patch);
}
const sector: SectorView = {
  id: 's1', key: 'a', e: 5000, n: 5000, azimuth: 0, tilt: 0, skew: 0, edge: false, budget: 100, threshold: -90, snr: 10, extra: 3,
  antenna: { name: '', peak: 0, width: 90, elevation: 360, h: Float32Array.from({ length: 360 }, (_, i) => (i > 90 && i < 270 ? 20 : 0)), v: new Float32Array(360) },
};

test('the probe has the values of the client', () => {
  const c = new Coverage();
  flat(c, 1, 0, 100, () => 74); // 80 dB at 2 km
  const p = c.probe([sector], 'classes', 5000, 7000)!;
  assert.deepEqual([p.margin, p.signal, p.snr].map(Math.round), [20, -67, 33]);
  assert.equal(Math.round(Math.abs(c.probe([sector], 'classes', 5000, 3000)!.margin)), 0, 'behind the antenna');
  assert.equal(c.probe([sector], 'classes', 5000, 10500), undefined);
  // a sector with more margin, and one with more signal
  const loud = { ...sector, id: 's2', budget: 95, threshold: -70 };
  assert.equal(c.probe([sector, loud], 'margin', 5000, 7000)!.id, 's1');
  assert.equal(c.probe([sector, loud], 'signal', 5000, 7000)!.id, 's2');
});

test('a complete map decides where the data ends', () => {
  const c = new Coverage();
  flat(c, 1, 0, 400, () => 74);
  flat(c, 1, 2, 100, (i) => (i % 101 > 60 ? -1 : 74));
  assert.ok(c.probe([sector], 'classes', 5500, 6000));
  assert.equal(c.probe([sector], 'classes', 6500, 6000), undefined);
});

test('the shares come from a detail map if it has the complete circle', () => {
  const { c } = setup();
  flat(c, 901, 0, 200, () => 10);
  flat(c, 901, 1, 50, () => 10);
  flat(c, 901, 2, 20, () => 10);
  const all = { ...sector, antenna: { ...sector.antenna, h: new Float32Array(360) } };
  assert.equal(c.shares([all])!.parts[0], 1);
  c.expect(902, 'a', 0, 10);
  flat(c, 902, 3, 20, () => 190);
  assert.deepEqual(c.shares([all])!.parts, [0, 0, 0, 0]);
});

test('a place in two circles counts one time, with its best sector', () => {
  const c = new Coverage();
  for (const [id, key, loss] of [[1, 'a', 200], [2, 'b', 10]] as const) {
    c.expect(id, key, 5000);
    c.add(gl, { id, pass: 2, west: 0, north: 10000, step: 100, noise: 0, free: 0, gas: 0, width: 101, height: 101, first: 0, rows: 101, data: new Uint16Array(2 * 101 * 101).map((_, i) => (i % 2 ? 512 : 1 + (loss + 40) / EXCESS_UNIT)) } as Patch);
  }
  const all = { ...sector, antenna: { ...sector.antenna, h: new Float32Array(360) } };
  const s = c.shares([all, { ...all, id: 's2', key: 'b' }])!;
  assert.deepEqual(s.parts, [1, 0, 0, 0]);
  assert.ok(Math.abs(s.area - 25 * Math.PI) < 0.2);
});

test('the elevation goes from -90 to 90 degrees', () => {
  assert.equal(elevation(512), 0);
  assert.equal(elevation(1023), 90);
  assert.equal(elevation(1), -90);
});

test('on open land the margin changes without steps', () => {
  const c = new Coverage();
  flat(c, 1, 0, 100, () => 80);
  let last = Infinity;
  for (let d = 2000; d < 2200; d += 5) { // one step of the old maps was 0.6 dB, or 150 m here
    const m = c.probe([sector], 'classes', 5000, 5000 + d)!.margin;
    assert.ok(m < last && last - m < 0.03 || last === Infinity, `${d} m: ${last} ${m}`);
    last = m;
  }
});

test('the cuts of new and old antennas', () => {
  const text = (b: Uint8Array) => btoa(String.fromCharCode(...b));
  const fine = new Uint8Array(720).fill(1), old = new Uint8Array(360).fill(15);
  assert.ok(Math.abs(cutOf(text(fine))[359] - 2.57) < 1e-5);
  assert.ok(Math.abs(cutOf(text(old))[0] - 3) < 1e-5);
});

test('each building with a link counts one time', async () => {
  const c = new Coverage();
  flat(c, 1, 0, 100, () => 74); // 80 dB at 2 km
  // cells of 64 m: two in front of the antenna, one behind it, one outside the circle
  const cells = [[5000, 7000, 3], [5200, 8000, 300], [5000, 2000, 7], [5000, 10500, 9]].map(([e, n, k]) => [Math.floor(n / 64) * 2 ** 20 + Math.floor(e / 64), k]).sort((a, b) => a[0] - b[0]);
  const b: number[] = [], put = (v: number) => { for (; v > 127; v = Math.floor(v / 128)) b.push((v % 128) | 128); b.push(v); };
  let last = 0;
  for (const [at, k] of cells) { put(at - last); put(k); last = at; }
  const z = new Uint8Array(await new Response(new Blob([Uint8Array.from(b)]).stream().pipeThrough(new CompressionStream('deflate-raw'))).arrayBuffer());
  const homes = await homesOf({ cell: 64, cells: btoa(String.fromCharCode(...z)) });
  assert.deepEqual([...homes.count].sort((a, b) => a - b), [3, 7, 9, 300]);
  const other = { ...sector, id: 's2' };
  assert.equal(await c.reached([sector, other], homes, () => true), 303);
  assert.equal(await c.reached([{ ...sector, budget: 200 }], homes, () => true), 310, 'also behind the antenna');
  assert.equal(await c.reached([{ ...sector, budget: 20 }], homes, () => true), 0);
});

test('the area behind the reach of a radio does not count', () => {
  const c = new Coverage();
  flat(c, 1, 0, 100, () => 60);
  const all = { ...sector, antenna: { ...sector.antenna, h: new Float32Array(360) } };
  assert.ok(Math.abs(c.shares([all])!.area - Math.PI * 25) < 1);
  const near = c.shares([{ ...all, reach: 1000 }])!;
  assert.ok(Math.abs(near.area - Math.PI) < 0.1 && near.parts[0] === 1);
});
