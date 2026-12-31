import { createSignal, For, Index, Show } from 'solid-js';
import { colorOf, gradient, MOST_STOPS, palettes, rescale, scales, spread, valid, type Mode, type Scale, type Stop } from '../map/palette.ts';
import { Choice, Field } from './Fields.tsx';

/** A palette that the user made. */
export interface Own { name: string; mode: Scale; stops: Stop[] }

interface Props {
  mode: Mode;
  /** the colours of a smooth scale */
  stops: Stop[];
  own: Own[];
  onMode(v: Mode): void;
  onStops(v: Stop[]): void;
  onOwn(v: Own[]): void;
}

const same = (a: Stop[], b: Stop[]) => a.length === b.length && a.every((s, i) => s.at === b[i].at && s.color.toLowerCase() === b[i].color.toLowerCase());

/** Legend shows a smooth scale with its limits. */
export function Legend(p: { mode: Scale; stops: Stop[] }) {
  const low = () => p.stops[0].at, high = () => p.stops[p.stops.length - 1].at, text = (v: number) => String(Math.round(v * 10) / 10).replace('-', '\u2212');
  return (
    <div class="scale-legend" role="img" aria-label={`${scales[p.mode].name}, ${low()} to ${high()} ${scales[p.mode].unit}`}>
      <i style={{ background: gradient(p.stops) }} />
      <p><span>{text(low())}</span><b>{scales[p.mode].name}, {scales[p.mode].unit}</b><span>{text(high())}</span></p>
    </div>
  );
}

/** Palette selects the scale of the coverage map and its colours. */
export function Palette(p: Props) {
  const [name, setName] = createSignal('');
  const mode = () => p.mode as Scale, info = () => scales[mode()];
  const low = () => p.stops[0].at, high = () => p.stops[p.stops.length - 1].at;
  const put = (v: Stop[]) => valid(v) && p.onStops(v);
  const own = () => p.own.filter((o) => o.mode === p.mode);
  const chosen = () => own().find((o) => same(o.stops, p.stops))?.name ?? palettes.find((x) => same(spread(x.colors, low(), high()), p.stops))?.name;
  const mine = () => own().find((o) => o.name === chosen());
  function choose(v: string) {
    const o = own().find((x) => x.name === v), usual = palettes.find((x) => x.name === v);
    if (o) put(o.stops.map((s) => ({ ...s })));
    else if (usual) put(spread(usual.colors, low(), high()));
  }
  function add() {
    let k = 1; // the largest distance gets the new colour
    p.stops.forEach((s, i) => {
      if (i && s.at - p.stops[i - 1].at > p.stops[k].at - p.stops[k - 1].at) k = i;
    });
    const at = Math.round(((p.stops[k - 1].at + p.stops[k].at) / 2) * 10) / 10;
    put([...p.stops.slice(0, k), { at, color: colorOf(p.stops, at) }, ...p.stops.slice(k)]);
  }
  function save() {
    const n = name().trim();
    if (!n || palettes.some((x) => x.name === n)) return;
    p.onOwn([...p.own.filter((o) => o.name !== n || o.mode !== p.mode), { name: n, mode: mode(), stops: p.stops.map((s) => ({ ...s })) }]);
    setName('');
  }
  return (
    <>
      <Choice label="Colours show" value={p.mode} options={[['margin', 'Margin'], ['signal', 'Signal'], ['snr', 'SNR'], ['classes', 'Classes']]} onChange={p.onMode} />
      <Show when={p.mode !== 'classes'}>
        <div class="field">
          <label for="palette">Palette</label>
          <div class="antenna">
            <select id="palette" onChange={(e) => choose(e.currentTarget.value)}>
              <Show when={!chosen()}><option value="" selected>Changed colours</option></Show>
              <For each={[...palettes, ...own()]}>{(x) => <option value={x.name} selected={x.name === chosen()}>{x.name}</option>}</For>
            </select>
            <Show when={mine()}>{(o) => <button type="button" onClick={() => p.onOwn(p.own.filter((x) => x !== o()))}>Delete</button>}</Show>
          </div>
        </div>
        <div class="pair">
          <Field label="Lowest" unit={info().unit} min={info().min} max={high() - 1} step={1} value={low()} onChange={(v) => put(rescale(p.stops, v, high()))} />
          <Field label="Highest" unit={info().unit} min={low() + 1} max={info().max} step={1} value={high()} onChange={(v) => put(rescale(p.stops, low(), v))} />
        </div>
        <details class="stops">
          <summary>Edit the colours</summary>
          <ul>
            <Index each={p.stops}>
              {(s, i) => {
                const change = (v: Partial<Stop>) => put(p.stops.map((x, k) => (k === i ? { ...x, ...v } : x)));
                return (
                  <li>
                    <input type="color" value={s().color} aria-label={`Colour ${i + 1}`} onInput={(e) => change({ color: e.currentTarget.value })} />
                    <Field bare label={`Value of colour ${i + 1}`} unit={info().unit} min={i ? p.stops[i - 1].at : info().min} max={p.stops[i + 1]?.at ?? info().max} step={1} value={s().at} onChange={(at) => change({ at })} />
                    <button type="button" class="icon" aria-label={`Remove colour ${i + 1}`} disabled={p.stops.length < 3} onClick={() => put(p.stops.filter((_, k) => k !== i))}><svg viewBox="0 0 16 16"><path d="m5 5 6 6m0-6-6 6" /></svg></button>
                  </li>
                );
              }}
            </Index>
          </ul>
          <div class="presets"><button type="button" disabled={p.stops.length >= MOST_STOPS} onClick={add}>Add a colour</button></div>
          <div class="antenna">
            <input type="text" value={name()} placeholder="Name of the palette" aria-label="Name of the palette" maxLength={40} onInput={(e) => setName(e.currentTarget.value)} onKeyDown={(e) => {
              if (e.key !== 'Enter') return;
              e.preventDefault();
              save();
            }} />
            <button type="button" disabled={!name().trim() || palettes.some((x) => x.name === name().trim())} onClick={save}>Save</button>
          </div>
          <p class="hint">Two colours with the same value make a sharp edge. Palettes stay in this browser.</p>
        </details>
      </Show>
    </>
  );
}
