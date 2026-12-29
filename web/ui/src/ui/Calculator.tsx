import { batch, For, Show } from 'solid-js';
import type { SetStoreFunction } from 'solid-js/store';
import { Choice, Export, Field, Row } from './Fields.tsx';
import type { MapView } from '../map/map.ts';
import type { Point } from '../map/overlay.ts';
import { Channel } from './Channel.tsx';
import { Frame } from './Frame.tsx';
import { Position } from './Position.tsx';
import { channelText, noises, outage, presets, treeHints, treeModes, verdict, type Radio, type Result, type Station } from './link.ts';

interface Props {
  radio: Radio;
  setRadio: SetStoreFunction<Radio>;
  step: 'a' | 'b' | 'done';
  result?: Result;
  error?: string;
  busy: boolean;
  map?: MapView;
  a?: Point;
  /** nothing while it follows the pointer */
  b?: Point;
  onPlace(end: 'a' | 'b', at: Point): void;
  onAgain(): void;
  onSwap(): void;
  onClose(): void;
  onExport(format: string): Promise<void>;
}

const sites: [keyof Station, string, string, number, number, number][] = [
  ['height', 'Height', 'm', 0, 500, 1], ['gain', 'Antenna gain', 'dBi', -20, 80, 0.5], ['power', 'Power', 'dBm', -50, 80, 1], ['loss', 'Cable loss', 'dB', 0, 100, 0.1],
];

const words = { good: 'Link works', weak: 'Weak link', bad: 'No link' };

const db = (v: number) => v.toFixed(1).replace('-', '\u2212');

