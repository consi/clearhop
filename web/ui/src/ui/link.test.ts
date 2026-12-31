import assert from 'node:assert/strict';
import { test } from 'node:test';
import { freeRange, otherBands } from './link.ts';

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
