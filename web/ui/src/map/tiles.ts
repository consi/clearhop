import { SIZE } from './codec.ts';
import type { Camera } from './camera.ts';
import type { Placed, Renderer, Textures } from './renderer.ts';
import type { Shapes } from './shapes.ts';
import { COVER, keyText, MAX_LEVEL, OBJECTS, SHAPE_LEVEL, type Decoded, type Item, type Key } from './types.ts';

interface Tile extends Key {
  textures: Textures;
  have: number; // planes
  pending: number;
  partial: boolean;
  failed: number; // planes that the server or the decoder could not make
  born: number; // time of the first picture, for the fade
  used: number; // number of the last frame that needed it
  low: number;
  high: number;
  wanted: boolean;
  shapes?: Shapes;
  /** the picture of the shapes is older than the shapes */
  stale: boolean;
}

const FADE = 140; // ms

/** Tiles selects the tiles for a view, asks for the missing ones, and keeps the old ones as long as there is space. */
export class Tiles {
  private all = new Map<string, Tile>();
  private frame = 0;
  private incoming: Decoded[] = [];
  private lastPlan = '';
  /** the heights on the screen, for the local colour ramp */
  range: [number, number] = [0, 200];
  waiting = 0;

  constructor(private renderer: Renderer, private ask: (type: 'want' | 'cancel', items: Item[]) => void, private look: (keys: Key[]) => void) {}

  /**
   * level selects cells of 0.8 to 1.6 pixels, or 1.1 to 2.2 pixels on a screen with small pixels. More detail is not visible.
   */
  static level(cam: Camera, ratio: number): number {
    return Math.min(MAX_LEVEL, Math.max(0, Math.floor(Math.log2(((ratio > 1.4 ? 2.2 : 1.6) * cam.scale) / ratio))));
  }

  /** shape keeps the new shapes of a tile. */
  shape(s: Shapes) {
    const t = this.all.get(keyText(s));
    if (!t) return;
    t.shapes = s;
    t.stale = true;
  }

  /** bake draws the shapes of the visible tiles. Each picture has the size that the tile has on the screen, or up to two times as many pixels. */
  private bake(cam: Camera, ratio: number, list: Iterable<Tile>, now: number): boolean {
    const end = now + 3;
    let left = 6;
    for (const t of list) {
      if (!t.shapes) continue;
      const side = ((SIZE * 2 ** t.level) / cam.scale) * ratio, size = Math.min(2048, Math.max(256, 2 ** Math.ceil(Math.log2(side) - 0.05))), old = t.textures.shapeSize;
      if (!t.stale && old && size <= old && size * 2 >= old) continue;
      if (left-- <= 0 || performance.now() > end) return true;
      this.renderer.bake(t.textures, t.shapes, size);
      t.stale = false;
    }
    return false;
  }

  receive(d: Decoded) {
    this.incoming.push(d);
  }

  /** settle moves decoded tiles to the graphics processor, but only for a short time in each frame. */
  settle(now: number): boolean {
    const end = performance.now() + 5;
    while (this.incoming.length && performance.now() < end) {
      const d = this.incoming.shift()!;
      const t = this.all.get(keyText(d));
      if (!t) continue;
      if (d.failed) { // the last picture stays; the next plan does not ask again until a new connection
        t.failed |= d.planes;
        t.pending &= ~d.planes;
        t.have |= d.planes;
        continue;
      }
      this.renderer.upload(t.textures, d);
      if (d.terrain) {
        if (!t.born) t.born = now;
        t.low = d.low;
        t.high = d.high;
      }
      t.have |= d.planes;
      t.pending &= ~d.planes;
      t.partial = d.partial;
    }
    return this.incoming.length > 0;
  }

  /** refresh asks again for the tiles that the server could not complete. */
  refresh() {
    for (const t of this.all.values()) {
      if (t.partial) {
        t.have = 0; // it stays partial until the new answer, so the tiles around it show through
      }
    }
    this.lastPlan = '';
  }
  /** forget removes the answers that will not come after a new connection, and tries the failed tiles again. */
  forget() {
    for (const t of this.all.values()) {
      t.have &= ~t.failed;
      t.pending = t.failed = 0;
    }
    this.lastPlan = '';
  }
  clear(textures = true) {
    if (textures) for (const t of this.all.values()) this.renderer.release(t.textures);
    this.all.clear();
    this.incoming = [];
    this.lastPlan = '';
  }

  private span(cam: Camera, level: number, margin: number): [number, number, number, number] {
    const size = SIZE * 2 ** level, m = margin * cam.scale;
    const [w, n] = cam.toMap(0, 0), [e, s] = cam.toMap(cam.width, cam.height);
    const c = (v: number) => Math.floor((v + 0.5) / size);
    return [Math.max(0, c(w - m)), Math.max(0, c(s - m)), c(e + m), c(n + m)];
  }

