import { batch, createEffect, createMemo, createSignal, For, on, onCleanup, onMount, Show } from 'solid-js';
import { createStore } from 'solid-js/store';
import { MapView } from '../map/map.ts';
import type { LinkView, Place, Point } from '../map/overlay.ts';
import { interval } from '../map/renderer.ts';
import { themes, type Layers } from '../map/themes.ts';
import type { ServerState } from '../map/types.ts';
import { Calculator } from './Calculator.tsx';
import { Frame } from './Frame.tsx';
import { Profile } from './Profile.tsx';
import { createSector, SectorPanel } from './Sector.tsx';
import { download } from './Fields.tsx';
import { locate, Position } from './Position.tsx';
import { recall, remember, sentence } from './store.ts';
import { left, tasks } from './tasks.ts';
import { climates, prepareClimate, valueAt, type Climate, type ClimateId } from '../map/climate.ts';
import { query, unpack, usual, verdict, type Radio, type Result } from './link.ts';

interface PointInfo { lat: number; lon: number; terrain?: number; object: number; sigma: number; class?: string; survey?: string; unit?: string; county?: string }

const layerNames: [keyof Layers, string, string][] = [
  ['relief', 'Relief', '1'], ['objects', 'Trees and buildings', '2'], ['cover', 'Land cover', '3'], ['contours', 'Contour lines', '4'],
  ['borders', 'Boundaries', '5'], ['names', 'Names', '6'], ['quality', 'Terrain error', '7'],
];

const plain = (s: string) => s.toLowerCase().replaceAll('ł', 'l').normalize('NFD').replace(/[\u0300-\u036f]/g, '');

