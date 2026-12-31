// The messages with rows of coverage maps, see web/PROTOCOL.md.
import { EXCESS_UNIT, type Patch } from './types.ts';

interface Held { west: number; north: number; step: number; width: number; rows: number; /** with the step of the message */ data: Uint16Array }

/** The number of detail maps to keep: the new one and mostBases in web/cover.go. */
const MOST_HELD = 6;

/** unpack reads deflate. */
export const unpack = async (b: Uint8Array) => new Uint8Array(await new Response(new Blob([b as Uint8Array<ArrayBuffer>]).stream().pipeThrough(new DecompressionStream('deflate-raw'))).arrayBuffer());

/** CoverRows keeps the last maps, because the server does not send the places that are already in one of them. */
export class CoverRows {
  private held = new Map<string, Held>();
  private details: string[] = [];
  private circle = 0; // number of the last map of a complete circle

  private endCircle() {
    for (let p = 0; p < 3; p++) this.held.delete(`${this.circle}/${p}`);
  }

  /** read decodes a message, one after the other. The patch has the loss and the elevation of each place side by side, as the texture needs them. */
  async read(b: Uint8Array): Promise<Patch> {
    const v = new DataView(b.buffer, b.byteOffset), f = (i: number) => v.getFloat64(6 + 8 * i, true), u = (i: number) => v.getUint16(62 + 2 * i, true);
    const id = v.getUint32(1, true), pass = b[5], key = `${id}/${pass}`, [west, north, step, noise, free, gas, unit] = [0, 1, 2, 3, 4, 5, 6].map(f), [width, height, first, rows] = [0, 1, 2, 3].map(u);
    const flat = await unpack(b.subarray(75)), sent = flat.length / 4;
    if (pass !== 3 && id !== this.circle) {
      this.endCircle();
      this.circle = id;
    }
    let m = this.held.get(key);
    if (!m) {
      this.held.set(key, (m = { west, north, step, width, rows: 0, data: new Uint16Array(2 * width * height) }));
      if (pass === 3 && this.details.push(key) > MOST_HELD) this.held.delete(this.details.shift()!);
    }
    const number = v.getUint32(70, true), base = number ? this.held.get(`${number}/${b[74]}`) : undefined;
    if (number && !base) throw new Error('the base of a map is not there');
    const place = (at: number, most: number) => { // of the base, or -1 if the server sends it
      const i = Math.round(at);
      return Math.abs(at - i) < 1e-3 && i >= 0 && i < most ? i : -1;
    };
    const columns = new Int32Array(width).fill(-1), data = new Uint16Array(2 * width * rows), scale = Math.round(unit / EXCESS_UNIT);
    if (base) for (let x = 0; x < width; x++) columns[x] = place((west - base.west + x * step) / base.step, base.width);
    for (let k = 0; k < 2; k++) {
      for (let y = 0, to = k, high = 2 * k * sent, low = high + sent; y < rows; y++) {
        const j = base ? place((base.north - north + (first + y) * step) / base.step, base.rows) : -1;
        for (let x = 0, last = 0; x < width; x++, to += 2) {
          if (j >= 0 && columns[x] >= 0) last = base!.data[2 * (j * base!.width + columns[x]) + k];
          else { // the difference to the place in the west
            const d = (flat[high++] << 8) | flat[low++];
            last += (d >> 1) ^ -(d & 1);
          }
          data[to] = last;
        }
      }
    }
    m.data.set(data, 2 * width * first);
    m.rows = first + rows;
    if (pass === 2 && m.rows === height) this.endCircle();
    if (scale !== 1) for (let i = 0; i < data.length; i += 2) if (data[i]) data[i] = (data[i] - 1) * scale + 1; // all maps get the same step
    return { id, pass, west, north, step, noise, free, gas, width, height, first, rows, data };
  }
}
