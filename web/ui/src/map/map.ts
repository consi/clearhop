import { Camera } from './camera.ts';
import DecodeWorker from './decode.worker.ts?worker';
import NetWorker from './net.worker.ts?worker';
import ShapeWorker from './shape.worker.ts?worker';
import type { ToShaper } from './shape.worker.ts';
import type { Shapes } from './shapes.ts';
import type { ClimateView } from './climate.ts';
import type { SectorView } from './coverage.ts';
import type { Paint } from './palette.ts';
import { Overlay, type LinkView, type Place, type Point, type SectorMarks } from './overlay.ts';
import { Renderer } from './renderer.ts';
import type { Layers, Theme } from './themes.ts';
import { Tiles } from './tiles.ts';
import { COVER, OBJECTS, QUALITY, TERRAIN, type Decoded, type FromNet, type ServerState, type ToNet } from './types.ts';

export interface MapEvents {
  state(s: ServerState): void;
  online(on: boolean): void;
  /** the pointer moved over the map; nothing if it left */
  pointer(at?: Point): void;
  click(at: Point): void;
  /** the user moves a point: a or b of the link, or a point of the sector */
  drag(id: string, at: Point, done: boolean): void;
  /** the user pressed a point without moving it */
  pick(id: string): void;
  /** new rows of the coverage map arrived */
  cover(): void;
  view(): void;
  bytes(received: number, cached: number): void;
  problem(text: string): void;
}

/** MapView has the canvas, the workers and the input of the map. It draws only when something changes. */
export class MapView {
  readonly cam = new Camera();
  link: LinkView = { state: 'none' };
  sector: { marks: SectorMarks; views: SectorView[]; opacity: number; paint: Paint } | undefined;
  /** the next press on the map selects a place */
  aiming = false;
  /** the user moved the map */
  touched = false;
  /** The view has its first place. Before that, there is nothing to draw. */
  placed = false;
  private renderer: Renderer;
  private tiles: Tiles;
  private overlay: Overlay;
  private net = new NetWorker();
  private shaper = new ShapeWorker();
  private ratio = 1;
  private dirty = false;
  private last = 0;
  private version = '';
  private ready = -1;
  private calls = new Map<number, { done: (v: never) => void; fail: (e: Error) => void; progress?: (done: number) => void }>();
  climate: ClimateView | undefined;
  private callId = 0;
  private lastPlan = 0;
  private later = 0;
  private online = false;

  constructor(private box: HTMLElement, private canvas: HTMLCanvasElement, private top: HTMLCanvasElement, private theme: Theme, private layers: Layers, private strength: number, private on: MapEvents) {
    this.renderer = new Renderer(canvas, () => {
      this.clear(false);
      this.redraw();
    });
    this.tiles = new Tiles(this.renderer, (type, items) => this.post({ type, items }), (keys) => this.shaper.postMessage({ type: 'view', keys } satisfies ToShaper));
    this.overlay = new Overlay(top, (items) => this.online ? this.post({ type: 'want', items }) : this.overlay.forget());
    const ports: MessagePort[] = [], cells: MessagePort[] = [];
    for (let i = Math.min(4, Math.max(1, (navigator.hardwareConcurrency || 4) - 2)); i > 0; i--) {
      const w = new DecodeWorker(), c = new MessageChannel(), s = new MessageChannel();
      w.postMessage([c.port1, s.port1], [c.port1, s.port1]);
      cells.push(s.port2);
      w.onmessage = (e: MessageEvent<Decoded>) => {
        this.tiles.receive(e.data);
        this.redraw();
      };
      ports.push(c.port2);
    }
    this.shaper.postMessage({ type: 'ports', ports: cells } satisfies ToShaper, cells);
    this.shaper.onmessage = (e: MessageEvent<Shapes>) => {
      this.tiles.shape(e.data);
      this.redraw();
    };
    this.net.onmessage = (e: MessageEvent<FromNet>) => this.receive(e.data);
    this.post({ type: 'start', url: `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws`, ports }, ports);
    fetch('/places.json').then((r) => r.json()).then((p: Place[]) => {
      this.overlay.places = p;
      this.redraw();
    }).catch(() => on.problem('The names of the places are not available.'));
    document.fonts.ready.then(() => {
      this.overlay.restyle();
      this.redraw();
    });
    new ResizeObserver(() => this.resize()).observe(box);
    this.resize();
    this.input();
  }

