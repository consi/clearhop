import { batch, createEffect, createMemo, createSignal, For, on, Show, untrack } from 'solid-js';
import { createStore } from 'solid-js/store';
import { cutOf, homesOf, STEP_ROUND, type Homes, type Antenna, type Probe, type SectorView } from '../map/coverage.ts';
import { classes, palettes, paintOf, scales, spread, valid, type Mode, type Scale, type Stop } from '../map/palette.ts';
import type { MapView } from '../map/map.ts';
import { MEASURE, type Point, type SectorMarks } from '../map/overlay.ts';
import { Choice, download, Export, Field } from './Fields.tsx';
import { Channel } from './Channel.tsx';
import { Frame } from './Frame.tsx';
import { channelText, freeRange, noises, otherBands, presets, treeHints, treeModes, unpack, verdict, type Noise, type Result, type Trees } from './link.ts';
import { Legend, Palette, type Own } from './Palette.tsx';
import { Position } from './Position.tsx';
import { recall, remember, sentence } from './store.ts';
import { begin } from './tasks.ts';

/** An antenna as the server sends it. The cuts are text, so they can go back in a query. */
interface Wire { name: string; peak: number; width: number; elevation: number; h: string; v: string }

const first = presets.find((x) => x.radio.ghz === 5.8)!;
const usual = {
  ...first.radio, height: 30, power: first.site.power, gain: 17, azimuth: 0, tilt: 2, skew: 0, radius: 5, clientHeight: 10, clientGain: first.site.gain, clientPower: first.site.power, clientLoss: 0,
  loss: 1, polarization: 'v' as 'v' | 'h', noise: 'rural' as Noise, model: 'budget' as 'budget' | 'p1812' | 'p2001', time: 50, opacity: 0.55, antenna: first.antenna,
  trees: 'model' as Trees, view: 'margin' as Mode, stops: {} as Partial<Record<Scale, Stop[]>>, own: [] as Own[],
  fileStep: 5, fileArea: 'circle' as 'circle' | 'view',
};
interface Client { id: string; name: string; at: Point; height: number; gain: number; power: number; loss: number; /** the sector that the user selected; without it, the best one */ sector?: string }
/** The values of one sector. The other values in the settings are the same for all sectors. */
interface Values { height: number; radius: number; antenna: string; azimuth: number; tilt: number; skew: number; gain: number; power: number; loss: number; ghz: number; mhz: number; snr: number; polarization: 'v' | 'h' }
interface Sector extends Values { id: string; name: string; site: Point; /** a draft: it stays in the plan, but the calculations ignore it */ off: boolean }
interface Answer { result?: Result; error?: string; /** the sector of the client */ sector?: string; query?: string; /** the margin with each sector near the client */ options: [string, number][] }

/** The list of typical antennas had this name for a dipole before version 0.0.3. */
const antennaName = (name: string) => (name === 'Omni 2.15 dBi' ? 'Vertical dipole' : name);
const whole = (v: number) => v.toLocaleString('en').replaceAll(',', '\u202f');
/** km2 is an area. A small one needs more figures. */
const km2 = (v: number) => `${v < 10 ? v.toFixed(2) : v < 100 ? v.toFixed(1) : whole(Math.round(v))} km²`;
const figure = (v: number) => v.toFixed(1).replace('-', '\u2212');
const one = (p: Point): Point => [Math.round(p[0] * 10) / 10, Math.round(p[1] * 10) / 10];
const same = (a: Point, b: Point) => a[0] === b[0] && a[1] === b[1];
const far = (a: Point, b: Point) => Math.hypot(a[0] - b[0], a[1] - b[1]);
const number = (l: { name: string }[]) => 1 + Math.max(0, ...l.map((x) => +x.name || 0));

