import { createSignal, For, type JSX } from 'solid-js';
import type { MapView } from '../map/map.ts';
import { begin } from './tasks.ts';

export function Field(p: { label: string; unit: string; value: number; min: number; max: number; step?: number; /** the label is only for screen readers */ bare?: boolean; onChange(v: number): void }) {
  const [wrong, setWrong] = createSignal(false);
  return (
    <label class="field">
      <span classList={{ unseen: p.bare }}>{p.label}</span>
      <span class="number" classList={{ wrong: wrong() }}>
        <input
          type="number" inputmode="decimal" min={p.min} max={p.max} step={p.step ?? 'any'} value={p.value}
          aria-invalid={wrong()} title={`From ${p.min} to ${p.max} ${p.unit}`}
          onInput={(e) => {
            const v = e.currentTarget.valueAsNumber, bad = !(v >= p.min && v <= p.max);
            setWrong(bad);
            if (!bad) p.onChange(v);
          }}
          onBlur={(e) => {
            e.currentTarget.value = String(p.value);
            setWrong(false);
          }}
        />
        <i>{p.unit}</i>
      </span>
    </label>
  );
}

export function Choice<T extends string>(p: { label: string; value: T; options: [T, string][]; onChange(v: T): void }) {
  return (
    <div class="field">
      <span id={`c-${p.label}`}>{p.label}</span>
      <div class="choice" role="radiogroup" aria-labelledby={`c-${p.label}`}>
        <For each={p.options}>{([v, name]) => <button type="button" role="radio" aria-checked={p.value === v} onClick={() => p.onChange(v)}>{name}</button>}</For>
      </div>
    </div>
  );
}

export function Row(p: { name: string; children: JSX.Element }) {
  return <div class="row"><dt>{p.name}</dt><dd>{p.children}</dd></div>;
}

/** Export has buttons for the files. The work goes on in the background, see tasks.ts. */
export function Export(p: { formats: [string, string][]; onExport(format: string): Promise<void>; children?: JSX.Element }) {
  const [problem, setProblem] = createSignal('');
  const [working, setWorking] = createSignal(0);
  return (
    <details class="export">
      <summary>Export</summary>
      {p.children}
      <div class="presets">
        <For each={p.formats}>
          {([format, name]) => (
            <button type="button" onClick={async () => {
              setProblem('');
              setWorking((n) => n + 1);
              try {
                await p.onExport(format);
              } catch (e) {
                const t = (e as Error).message;
                if (t !== 'canceled') setProblem(`${t.charAt(0).toUpperCase()}${t.slice(1)}.`);
              }
              setWorking((n) => n - 1);
            }}>{name}</button>
          )}
        </For>
      </div>
      <p class="hint" role="status">{problem() || (working() ? 'The server calculates the file in the background. The download starts when it is ready.' : '')}</p>
    </details>
  );
}

function save(url: string, name: string) {
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
}

/** download gets a file from the server, or the picture of the map from this page. */
export async function download(map: MapView, name: string, query: { format: string }) {
  if (query.format === 'map') {
    const b = await map.picture();
    if (!b) throw new Error('The browser cannot make the picture');
    const url = URL.createObjectURL(b);
    save(url, 'map.png');
    setTimeout(() => URL.revokeObjectURL(url), 10000);
    return;
  }
  let call = 0;
  const task = begin(name, () => map.tell('cancel', call));
  try {
    const f = await map.call<{ url: string; name: string }>('export', query, { started: (id) => (call = id), progress: task.progress });
    save(f.url, f.name);
  } finally {
    task.end();
  }
}
