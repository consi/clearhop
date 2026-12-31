// This worker keeps the heights of the tiles near the view, and makes the shapes of buildings and trees from them.
import { shape, type Cells } from './shapes.ts';
import { keyText, type Key } from './types.ts';

const MOST = 200; // tiles of up to 130 KB
const cells = new Map<string, Cells>(); // the old ones first
/** the tiles that have shapes, with the number of neighbours at that time */
const made = new Map<string, number>();
let view: { keys: Key[] } = { keys: [] };
let timer = 0, last = 0;

const near = (k: Key) => [-1, 0, 1].flatMap((dy) => [-1, 0, 1].map((dx) => ({ level: k.level, x: k.x + dx, y: k.y + dy })));

/** next finds the tile that is the most important one: in the view, near the middle, and with all its neighbours. */
function next(): Cells | undefined {
  const all = new Set(view.keys.map(keyText));
  let wait: Cells | undefined;
  for (const k of view.keys) {
    const c = cells.get(keyText(k));
    if (!c) continue;
    const n = near(k), have = n.filter((q) => cells.has(keyText(q))).length, done = made.get(keyText(k));
    if (done !== undefined && done >= have) continue;
    if (n.every((q) => cells.has(keyText(q)) || !all.has(keyText(q)))) return c;
    if (done === undefined) wait ??= c;
  }
  return performance.now() - last > 60 ? wait : undefined; // no new data: a picture with a cut object is better than none
}

function work() {
  const end = performance.now() + 12; // then read the messages: the view can be another one
  do {
    const t = next();
    if (!t) {
      if (!timer && view.keys.some((k) => cells.has(keyText(k)) && !made.has(keyText(k)))) timer = self.setTimeout(() => { timer = 0; work(); }, 30);
      return;
    }
    made.set(keyText(t), near(t).filter((q) => cells.has(keyText(q))).length);
    const o = shape(t, (x, y) => cells.get(keyText({ level: t.level, x, y })));
    (self as unknown as Worker).postMessage(o, [o.roofs.data.buffer, o.crowns.buffer, o.canopy.buffer]);
  } while (performance.now() < end);
  later();
}
// A message to the worker itself is faster than a timer, because a browser makes timers in a row at least 4 ms long.
const turn = new MessageChannel();
let asked = false;
turn.port1.onmessage = () => {
  asked = false;
  work();
};
function later() {
  if (asked) return;
  asked = true;
  turn.port2.postMessage(0);
}

function add(c: Cells) {
  const id = keyText(c), again = cells.delete(id);
  cells.set(id, c);
  if (again) for (const k of near(c)) made.delete(keyText(k)); // new data
  last = performance.now();
  if (cells.size > MOST) {
    const keep = new Set(view.keys.map(keyText));
    for (const k of cells.keys()) {
      if (cells.size <= MOST) break;
      if (keep.has(k)) continue;
      cells.delete(k);
      made.delete(k);
    }
  }
  later();
}

export type ToShaper = { type: 'ports'; ports: MessagePort[] } | { type: 'view'; keys: Key[] } | { type: 'clear' };

self.onmessage = (e: MessageEvent<ToShaper>) => {
  const m = e.data;
  if (m.type === 'ports') for (const p of m.ports) p.onmessage = (d: MessageEvent<Cells>) => add(d.data);
  else if (m.type === 'clear') {
    cells.clear();
    made.clear();
  } else {
    view = m;
    later();
  }
};
