import type { Camera } from './camera.ts';
import { drawClimate, type ClimateView } from './climate.ts';
import { rgb, type Layers, type Theme } from './themes.ts';
import type { Item } from './types.ts';

export interface Place { name: string; kind: 'voivodeship' | 'county' | 'city' | 'village' | 'district'; code: string; e: number; n: number; size: number }
export type Point = [number, number];

/** A point that the user can move. */
export interface Handle { id: string; x: number; y: number }

export type State = 'none' | 'good' | 'weak' | 'bad';

/** The id of the handle for the picked place. */
export const MEASURE = 'measure';

/** What the coverage planner shows on the map. */
export interface SectorMarks {
  /** a place where the user reads the signal; it is not a client */
  measured?: { at: Point; text: string[] };
  sectors: {
    id: string;
    name: string;
    site: Point;
    azimuth: number;
    /** 3 dB width of the antenna, 360 = no direction */
    width: number;
    radius: number;
    selected: boolean;
    /** a draft: it does not take part in the calculation */
    off: boolean;
  }[];
  clients: { id: string; name: string; at: Point; /** the site of its sector */ site?: Point; state: State; selected: boolean }[];
}

/** What the link calculator shows on the map. */
export interface LinkView {
  a?: Point;
  b?: Point;
  /** position of the free end while the user selects B */
  loose?: boolean;
  state: State;
  hover?: number; // fraction of the path
  worst?: number;
  /** only the line, because other marks show the sites */
  plain?: boolean;
}

const CELLS = 1024, UNITS = 4096;
const FONT = '"Overpass Variable", sans-serif';

interface Lines { level: number; x: number; y: number; paths: Path2D[]; used: number }

/** Overlay draws the lines and the names over the terrain. */
export class Overlay {
  private all: Place[] = [];
  private kinds = new Map<Place['kind'], Place[]>(); // the same places, so a kind that is not visible needs no time
  private g: CanvasRenderingContext2D;
  private lines = new Map<string, Lines | null>(); // null = the answer is on its way
  private labels = new Map<string, HTMLCanvasElement>();
  private style = '';
  private frame = 0;
  /** the points of the last picture that the user can move */
  handles: Handle[] = [];
  /** a position that the user looked for */
  pin?: Point;

  get places(): Place[] {
    return this.all;
  }
  set places(l: Place[]) {
    this.all = l;
    this.kinds.clear();
    for (const p of l) {
      const k = this.kinds.get(p.kind);
      if (k) k.push(p);
      else this.kinds.set(p.kind, [p]);
    }
  }

  constructor(private canvas: HTMLCanvasElement, private ask: (items: Item[]) => void) {
    this.g = canvas.getContext('2d')!;
  }

  receive(b: Uint8Array) {
    const level = b[1], x = b[2] | (b[3] << 8), y = b[4] | (b[5] << 8);
    const paths: Path2D[] = [];
    let at = 6;
    const uv = () => {
      let v = 0, k = 1, c: number;
      do {
        c = b[at++];
        v += (c & 127) * k;
        k *= 128;
      } while (c > 127);
      return v;
    };
    const sv = () => {
      const v = uv();
      return v % 2 ? -(v + 1) / 2 : v / 2;
    };
    while (at < b.length) {
      const rank = b[at++], n = uv(), p = (paths[rank] ??= new Path2D());
      let px = 0, py = 0;
      for (let i = 0; i < n; i++) {
        px += sv();
        py += sv();
        if (i) p.lineTo(px, py);
        else p.moveTo(px, py);
      }
    }
    this.lines.set(`${level}/${x}/${y}`, { level, x, y, paths, used: this.frame });
  }

  forget() {
    for (const [k, v] of this.lines) if (!v) this.lines.delete(k);
  }
  restyle() {
    this.labels.clear();
  }