export function App() {
  let box!: HTMLDivElement, canvas!: HTMLCanvasElement, top!: HTMLCanvasElement, searchBox!: HTMLInputElement, about!: HTMLDialogElement;
  const saved = recall('look', { theme: matchMedia('(prefers-color-scheme: dark)').matches ? 'night' : 'survey', strength: 1 });
  const [themeId, setThemeId] = createSignal(saved.theme);
  const [strength, setStrength] = createSignal(saved.strength);
  const [layers, setLayers] = createStore<Layers>(recall('layers', { relief: true, objects: true, cover: true, contours: false, borders: true, names: true, quality: false }));
  const theme = createMemo(() => themes.find((t) => t.id === themeId()) ?? themes[0]);
  const [state, setState] = createSignal<ServerState>();
  const [online, setOnline] = createSignal<boolean>(); // nothing before the first connection
  const [problem, setProblem] = createSignal('');
  const [scale, setScale] = createSignal(1000);
  const [info, setInfo] = createSignal<PointInfo>();
  const [menu, setMenu] = createSignal(innerWidth > 820);
  const [bytes, setBytes] = createSignal<[number, number]>([0, 0]);
  let map: MapView | undefined;
  const [climateId, setClimateId] = createSignal<ClimateId | 'off'>(recall<{ id: ClimateId | 'off' }>('climate', { id: 'off' }).id);
  const [climate, setClimate] = createSignal<Climate>();
  const [under, setUnder] = createSignal<Point>();
  // a change of the climate file does not change the version of the terrain, but it changes the results
  const data = createMemo(() => `${state()?.version}/${state()?.climate}`);
  const sector = createSector(() => map, () => !!online(), data);
  const client = () => (sector.open() && sector.selected() ? sector.results[sector.selected()!]?.result : undefined);

  // ---- the link

  const [radio, setRadio] = createStore<Radio>(recall('radio', usual));
  const [tool, setTool] = createSignal<'none' | 'a' | 'b' | 'done'>('none');
  const [a, setA] = createSignal<Point>();
  const [b, setB] = createSignal<Point>();
  const [result, setResult] = createSignal<Result>();
  const [error, setError] = createSignal('');
  const [busy, setBusy] = createSignal(false);
  const [hover, setHover] = createSignal<number>();

  // Only one calculation is on its way. During a movement, the next one takes the newest positions.
  let running = false, again = false;
  async function calculate() {
    const from = a(), to = b();
    if (tool() !== 'done' || !from || !to || !map) return;
    if (running) {
      again = true;
      return;
    }
    running = true;
    setBusy(true);
    try {
      const r = unpack(await map.call<Result>('link', query(from, to, { ...radio })));
      if (tool() === 'done') batch(() => {
        setResult(r);
        setError('');
      });
    } catch (e) {
      if (tool() === 'done') batch(() => {
        setResult(undefined);
        setError(sentence((e as Error).message));
      });
    }
    running = false;
    setBusy(false);
    if (again) {
      again = false;
      calculate();
    }
  }
  createEffect(on([a, b, tool, () => JSON.stringify(radio), online, data], () => {
    remember('radio', radio);
    if (tool() === 'done' && online()) calculate();
  }));
  createEffect(() => {
    const r = result();
    const at = sector.clients().find((c) => c.id === sector.selected())?.at, picked = client();
    const link: LinkView = sector.open() ? { state: picked ? verdict(picked) : 'none', a: at && sector.siteOf(sector.selected()), b: at, plain: true, hover: hover(), worst: picked && picked.clearance < 0.6 ? picked.worst / (picked.distance * 1000) : undefined } : tool() === 'none' ? { state: 'none' } : {
      a: a(), b: b(), loose: tool() === 'a' || tool() === 'b', state: r && !error() ? verdict(r) : 'none', hover: hover(),
      worst: r && r.clearance < 0.6 ? r.worst / (r.distance * 1000) : undefined,
    };
    const marks = sector.marks(), views = sector.views(), opacity = sector.set.opacity, paint = sector.paint(), aiming = sector.aiming() || tool() === 'a' || tool() === 'b';
    if (!map) return; // the values are read above, so this runs again when they change
    map.sector = marks && { marks, views, opacity, paint };
    map.aiming = aiming;
    map.link = link;
    map.redraw();
  });
  function startSector() {
    closeLink();
    if (innerWidth <= 820) setMenu(false);
    sector.start();
  }
  function startLink() {
    if (sector.open()) sector.close();
    batch(() => {
      setTool('a');
      setA(undefined);
      setB(undefined);
      setResult(undefined);
      setError('');
      setHover(undefined);
      if (innerWidth <= 820) setMenu(false);
    });
  }
  function closeLink() {
    batch(() => {
      setTool('none');
      setA(undefined);
      setB(undefined);
      setResult(undefined);
      setError('');
      setHover(undefined);
    });
  }

  /** place sets one end of the link, from the map or from a text. */
  function place(end: 'a' | 'b', at: Point) {
    batch(() => {
      if (tool() === 'b' && end === 'a') setA(at);
      else {
        (end === 'a' ? setA : setB)(at);
        // Without A, a position for B waits for it.
        setTool(end === 'a' ? (tool() === 'a' && !b() ? 'b' : 'done') : a() ? 'done' : 'a');
      }
    });
  }

  // ---- the address keeps the view and the link

  let addressTimer = 0;
  function address() {
    if (!map?.placed) return; // the first state of the server decides the start view
    clearTimeout(addressTimer);
    addressTimer = window.setTimeout(() => {
      if (!map) return;
      const c = map.cam, p = (q?: Point) => (q ? q.map((v) => Math.round(v)).join(',') : '');
      const link = tool() === 'done' ? `/${p(a())}/${p(b())}` : '';
      history.replaceState(null, '', `#${Math.round(c.e)},${Math.round(c.n)},${c.scale.toPrecision(4)}${link}`);
    }, 250);
  }
  createEffect(on([a, b, tool], address));
  function fromAddress(): boolean {
    const [view, p, q] = location.hash.slice(1).split('/').map((s) => s.split(',').map(Number));
    if (!map || view?.length !== 3 || !view.every(Number.isFinite)) return false;
    map.cam.fly(view[0], view[1], view[2], true);
    if (p?.length === 2 && q?.length === 2 && [...p, ...q].every(Number.isFinite)) batch(() => {
      setA(p as Point);
      setB(q as Point);
      setTool('done');
    });
    return true;
  }

  // ---- the place under the pointer

  let pointer: Point | undefined, asking = false, asked: Point | undefined;
  async function ask() {
    if (asking || !map || !pointer || pointer === asked) return;
    asking = true;
    asked = pointer;
    try {
      setInfo(await map.call<PointInfo>('point', { at: pointer.map((v) => Math.round(v * 10) / 10) }));
    } catch {
      setInfo(undefined);
    }
    setTimeout(() => {
      asking = false;
      ask();
    }, 60);
  }

  onMount(() => {
    let placed = false, fitted = false;
    try {
      map = new MapView(box, canvas, top, theme(), { ...layers }, strength(), {
        state(s) {
          setState(s);
          if (!placed) {
            placed = true;
            fitted = !fromAddress();
            if (fitted) home(true);
            if (map) map.placed = true;
            map?.redraw();
          } else if (fitted && !map?.touched) home(); // new data arrived, and the user did not move the map
        },
        online: setOnline,
        pointer(at) {
          pointer = at;
          if (climateId() !== 'off') setUnder(at);
          sector.point(at);
          if (at) {
            if (tool() === 'b') setB(at);
            ask();
          }
        },
        click(at) {
          pointer = at;
          sector.point(at);
          ask();
          if (sector.open()) sector.click(at);
          else if (tool() === 'a') place('a', at);
          else if (tool() === 'b') place('b', at);
        },
        drag(id, at, done) {
          if (id === 'pin') setPin(at);
          else if (sector.open()) sector.drag(id, at, done);
          else (id === 'a' ? setA : setB)(at);
        },
        pick(id) {
          if (id === 'pin') { // the exact position for a site
            const at = pin()!;
            if (sector.aiming()) sector.click(at);
            else if (tool() === 'a' || tool() === 'b') place(tool() as 'a' | 'b', at);
          } else if (sector.open()) sector.pick(id);
        },
        cover: () => sector.rows(),
        view() {
          if (map && map.cam.scale !== scale()) setScale(map.cam.scale);
          sector.look();
          address();
        },
        bytes: (received, cached) => {
          if (received !== bytes()[0] || cached !== bytes()[1]) setBytes([received, cached]);
        },
        problem: setProblem,
      });
    } catch (e) {
      setProblem((e as Error).message);
    }
    const back = () => fromAddress() && map?.redraw();
    addEventListener('hashchange', back);
    addEventListener('keydown', keys);
    onCleanup(() => {
      removeEventListener('hashchange', back);
      removeEventListener('keydown', keys);
    });
  });
  createEffect(on([climateId, online, data], () => {
    remember('climate', { id: climateId() });
    if (climateId() === 'off' || !online() || !state()?.climate || !map) return;
    map.call<Climate>('climate', {}).then(setClimate, (e) => setProblem(sentence((e as Error).message)));
  }));
  const climateView = createMemo(() => {
    const c = climate(), id = climateId();
    return c && id !== 'off' && state()?.climate ? prepareClimate(c, id, theme().dark) : undefined;
  });
  createEffect(() => {
    const v = climateView();
    if (!map) return;
    map.climate = v;
    map.redraw();
  });
  const here = () => {
    const c = climate(), id = climateId(), p = under();
    return c && p && id !== 'off' ? valueAt(c, id, p[0], p[1]) : undefined;
  };
  const number = (v: number) => (climateId() === 'k' ? v.toFixed(2) : climateId() === 'rain' ? v.toFixed(1) : v.toFixed(0));
  let lastClimate: ClimateId = 'rain';
  function toggleClimate() {
    const id = climateId();
    if (id !== 'off') lastClimate = id;
    setClimateId(id === 'off' ? lastClimate : 'off');
  }
  createEffect(() => {
    map?.setLook(theme(), { ...layers }, strength());
    remember('look', { theme: themeId(), strength: strength() });
    remember('layers', layers);
    document.documentElement.dataset.tone = theme().dark ? 'dark' : 'light';
  });

  function home(now = false) {
    const s = state()?.bounds;
    if (!map) return;
    const [w, so, e, n] = s ?? [170000, 130000, 865000, 780000];
    // The data goes into the part of the map that the windows do not cover.
    let left = 12, right = 62, top = innerWidth > 820 ? 12 : 68, bottom = 42;
    if (innerWidth > 820) {
      for (const p of document.querySelectorAll('.side, .calculator, .dock')) {
        const r = p.getBoundingClientRect();
        if (r.height < 90) continue;
        if (r.left < 40) left = Math.max(left, r.right + 12);
        else if (r.right > innerWidth - 40) right = Math.max(right, innerWidth - r.left + 12);
        else if (r.bottom > innerHeight - 80) bottom = Math.max(bottom, innerHeight - r.top + 12);
      }
    }
    const free = [Math.max(100, map.cam.width - left - right), Math.max(100, map.cam.height - top - bottom)];
    const scale = Math.max((e - w) / free[0], (n - so) / free[1]) * 1.06;
    map.cam.fly((w + e) / 2 + ((right - left) / 2) * scale, (so + n) / 2 + ((top - bottom) / 2) * scale, scale, now);
    map.redraw();
  }
  function zoom(f: number) {
    map?.cam.zoom(f);
    map?.redraw();
  }
  function keys(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      if (about.open) return; // the browser closes it
      if (sector.adding()) sector.setAdding(undefined);
      else if (document.activeElement instanceof HTMLElement && document.activeElement !== document.body) document.activeElement.blur();
      else if (sector.open()) sector.close();
      else if (tool() !== 'none') closeLink();
      return;
    }
    if (about.open) return;
    if (e.target instanceof HTMLInputElement || e.target instanceof HTMLSelectElement || e.metaKey || e.ctrlKey || e.altKey) return;
    const layer = layerNames.find((l) => l[2] === e.key);
    if (layer) setLayers(layer[0], (v) => !v);
    else if (e.key === '8') toggleClimate();
    else if (e.key === '+' || e.key === '=') zoom(0.6);
    else if (e.key === '-') zoom(1 / 0.6);
    else if (e.key === 'l') startLink();
    else if (e.key === 's') startSector();
    else if (e.key === 't') setThemeId(themes[(themes.indexOf(theme()) + (1)) % themes.length].id);
    else if (e.key === 'h') home();
    else if (e.key === '/') searchBox.focus();
    else if (e.key.startsWith('Arrow') && map && !(e.target instanceof HTMLButtonElement)) {
      const d = 90;
      map.cam.pan(e.key === 'ArrowLeft' ? d : e.key === 'ArrowRight' ? -d : 0, e.key === 'ArrowUp' ? d : e.key === 'ArrowDown' ? -d : 0);
      map.redraw();
    } else return;
    e.preventDefault();
  }

  // ---- search

  const [text, setText] = createSignal('');
  const [pin, setPin] = createSignal<Point>(); // a position from the search
  createEffect(() => {
    const at = pin();
    map?.pin(at);
  });
  const [active, setActive] = createSignal(0);
  const [open, setOpen] = createSignal(false);
  const found = createMemo((): Place[] => {
    const t = plain(text().trim());
    if (t.length < 2 || !map) return [];
    // No name has two digits. The server knows the formats of positions.
    if ((t.match(/\d/g)?.length ?? 0) > 1) return [{ name: text().trim(), kind: 'city', code: '', size: 1500, e: 0, n: 0 }];
    const order = ['city', 'village', 'district', 'county', 'voivodeship'];
    return map.places.map((p) => ({ p, k: plain(p.name) })).filter(({ k }) => k.includes(t))
      .sort((x, y) => Number(y.k === t) - Number(x.k === t) || Number(y.k.startsWith(t)) - Number(x.k.startsWith(t)) || order.indexOf(x.p.kind) - order.indexOf(y.p.kind) || y.p.size - x.p.size)
      .slice(0, 8).map(({ p }) => p);
  });
  async function go(p?: Place) {
    if (!p || !map) return;
    if (!p.code) { // a position: the server knows the coordinate systems
      try {
        const [e, n] = await locate(map, p.name);
        p = { ...p, e, n };
        setPin([e, n]);
        setProblem('');
      } catch (e) {
        setProblem(sentence((e as Error).message));
        return;
      }
    }
    map.cam.fly(p.e, p.n, Math.max(0.8, (p.size * 1.25) / Math.min(map.cam.width, map.cam.height)));
    map.redraw();
    setOpen(false);
    searchBox.blur();
  }

  const bar = createMemo(() => {
    const m = scale() * 110, k = 10 ** Math.floor(Math.log10(m)), v = [5, 2, 1].map((q) => q * k).find((q) => q <= m)!;
    return { width: v / scale(), text: v >= 1000 ? `${v / 1000} km` : `${v} m` };
  });
  const minus = (v: number) => v.toFixed(1).replace('-', '\u2212');
  const megabytes = (v: number) => (v < 1e6 ? `${Math.round(v / 1e3)} KB` : `${(v / 1e6).toFixed(1)} MB`);
  const waiting = () => {
    const s = state();
    return s && s.ready < s.tiles ? s : undefined;
  };

  return (
    <div class="app" classList={{ 'with-link': tool() !== 'none' || sector.open(), 'with-profile': !!result() || !!client() }}>
      <div class="map" ref={box}>
        <canvas ref={canvas} />
        <canvas ref={top} class="top" tabindex="0" aria-label="Map. Use the arrow keys to move, and plus and minus to zoom." />
      </div>

      <Frame id="map" name="the map settings" class={`side ${menu() ? '' : 'closed'}`} label="Map settings">
        {({ grip }) => <>
        <div class="search" role="search">
          {grip}
          <svg viewBox="0 0 16 16"><circle cx="7" cy="7" r="4.5" /><path d="m10.5 10.5 3.5 3.5" /></svg>
          <input
            ref={searchBox} type="text" placeholder="Find a place or a position" aria-label="Find a place or a position" title="A name, degrees, EPSG:2180, PL-2000, UTM, a locator, or an address from Google Maps or OpenStreetMap" role="combobox" aria-expanded={open() && found().length > 0} aria-controls="found" autocomplete="off" spellcheck={false}
            value={text()}
            onInput={(e) => batch(() => {
              setText(e.currentTarget.value);
              setActive(0);
              setOpen(true);
            })}
            onFocus={(e) => {
              setOpen(true);
              e.currentTarget.select();
            }}
            onBlur={() => setTimeout(() => setOpen(false), 120)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') go(found()[active()]);
              else if (e.key === 'ArrowDown') setActive((v) => Math.min(found().length - 1, v + 1));
              else if (e.key === 'ArrowUp') setActive((v) => Math.max(0, v - 1));
              else return;
              e.preventDefault();
            }}
          />
          <button type="button" class="icon" aria-expanded={menu()} aria-label="Layers and themes" onClick={() => setMenu(!menu())}><svg viewBox="0 0 16 16"><path d="m8 2 6 3.2-6 3.2-6-3.2zM2 8.3l6 3.2 6-3.2M2 11.2l6 3.2 6-3.2" /></svg></button>
          <Show when={open() && text().trim().length > 1}>
            <ul id="found" role="listbox">
              <For each={found()} fallback={<li class="none">Nothing found</li>}>
                {(p, i) => (
                  <li role="option" aria-selected={i() === active()} onPointerDown={(e) => {
                    e.preventDefault();
                    go(p);
                  }}>
                    <b>{p.name}</b><span>{p.code ? p.kind : 'position'}</span>
                  </li>
                )}
              </For>
            </ul>
          </Show>
        </div>
        <Show when={pin()}>
          {(at) => (
            <div class="pin">
              <Position bare label="Found position" map={map} at={at()} onChange={(v) => {
                setPin(v);
                map?.show(v);
              }} />
              <button type="button" class="icon" aria-label="Remove the mark" title="Remove the mark" onClick={() => setPin(undefined)}><svg viewBox="0 0 16 16"><path d="m5 5 6 6m0-6-6 6" /></svg></button>
            </div>
          )}
        </Show>
        <Show when={menu()}>
          <div class="settings">
            <h2 id="themes">Theme</h2>
            <div class="themes" role="radiogroup" aria-labelledby="themes">
              <For each={themes}>
                {(t) => (
                  <button type="button" role="radio" aria-checked={t.id === theme().id} onClick={() => setThemeId(t.id)}>
                    <Swatch theme={t} />
                    {t.name}
                  </button>
                )}
              </For>
            </div>
            <h2>Layers</h2>
            <For each={layerNames}>
              {([id, name, key]) => (
                <label class="layer">
                  <input type="checkbox" checked={layers[id]} onChange={(e) => setLayers(id, e.currentTarget.checked)} />
                  <span>{name}<Show when={id === 'contours' && layers.contours}><em> every {interval(scale())} m</em></Show></span>
                  <kbd>{key}</kbd>
                </label>
              )}
            </For>
            <Show when={layers.quality}>
              <div class="legend"><i /><span>±10 cm</span><span>±4 m</span></div>
            </Show>
            <label class="layer">
              <input type="checkbox" checked={climateId() !== 'off'} disabled={state()?.climate === false} onChange={toggleClimate} />
              <span>Climate<Show when={state()?.climate === false}><em> run clearhop doctor climate</em></Show></span>
              <kbd>8</kbd>
            </label>
            <Show when={climateId() !== 'off' && climateView()}>
              {(v) => (
                <div class="climate">
                  <div class="choice" role="radiogroup" aria-label="Climate value">
                    <For each={climates}>{(c) => <button type="button" role="radio" aria-checked={c.id === climateId()} title={c.text} onClick={() => setClimateId(c.id)}>{c.name}</button>}</For>
                  </div>
                  <i style={{ background: v().css }} />
                  <p><span>{number(v().low)}</span><b>{here() === undefined ? '' : `${number(here()!)} ${v().unit}`}</b><span>{number(v().high)} {v().unit}</span></p>
                  <p class="hint">{climates.find((c) => c.id === climateId())!.text}</p>
                </div>
              )}
            </Show>
            <label class="strength">
              <span>Relief strength</span>
              <input type="range" min="0.3" max="2.5" step="0.05" value={strength()} disabled={!layers.relief} onInput={(e) => setStrength(e.currentTarget.valueAsNumber)} />
            </label>
          </div>
        </Show>
        </>}
      </Frame>

      <Show when={tool() === 'none' && !sector.open()}>
        <div class="start">
        <button type="button" class="primary" onClick={startSector}><svg viewBox="0 0 20 16"><path d="M10 14 3 4a12 12 0 0 1 14 0z" /></svg>Plan coverage</button>
        <button type="button" class="primary" onClick={startLink}><svg viewBox="0 0 20 16"><path d="M3 11c4-8 10-8 14 0" /><circle cx="3" cy="11.5" r="2" /><circle cx="17" cy="11.5" r="2" /></svg>Plan a link</button>
        </div>
      </Show>
      <Show when={tool() !== 'none'}>
        <Calculator radio={radio} setRadio={setRadio} step={tool() as 'a' | 'b' | 'done'} result={result()} error={error()} busy={busy()} onAgain={startLink} onClose={closeLink}
          map={map} a={a()} b={tool() === 'b' ? undefined : b()} onPlace={(end, at) => {
            place(end, at);
            map?.show(at);
          }}
          onExport={(format) => download(map!, 'Export of the link', { format, link: query(a()!, b()!, { ...radio }) } as { format: string })}
          onSwap={() => batch(() => {
            const [p, q, x, y] = [a(), b(), { ...radio.a }, { ...radio.b }];
            setA(q);
            setB(p);
            setRadio({ a: y, b: x });
          })} />
      </Show>
      <Show when={result()}>{(r) => <Profile result={r()} ghz={radio.ghz} bare={radio.trees === 'none'} theme={theme()} hover={hover()} onHover={setHover} />}</Show>

      <Show when={sector.open()}><SectorPanel s={sector} /></Show>
      <Show when={client()}>{(r) => <Profile result={r()} ghz={sector.ghzOf(sector.selected())} bare={sector.set.trees === 'none'} theme={theme()} hover={hover()} onHover={setHover} />}</Show>

      <Frame id="zoom" name="the zoom buttons" class="zoom" label="Zoom">
        {(t) => <>
          {t.grip}
          <button type="button" aria-label="Zoom in" onClick={() => zoom(0.5)}><svg viewBox="0 0 16 16"><path d="M8 3v10M3 8h10" /></svg></button>
          <button type="button" aria-label="Zoom out" onClick={() => zoom(2)}><svg viewBox="0 0 16 16"><path d="M3 8h10" /></svg></button>
          <button type="button" aria-label="Show all data" title="Show all data" onClick={() => home()}><svg viewBox="0 0 16 16"><path d="M2.5 6V2.5H6M10 2.5h3.500V6M13.500 10v3.500H10M6 13.500H2.500V10" /></svg></button>
        </>}
      </Frame>

      <footer class="status">
        <div class="scale"><i style={{ width: `${bar().width}px` }} /><span>{bar().text}</span></div>
        <Show when={info()} fallback={<span class="where">Move over the map to read heights</span>}>
          {(v) => (
            <span class="where">
              <Show when={v().terrain !== undefined} fallback={<b>No terrain data</b>}>
                <b>{v().terrain!.toFixed(1)} m</b>
                <Show when={v().object > 0}><span class="object">+{v().object.toFixed(0)} m</span></Show>
                <Show when={v().class}><span>{v().class}</span></Show>
                <span class="extra">±{v().sigma.toFixed(2)} m, {v().survey}</span>
              </Show>
              <Show when={sector.probe()}>{(q) => <span>{minus(q().signal)} dBm, SNR {minus(q().snr)} dB</span>}</Show>
              <span class="extra">{v().unit}</span>
              <span class="position">{v().lat.toFixed(5)}, {v().lon.toFixed(5)}</span>
            </span>
          )}
        </Show>
        <span class="bytes extra" title="Received from the server, and read from the store of this browser">{megabytes(bytes()[0])} received{bytes()[1] ? `, ${megabytes(bytes()[1])} from this browser` : ''}</span>
        <button type="button" class="about" onClick={() => about.showModal()}>About{state() && ` clearhop ${state()!.program}`}</button>
      </footer>

      <dialog ref={about} class="panel" aria-labelledby="about" onClick={(e) => e.target === about && about.close()}>
        <div>
          <h2 id="about">Clearhop {state()?.program}</h2>
          <p>An RF planner for Poland that uses the elevation data of GUGiK. It calculates links and coverage from 30 MHz to 100 GHz.</p>
          <p>Designed by <b>Marek Wajdzik SP9UP</b></p>
          <h3>Data</h3>
          <ul>
            <li>Terrain, surface, land cover (BDOT10k) and boundaries (PRG): GUGiK</li>
            <li>Terrain outside the border: Copernicus GLO-30, © DLR e.V. 2010-2014 and © Airbus Defence and Space GmbH 2014-2018, provided under COPERNICUS by the European Union and ESA</li>
            <li>Climate: ITU-R P.453, P.837 and P.2001</li>
          </ul>
          <p class="hint"><a href="https://github.com/consi/clearhop" target="_blank" rel="noreferrer">github.com/consi/clearhop</a>, MIT license. Font: Overpass, <a href="/overpass-license.txt" target="_blank">SIL Open Font License</a></p>
          <button type="button" class="primary" onClick={() => about.close()}>Close</button>
        </div>
      </dialog>

      <div class="notices">
      <div class="messages" aria-live="polite">
        <Show when={problem()}><p class="bad">{problem()}</p></Show>
        <Show when={online() === false}><p>No connection to the server. Trying again.</p></Show>
        <Show when={state()?.tiles === 0}><p>There is no terrain data yet. Get an area with <code>clearhop doctor fetch county:1404</code>. The map shows it immediately.</p></Show>
        <Show when={waiting()}>{(s) => <p>Preparing the overview: {s().ready} of {s().tiles}</p>}</Show>
      </div>
      <div class="tasks" role="status">
        <For each={tasks}>
          {(t) => (
            <div class="task">
              <span>{t.name}</span>
              <progress value={Math.max(0, t.done)} max="1" />
              <em>{t.done < 0 ? 'waits for other calculations' : `${Math.round(t.done * 100)} %${left(t) && `, ${left(t)}`}`}</em>
              <Show when={t.cancel}><button type="button" class="icon" aria-label={`Stop: ${t.name}`} onClick={() => t.cancel!()}><svg viewBox="0 0 16 16"><path d="m4 4 8 8m0-8-8 8" /></svg></button></Show>
            </div>
          )}
        </For>
      </div>
      </div>
    </div>
  );
}

function Swatch(p: { theme: (typeof themes)[number] }) {
  const t = p.theme, mid = t.ramp[Math.floor(t.ramp.length / 2)][1];
  return (
    <svg class="swatch" viewBox="0 0 48 30" preserveAspectRatio="xMidYMid slice" aria-hidden="true">
      <rect width="48" height="30" fill={t.ramp[1][1]} />
      <path d="M0 30V17C10 9 18 20 28 12S42 8 48 5v25z" fill={mid} />
      <path d="M0 30v-7c9-5 15 2 23-3s10 1 13 10z" fill={t.trees[1]} />
      <path d="M31 30c1-7 8-9 17-9" fill="none" stroke={t.cover[6][0]} stroke-width="4" />
      <path d="M30 4h5v5h-5zM38 6h4v6h-4z" fill={t.building} />
    </svg>
  );
}