  /** plan asks for the planes that the view needs: first the sharp tiles from the middle, then the coarse ones below them. */
  plan(cam: Camera, ratio: number, planes: number, force = false) {
    const level = Tiles.level(cam, ratio);
    const near = this.span(cam, level, 0), far = this.span(cam, level, 160);
    const text = `${level}/${far}/${planes}`;
    if (text === this.lastPlan && !force) return;
    this.lastPlan = text;
    const list: Key[] = [];
    const add = (l: number, [x0, y0, x1, y1]: number[]) => {
      const some: [number, Key][] = [];
      const size = SIZE * 2 ** l;
      for (let y = y0; y <= y1; y++) for (let x = x0; x <= x1; x++) some.push([Math.hypot((x + 0.5) * size - cam.e, (y + 0.5) * size - cam.n), { level: l, x, y }]);
      some.sort((a, b) => a[0] - b[0]);
      list.push(...some.map((s) => s[1]));
    };
    // The level two steps up has 1/16 of the tiles. It comes first, so there is a picture at once, also after a zoom out.
    const coarse = Math.min(MAX_LEVEL, level + 2);
    if (coarse > level) add(coarse, this.span(cam, coarse, 300));
    add(level, near);
    add(level, far);
    this.look(level <= SHAPE_LEVEL ? list.filter((k) => k.level === level) : []);
    const want: Item[] = [], keys = new Set<string>();
    for (const t of this.all.values()) t.wanted = false;
    for (const k of list) {
      const id = keyText(k);
      if (keys.has(id)) continue;
      keys.add(id);
      let t = this.all.get(id);
      if (!t) {
        t = { ...k, textures: { shapeSize: 0, objectSize: 0, coverSize: 0, qualitySize: 0, base: 0 }, have: 0, pending: 0, partial: false, failed: 0, born: 0, used: this.frame, stale: false, low: 0, high: 0, wanted: true };
        this.all.set(id, t);
      }
      t.wanted = true;
      let p = planes & ~(t.have | t.pending);
      if (p & OBJECTS && k.level <= SHAPE_LEVEL) p |= COVER; // the decoder needs both at the same time
      if (p) {
        want.push({ ...k, planes: p });
        t.pending |= p;
      }
    }
    const cancel: Item[] = [];
    for (const [id, t] of this.all) {
      if (t.pending && !t.wanted) {
        cancel.push({ level: t.level, x: t.x, y: t.y, planes: t.pending });
        t.pending = 0;
        if (!t.have) this.all.delete(id);
      }
    }
    if (cancel.length) this.ask('cancel', cancel);
    if (want.length) this.ask('want', want);
  }

  /** place returns the tiles to draw, the coarse ones first. A missing tile shows its parents or its children. */
  place(cam: Camera, ratio: number, now: number): { list: Placed[]; moves: boolean } {
    this.frame++;
    const level = Tiles.level(cam, ratio);
    const [x0, y0, x1, y1] = this.span(cam, level, 0);
    const draw = new Map<Tile, number>();
    let moves = false, low = Infinity, high = -Infinity;
    this.waiting = 0;
    const show = (t: Tile, fade: number) => {
      t.used = this.frame;
      draw.set(t, Math.max(fade, draw.get(t) ?? 0));
    };
    for (let y = y0; y <= y1; y++) {
      for (let x = x0; x <= x1; x++) {
        const t = this.all.get(`${level}/${x}/${y}`);
        let fade = 0;
        if (t) t.used = this.frame;
        if (t?.textures.terrain) {
          fade = Math.min(1, (now - t.born) / FADE);
          show(t, fade);
          low = Math.min(low, t.low);
          high = Math.max(high, t.high);
          if (fade < 1) moves = true;
        } else if (t && t.have & 1 && !t.partial) continue; // no data here
        else this.waiting++;
        if (fade >= 1 && !t!.partial) continue; // a partial tile has holes, and other levels can fill them
        let parent = false;
        for (let k = 1; level + k <= MAX_LEVEL && !parent; k++) {
          const p = this.all.get(`${level + k}/${x >> k}/${y >> k}`);
          if (p?.textures.terrain) {
            show(p, 1);
            parent = true;
          }
        }
        for (let k = 1; k <= 2 && level - k >= 0; k++) {
          const n = 1 << k;
          for (let i = 0; i < n * n; i++) {
            const c = this.all.get(`${level - k}/${x * n + (i % n)}/${y * n + Math.floor(i / n)}`);
            if (c?.textures.terrain) show(c, 1);
          }
        }
      }
    }
    if (high > low) {
      const goal: [number, number] = [low, Math.max(high, low + 10)];
      for (const i of [0, 1] as const) {
        const d = goal[i] - this.range[i];
        this.range[i] += Math.abs(d) < 0.3 ? d : d * 0.18;
        if (Math.abs(d) >= 0.3) moves = true;
      }
    }
    // The sharp tiles of this level come last, and finer ones that replace a missing tile before them.
    const list = [...draw].sort(([a], [b]) => (a.level === level ? 1 : 0) - (b.level === level ? 1 : 0) || b.level - a.level).map(([t, fade]) => ({ level: t.level, x: t.x, y: t.y, textures: t.textures, fade }));
    if (this.bake(cam, ratio, [...draw.keys()].filter((t) => t.level <= SHAPE_LEVEL), performance.now())) moves = true;
    this.trim(draw.size);
    return { list, moves };
  }

  private trim(visible: number) {
    let pixels = 0; // of the pictures that are not on the screen; they can be made again at once
    for (const t of [...this.all.values()].filter((t) => t.textures.shapeSize && t.used < this.frame).sort((a, b) => b.used - a.used)) {
      pixels += t.textures.shapeSize ** 2;
      if (pixels > 16e6) this.renderer.strip(t.textures);
    }
    const limit = Math.max(260, visible * 3);
    if (this.all.size <= limit) return;
    const old = [...this.all].filter(([, t]) => !t.wanted && t.used < this.frame - 30).sort(([, a], [, b]) => a.used - b.used);
    for (const [id, t] of old.slice(0, this.all.size - limit)) {
      this.renderer.release(t.textures);
      this.all.delete(id);
    }
  }
}
