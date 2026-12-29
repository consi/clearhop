// This worker has the connection to the server and the store of the browser. The main thread thus never waits for them.
import { readLength } from './codec.ts';
import { BORDERS, keyText, type FromNet, type Item, type ServerState, type ToNet } from './types.ts';

const say = (m: FromNet, move: Transferable[] = []) => (self as unknown as Worker).postMessage(m, move);

let url = '';
let ports: MessagePort[] = [];
let socket: WebSocket | undefined;
let pause = 250;
let turn = 0;
let received = 0, cached = 0;

function connect() {
  const s = new WebSocket(url);
  s.binaryType = 'arraybuffer';
  s.onopen = () => {
    socket = s;
    pause = 250;
    say({ type: 'online' });
  };
  s.onmessage = (e) => {
    if (typeof e.data === 'string') {
      received += e.data.length;
      text(e.data);
      return;
    }
    const b = new Uint8Array(e.data as ArrayBuffer);
    received += b.length;
    if (b[0] === 1) tiles(b);
    else if (b[0] === 3) cover(b).catch((err) => console.error('coverage', err));
    else say({ type: 'borders', data: b }, [b.buffer]);
  };
  s.onclose = () => {
    if (socket === s) say({ type: 'offline' });
    socket = undefined;
    setTimeout(connect, pause);
    pause = Math.min(8000, pause * 2);
  };
}

function text(t: string) {
  const m = JSON.parse(t) as ServerState | { event?: undefined };
  if (m.event === 'state') setVersion(m.version);
  say({ type: 'text', text: t });
}

/** cover unpacks rows of a coverage map and mixes the two values of each place, as the texture needs them. */
async function cover(b: Uint8Array) {
  const v = new DataView(b.buffer), f = (i: number) => v.getFloat64(6 + 8 * i, true), u = (i: number) => v.getUint16(38 + 2 * i, true);
  const width = u(0), rows = u(3), n = width * rows;
  const flat = new Uint8Array(await new Response(new Blob([b.slice(46)]).stream().pipeThrough(new DecompressionStream('deflate-raw'))).arrayBuffer());
  const data = new Uint8Array(2 * n);
  for (let k = 0; k < 2; k++) {
    for (let i = 0, last = 0; i < n; i++) {
      if (i % width === 0) last = 0;
      last = (last + flat[k * n + i]) & 255;
      data[2 * i + k] = last;
    }
  }
  say({ type: 'cover', patch: { id: v.getUint32(1, true), pass: b[5], west: f(0), north: f(1), step: f(2), noise: f(3), width, height: u(1), first: u(2), rows, data } }, [data.buffer]);
}

/** tiles splits a frame into records and gives them to the decoders. */
function tiles(b: Uint8Array) {
  let at = 1;
  while (at < b.length) {
    const start = at;
    const planes = b[at], level = b[at + 1], x = b[at + 2] | (b[at + 3] << 8), y = b[at + 4] | (b[at + 5] << 8), flags = b[at + 6];
    at += 7;
    for (let p = 0; p < 4; p++) {
      if ((planes >> p) & 1) {
        const [n, k] = readLength(b, at);
        if (flags === 0) keep(`${keyText({ level, x, y })}/${p}`, b.slice(k, k + n));
        at = k + n;
      }
    }
    decode(b.slice(start, at));
  }
}

function decode(record: Uint8Array) {
  ports[turn++ % ports.length].postMessage(record, [record.buffer]);
}

function send(kind: number, items: Item[]) {
  if (!items.length || !socket) return;
  const b = new Uint8Array(1 + 6 * items.length);
  b[0] = kind;
  items.forEach((i, k) => b.set([i.planes, i.level, i.x & 255, i.x >> 8, i.y & 255, i.y >> 8], 1 + 6 * k));
  socket.send(b);
}

// The store keeps encoded planes between visits. The key has the version of the data, so old tiles never return.
let db: IDBDatabase | undefined;
let version = '';
let batch: [string, Uint8Array][] = [];
let timer = 0;
let stored = new Set<string>(); // the keys in the store, so a tile that is not there needs no search
let known: Promise<void> = Promise.resolve(); // until stored is ready
const LIMIT = 30000; // planes, approximately 200 MB

const opened = new Promise<void>((done) => {
  try {
    const r = indexedDB.open('clearhop', 1);
    r.onupgradeneeded = () => r.result.createObjectStore('planes');
    r.onsuccess = () => {
      db = r.result;
      db.onclose = () => (db = undefined); // the user deleted the data of the page
      done();
    };
    r.onerror = () => done(); // private windows can refuse the store
  } catch {
    done();
  }
});

