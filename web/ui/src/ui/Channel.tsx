import { For, Show } from 'solid-js';
import { Field } from './Fields.tsx';
import { modes, MODES_BELOW, modulations } from './link.ts';

interface Values { mhz: number; snr: number }

/** Channel has the bandwidth and the signal-to-noise ratio, with buttons for the usual modes and modulations. */
export function Channel(p: { ghz: number; mhz: number; snr: number; onChange(v: Partial<Values>): void }) {
  return (
    <>
      <div class="pair">
        <Field label="Bandwidth" unit="MHz" min={0.0001} max={10000} value={p.mhz} onChange={(mhz) => p.onChange({ mhz })} />
        <Field label="Signal to noise" unit="dB" min={-30} max={60} step={1} value={p.snr} onChange={(snr) => p.onChange({ snr })} />
      </div>
      <div class="presets" role="group" aria-label="Mode or modulation">
        <Show when={p.ghz <= MODES_BELOW}>
          <For each={modes}>{(x) => <button type="button" aria-pressed={p.mhz === x.mhz && p.snr === x.snr} title={`${x.mhz * 1000} kHz, ${x.snr} dB`} onClick={() => p.onChange({ mhz: x.mhz, snr: x.snr })}>{x.name}</button>}</For>
        </Show>
        <For each={modulations}>{([name, snr]) => <button type="button" aria-pressed={p.snr === snr} title={`${snr} dB`} onClick={() => p.onChange({ snr })}>{name}</button>}</For>
      </div>
    </>
  );
}