  draw(cam: Camera, ratio: number, theme: Theme, layers: Layers, level: number, link: LinkView, sector?: SectorMarks, climate?: ClimateView) {
    const g = this.g;
    this.frame++;
    if (this.style !== theme.id) {
      this.style = theme.id;
      this.labels.clear();
    }
    g.setTransform(1, 0, 0, 1, 0, 0);
    g.clearRect(0, 0, this.canvas.width, this.canvas.height);
    if (climate) drawClimate(g, cam, ratio, climate);
    if (layers.borders) this.borders(cam, ratio, theme, level);
    if (layers.names) this.names(cam, ratio, theme);
    g.setTransform(ratio, 0, 0, ratio, 0, 0);
    this.handles = [];
    if (this.pin) this.mark(cam, theme, this.pin); // below the other points, so they win
    if (sector) this.sector(cam, theme, sector, link);
    this.link(cam, theme, link);
  }

  private borders(cam: Camera, ratio: number, theme: Theme, level: number) {
    const g = this.g, size = CELLS * 2 ** level;
    const [w, n] = cam.toMap(0, 0), [e, s] = cam.toMap(cam.width, cam.height);
    const want: Item[] = [];
    const show: Lines[] = [];
    const range = (a: number, b: number) => [Math.max(0, Math.floor(a / size)), Math.floor(b / size)];
    const [x0, x1] = range(w, e), [y0, y1] = range(s, n);
    for (let y = y0; y <= y1; y++) {
      for (let x = x0; x <= x1; x++) {
        const id = `${level}/${x}/${y}`, t = this.lines.get(id);
        if (t === undefined) {
          this.lines.set(id, null);
          want.push({ level, x, y, planes: 128 });
        } else if (t) {
          t.used = this.frame;
          show.push(t);
        }
        if (!t) { // lines of another level until the answer comes
          for (const k of [1, 2, -1]) {
            const p = k > 0 ? this.lines.get(`${level + k}/${x >> k}/${y >> k}`) : undefined;
            if (p && !show.includes(p)) {
              show.push(p);
              break;
            }
          }
        }
      }
    }
    if (want.length) this.ask(want);
    const widths = [2.6, 2, 1.4, 0.9, 0.7, 0.6], alpha = [0.95, 0.8, 0.65, 0.5, 0.4, 0.4];
    g.lineJoin = 'round';
    g.strokeStyle = theme.border;
    for (const t of show) {
      const cells = CELLS * 2 ** t.level, k = (cells / UNITS / cam.scale) * ratio;
      const [x, y] = cam.toScreen(t.x * cells, (t.y + 1) * cells);
      g.setTransform(k, 0, 0, k, x * ratio, y * ratio);
      for (let r = 5; r >= 0; r--) {
        const p = t.paths[r];
        if (!p) continue;
        if (r === 0) { // the national border has a wide band, as on printed maps
          g.globalAlpha = 0.22;
          g.lineWidth = (8 * ratio) / k;
          g.stroke(p);
        }
        g.globalAlpha = alpha[r];
        g.lineWidth = (widths[r] * ratio) / k;
        g.setLineDash(r === 3 ? [(5 * ratio) / k, (3 * ratio) / k] : r > 3 ? [(2 * ratio) / k, (3 * ratio) / k] : []);
        g.stroke(p);
      }
    }
    g.setLineDash([]);
    g.globalAlpha = 1;
    if (this.lines.size > 300) for (const [id, t] of this.lines) if (t && t.used < this.frame - 60) this.lines.delete(id);
  }

  /** look selects the size and the style of a name, or nothing if it is not important at this scale. */
  private look(p: Place, scale: number): { size: number; weight: number; italic?: boolean; wide?: boolean; soft?: boolean } | undefined {
    switch (p.kind) {
      case 'voivodeship':
        return scale > 260 ? { size: 13, weight: 500, wide: true, soft: true } : undefined;
      case 'county':
        return scale > 45 && scale < 190 ? { size: 12, weight: 400, italic: true, soft: true } : undefined;
      case 'city': {
        const near = Math.min(4, Math.max(0, Math.log2(300 / scale)) * 0.8);
        if (p.size > 11000) return { size: 14 + near, weight: 700 };
        if (p.size > 7500) return scale < 700 ? { size: 12.5 + near, weight: 650 } : undefined;
        if (p.size > 4500) return scale < 260 ? { size: 12 + near, weight: 600 } : undefined;
        return scale < 130 ? { size: 11.5 + near, weight: 600 } : undefined;
      }
      case 'district':
        return scale < 28 ? { size: 12.5, weight: 500, wide: true, soft: true } : undefined;
      default:
        return scale < 75 ? { size: 12, weight: 450 } : undefined;
    }
  }

