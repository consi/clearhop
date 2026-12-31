import assert from 'node:assert/strict';
import test from 'node:test';
import { Coverage, elevation, type SectorView } from './coverage.ts';
import type { Patch } from './types.ts';

const gl = { deleteTexture() {} } as unknown as WebGL2RenderingContext;

function setup() {
  const c = new Coverage();
  let id = 0;
  const patch = (pass: number, west: number, north: number, step: number, size: number, rows = size): Patch =>
    ({ id, pass, west, north, step, noise: 0, width: size, height: size, first: 0, rows, data: new Uint8Array(2 * size * rows) }) as Patch;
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

/** a sector in the centre of the maps of setup, and a complete map with one loss */
function flat(c: Coverage, id: number, pass: number, step: number, loss: (i: number) => number) {
  const size = 10000 / step + 1, data = new Uint8Array(2 * size * size);
  for (let i = 0; i < size * size; i++) data.set([loss(i), 128], 2 * i);
  if (pass === 0) c.expect(id, 'a', 5000);
  c.add(gl, { id, pass, west: 0, north: 10000, step, noise: 0, width: size, height: size, first: 0, rows: size, data } as Patch);
}
const sector: SectorView = {
  id: 's1', key: 'a', e: 5000, n: 5000, azimuth: 0, tilt: 0, skew: 0, edge: false, budget: 100, threshold: -90, snr: 10, extra: 3,
  antenna: { name: '', peak: 0, width: 90, elevation: 360, h: Uint8Array.from({ length: 360 }, (_, i) => (i > 90 && i < 270 ? 100 : 0)), v: new Uint8Array(360) },
};

test('the probe has the values of the client', () => {
  const c = new Coverage();
  flat(c, 1, 0, 100, () => 51); // 80 dB
  const p = c.probe([sector], 'classes', 5000, 7000)!;
  assert.deepEqual([p.margin, p.signal, p.snr].map(Math.round), [20, -67, 33]);
  assert.equal(Math.round(c.probe([sector], 'classes', 5000, 3000)!.margin), 0, 'behind the antenna');
  assert.equal(c.probe([sector], 'classes', 5000, 10500), undefined);
  // a sector with more margin, and one with more signal
  const loud = { ...sector, id: 's2', budget: 95, threshold: -70 };
  assert.equal(c.probe([sector, loud], 'margin', 5000, 7000)!.id, 's1');
  assert.equal(c.probe([sector, loud], 'signal', 5000, 7000)!.id, 's2');
});

test('a complete map decides where the data ends', () => {
  const c = new Coverage();
  flat(c, 1, 0, 400, () => 51);
  flat(c, 1, 2, 100, (i) => (i % 101 > 60 ? 0 : 51));
  assert.ok(c.probe([sector], 'classes', 5500, 6000));
  assert.equal(c.probe([sector], 'classes', 6500, 6000), undefined);
});

test('the largest loss is no signal, also with a very large budget', () => {
  const { c } = setup();
  flat(c, 900, 0, 200, () => 255);
  flat(c, 900, 1, 50, () => 255);
  flat(c, 900, 2, 20, () => 255);
  const strong = { ...sector, budget: 240 };
  assert.deepEqual(c.shares([strong])!.parts, [0, 0, 0, 0]);
  assert.ok(c.probe([strong], 'classes', 5000, 7000)!.deep);
});

test('the shares come from a detail map if it has the complete circle', () => {
  const { c } = setup();
  flat(c, 901, 0, 200, () => 10);
  flat(c, 901, 1, 50, () => 10);
  flat(c, 901, 2, 20, () => 10);
  const all = { ...sector, antenna: { ...sector.antenna, h: new Uint8Array(360) } };
  assert.equal(c.shares([all])!.parts[0], 1);
  c.expect(902, 'a', 0, 10);
  flat(c, 902, 3, 20, () => 200);
  assert.deepEqual(c.shares([all])!.parts, [0, 0, 0, 0]);
});

test('the elevation goes from -90 to 90 degrees', () => {
  assert.equal(elevation(128), 0);
  assert.equal(elevation(255), 90);
  assert.equal(elevation(1), -90);
  assert.ok(Math.abs(elevation(148) - 2.23) < 0.01);
});