  get places() {
    return this.overlay.places;
  }

  private clear(textures = true) {
    this.tiles.clear(textures);
    this.shaper.postMessage({ type: 'clear' } satisfies ToShaper);
  }

  private post(m: ToNet, move: Transferable[] = []) {
    this.net.postMessage(m, move);
  }

  /** call asks the server for a calculation. */
  call<T>(method: string, params: unknown, o: { started?: (id: number) => void; progress?: (done: number) => void } = {}): Promise<T> {
    if (!this.online) return Promise.reject(new Error('There is no connection to the server.'));
    const id = ++this.callId;
    o.started?.(id);
    this.post({ type: 'call', text: JSON.stringify({ id, method, params }) });
    return new Promise((done, fail) => this.calls.set(id, { done, fail, progress: o.progress }));
  }

  private receive(m: FromNet) {
    switch (m.type) {
      case 'online':
      case 'offline':
        this.online = m.type === 'online';
        this.tiles.forget();
        this.overlay.forget();
        for (const c of this.calls.values()) c.fail(new Error('The connection to the server ended.'));
        this.calls.clear();
        this.on.online(this.online);
        this.redraw();
        break;
      case 'borders':
        this.overlay.receive(m.data);
        this.redraw();
        break;
      case 'cover':
        if (this.renderer.coverage.add(this.renderer.gl, m.patch)) {
          this.on.cover();
          this.redraw();
        }
        break;
      case 'bytes':
        this.on.bytes(m.received, m.cached);
        break;
      case 'text': {
        const v = JSON.parse(m.text);
        if (v.event === 'state') {
          const s = v as ServerState;
          if (this.version && s.version !== this.version) this.clear();
          else if (s.ready !== this.ready) this.tiles.refresh();
          this.version = s.version;
          this.ready = s.ready;
          this.on.state(s);
          this.redraw();
        } else if (v.event === 'progress') {
          this.calls.get(v.id)?.progress?.(v.done);
        } else {
          const c = this.calls.get(v.id);
          this.calls.delete(v.id);
          if (v.error) c?.fail(new Error(v.error));
          else c?.done(v.result as never);
        }
      }
    }
  }

  /** cover asks for a new coverage map. The rows arrive while the promise waits. */
  cover<T>(key: string, query: { radius: number; quick: boolean }, progress: (done: number) => void): Promise<T> {
    return this.call<T>('cover', query, { started: (id) => this.renderer.coverage.expect(id, key, query.radius), progress });
  }
  /** detail asks for more places in the window of the coverage map. */
  detail<T>(key: string, query: { window: number[]; step: number }, progress: (done: number) => void): Promise<T> {
    return this.call<T>('detail', query, { started: (id) => this.renderer.coverage.expect(id, key, 0, query.step), progress });
  }
  /** window returns the visible part of the map: west, south, east, north. */
  window(): [number, number, number, number] {
    const [w, n] = this.cam.toMap(0, 0), [e, s] = this.cam.toMap(this.cam.width, this.cam.height);
    return [w, s, e, n];
  }
  /** recall shows an earlier detail map if it is sufficient for a window. */
  recall(key: string, [west, south, east, north]: number[], step: number): boolean {
    const ok = this.renderer.coverage.recall(this.renderer.gl, key, west, south, east, north, step);
    if (ok) this.redraw();
    return ok;
  }
  get coverage() {
    return this.renderer.coverage;
  }
  /** keepCover removes the coverage maps that no sector needs. */
  keepCover(list: { id: string; key: string }[]) {
    this.renderer.coverage.keep(this.renderer.gl, list);
    this.redraw();
  }
  /** pin marks a position. */
  pin(at?: Point) {
    this.overlay.pin = at;
    this.redraw();
  }
  /** show moves the map to a point if it is not on the screen. */
  show([e, n]: Point) {
    const [x, y] = this.cam.toScreen(e, n), edge = 60;
    if (x > edge && y > edge && x < this.cam.width - edge && y < this.cam.height - edge) return;
    this.cam.fly(e, n, Math.min(this.cam.scale, 20));
    this.redraw();
  }
  clearCover() {
    this.renderer.coverage.clear(this.renderer.gl);
    this.tell('stop');
    this.redraw();
  }

