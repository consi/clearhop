// This worker has the connection to the server and the store of the browser. The main thread thus never waits for them.
import { readLength } from './codec.ts';
import { CoverRows, unpack } from './rows.ts';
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
    else if (b[0] === 3) cover(b);
    else if (b[0] === 4) unpack(b.subarray(1)).then((t) => text(new TextDecoder().decode(t))).catch((err) => console.error('answer', err));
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
  if (t.startsWith('{"event":"state"')) setVersion((JSON.parse(t) as ServerState).version); // the main thread reads all others
  if (t.startsWith('{"event"')) say({ type: 'text', text: t });
  else queue.then(() => say({ type: 'text', text: t })); // the answer of a coverage map comes after its last rows
}

const rows = new CoverRows();
let queue = Promise.resolve(); // a map can need the one before it, so the messages stay in their sequence

/** cover decodes some rows of a coverage map. */
function cover(b: Uint8Array) {
  queue = queue.then(async () => {
    const patch = await rows.read(b);
    say({ type: 'cover', patch }, [patch.data.buffer]);
  }).catch((err) => console.error('coverage', err));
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
let added: string[] = []; // the keys that came before stored is ready
let timer = 0;
let stored: Set<string> | undefined = new Set(); // the keys in the store, so a tile that is not there needs no search; undefined = not known yet
let checked: Promise<void> = Promise.resolve(); // until the store has only this version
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
  added = [];
  stored = undefined;
  checked = check(v);
}

const ended = (s: IDBObjectStore) => new Promise<void>((done) => {
  s.transaction.addEventListener('complete', () => done());
  s.transaction.addEventListener('abort', () => done());
});

/** check empties the store if it has an old version. */
async function check(v: string) {
  await opened;
  const s = store('readwrite');
  if (!s) return;
  const old = s.get('version');
  old.onsuccess = () => {
    if (old.result === v) return;
    s.clear();
    s.put(v, 'version');
    if (version === v) stored = new Set();
  };
  await ended(s);
  if (version === v && !stored) setTimeout(index, 2000, v);
}

/** index reads the keys, or empties the store if it is full. This needs 0.1 s for a full store, so the first tiles come before it. */
async function index(v: string) {
  if (version !== v) return;
  const s = store('readonly');
  if (!s) return;
  const keys = s.getAllKeys();
  await ended(s);
  if (version !== v) return;
  stored = new Set(keys.readyState === 'done' && !keys.error ? (keys.result as string[]) : []);
  for (const k of added) stored.add(k);
  added = [];
  if (stored.size > LIMIT) empty();
}

function empty() {
  stored = new Set();
  const s = store('readwrite');
  s?.clear();
  s?.put(version, 'version');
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
        if (stored) stored.add(k);
        else added.push(k);
      }
      if (stored && stored.size > LIMIT) empty(); // a long visit
    }, 400);
  }
}

async function want(items: Item[]) {
  const vector = items.filter((i) => i.planes === BORDERS), raster = items.filter((i) => i.planes !== BORDERS);
  send(1, vector);
  if (!raster.length) return;
  await checked;
  const missing: Item[] = [], here: Item[] = [];
  for (const i of raster) {
    let have = 0;
    for (let p = 0; p < 4; p++) if ((i.planes >> p) & 1 && (!stored || stored.has(`${version}:${keyText(i)}/${p}`))) have |= 1 << p; // without the keys, look for all
    if (have) here.push({ ...i, planes: have });
    if (have !== i.planes) missing.push({ ...i, planes: i.planes & ~have });
  }
  const s = here.length ? store('readonly') : undefined;
  send(1, s ? missing : raster);
  if (!s) return;
  const lost: Item[] = []; // the browser can remove a value at any time
  let open = here.length;
  for (const i of here) {
    // One question for all planes of a tile is faster than one for each plane. The keys tell which planes there are.
    const list = [0, 1, 2, 3].filter((p) => (i.planes >> p) & 1), name = (p: number) => `${version}:${keyText(i)}/${p}`;
    const range = IDBKeyRange.bound(name(list[0]), name(list[list.length - 1])), keys = s.getAllKeys(range), values = s.getAll(range);
    const one = () => {
      let have = 0;
      const parts: Uint8Array[] = [];
      for (const p of list) {
        const at = values.error || keys.error ? -1 : keys.result.indexOf(name(p));
        if (at < 0) continue;
        const b = values.result[at] as Uint8Array;
        have |= 1 << p;
        cached += b.length;
        const n: number[] = [];
        let v = b.length;
        for (; v > 127; v = Math.floor(v / 128)) n.push((v & 127) | 128);
        parts.push(new Uint8Array([...n, v]), b);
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
    values.onsuccess = values.onerror = one;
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
