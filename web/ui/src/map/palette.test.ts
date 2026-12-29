import assert from 'node:assert/strict';
import test from 'node:test';
import { classes, paintOf, palettes, rescale, spread, valid } from './palette.ts';

const color = (p: { ramp: Uint8Array }, i: number) => `#${[...p.ramp.slice(4 * i, 4 * i + 3)].map((v) => v.toString(16).padStart(2, '0')).join('')}`;

test('the classes have their colours at the limits', () => {
  const p = paintOf('classes', []);
  assert.equal(p.ramp[3], 0);
  const at = (m: number) => color(p, Math.min(255, 1 + Math.floor((m - p.low) * p.steps)));
  assert.deepEqual([0, 9.9, 10, 19.9, 20, 60, 90].map(at), [2, 2, 1, 1, 0, 0, 0].map((i) => classes[i].color));
});

test('a smooth scale goes from the first to the last colour', () => {
  const p = paintOf('signal', [{ at: -120, color: '#000000' }, { at: -100, color: '#ff0000' }, { at: -80, color: '#ffff00' }]);
  assert.equal(color(p, 1), '#010000');
  assert.equal(color(p, 255), '#ffff00');
  assert.ok(Math.abs(p.ramp[4 * 128] - 255) < 3 && p.ramp[4 * 128 + 1] < 4);
});

test('two stops with the same value make an edge', () => {
  const p = paintOf('snr', [{ at: 0, color: '#000000' }, { at: 10, color: '#000000' }, { at: 10, color: '#ffffff' }, { at: 20, color: '#ffffff' }]);
  assert.equal(color(p, 120), '#000000');
  assert.equal(color(p, 135), '#ffffff');
});

test('the stops', () => {
  const s = spread(palettes[0].colors, -120, -40);
  assert.deepEqual(s.map((x) => x.at), [-120, -100, -80, -60, -40]);
  assert.deepEqual(rescale(s, 0, 40).map((x) => x.at), [0, 10, 20, 30, 40]);
  assert.ok(valid(s));
  for (const bad of [undefined, [], [s[0]], [s[1], s[0]], [s[0], { ...s[0] }], [s[0], { at: 1, color: 'red' }], [s[0], { at: NaN, color: '#000000' }]]) assert.ok(!valid(bad));
});