  private names(cam: Camera, ratio: number, theme: Theme) {
    const g = this.g, used: number[][] = [];
    g.setTransform(1, 0, 0, 1, 0, 0);
    // The list has the large areas first. Cities come before the names of areas.
    const [west, north] = cam.toMap(-80, -20), [east, south] = cam.toMap(cam.width + 80, cam.height + 20);
    for (const pass of ['city', 'district', 'village', 'voivodeship', 'county'] as const) {
      for (const p of this.kinds.get(pass) ?? []) {
        if (p.e < west || p.e > east || p.n < south || p.n > north) continue;
        const s = this.look(p, cam.scale);
        if (!s) continue;
        const [x, y] = cam.toScreen(p.e, p.n);
        const c = this.label(p.name, { ...s, size: Math.round(s.size) }, theme, ratio);
        const w = c.width / ratio, h = c.height / ratio;
        const box = [x - w / 2 - 6, y - h / 2, x + w / 2 + 6, y + h / 2];
        if (used.some((u) => box[0] < u[2] && box[2] > u[0] && box[1] < u[3] && box[3] > u[1])) continue;
        used.push(box);
        g.drawImage(c, Math.round((x - w / 2) * ratio), Math.round((y - h / 2) * ratio));
      }
    }
  }

  private label(name: string, s: { size: number; weight: number; italic?: boolean; wide?: boolean; soft?: boolean }, theme: Theme, ratio: number): HTMLCanvasElement {
    const id = `${name}|${s.size}|${s.weight}|${ratio}|${s.wide}`;
    let c = this.labels.get(id);
    if (c) return c;
    c = document.createElement('canvas');
    const g = c.getContext('2d')!;
    const text = s.wide ? name.toUpperCase() : name;
    const set = () => {
      g.font = `${s.italic ? 'italic ' : ''}${s.weight} ${s.size}px ${FONT}`;
      g.letterSpacing = s.wide ? '1.6px' : '0.1px';
    };
    set();
    c.width = Math.ceil((g.measureText(text).width + 8) * ratio);
    c.height = Math.ceil((s.size + 10) * ratio);
    g.scale(ratio, ratio);
    set();
    g.textBaseline = 'middle';
    g.lineJoin = 'round';
    const [r, q, b] = rgb(theme.halo).map((v) => Math.round(v * 255));
    g.strokeStyle = `rgba(${r},${q},${b},.85)`;
    g.lineWidth = 3;
    g.fillStyle = theme.ink;
    g.globalAlpha = s.soft ? 0.75 : 1;
    g.strokeText(text, 4, s.size / 2 + 6);
    g.fillText(text, 4, s.size / 2 + 6);
    if (this.labels.size > 1500) this.labels.clear();
    this.labels.set(id, c);
    return c;
  }