  /** picture returns the map as it is on the screen. */
  picture(): Promise<Blob | null> {
    this.renderer.forget();
    this.frame(performance.now()); // the canvas of the graphics processor is only readable directly after drawing
    const c = document.createElement('canvas');
    c.width = this.canvas.width;
    c.height = this.canvas.height;
    const g = c.getContext('2d')!;
    g.drawImage(this.canvas, 0, 0);
    g.drawImage(this.top, 0, 0);
    return new Promise((done) => c.toBlob(done, 'image/png'));
  }

  /** tell sends a message that has no answer. */
  tell(method: string, params?: unknown) {
    if (this.online) this.post({ type: 'call', text: JSON.stringify({ id: ++this.callId, method, params }) });
  }

  setLook(theme: Theme, layers: Layers, strength: number) {
    [this.theme, this.layers, this.strength] = [theme, layers, strength];
    this.redraw();
  }

  private resize() {
    const r = this.box.getBoundingClientRect();
    this.ratio = Math.min(3, window.devicePixelRatio || 1);
    this.cam.width = Math.max(1, r.width);
    this.cam.height = Math.max(1, r.height);
    for (const c of [this.canvas, this.top]) {
      c.width = Math.max(1, Math.round(r.width * this.ratio));
      c.height = Math.max(1, Math.round(r.height * this.ratio));
    }
    this.renderer.forget();
    // Draw at once. An empty canvas would flash.
    this.frame(performance.now());
  }

  redraw = () => {
    if (this.dirty) return;
    this.dirty = true;
    requestAnimationFrame((t) => {
      this.dirty = false;
      this.frame(t);
    });
  };

  private frame(now: number) {
    if (!this.placed) return;
    const dt = this.last && now - this.last < 100 ? now - this.last : 16;
    this.last = now;
    const moves = this.cam.step(dt);
    const more = this.tiles.settle(now);
    const planes = TERRAIN | (this.layers.objects ? OBJECTS : 0) | (this.layers.cover || this.layers.objects ? COVER : 0) | (this.layers.quality ? QUALITY : 0);
    if (this.online) {
      // During a movement, a new plan each 60 ms is sufficient. The server cancels what left the screen.
      if (!moves || now - this.lastPlan > 60) {
        this.tiles.plan(this.cam, this.ratio, planes);
        this.lastPlan = now;
      } else if (!this.later) {
        this.later = window.setTimeout(() => {
          this.later = 0;
          this.redraw();
        }, 70);
      }
    }
    const { list, moves: fades } = this.tiles.place(this.cam, this.ratio, now);
    this.renderer.draw(this.cam, this.ratio, list, this.theme, this.layers, this.strength, this.tiles.range, this.sector?.views, this.sector?.opacity, this.sector?.paint);
    this.overlay.draw(this.cam, this.ratio, this.theme, this.layers, Tiles.level(this.cam, this.ratio), this.link, this.sector?.marks, this.climate);
    this.on.view();
    if (moves || more || fades) this.redraw();
  }

  /** handle finds the point under the pointer. The points that are drawn last are on top. */
  private handle(x: number, y: number, reach: number): string | undefined {
    return this.overlay.handles.findLast((h) => Math.hypot(h.x - x, h.y - y) <= reach)?.id;
  }