export function Calculator(p: Props) {
  const r = () => p.radio;
  return (
    <Frame id="link" name="the calculator" class="calculator" label="Link calculator">
      {({ grip, fold, folded }) => <>
      <header>
        {grip}
        <h2>Link<Show when={folded() && p.result}>{(v) => <span class="short" data-state={verdict(v())}>{v().margin > 0 ? '+' : ''}{db(v().margin)} dB</span>}</Show></h2>
        <button type="button" class="quiet" onClick={p.onSwap} disabled={p.step !== 'done'} title="Exchange A and B">Swap</button>
        <button type="button" class="quiet" onClick={p.onAgain}>New</button>
        {fold}
        <button type="button" class="icon" onClick={p.onClose} aria-label="Close the calculator"><svg viewBox="0 0 16 16"><path d="m4 4 8 8m0-8-8 8" /></svg></button>
      </header>
      <Show when={!folded()}>
      <Show when={p.step === 'done'} fallback={<p class="prompt"><b>{p.step === 'a' ? 'A' : 'B'}</b>{p.step === 'a' ? 'Select the first site on the map' : 'Select the second site'}</p>}>
        <Show when={!p.error} fallback={<p class="error" role="alert">{p.error}</p>}>
          <Show when={p.result} fallback={<p class="prompt">Calculating</p>}>
            {(v) => (
              <section class="result" classList={{ stale: p.busy }} aria-live="polite">
                <div class="verdict" data-state={verdict(v())}>
                  <strong>{v().margin > 0 ? '+' : ''}{db(v().margin)}<small> dB margin</small></strong>
                  <span>{words[verdict(v())]}</span>
                </div>
                <dl>
                  <Row name="Distance">{v().distance.toFixed(2)} km</Row>
                  <Row name="Received at A">{db(v().up)} dBm <em>needs {db(v().threshold)}</em></Row>
                  <Row name="Received at B">{db(v().received)} dBm <em>needs {db(v().threshold)}</em></Row>
                  <Row name="Fresnel zone">{v().clearance < 0 ? <b class="bad">{v().bare >= 0 ? 'blocked only by trees' : 'line of sight blocked'}</b> : `${Math.round(v().clearance * 100)} % free`}</Row>
                  <Show when={r().trees !== 'none' && v().bare > v().clearance + 0.005}><Row name="Without trees">{v().bare < 0 ? 'line of sight blocked' : `${Math.round(v().bare * 100)} % free`}</Row></Show>
                  <Row name="Trees">{r().trees === 'none' ? 'ignored' : r().trees === 'solid' ? 'solid' : v().foliage > 0 ? <>through them <em>{Math.round(v().trees)} m, {db(v().foliage)} dB</em></> : v().trees > 0 ? 'the wave goes over them' : 'not in the way'}</Row>
                  <Row name="Available">{v().availability.toFixed(v().availability > 99.9 ? 4 : 2)} % <em>{v().margin < 0 ? '' : `out ${outage(v().availability)}`}</em></Row>
                </dl>
                <details>
                  <summary>Losses and directions</summary>
                  <dl>
                    <Row name="Free space">{db(v().freeSpace)} dB</Row>
                    <Show when={r().model === 'budget'} fallback={<Row name="Other loss of the model">{db(v().modelLoss)} dB</Row>}>
                      <Row name="Diffraction">{db(v().diffraction)} dB</Row>
                      <Row name="Gases">{db(v().gas)} dB</Row>
                    </Show>
                    <Show when={v().foliage > 0}><Row name="Trees">{db(v().foliage)} dB</Row></Show>
                    <Row name="A to B">{v().azimuth[0].toFixed(1)}° <em>tilt {v().tilt[0].toFixed(2)}°</em></Row>
                    <Row name="B to A">{v().azimuth[1].toFixed(1)}° <em>tilt {v().tilt[1].toFixed(2)}°</em></Row>
                    <Row name="Terrain error">±{v().sigma.toFixed(2)} m</Row>
                  </dl>
                </details>
                <Export formats={[['kml', 'KML'], ['csv', 'CSV profile'], ['geojson', 'GeoJSON'], ['map', 'Map picture']]} onExport={p.onExport} />
                <Show when={v().unknown > 0.001}><p class="note">{Math.max(1, Math.round(v().unknown * 100))} % of the path has no terrain data, so the result can be too good.</p></Show>
              </section>
            )}
          </Show>
        </Show>
      </Show>
      <form onSubmit={(e) => e.preventDefault()}>
        <div class="presets" role="group" aria-label="Radio examples">
          <For each={presets}>{(x) => <button type="button" aria-pressed={r().ghz === x.radio.ghz} onClick={() => batch(() => {
            p.setRadio(x.radio);
            p.setRadio('a', x.site);
            p.setRadio('b', x.site);
          })}>{x.name}</button>}</For>
        </div>
        <div class="ends">
          <b>A</b><Position bare label="Position of A" map={p.map} at={p.a} onChange={(at) => p.onPlace('a', at)} />
          <b>B</b><Position bare label="Position of B" map={p.map} at={p.b} onChange={(at) => p.onPlace('b', at)} />
        </div>
        <div class="sites">
          <span />
          <b>A</b>
          <b>B</b>
          <For each={sites}>
            {([key, name, unit, min, max, step]) => (
              <>
                <span aria-hidden="true">{name}</span>
                <Field bare label={`${name} at A`} unit={unit} min={min} max={max} step={step} value={r().a[key]} onChange={(v) => p.setRadio('a', key, v)} />
                <Field bare label={`${name} at B`} unit={unit} min={min} max={max} step={step} value={r().b[key]} onChange={(v) => p.setRadio('b', key, v)} />
              </>
            )}
          </For>
        </div>
        <Field label="Frequency" unit="GHz" min={0.03} max={100} value={r().ghz} onChange={(v) => p.setRadio('ghz', v)} />
        <Choice label="Trees in the calculation" value={r().trees} options={treeModes} onChange={(v) => p.setRadio('trees', v)} />
        <p class="hint">{treeHints[r().trees]} The layer on the map changes only the picture.</p>
        <details>
          <summary>Channel and model<em>{channelText(r().mhz, r().snr)}</em></summary>
          <Channel ghz={r().ghz} mhz={r().mhz} snr={r().snr} onChange={(v) => p.setRadio(v)} />
          <Choice label="Polarization" value={r().polarization} options={[['v', 'Vertical'], ['h', 'Horizontal']]} onChange={(v) => p.setRadio('polarization', v)} />
          <Show when={r().ghz < 1}><Choice label="Radio noise" value={r().noise} options={noises} onChange={(v) => p.setRadio('noise', v)} /></Show>
          <Choice label="Model" value={r().model} options={[['budget', 'P.530'], ['p1812', 'P.1812'], ['p2001', 'P.2001']]} onChange={(v) => p.setRadio('model', v)} />
          <Show when={r().model !== 'budget'}>
            <Field label="Loss not higher for" unit="% of time" min={0.01} max={r().model === 'p1812' ? 50 : 100} value={r().time} onChange={(v) => p.setRadio('time', v)} />
          </Show>
        </details>
      </form>
      </Show>
      </>}
    </Frame>
  );
}