  private sector(cam: Camera, theme: Theme, s: SectorMarks, l: LinkView) {
    const g = this.g, accent = theme.dark ? '#ff5fa8' : '#c2185b', grey = '#66757f';
    const colors: Record<State, string> = { none: grey, good: '#1f9d5b', weak: '#e39a1c', bad: '#d0342c' };
    const turn = (a: number) => ((a - 90) * Math.PI) / 180;
    const dot = (x: number, y: number, r: number, fill: string, name: string) => {
      g.beginPath();
      g.arc(x, y, r, 0, 7);
      g.fillStyle = fill;
      g.fill();
      g.lineWidth = 2.5;
      g.strokeStyle = theme.halo;
      g.stroke();
      g.fillStyle = '#ffffff';
      g.font = `700 12px ${FONT}`;
      g.textAlign = 'center';
      g.textBaseline = 'middle';
      g.fillText(name, x, y + 1.5);
      g.textAlign = 'start';
    };
    for (const c of s.clients) {
      if (!c.site || (c.selected && l.plain)) continue; // the line of the link shows the selected one
      g.beginPath();
      g.moveTo(...cam.toScreen(...c.site));
      g.lineTo(...cam.toScreen(...c.at));
      g.lineWidth = 3.5;
      g.strokeStyle = theme.halo;
      g.globalAlpha = 0.6;
      g.stroke();
      g.globalAlpha = 1;
      g.lineWidth = 1.6;
      g.strokeStyle = colors[c.state];
      g.stroke();
    }
    if (s.measured) this.measure(cam, theme, s.measured.at, s.measured.text);
    // The selected sector is on top. Its lines go to the edge of the circle, the lines of the other ones are short.
    const list = [...s.sectors].sort((a, b) => +a.selected - +b.selected);
    const ends: { id: string; x: number; y: number; name: string; color: string; selected: boolean }[] = [];
    for (const q of list) {
      const [x, y] = cam.toScreen(...q.site), reach = Math.min(q.radius / cam.scale, 4000), color = q.off ? grey : accent;
      const arm = Math.max(q.selected ? 64 : 44, Math.min(q.selected ? 150 : 90, reach * 0.6));
      if (q.width >= 360) continue;
      const line = (r: number, angles: number[]) => {
        g.beginPath();
        for (const a of angles) {
          g.moveTo(x, y);
          g.lineTo(x + r * Math.cos(turn(a)), y + r * Math.sin(turn(a)));
        }
        g.stroke();
      };
      for (const [w, c] of [[4, theme.halo], [1.6, color]] as const) {
        g.lineWidth = w;
        g.strokeStyle = c;
        g.setLineDash([7, 5]);
        line(q.selected ? reach : arm, [q.azimuth - q.width / 2, q.azimuth + q.width / 2]);
        g.setLineDash([]);
        line(arm, [q.azimuth]);
      }
      ends.push({ id: `turn:${q.id}`, x: x + arm * Math.cos(turn(q.azimuth)), y: y + arm * Math.sin(turn(q.azimuth)), name: q.name, color, selected: q.selected });
    }
    for (const c of s.clients) {
      const [x, y] = cam.toScreen(...c.at);
      dot(x, y, c.selected ? 13 : 10, colors[c.state], c.name);
      this.handles.push({ id: c.id, x, y });
    }
    for (const q of ends) {
      dot(q.x, q.y, q.selected ? 11 : 9, q.color, q.name);
      this.handles.push({ id: q.id, x: q.x, y: q.y });
    }
    for (const q of list) {
      const [x, y] = cam.toScreen(...q.site), round = q.width >= 360;
      dot(x, y, 11, q.off && !list.some((o) => !o.off && o.site[0] === q.site[0] && o.site[1] === q.site[1]) ? grey : accent, round ? q.name : '');
      if (!round) {
        g.beginPath();
        g.arc(x, y, 3.5, 0, 7);
        g.fillStyle = '#ffffff';
        g.fill();
      }
      this.handles.push({ id: q.id, x, y });
    }
  }