/** createSector has the state of the coverage planner. It lives as long as the page. */
export function createSector(map: () => MapView | undefined, online: () => boolean, version: () => string) {
  const [set, setSet] = createStore({ ...usual, ...recall('sector', {}) });
  setSet('antenna', antennaName(set.antenna));
  const values = (v: Values): Values => ({ height: v.height, radius: v.radius, antenna: v.antenna, azimuth: v.azimuth, tilt: v.tilt, skew: v.skew, gain: v.gain, power: v.power, loss: v.loss, ghz: v.ghz, mhz: v.mhz, snr: v.snr, polarization: v.polarization });
  // the first version had only one site
  const old = recall<{ site?: Point; sectors?: Sector[]; clients: Client[] }>('sector.plan', { clients: [] });
  const typicalClient = () => ({ height: set.clientHeight, gain: set.clientGain, power: set.clientPower, loss: set.clientLoss });
  // a store, so a change of one value keeps the row and the focus
  const [plan, setPlan] = createStore({
    sectors: (old.sectors ?? (old.site ? [{ id: 's1', name: '1', site: old.site, off: false } as Sector] : [])).map((s) => ({ ...untrack(() => values(set)), ...s })).map((s) => ({ ...s, antenna: antennaName(s.antenna) })),
    clients: old.clients.map((c) => ({ ...untrack(typicalClient), ...c })),
  });
  const clients = () => plan.clients, sectors = () => plan.sectors;
  const active = () => plan.sectors.filter((s) => !s.off);
  const [open, setOpen] = createSignal(false);
  const [chosen, choosePlace] = createSignal<string | undefined>(plan.sectors[0]?.id);
  const current = () => plan.sectors.find((s) => s.id === chosen()) ?? plan.sectors[0];
  /** the values in the form: of the selected sector, or for the first one */
  const now = (): Values => current() ?? set;
  const [results, setResults] = createStore<Record<string, Answer | undefined>>({});
  const [selected, setSelected] = createSignal<string>();
  const [adding, setAdding] = createSignal<'client' | 'sector'>();
  const [error, setError] = createSignal('');
  const [busy, setBusy] = createSignal(false);
  const [thresholds, setThresholds] = createStore<Record<string, number>>({}); // for each map of the path loss
  const [air, setAir] = createStore<Record<string, { free: number; gas: number }>>({}); // for each frequency the loss on a free path
  const [shares, setShares] = createSignal<{ parts: number[]; area: number }>();
  const [typical, setTypical] = createSignal<Wire[]>([]);
  const custom0 = recall<{ a?: Wire; list?: Wire[] }>('sector.antenna', {});
  const [custom, setCustom] = createSignal<Wire[]>(custom0.list ?? (custom0.a ? [custom0.a] : []));
  const antennas = createMemo(() => [...typical(), ...custom()].map((w) => ({ wire: w, antenna: { ...w, h: cutOf(w.h), v: cutOf(w.v) } as Antenna })));
  const antennaOf = (name: string) => antennas().find((a) => a.wire.name === name) ?? antennas()[1];
  const threshold = (s: Sector) => (thresholds[keyOf(s)] ?? thresholds.last ?? 0) + 10 * Math.log10(s.mhz) + s.snr;
  let moving = false;

  createEffect(() => {
    remember('sector', set);
    remember('sector.plan', { sectors: sectors(), clients: clients() });
  });
  createEffect(() => remember('sector.antenna', { list: custom() }));

  createEffect(on([open, online], () => open() && online() && load()));
  async function load() {
    const m = map();
    if (!m || typical().length) return;
    try {
      setTypical(await m.call<Wire[]>('antennas', {}));
    } catch (e) {
      setError(sentence((e as Error).message));
    }
  }
  function start() {
    setError('');
    setOpen(true);
  }
  function close() {
    batch(() => {
      setOpen(false);
      setBusy(false);
      setAdding(undefined);
      setSelected(undefined);
      setPicked(undefined);
      setShares(undefined);
    });
    run++;
    clearTimeout(still);
    endDetail();
    running = undefined;
    made.clear();
    map()?.clearCover();
  }

  // ---- the path loss: only the place, the heights, the frequency and the model need a new calculation

  const query = (s: Sector) => ({
    site: one(s.site), height: s.height, clientHeight: set.clientHeight, radius: s.radius * 1000, ghz: s.ghz, polarization: s.polarization, noise: set.noise, model: set.model, time: set.time, trees: set.trees,
  });
  /** keyOf names the path loss of a sector. Sectors with the same key need only one calculation. */
  const keyOf = (s: Sector) => JSON.stringify(query(s));
  /** groups returns one sector for each key, the selected one first. */
  function groups(): [string, Sector][] {
    const o = new Map<string, Sector>(), c = current();
    for (const s of c && !c.off ? [c, ...active()] : active()) if (!o.has(keyOf(s))) o.set(keyOf(s), s);
    return [...o];
  }
  const keys = createMemo(() => groups().map(([k]) => k).sort().join('\n'));
  // the finished maps and the distance between their places in m; 0 = only the coarse map, or an error
  const made = new Map<string, number>();
  let madeFor = '', timer = 0, last = 0, run = 0, running: { key: string; quick: boolean } | undefined;
  const [speed, setSpeed] = createSignal(30000); // places in a second for a file, from the last map

  /** work calculates the missing maps, one after the other, because each one uses all processors of the server. */
  async function work(quick: boolean) {
    const m = map();
    if (!m) return;
    // Drafts keep their maps, so they are back at once.
    const list = sectors().map((s) => ({ id: s.id, key: keyOf(s) }));
    m.keepCover(list);
    for (const k of made.keys()) if (!list.some((s) => s.key === k)) made.delete(k);
    const missing = () => groups().find(([k]) => (quick ? !made.has(k) : !made.get(k)));
    if (running && running.quick === quick && groups().some(([k]) => k === running!.key)) return; // it goes on with the others
    const mine = ++run, failed = new Set<string>();
    if (!missing()) {
      if (running) m.tell('stop');
      running = undefined;
      setBusy(false);
      measure();
      look();
      return;
    }
    endDetail();
    setError('');
    setBusy(true);
    for (let next = missing(); next; next = groups().find(([k]) => !failed.has(k) && (quick ? !made.has(k) : !made.get(k)))) {
      const [key, s] = next, name = sectors().length > 1 ? `Coverage of sector ${s.name}` : 'Coverage map';
      last = performance.now();
      running = { key, quick };
      const task = show(quick ? undefined : name);
      try {
        const r = await m.cover<{ step: number; seconds: number; rough?: boolean; free: number; gas: number }>(key, { ...query(s), quick }, (done) => task?.progress(done));
        if (mine !== run) return;
        setAir(String(s.ghz), { free: r.free, gas: r.gas });
        made.set(key, quick ? 0 : r.rough ? Infinity : r.step); // a detail map is always better than a rough one
        if (!quick && r.seconds > 0.1) setSpeed(120000 / r.seconds / Math.min(30, Math.max(1, s.radius / 4) ** 2)); // 200000 places, but a file has more exact profiles, and long ones need more time
        measure();
      } catch (e) {
        if (mine !== run) return; // a newer calculation is on its way
        failed.add(key);
        setError(sentence(`${sectors().length > 1 ? `sector ${s.name}: ` : ''}${(e as Error).message}`));
        if (!online()) break;
      } finally {
        task?.end();
      }
    }
    running = undefined;
    setBusy(false);
    if (!quick) look();
  }
  createEffect(on(() => [open(), online(), version(), keys(), active().length], () => {
    clearTimeout(timer);
    if (madeFor !== `${online()} ${version()}`) {
      made.clear();
      madeFor = `${online()} ${version()}`;
      run++;
      running = undefined;
    }
    if (!open() || !online()) return;
    if (!active().length) setShares(undefined);
    if (moving && performance.now() - last > 130) work(true);
    timer = window.setTimeout(() => work(moving), moving ? 130 : 220);
  }));

  // ---- more places for the part of the map on the screen

  let still = 0, looking = 0, asking = ''; // asking names the detail maps in work
  let box: ReturnType<typeof begin> | undefined;
  /** show replaces the progress on the screen. The answer of a calculation that stopped comes later, so two of them would be visible. */
  function show(name?: string) {
    box?.end();
    return (box = name ? begin(name) : undefined);
  }
  /** endDetail forgets the detail maps in work, because the server stops them for a new map. */
  function endDetail() {
    looking++;
    asking = '';
  }
  /** look calculates finer maps when the view does not move any more. */
  function look() {
    clearTimeout(still);
    if (open() && online() && !running) still = window.setTimeout(detail, 280);
  }
  async function detail() {
    const m = map();
    if (!m || !open() || running) return;
    const [w, s, e, n] = m.window();
    const list = groups().flatMap(([key, q]) => {
      const r = q.radius * 1000, box = [Math.max(w, q.site[0] - r), Math.max(s, q.site[1] - r), Math.min(e, q.site[0] + r), Math.min(n, q.site[1] + r)];
      return made.get(key) && box[2] > box[0] && box[3] > box[1] ? [{ key, q, box }] : [];
    });
    // One place for 2.5 pixels, but not so many that the user waits a long time.
    const want = Math.max(1, 2.5 * m.cam.scale, Math.sqrt(list.reduce((a, { box }) => a + (box[2] - box[0]) * (box[3] - box[1]), 0) / 200000));
    const todo = list.filter(({ key, box }) => want * STEP_ROUND <= made.get(key)! && !m.recall(key, box, want));
    // Each picture calls look, also the ones with new rows. The same maps must go on, because a new start would never come to an end.
    const text = todo.length ? JSON.stringify([want, todo.map(({ key, box }) => [key, box])]) : '';
    if (text && text === asking) return;
    const mine = ++looking;
    if (!text) {
      if (asking) m.tell('stop'); // the calculation for the last view is not necessary now
      asking = '';
      return;
    }
    asking = text;
    const more = 20 * m.cam.scale, task = show('More detail for this view')!;
    try {
      for (const [i, { key, q, box }] of todo.entries()) {
        await m.detail(key, { ...query(q), window: [box[0] - more, box[1] - more, box[2] + more, box[3] + more], step: want }, (v) => task.progress(v < 0 ? v : (i + v) / todo.length));
        if (mine !== looking) return;
      }
      measure(); // a detail map of the complete circle is better than the rough one
    } catch (err) {
      if (mine === looking && (err as Error).message !== 'replaced') setError(sentence((err as Error).message));
    } finally {
      if (mine === looking) asking = '';
      task.end();
    }
  }

  // ---- the clients: complete link calculations

  let turn = 0, linkTimer = 0;
  const margins = new Map<string, number>(); // of the last links, so a change of one sector needs only the links with it
  createEffect(on([version, online], () => margins.clear()));
  createEffect(on(() => [open(), online(), version(), clients().map((c) => ({ ...c })), active().map((s) => ({ ...s })), antennas(), set.noise, set.model, set.time, set.trees], () => {
    clearTimeout(linkTimer);
    if (open() && online()) linkTimer = window.setTimeout(evaluate, 120);
  }));
  async function evaluate() {
    const mine = ++turn, m = map();
    if (!m || !antennas().length) return;
    if (margins.size > 5000) margins.clear();
    for (const c of clients()) {
      const reach = (s: Sector) => far(s.site, c.at) - s.radius * 1000;
      const near = active().sort((a, b) => far(a.site, c.at) - far(b.site, c.at));
      const list = near.filter((s, i) => s.id === c.sector || i === 0 || reach(s) <= 0).slice(0, 8);
      const pinned = c.sector ? active().find((s) => s.id === c.sector) : undefined;
      if (pinned && !list.includes(pinned)) list.push(pinned);
      if (!list.length || (c.sector && !pinned)) {
        setResults(c.id, { result: undefined, error: c.sector ? 'Its sector is a draft' : 'No active sector', sector: undefined, query: undefined, options: [] });
        continue;
      }
      try {
        const full = new Map<string, Result>();
        const ask = async (q: string) => {
          const r = unpack(await m.call<Result>('link', JSON.parse(q)));
          if (mine === turn) {
            full.set(q, r);
            margins.set(q, r.margin);
          }
        };
        const options: { s: Sector; q: string }[] = [];
        for (const s of list) {
          const w = antennaOf(s.antenna).wire;
          const q = JSON.stringify({
            a: { at: one(s.site), height: s.height, gain: s.gain, power: s.power, loss: s.loss }, b: { at: one(c.at), height: c.height, gain: c.gain, power: c.power, loss: c.loss }, ghz: s.ghz, mhz: s.mhz, snr: s.snr,
            polarization: s.polarization, noise: set.noise, model: set.model, time: set.time, trees: set.trees, sector: { azimuth: s.azimuth, tilt: s.tilt, skew: s.skew, h: w.h, v: w.v },
          });
          if (!margins.has(q)) await ask(q);
          if (mine !== turn) return;
          options.push({ s, q });
        }
        const best = pinned ? options.find((o) => o.s.id === pinned.id)! : options.reduce((a, b) => (margins.get(b.q)! > margins.get(a.q)! ? b : a));
        const before = results[c.id];
        if (before?.query !== best.q || !before.result) {
          if (!full.has(best.q)) await ask(best.q);
          if (mine !== turn) return;
        }
        setResults(c.id, { result: full.get(best.q) ?? before!.result, error: undefined, sector: best.s.id, query: best.q, options: options.map((o) => [o.s.id, margins.get(o.q)!]) });
      } catch (e) {
        if (mine !== turn) return;
        setResults(c.id, { result: undefined, error: (e as Error).message, sector: undefined, query: undefined, options: [] });
      }
    }
  }

  // ---- the map

  const views = createMemo((): SectorView[] => (!open() || !antennas().length ? [] : active().map((s) => ({
    id: s.id, key: keyOf(s), e: one(s.site)[0], n: one(s.site)[1], azimuth: s.azimuth, tilt: s.tilt, skew: s.skew, antenna: antennaOf(s.antenna).antenna, edge: s.id === current()?.id,
    budget: s.power + s.gain - s.loss - set.clientLoss + set.clientGain - threshold(s) - Math.max(0, s.power - set.clientPower),
    threshold: threshold(s), snr: s.snr, extra: Math.max(0, s.power - set.clientPower),
  })).map((v, i) => ({ ...v, reach: reachOf(active()[i], v.budget) }))));
  /** reachOf is the distance at which there is no link any more, with a reserve of 0.5 dB. It is nothing before the first map. */
  function reachOf(s: Sector, budget: number): number | undefined {
    const a = air[String(s.ghz)];
    return a && keyOf(s) in thresholds ? 1000 * freeRange(budget + 0.5, a.free, a.gas) : undefined;
  }
  /** short has the sectors with a radius that is much larger than their range on a free path. */
  const short = createMemo(() => views().flatMap((v) => {
    const s = active().find((x) => x.id === v.id)!, range = (v.reach ?? Infinity) / 1000;
    return s.radius > 1.2 * range ? [{ name: s.name, range }] : [];
  }));
  const mode = (): Mode => (set.view in scales ? set.view : 'classes');
  /** stopsOf returns the colours of a smooth scale. */
  const stopsOf = (m: Scale): Stop[] => {
    const v = set.stops[m];
    return valid(v) ? v : spread(palettes[0].colors, scales[m].low, scales[m].high);
  };
  const paint = createMemo(() => {
    const m = mode();
    return paintOf(m, m === 'classes' ? [] : stopsOf(m));
  });
  const [spot, setSpot] = createSignal<Point>();
  const [arrived, setArrived] = createSignal(0); // changes with new rows of a map
  const read = (at?: Point) => {
    arrived();
    const m = map(), v = views();
    return m && at && open() ? m.coverage.probe(v, mode(), at[0], at[1]) : undefined;
  };
  /** probe has the values under the pointer, and measured has them at the place that the user picked. */
  const probe = createMemo(() => read(spot()));
  const [picked, setPicked] = createSignal<Point>();
  const measured = createMemo(() => read(picked()));
  /** sectorOf returns the sector that a client uses now. */
  const sectorOf = (client?: string) => {
    const r = client ? results[client] : undefined;
    return r && sectors().find((s) => s.id === r.sector);
  };
  const siteOf = (client?: string) => sectorOf(client)?.site;
  const marks = createMemo((): SectorMarks | undefined => (open() ? {
    measured: picked() && { at: picked()!, text: measured() ? [`${figure(measured()!.signal)} dBm`, `SNR ${figure(measured()!.snr)} dB`] : ['No signal data'] },
    sectors: sectors().map((s) => ({ id: s.id, name: s.name, site: s.site, azimuth: s.azimuth, width: antennas().length ? antennaOf(s.antenna).wire.width : 360, radius: s.radius * 1000, selected: s.id === current()?.id, off: s.off })),
    clients: clients().map((c) => ({ id: c.id, name: c.name, at: c.at, site: siteOf(c.id), selected: c.id === selected(), state: results[c.id]?.result ? verdict(results[c.id]!.result!) : results[c.id]?.error ? 'bad' : 'none' })),
  } : undefined));
  // ---- the buildings with a link

  const [homes, setHomes] = createSignal<number>();
  let buildings: { key: string; data: Homes } | undefined, asked = '', counting = 0;
  /** count shows how many buildings have a link. The server sends the buildings only when the circles change, or the range of a radio. */
  async function count() {
    const m = map(), v = untrack(views), mine = ++counting;
    if (!m || !open() || !v.length) {
      setHomes(undefined);
      return;
    }
    if (v.some((s) => s.reach === undefined)) return; // the first map comes soon
    // The range in steps of 25 %, so a small change of the power needs no new data.
    const circles = v.map((s) => ({ site: [s.e, s.n], radius: Math.min(1000 * active().find((x) => x.id === s.id)!.radius, 500 * 1.25 ** Math.ceil(Math.log(Math.max(500, s.reach!) / 500) / Math.log(1.25))) }));
    const key = `${version()} ${JSON.stringify(circles)}`;
    if (buildings?.key !== key) {
      if (asked === key) return; // the answer calls count
      asked = key;
      try {
        const r = await m.call<{ missing: number; cell: number; cells: string }>('homes', { circles });
        const data = await homesOf(r);
        if (asked !== key) return;
        buildings = { key, data };
        if (r.missing) window.setTimeout(() => { // the server makes the overviews now
          if (buildings?.key === key) buildings = undefined;
          measure();
        }, 15000);
      } catch { // the coverage is useful without this number
        return;
      } finally {
        if (asked === key) asked = '';
      }
      return count();
    }
    const linked = await m.coverage.reached(v, buildings.data, () => mine === counting && open());
    if (linked !== undefined && mine === counting) setHomes(linked);
  }
  let shareTimer = 0;
  function measure() {
    if (shareTimer) return;
    shareTimer = window.setTimeout(() => {
      shareTimer = 0;
      const m = map(), v = untrack(views);
      if (m && open()) setShares(v.length ? m.coverage.shares(v) ?? shares() : undefined);
      void count();
    }, 150);
  }
  createEffect(on(views, measure));

  function add(site: Point, change: Partial<Values> = {}) {
    const n = number(sectors()), id = `s${n}`;
    batch(() => {
      setPlan('sectors', sectors().length, { ...values(now()), ...change, id, name: String(n), site: [...site], off: false });
      choosePlace(id);
      setAdding(undefined);
    });
  }
  /** put changes the selected sector. The next new sector gets the same values. */
  function put(change: Partial<Values>) {
    const s = current();
    batch(() => {
      if (s) setPlan('sectors', (x) => x.id === s.id, change);
      setSet(change);
    });
  }
  const toggle = (id: string) => setPlan('sectors', (s) => s.id === id, 'off', (off) => !off);

  return {
    set, setSet, now, put, open, start, close, sectors, active, current, choosePlace, toggle, clients, results, selected, setSelected, adding, setAdding, error, busy, shares, homes, short, antennas, views, marks, siteOf, ghzOf: (client?: string) => sectorOf(client)?.ghz ?? set.ghz,
    antenna: () => (antennas().length ? antennaOf(now().antenna) : undefined),
    aiming: () => open() && (!sectors().length || !!adding()),
    paint, mode, stopsOf, probe, point: setSpot,
    rows() {
      setArrived((n) => n + 1);
      const m = map();
      if (m) setThresholds(Object.fromEntries([['last', m.coverage.noise], ...active().map((s) => [keyOf(s), m.coverage.noiseOf(keyOf(s))])]));
      measure();
    },
    click(at: Point) {
      if (!sectors().length || adding() === 'sector') add(at);
      else if (adding()) {
        const n = number(clients());
        batch(() => {
          setPlan('clients', clients().length, { id: `c${n}`, name: String(n), at: [...at], ...typicalClient() });
          setSelected(`c${n}`);
        });
      }
      else setPicked([...at]);
    },
    picked, measured,
    /** beside adds a sector on the same mast, next to the selected one. */
    beside() {
      const s = current(), w = s && antennas().length ? antennaOf(s.antenna).wire.width : 360;
      if (s) add(s.site, { azimuth: w >= 360 ? s.azimuth : (s.azimuth + Math.max(5, Math.round(w / 5) * 5)) % 360 });
    },
    drag(id: string, at: Point, done: boolean) {
      if (id === MEASURE) {
        setPicked([...at]);
        return;
      }
      moving = !done;
      const s = sectors().find((x) => x.id === id || `turn:${x.id}` === id);
      if (!s) setPlan('clients', (c) => c.id === id, 'at', [...at]);
      else if (s.id !== id) {
        choosePlace(s.id);
        put({ azimuth: Math.round((Math.atan2(at[0] - s.site[0], at[1] - s.site[1]) * 180) / Math.PI + 360) % 360 });
      } else {
        const from: Point = [...s.site];
        setPlan('sectors', (x) => same(x.site, from), 'site', [...at]); // the mast with all its sectors
      }
      if (done) { // the pointer can stop before the release, so the last position has only a quick map
        clearTimeout(timer);
        timer = window.setTimeout(() => open() && online() && work(false), 220);
      }
    },
    /** pick selects a client or a sector. A second press on a mast goes to its next sector, and on a number it turns the sector off or on. */
    pick(id: string) {
      if (id === MEASURE) {
        batch(() => {
          setPicked(undefined);
          setSpot(undefined); // a finger does not move away after the press
        });
        return;
      }
      const s = sectors().find((x) => x.id === id || `turn:${x.id}` === id), c = current();
      if (!s) setSelected(id === selected() ? undefined : id);
      else if (s.id !== id) s.id === c?.id ? toggle(s.id) : choosePlace(s.id);
      else {
        const mast = sectors().filter((x) => same(x.site, s.site)), i = mast.findIndex((x) => x.id === c?.id);
        choosePlace(mast[(i + 1) % mast.length].id);
      }
    },
    adjust(id: string, change: Partial<Pick<Client, 'height' | 'gain' | 'power' | 'loss' | 'sector'>>) {
      setPlan('clients', (c) => c.id === id, change);
    },
    remove(id: string) {
      batch(() => {
        if (selected() === id) setSelected(undefined);
        setResults(id, undefined!); // the next client can get the same number
        setPlan('clients', clients().filter((c) => c.id !== id));
      });
    },
    removeSector(id: string) {
      batch(() => {
        setPlan('clients', (c) => c.sector === id, 'sector', undefined);
        setPlan('sectors', sectors().filter((s) => s.id !== id));
        if (chosen() === id) choosePlace(sectors()[0]?.id);
      });
    },
    choose(name: string) {
      const a = antennas().find((x) => x.wire.name === name)?.wire;
      if (a) put({ antenna: name, gain: Math.round(a.peak * 10) / 10 });
    },
    /** preset sets the band, the power and the antenna of the sector. The typical client is common, so it changes only if no other band needs it. */
    preset(x: (typeof presets)[number]) {
      batch(() => {
        put({ ...x.radio, power: x.site.power });
        if (!otherBands(x.radio.ghz, active().filter((s) => s.id !== current()?.id))) setSet({ clientPower: x.site.power, clientGain: x.site.gain });
        this.choose(x.antenna);
      });
    },
    async read(f: File) {
      const a = await map()!.call<Wire>('antenna', { text: await f.text(), name: f.name.replace(/\.\w+$/, '') });
      if (typical().some((t) => t.name === a.name)) a.name += ' (file)';
      batch(() => {
        setCustom([...custom().filter((x) => x.name !== a.name), a]); // a new version of a file has the same name
        put({ antenna: a.name, gain: Math.round(a.peak * 10) / 10 });
      });
    },
    custom,
    /** rename changes the name of a loaded antenna, also in the sectors that use it. It returns a problem as text. */
    rename(name: string, to: string): string {
      to = to.trim();
      if (!to || to === name) return '';
      if (antennas().some((x) => x.wire.name === to)) return 'Another antenna has this name.';
      batch(() => {
        setPlan('sectors', (s) => s.antenna === name, 'antenna', to);
        if (set.antenna === name) setSet('antenna', to);
        setCustom(custom().map((x) => (x.name === name ? { ...x, name: to } : x)));
      });
      return '';
    },
    /** users returns the names of the sectors with an antenna. */
    users: (name: string) => sectors().filter((s) => s.antenna === name).map((s) => s.name),
    /** forget removes a loaded antenna that no sector uses. */
    forget(name: string) {
      if (sectors().some((s) => s.antenna === name)) return;
      batch(() => {
        if (set.antenna === name) setSet('antenna', usual.antenna);
        setCustom(custom().filter((x) => x.name !== name));
      });
    },
    /** move puts the mast of the selected sector at a position. Without a sector, it makes the first one. */
    move(at: Point) {
      const s = current();
      if (!s) add(at);
      else {
        const from: Point = [...s.site];
        setPlan('sectors', (x) => same(x.site, from), 'site', [...at]);
      }
      map()?.show(at);
    },
    moveClient(id: string, at: Point) {
      setPlan('clients', (c) => c.id === id, 'at', [...at]);
      map()?.show(at);
    },
    /** put a new mast or client at a position from a text */
    enter(at: Point) {
      this.click(at);
      map()?.show(at);
    },
    map,
    look, speed,
    /** file counts the places of a file and gives the area for it. */
    file() {
      const m = map();
      if (!m) return { places: 0, window: undefined };
      const [w, s, e, n] = set.fileArea === 'view' ? m.window() : [-Infinity, -Infinity, Infinity, Infinity];
      let area = 0;
      for (const [, q] of groups()) {
        const r = q.radius * 1000;
        area += Math.max(0, Math.min(e, q.site[0] + r) - Math.max(w, q.site[0] - r)) * Math.max(0, Math.min(n, q.site[1] + r) - Math.max(s, q.site[1] - r));
      }
      return { places: area / set.fileStep ** 2, window: set.fileArea === 'view' ? [w, s, e, n] : undefined };
    },
    async export(format: string) {
      const m = map();
      if (!m || !active().length || !antennas().length) throw new Error('there is no active sector');
      await download(m, `Export, ${set.fileStep} m`, {
        format, cover: {
          window: this.file().window, step: set.fileStep, clientHeight: set.clientHeight, noise: set.noise, model: set.model, time: set.time, trees: set.trees,
          paint: { mode: mode(), stops: mode() === 'classes' ? [] : stopsOf(mode() as Scale) },
          sectors: active().map((s) => {
            const w = antennaOf(s.antenna).wire;
            return { name: `Sector ${s.name}`, site: one(s.site), height: s.height, radius: s.radius * 1000, gain: s.gain, power: s.power, loss: s.loss, ghz: s.ghz, polarization: s.polarization, mhz: s.mhz, snr: s.snr, sector: { azimuth: s.azimuth, tilt: s.tilt, skew: s.skew, name: w.name, h: w.h, v: w.v } };
          }),
          clientGain: set.clientGain, clientPower: set.clientPower, clientLoss: set.clientLoss,
          clients: clients().map((c) => ({ name: `Client ${c.name}`, at: one(c.at), height: c.height, gain: c.gain, power: c.power, loss: c.loss })),
        },
      } as { format: string });
    },
  };
}

