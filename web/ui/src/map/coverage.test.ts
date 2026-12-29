import assert from 'node:assert/strict';
import test from 'node:test';
import { Coverage } from './coverage.ts';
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