/** store opens the planes, or gives nothing if the browser does not have them any more. All tiles then come from the server. */
function store(mode: IDBTransactionMode): IDBObjectStore | undefined {
  try {
    const t = db?.transaction('planes', mode, { durability: 'relaxed' });
    if (t) t.onabort = () => (db = undefined); // no space
    return t?.objectStore('planes');
  } catch {
    db = undefined;
  }
}

function setVersion(v: string) {
  if (v === version) return;
  version = v;
  batch = [];
  stored = new Set();
  known = index(v);
}

/** index reads the keys of this version, or empties the store if it has an old version or is full. */
async function index(v: string) {
  await opened;
  const s = store('readwrite');
  if (!s) return;
  await new Promise<void>((done) => {
    s.transaction.addEventListener('complete', () => done());
    s.transaction.addEventListener('abort', () => done());
    const old = s.get('version'), keys = s.getAllKeys();
    keys.onsuccess = () => {
      if (old.result === v && keys.result.length <= LIMIT) {
        if (version === v) for (const k of keys.result) stored.add(k as string);
        return;
      }
      s.clear();
      s.put(v, 'version');
    };
  });
}

function keep(key: string, b: Uint8Array) {
  if (!db || !version) return;
  batch.push([`${version}:${key}`, b]);
  if (!timer) {
    timer = self.setTimeout(() => {
      timer = 0;
      const l = batch;
      batch = [];
      const s = l.length ? store('readwrite') : undefined;
      if (!s) return;
      for (const [k, v] of l) {
        s.put(v, k);
        stored.add(k);
      }
      if (stored.size > LIMIT) { // a long visit
        stored.clear();
        s.clear();
        s.put(version, 'version');
      }
    }, 400);
  }
}

const EMPTY = new Uint8Array(0);

async function want(items: Item[]) {
  const vector = items.filter((i) => i.planes === BORDERS), raster = items.filter((i) => i.planes !== BORDERS);
  send(1, vector);
  if (!raster.length) return;
  await known;
  const missing: Item[] = [], here: Item[] = [];
  for (const i of raster) {
    let have = 0;
    for (let p = 0; p < 4; p++) if ((i.planes >> p) & 1 && stored.has(`${version}:${keyText(i)}/${p}`)) have |= 1 << p;
    if (have) here.push({ ...i, planes: have });
    if (have !== i.planes) missing.push({ ...i, planes: i.planes & ~have });
  }
  const s = here.length ? store('readonly') : undefined;
  send(1, s ? missing : raster);
  if (!s) return;
  const lost: Item[] = []; // the browser can remove a value at any time
  let open = here.length;
  for (const i of here) {
    const found: (Uint8Array | undefined)[] = [];
    const list = [0, 1, 2, 3].filter((p) => (i.planes >> p) & 1);
    let left = list.length;
    const one = () => {
      if (--left > 0) return;
      let have = 0;
      const parts: Uint8Array[] = [];
      for (const p of list) {
        const b = found[p];
        if (b) {
          have |= 1 << p;
          cached += b.length;
          const n: number[] = [];
          let v = b.length;
          for (; v > 127; v = Math.floor(v / 128)) n.push((v & 127) | 128);
          parts.push(new Uint8Array([...n, v]), b.length ? b : EMPTY);
        }
      }
      if (have) {
        const r = new Uint8Array(7 + parts.reduce((n, b) => n + b.length, 0));
        r.set([have, i.level, i.x & 255, i.x >> 8, i.y & 255, i.y >> 8, 0]);
        let at = 7;
        for (const b of parts) {
          r.set(b, at);
          at += b.length;
        }
        decode(r);
      }
      if (have !== i.planes) lost.push({ ...i, planes: i.planes & ~have });
      if (--open === 0) send(1, lost);
    };
    for (const p of list) {
      const q = s.get(`${version}:${keyText(i)}/${p}`);
      q.onsuccess = () => {
        found[p] = q.result as Uint8Array | undefined;
        one();
      };
      q.onerror = one;
    }
  }
}

self.onmessage = (e: MessageEvent<ToNet>) => {
  const m = e.data;
  switch (m.type) {
    case 'start':
      url = m.url;
      ports = m.ports;
      connect();
      setInterval(() => say({ type: 'bytes', received, cached }), 1000);
      break;
    case 'want':
      want(m.items);
      break;
    case 'cancel':
      send(2, m.items);
      break;
    case 'call':
      socket?.send(m.text);
  }
};