export type SectorState = ReturnType<typeof createSector>;

/** Cut draws one plane of an antenna: 0 to 30 dB from the edge to the centre. */
function Cut(p: { name: string; cut: Float32Array; start: number }) {
  const path = () => {
    let d = '';
    for (let i = 0; i < 360; i += 2) {
      const r = 27 * Math.max(0, 1 - p.cut[i] / 30), a = ((i + p.start) * Math.PI) / 180;
      d += `${i ? 'L' : 'M'}${(30 + r * Math.cos(a)).toFixed(1)} ${(30 + r * Math.sin(a)).toFixed(1)}`;
    }
    return `${d}Z`;
  };
  return (
    <figure class="cut">
      <svg viewBox="0 0 60 60" aria-hidden="true"><circle cx="30" cy="30" r="27" /><circle cx="30" cy="30" r="18" /><circle cx="30" cy="30" r="9" /><path d={path()} /></svg>
      <figcaption>{p.name}</figcaption>
    </figure>
  );
}

/** amount describes the size of a file and the time for it, if the server has no other work. */
function amount(places: number, speed: number): string {
  const s = places / speed, n = places < 1e6 ? `${Math.round(places / 1000)} thousand` : `${(places / 1e6).toFixed(1)} million`;
  return `${n} places, approximately ${s < 60 ? `${Math.max(1, Math.round(s))} s` : `${Math.round(s / 60)} min`}`;
}