  private input() {
    const el = this.top;
    const down = new Map<number, { x: number; y: number }>();
    let held: string | undefined, start = { x: 0, y: 0, t: 0 }, moved = false, track: { x: number; y: number; t: number }[] = [], lastTap = { x: 0, y: 0, t: 0 };
    const at = (e: MouseEvent) => {
      const r = el.getBoundingClientRect();
      return { x: e.clientX - r.left, y: e.clientY - r.top };
    };
    el.addEventListener('pointerdown', (e) => {
      if (e.button !== 0) return;
      const p = at(e);
      this.touched = true;
      el.setPointerCapture(e.pointerId);
      this.cam.stop();
      down.set(e.pointerId, p);
      if (down.size === 1) {
        start = { ...p, t: e.timeStamp };
        moved = false;
        track = [{ ...p, t: e.timeStamp }];
        held = this.handle(p.x, p.y, e.pointerType === 'touch' ? 26 : 15);
      } else if (held) { // a second finger: the movement of the point ends here
        if (moved) this.on.drag(held, this.cam.toMap(p.x, p.y), true);
        held = undefined;
      }
    });
    el.addEventListener('pointermove', (e) => {
      const p = at(e), old = down.get(e.pointerId);
      if (!old) {
        el.style.cursor = this.handle(p.x, p.y, 15) ? 'move' : this.aiming ? 'crosshair' : '';
        this.on.pointer(this.cam.toMap(p.x, p.y));
        return;
      }
      if (Math.hypot(p.x - start.x, p.y - start.y) > 4) moved = true;
      if (down.size === 2) {
        const [a, b] = [...down.entries()].map(([id, q]) => (id === e.pointerId ? [q, p] : [q, q]));
        const d0 = Math.hypot(a[0].x - b[0].x, a[0].y - b[0].y), d1 = Math.hypot(a[1].x - b[1].x, a[1].y - b[1].y);
        const m0 = { x: (a[0].x + b[0].x) / 2, y: (a[0].y + b[0].y) / 2 }, m1 = { x: (a[1].x + b[1].x) / 2, y: (a[1].y + b[1].y) / 2 };
        this.cam.pan(m1.x - m0.x, m1.y - m0.y);
        if (d0 > 0 && d1 > 0) this.cam.zoom(d0 / d1, m1.x, m1.y, true);
        moved = true;
        track = [];
      } else if (held) {
        if (moved) this.on.drag(held, this.cam.toMap(p.x, p.y), false);
      } else if (moved) {
        this.cam.pan(p.x - old.x, p.y - old.y);
        track.push({ ...p, t: e.timeStamp });
        while (track.length > 2 && e.timeStamp - track[0].t > 90) track.shift();
        el.style.cursor = 'grabbing';
      }
      down.set(e.pointerId, p);
      this.redraw();
    });
    const up = (e: PointerEvent) => {
      if (!down.delete(e.pointerId)) return;
      el.style.cursor = '';
      const p = at(e);
      if (held) {
        if (moved) this.on.drag(held, this.cam.toMap(p.x, p.y), true);
        else this.on.pick(held);
        held = undefined;
      } else if (moved && down.size === 0 && track.length > 1) {
        const a = track[0], b = track[track.length - 1], t = b.t - a.t;
        if (t > 12 && e.timeStamp - b.t < 40) this.cam.throw((b.x - a.x) / t, (b.y - a.y) / t);
      } else if (!moved && e.type === 'pointerup') {
        if (e.timeStamp - lastTap.t < 320 && Math.hypot(p.x - lastTap.x, p.y - lastTap.y) < 20 && !this.aiming) this.cam.zoom(0.5, p.x, p.y);
        else this.on.click(this.cam.toMap(p.x, p.y));
        lastTap = { ...p, t: e.timeStamp };
      }
      this.redraw();
    };
    el.addEventListener('pointerup', up);
    el.addEventListener('pointercancel', up);
    el.addEventListener('pointerleave', (e) => e.pointerType !== 'touch' && this.on.pointer()); // a finger leaves after each tap, and the values must stay
    el.addEventListener('wheel', (e) => {
      e.preventDefault();
      this.touched = true;
      const p = at(e);
      const lines = e.deltaMode === 1 ? 33 : e.deltaMode === 2 ? 400 : 1;
      const d = Math.max(-240, Math.min(240, e.deltaY * lines));
      this.cam.zoom(Math.exp(d * (e.ctrlKey ? 0.011 : 0.0022)), p.x, p.y, e.ctrlKey);
      this.redraw();
    }, { passive: false });
  }
}
