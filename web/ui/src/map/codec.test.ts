import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { APRON, decodeClasses, decodeSmooth, loadModels, readLength, SIZE } from './codec.ts';

const view = new URL('../../../../ridgeline/view/', import.meta.url);
loadModels(readFileSync(new URL('models.bin', view)));

function sum(v: ArrayLike<number>) {
  let h = 2166136261;
  for (let i = 0; i < v.length; i++) h = Math.imul(h ^ v[i], 16777619);
  return h >>> 0;
}

// The Go tests write these files with "go test ./ridgeline/view -vectors".
for (const level of [1, 3, 7]) {
  test(`level ${level} is equal to the decoder in Go`, () => {
    const b = readFileSync(new URL(`testdata/level${level}.bin`, view));
    const planes: Uint8Array[] = [];
    let at = 1;
    for (let i = 0; i < 3; i++) {
      const n = b.readUInt32LE(at);
      planes.push(b.subarray(at + 4, at + 4 + n));
      at += 4 + n;
    }
    const [mask, start] = readLength(planes[0], 0);
    assert.equal(sum(decodeSmooth(planes[0], start + mask, SIZE + 2 * APRON, APRON)), b.readUInt32LE(at));
    assert.equal(sum(decodeClasses(planes[2], 0, (SIZE >> Math.max(0, 2 - level)) + 2)), b.readUInt32LE(at + 4));
    const broken = planes[2].slice();
    broken[broken.length >> 1] ^= 4;
    assert.throws(() => decodeClasses(broken, 0, (SIZE >> Math.max(0, 2 - level)) + 2));
  });
}

test('speed', () => {
  const b = readFileSync(new URL('testdata/level3.bin', view));
  const p = b.subarray(5, 5 + b.readUInt32LE(1));
  const [mask, start] = readLength(p, 0);
  const t = performance.now();
  for (let i = 0; i < 100; i++) decodeSmooth(p, start + mask, SIZE + 2 * APRON, APRON);
  console.log(`heights: ${((performance.now() - t) / 100).toFixed(2)} ms for each tile`);
});
