import assert from 'node:assert/strict';
import { test } from 'node:test';
import { freeRange, otherBands, unpack, type Result } from './link.ts';

test('the range on a free path', () => {
  const free = 107.72, gas = 0.009; // 5.8 GHz
  assert.ok(Math.abs(freeRange(128, free, gas) - 10.2) < 0.2);
  assert.ok(Math.abs(freeRange(114, free, gas) - 2.05) < 0.1);
  assert.ok(freeRange(163, free, gas) > 100);
  assert.ok(freeRange(150, 128, 15) < 4, 'oxygen at 60 GHz');
  assert.ok(freeRange(20, free, gas) < 0.01);
});

test('a preset keeps the client if another sector has another band', () => {
  assert.ok(!otherBands(5.8, []));
  assert.ok(!otherBands(5.8, [{ ghz: 5.8 }]));
  assert.ok(otherBands(0.145, [{ ghz: 5.8 }]));
});

test('the profile has the heights in m', () => {
  const r = unpack({ profile: { at: [0, 28, 27], terrain: [7668, -12, 3], object: [0, 105, -105], kind: 'gtg' } } as Result);
  assert.deepEqual(r.profile, { at: [0, 28, 55], terrain: [766.8, 765.6, 765.9], object: [0, 10.5, 0], kind: 'gtg' });
});