  /** measure draws a cross with a label, so it does not look like a client. */
  private measure(cam: Camera, theme: Theme, at: Point, text: string[]) {
    const g = this.g, [x, y] = cam.toScreen(...at);
    for (const [w, c] of [[5, theme.halo], [2, theme.ink]] as const) {
      g.lineWidth = w;
      g.strokeStyle = c;
      g.lineCap = 'round';
      g.beginPath();
      for (const [a, b] of [[1, 1], [-1, 1], [1, -1], [-1, -1]]) {
        g.moveTo(x + 2.5 * a, y + 2.5 * b);
        g.lineTo(x + 7 * a, y + 7 * b);
      }
      g.stroke();
    }
    const font = (i: number) => (g.font = `${i ? 500 : 700} 12.5px ${FONT}`), line = 16;
    const w = Math.max(...text.map((t, i) => (font(i), g.measureText(t).width))) + 18, h = text.length * line + 9;
    // The label is above the place. At the top of the map it goes below, and at the sides it stays on the screen.
    const left = Math.max(6, Math.min(cam.width - w - 6, x - w / 2)), below = y - h - 14 < 70, top = below ? y + 14 : y - h - 14;
    g.beginPath();
    g.roundRect(left, top, w, h, 6);
    g.fillStyle = theme.halo;
    g.globalAlpha = 0.94;
    g.fill();
    g.globalAlpha = 1;
    g.lineWidth = 1;
    g.strokeStyle = theme.ink;
    g.stroke();
    g.fillStyle = theme.ink;
    g.textBaseline = 'middle';
    text.forEach((t, i) => {
      font(i);
      g.fillText(t, left + 9, top + 5 + line * (i + 0.5) + 1);
    });
    this.handles.push({ id: MEASURE, x, y });
  }

  private mark(cam: Camera, theme: Theme, p: Point) {
    const g = this.g, [x, y] = cam.toScreen(...p);
    for (const [w, c] of [[6, theme.halo], [2.5, theme.ink]] as const) {
      g.lineWidth = w;
      g.strokeStyle = c;
      g.beginPath();
      g.arc(x, y, 9, 0, 7);
      for (const [a, b] of [[1, 0], [-1, 0], [0, 1], [0, -1]]) {
        g.moveTo(x + 5 * a, y + 5 * b);
        g.lineTo(x + 15 * a, y + 15 * b);
      }
      g.stroke();
    }
    this.handles.push({ id: 'pin', x, y });
  }

  private link(cam: Camera, theme: Theme, l: LinkView) {
    const g = this.g;
    if (!l.a) return;
    const [ax, ay] = cam.toScreen(...l.a);
    const accent = theme.dark ? '#ff5fa8' : '#c2185b';
    const handle = (x: number, y: number, name: string) => {
      g.beginPath();
      g.arc(x, y, 11, 0, 7);
      g.fillStyle = accent;
      g.fill();
      g.lineWidth = 2.5;
      g.strokeStyle = theme.halo;
      g.stroke();
      g.fillStyle = theme.dark ? '#1a0610' : '#ffffff';
      g.font = `700 13px ${FONT}`;
      g.textAlign = 'center';
      g.textBaseline = 'middle';
      g.fillText(name, x, y + 1.5);
      g.textAlign = 'start';
    };
    if (l.b) {
      const [bx, by] = cam.toScreen(...l.b);
      g.beginPath();
      g.moveTo(ax, ay);
      g.lineTo(bx, by);
      g.lineCap = 'round';
      g.strokeStyle = theme.halo;
      g.lineWidth = 6.5;
      g.globalAlpha = 0.8;
      g.stroke();
      g.globalAlpha = 1;
      g.strokeStyle = accent;
      g.lineWidth = 3;
      g.setLineDash(l.loose ? [2, 7] : l.state === 'bad' ? [9, 7] : []);
      g.stroke();
      g.setLineDash([]);
      const mark = (t: number, r: number, fill: string, line: string) => {
        g.beginPath();
        g.arc(ax + (bx - ax) * t, ay + (by - ay) * t, r, 0, 7);
        g.fillStyle = fill;
        g.fill();
        g.lineWidth = 2;
        g.strokeStyle = line;
        g.stroke();
      };
      if (l.worst !== undefined && !l.loose) mark(l.worst, 4.5, theme.halo, accent);
      if (l.hover !== undefined) mark(l.hover, 6.5, theme.ink, theme.halo);
      if (!l.loose && !l.plain) {
        handle(bx, by, 'B');
        this.handles.push({ id: 'b', x: bx, y: by });
      }
    }
    if (l.plain) return;
    handle(ax, ay, 'A');
    if (!l.loose) this.handles.push({ id: 'a', x: ax, y: ay });
  }
}