/** Figures shows the values of the best sector at a place. */
function Figures(p: { s: SectorState; v: Probe }) {
  const name = () => p.s.sectors().find((x) => x.id === p.v.id)?.name;
  return <><b>{figure(p.v.signal)} dBm</b><span>SNR {figure(p.v.snr)} dB</span><span>margin {p.v.margin > 0 ? '+' : ''}{figure(p.v.margin)} dB</span><Show when={p.s.active().length > 1}><span>sector {name()}</span></Show></>;
}

export function SectorPanel(p: { s: SectorState }) {
  const s = p.s, set = s.set, put = s.setSet;
  const [problem, setProblem] = createSignal('');
  let input!: HTMLInputElement;
  const signed = (v: number) => `${v > 0 ? '+' : ''}${v.toFixed(1).replace('-', '\u2212')} dB`;
  const nameOf = (id?: string) => s.sectors().find((x) => x.id === id)?.name;
  /** km² with a link */
  const covered = () => (s.shares()?.parts.slice(0, 3).reduce((a, b) => a + b, 0) ?? 0) * (s.shares()?.area ?? 0);
  const read = async (f?: File) => {
    if (!f) return;
    setProblem('');
    try {
      await s.read(f);
    } catch (e) {
      setProblem(sentence((e as Error).message));
    }
    input.value = '';
  };
  return (
    <Frame id="sector" name="the coverage planner" class="calculator" label="Coverage planner">
      {({ grip, fold, folded }) => <>
        <header>
          {grip}
          <h2>Coverage<Show when={folded() && s.shares()}><span class="short">{km2(covered())}</span></Show></h2>
          {fold}
          <button type="button" class="icon" onClick={s.close} aria-label="Close the coverage planner"><svg viewBox="0 0 16 16"><path d="m4 4 8 8m0-8-8 8" /></svg></button>
        </header>
        <Show when={!folded()}>
          <Show when={s.error()}><p class="error" role="alert">{s.error()}</p></Show>
          <Show when={s.sectors().length} fallback={<p class="prompt"><b>1</b>Select the site of the sector on the map</p>}>
            <section class="result" classList={{ stale: s.busy() }}>
              <div class="clients first">
                <h3>Sectors</h3>
                <span>
                  <button type="button" class="quiet" onClick={s.beside}>Same mast</button>
                  <button type="button" class="quiet" aria-pressed={s.adding() === 'sector'} onClick={() => s.setAdding(s.adding() === 'sector' ? undefined : 'sector')}>{s.adding() === 'sector' ? 'Cancel' : 'New mast'}</button>
                </span>
                <Show when={s.adding() === 'sector'}><div class="enter"><p class="hint">Press the map for the new mast, or enter its position.</p><Position bare label="Position of the new mast" map={s.map()} onChange={(at) => s.enter(at)} /></div></Show>
                <ul>
                  <For each={s.sectors()}>
                    {(q) => (
                      <li aria-current={q.id === s.current()?.id} classList={{ off: q.off }}>
                        <button type="button" onClick={() => s.choosePlace(q.id)}>
                          <b data-state={q.off ? undefined : 'sector'}>{q.name}</b>
                          <span class="wide">{q.antenna}</span><span>{q.azimuth}°, {q.height} m</span>
                        </button>
                        <input type="checkbox" checked={!q.off} onChange={() => s.toggle(q.id)} aria-label={`Use sector ${q.name}`} title="Use this sector. Without the mark, it is a draft." />
                        <button type="button" class="icon" aria-label={`Remove sector ${q.name}`} onClick={() => s.removeSector(q.id)}><svg viewBox="0 0 16 16"><path d="m5 5 6 6m0-6-6 6" /></svg></button>
                      </li>
                    )}
                  </For>
                </ul>
              </div>
              <Show when={s.active().length} fallback={<p class="note">All sectors are drafts. Mark one to calculate its coverage.</p>}>
              <Show when={s.shares()} fallback={<p class="hint">{s.error() ? '' : 'Calculating'}</p>}>
                {(v) => (
                  <>
                    <Show when={s.mode() === 'classes'}><div class="shares" role="img" aria-label={`${km2(covered())} have a link`}>
                      <For each={classes}>{(c, i) => <i style={{ width: `${(100 * v().parts[i()] * v().area) / (covered() || 1)}%`, background: c.color }} />}</For>
                    </div></Show>
                    <Show when={s.mode() === 'classes'} fallback={<>
                      <Legend mode={s.mode() as Scale} stops={s.stopsOf(s.mode() as Scale)} />
                    </>}>
                    <dl class="legend-list">
                      <For each={classes}>{(c, i) => <div class="row"><dt><i style={{ background: c.color }} />{c.name}</dt><dd>{km2(v().parts[i()] * v().area)}</dd></div>}</For>
                    </dl>
                    </Show>
                    <dl class="sums">
                      <div class="row"><dt>Covered area</dt><dd>{km2(covered())}</dd></div>
                      <Show when={s.homes() !== undefined}><div class="row" title="An estimate from the terrain data. Buildings that touch each other count as one. The signal is for the height of the typical client."><dt>Covered buildings</dt><dd>{whole(s.homes()!)}</dd></div></Show>
                    </dl>
                    <Show when={v().parts[3] > 0.01}><p class="note">{Math.round(v().parts[3] * 100)} % of the area in range has no terrain data.</p></Show>
                    <For each={s.short()}>{(x) => <p class="note">{s.active().length > 1 ? `Sector ${x.name}: without` : 'Without'} obstacles, this radio reaches {x.range < 10 ? x.range.toFixed(1) : Math.round(x.range)} km.</p>}</For>
                  </>
                )}
              </Show>
              <p class="probe hint">
                <Show when={s.picked() ? s.measured() : s.probe()} fallback={s.picked() ? 'No signal data here' : 'Press the coverage to see the signal at a place'}>{(v) => <Figures s={s} v={v()} />}</Show>
              </p>
              <Export formats={[['kmz', 'KMZ'], ['tif', 'GeoTIFF'], ['png', 'PNG with position'], ['csv', 'CSV'], ['map', 'Map picture']]} onExport={(f) => s.export(f)}>
                <Choice label="Area of the file" value={set.fileArea} options={[['circle', 'All of it'], ['view', 'This view']]} onChange={(v) => put('fileArea', v)} />
                <Field label="Resolution" unit="m" min={1} max={1000} step={0.5} value={set.fileStep} onChange={(v) => put('fileStep', v)} />
                <p class="hint">{amount(s.file().places, s.speed())}</p>
              </Export>
              </Show>
              <div class="clients">
                <h3>Clients</h3>
                <button type="button" class="quiet" aria-pressed={s.adding() === 'client'} onClick={() => s.setAdding(s.adding() === 'client' ? undefined : 'client')}>{s.adding() === 'client' ? 'Done' : 'Add on the map'}</button>
                <Show when={s.adding() === 'client'}><div class="enter"><p class="hint">Press the map for each client, or enter its position.</p><Position bare label="Position of the new client" map={s.map()} onChange={(at) => s.enter(at)} /></div></Show>
                <ul>
                  <For each={s.clients()}>
                    {(c) => {
                      const r = () => s.results[c.id];
                      return (
                        <li aria-current={c.id === s.selected()}>
                          <button type="button" onClick={() => s.setSelected(c.id === s.selected() ? undefined : c.id)}>
                            <b data-state={r()?.result ? verdict(r()!.result!) : r()?.error ? 'bad' : undefined}>{c.name}</b>
                            <Show when={r()?.result} fallback={<span class="hint">{r()?.error ?? 'Calculating'}</span>}>
                              {(v) => <><span>{v().distance.toFixed(2)} km</span><span>{signed(v().margin)}</span><span>{v().margin < 0 ? 'no link' : `${v().availability.toFixed(2)} %`}</span></>}
                            </Show>
                          </button>
                          <button type="button" class="icon" aria-label={`Remove client ${c.name}`} onClick={() => s.remove(c.id)}><svg viewBox="0 0 16 16"><path d="m5 5 6 6m0-6-6 6" /></svg></button>
                          <Show when={c.id === s.selected()}>
                            <Position label="Position" map={s.map()} at={c.at} onChange={(at) => s.moveClient(c.id, at)} />
                            <Show when={s.sectors().length > 1}>
                              <label class="field"><span>Sector</span>
                                <select value={c.sector ?? ''} onChange={(e) => s.adjust(c.id, { sector: e.currentTarget.value || undefined })}>
                                  <option value="" selected={!c.sector}>Best sector{!c.sector && r()?.sector ? `, now ${nameOf(r()!.sector)}` : ''}</option>
                                  <For each={s.sectors()}>
                                    {(q) => {
                                      const m = () => r()?.options.find(([id]) => id === q.id)?.[1];
                                      return <option value={q.id} selected={c.sector === q.id}>{`Sector ${q.name}${q.off ? ', draft' : m() !== undefined ? `, ${signed(m()!)}` : ', out of its radius'}`}</option>;
                                    }}
                                  </For>
                                </select>
                              </label>
                            </Show>
                            <div class="pair">
                              <Field label="Height" unit="m" min={0} max={500} step={1} value={c.height} onChange={(height) => s.adjust(c.id, { height })} />
                              <Field label="Gain" unit="dBi" min={-20} max={80} step={1} value={c.gain} onChange={(gain) => s.adjust(c.id, { gain })} />
                              <Field label="Power" unit="dBm" min={-50} max={80} step={1} value={c.power} onChange={(power) => s.adjust(c.id, { power })} />
                              <Field label="Cable loss" unit="dB" min={0} max={100} step={0.1} value={c.loss} onChange={(loss) => s.adjust(c.id, { loss })} />
                            </div>
                            <Show when={r()?.result}>
                              {(v) => <p class="hint">Client receives {v().received.toFixed(1).replace('-', '\u2212')} dBm, sector {nameOf(r()?.sector)} receives {v().up.toFixed(1).replace('-', '\u2212')} dBm</p>}
                            </Show>
                          </Show>
                        </li>
                      );
                    }}
                  </For>
                </ul>
              </div>
            </section>
          </Show>
          <form onSubmit={(e) => e.preventDefault()} onDragOver={(e) => e.preventDefault()} onDrop={(e) => {
            e.preventDefault();
            read(e.dataTransfer?.files[0]);
          }}>
            <div class="presets" role="group" aria-label="Radio examples">
              <For each={presets}>{(x) => <button type="button" aria-pressed={s.now().ghz === x.radio.ghz && s.now().mhz === x.radio.mhz && s.now().snr === x.radio.snr && s.now().power === x.site.power && s.now().antenna === x.antenna} title={`${x.antenna}, ${x.site.power} dBm`} onClick={() => s.preset(x)}>{x.name}</button>}</For>
            </div>
            <Show when={s.active().some((x) => x.ghz !== s.active()[0].ghz)}><p class="hint">The sectors have different bands, but the typical client is the same for all: {set.clientGain} dBi, {set.clientPower} dBm.</p></Show>
            <Show when={s.current()}>{(q) => <h3>Sector {q().name}{q().off ? ', draft' : ''}</h3>}</Show>
            <Position label={(s.current() && s.sectors().filter((x) => same(x.site, s.current()!.site)).length > 1) ? 'Position of the mast, for all its sectors' : 'Position of the mast'} map={s.map()} at={s.current()?.site} onChange={(at) => s.move(at)} />
            <div class="field">
              <label for="antenna">Antenna</label>
              <div class="antenna">
                <select id="antenna" value={s.antenna()?.wire.name} onChange={(e) => s.choose(e.currentTarget.value)}>
                  <For each={s.antennas()}>{(a) => <option value={a.wire.name} selected={a.wire.name === s.antenna()?.wire.name}>{a.wire.name}</option>}</For>
                </select>
                <button type="button" onClick={() => input.click()}>Load file</button>
                <input ref={input} type="file" hidden accept=".msi,.pln,.adf,.ant,.txt" onChange={(e) => read(e.currentTarget.files?.[0])} />
              </div>
              <Show when={problem()}><p class="bad" role="alert">{problem()}</p></Show>
              <Show when={s.custom().length}>
                <details class="files">
                  <summary>Loaded files ({s.custom().length})</summary>
                  <ul>
                    <For each={s.custom().map((a) => a.name)}>
                      {(name) => (
                        <li>
                          <input type="text" value={name} aria-label={`Name of ${name}`} title="Change the name" onChange={(e) => {
                            const p = s.rename(name, e.currentTarget.value);
                            setProblem(p);
                            if (p || !e.currentTarget.value.trim()) e.currentTarget.value = name;
                          }} onKeyDown={(e) => e.key === 'Enter' && e.currentTarget.blur()} />
                          <Show when={s.users(name).length} fallback={<button type="button" class="icon" aria-label={`Remove ${name}`} title="Remove" onClick={() => s.forget(name)}><svg viewBox="0 0 16 16"><path d="m5 5 6 6m0-6-6 6" /></svg></button>}>
                            <span class="hint">sector {s.users(name).join(', ')}</span>
                          </Show>
                        </li>
                      )}
                    </For>
                  </ul>
                  <p class="hint">To replace a file, load it again with the same name. An antenna that a sector uses cannot be removed.</p>
                </details>
              </Show>
            </div>
            <Show when={s.antenna()}>
              {(a) => (
                <div class="cuts">
                  <Cut name={a().wire.width >= 360 ? 'Horizontal' : `Horizontal ${a().wire.width}°`} cut={a().antenna.h} start={-90} />
                  <Cut name={a().wire.elevation >= 180 ? 'Vertical' : `Vertical ${a().wire.elevation}°`} cut={a().antenna.v} start={0} />
                  <p class="hint">Files of manufacturers: MSI Planet (.msi, .pln) or NSMA, TIA-804 (.adf)</p>
                </div>
              )}
            </Show>
            <div class="triple">
              <Field label="Azimuth" unit="°" min={0} max={360} step={1} value={s.now().azimuth} onChange={(azimuth) => s.put({ azimuth })} />
              <Field label="Tilt down" unit="°" min={-90} max={90} step={0.5} value={s.now().tilt} onChange={(tilt) => s.put({ tilt })} />
              <Field label="Skew" unit="°" min={-180} max={180} step={1} value={s.now().skew} onChange={(skew) => s.put({ skew })} />
            </div>
            <div class="pair">
              <Field label="Height" unit="m" min={0} max={500} step={1} value={s.now().height} onChange={(height) => s.put({ height })} />
              <Field label="Gain" unit="dBi" min={-20} max={80} step={0.5} value={s.now().gain} onChange={(gain) => s.put({ gain })} />
              <Field label="Power" unit="dBm" min={-50} max={80} step={1} value={s.now().power} onChange={(power) => s.put({ power })} />
              <Field label="Frequency" unit="GHz" min={0.03} max={100} value={s.now().ghz} onChange={(ghz) => s.put({ ghz })} />
              <Field label="Cable loss" unit="dB" min={0} max={100} step={0.1} value={s.now().loss} onChange={(loss) => s.put({ loss })} />
              <Field label="Radius" unit="km" min={0.1} max={250} step={0.5} value={s.now().radius} onChange={(radius) => {
                s.put({ radius });
                put('fileStep', Math.max(1, Math.round(radius)));
              }} />
            </div>
            <details>
              <summary>Channel of the sector<em>{channelText(s.now().mhz, s.now().snr)}</em></summary>
              <Channel ghz={s.now().ghz} mhz={s.now().mhz} snr={s.now().snr} onChange={(v) => s.put(v)} />
              <Choice label="Polarization" value={s.now().polarization} options={[['v', 'Vertical'], ['h', 'Horizontal']]} onChange={(polarization) => s.put({ polarization })} />
            </details>
            <h3>Typical client, for all sectors</h3>
            <p class="hint">The coverage map and new clients use these values. Select a client in the list to change only that one.</p>
            <div class="pair">
              <Field label="Height" unit="m" min={0} max={500} step={1} value={set.clientHeight} onChange={(v) => put('clientHeight', v)} />
              <Field label="Gain" unit="dBi" min={-20} max={80} step={1} value={set.clientGain} onChange={(v) => put('clientGain', v)} />
              <Field label="Power" unit="dBm" min={-50} max={80} step={1} value={set.clientPower} onChange={(v) => put('clientPower', v)} />
              <Field label="Cable loss" unit="dB" min={0} max={100} step={0.1} value={set.clientLoss} onChange={(v) => put('clientLoss', v)} />
            </div>
            <details>
              <summary>Colours</summary>
              <Palette mode={s.mode()} stops={s.mode() === 'classes' ? [] : s.stopsOf(s.mode() as Scale)} own={set.own} onMode={(v) => put('view', v)} onStops={(v) => put('stops', { [s.mode()]: v })} onOwn={(v) => put('own', v)} />
              <label class="strength"><span>Strength of the colours</span><input type="range" min="0.15" max="0.9" step="0.05" value={set.opacity} onInput={(e) => put('opacity', e.currentTarget.valueAsNumber)} /></label>
            </details>
            <Choice label="Trees in the calculation" value={set.trees} options={treeModes} onChange={(v) => put('trees', v)} />
            <p class="hint">{treeHints[set.trees]} The layer on the map changes only the picture.</p>
            <details>
              <summary>Model</summary>
              <Show when={s.sectors().some((q) => q.ghz < 1) || s.now().ghz < 1}><Choice label="Radio noise" value={set.noise} options={noises} onChange={(v) => put('noise', v)} /></Show>
              <Choice label="Model" value={set.model} options={[['budget', 'P.530'], ['p1812', 'P.1812'], ['p2001', 'P.2001']]} onChange={(v) => put('model', v)} />
              <Show when={set.model !== 'budget'}>
                <Field label="Loss not higher for" unit="% of time" min={0.01} max={set.model === 'p1812' ? 50 : 100} value={set.time} onChange={(v) => put('time', v)} />
              </Show>
            </details>
          </form>
        </Show>
      </>}
    </Frame>
  );
}
