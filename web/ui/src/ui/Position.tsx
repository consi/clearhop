import { createEffect, createSignal, For, on, onCleanup, Show } from 'solid-js';
import type { MapView } from '../map/map.ts';
import type { Point } from '../map/overlay.ts';
import { recall, remember, sentence } from './store.ts';

interface Form { id: string; name: string; text: string }

// All fields show the same format.
const [format, setFormat] = createSignal(recall('position', { format: 'degrees' }).format);
let names: [string, string][] = [['degrees', 'Degrees']];
const [known, setKnown] = createSignal(names);

/** locate reads a position in any format. The server knows the formats, see area/point.go. */
export const locate = (map: MapView, text: string) => map.call<Point>('locate', { text });

/** Position shows a point as text. The user can copy it, select its format, or write or paste a new one in any format. */
export function Position(p: { label: string; map?: MapView; at?: Point; /** the label is only for screen readers */ bare?: boolean; onChange(at: Point): void }) {
  const [forms, setForms] = createSignal<Form[]>([]);
  const [problem, setProblem] = createSignal('');
  const [copied, setCopied] = createSignal(false);
  let input!: HTMLInputElement, timer = 0, turn = 0, edited = false;
  const text = () => forms().find((f) => f.id === format())?.text ?? '';
  onCleanup(() => clearTimeout(timer));

  createEffect(on(() => (p.at ? p.at.join() : ''), (at) => {
    clearTimeout(timer);
    const mine = ++turn;
    if (!at) {
      setForms([]);
      return;
    }
    // A movement on the map changes the point many times in a second.
    timer = window.setTimeout(async () => {
      try {
        const l = await p.map!.call<Form[]>('forms', { at: at.split(',').map(Number) });
        if (mine !== turn) return;
        setForms(l);
        setProblem('');
        if (known().length !== l.length) setKnown((names = l.map((f) => [f.id, f.name])));
      } catch {
        if (mine === turn) setForms([]);
      }
    }, 60);
  }));
  createEffect(on(text, (t) => {
    if (!edited) input.value = t;
  }));

  async function commit() {
    const t = input.value.trim();
    if (!edited || !p.map) return;
    if (!t || t === text()) {
      edited = false;
      input.value = text();
      setProblem('');
      return;
    }
    try {
      const at = await locate(p.map, t);
      if (input.value.trim() !== t) return; // the user goes on
      edited = false;
      setProblem('');
      input.value = text();
      p.onChange(at);
    } catch (e) {
      setProblem(sentence((e as Error).message));
    }
  }
  async function copy() {
    try {
      await navigator.clipboard.writeText(text());
    } catch { // without HTTPS, the browser has no clipboard for pages
      input.select();
      document.execCommand('copy');
    }
    setCopied(true);
    setTimeout(() => setCopied(false), 1200);
  }
  return (
    <div class="field position-field">
      <span classList={{ unseen: p.bare }}>{p.label}</span>
      <div class="number" classList={{ wrong: !!problem() }}>
        <input
          ref={input} type="text" aria-label={p.label} aria-invalid={!!problem()} autocomplete="off" spellcheck={false}
          placeholder="Write or paste a position" title={text() || "Degrees, EPSG:2180, PL-2000, UTM, a locator, or an address from Google Maps or OpenStreetMap"}
          onInput={() => {
            edited = true;
            setProblem('');
          }}
          onFocus={(e) => e.currentTarget.select()}
          onPaste={() => setTimeout(commit)}
          onBlur={commit}
          onKeyDown={(e) => {
            if (e.key === 'Enter') commit();
            else if (e.key === 'Escape' && edited) {
              edited = false;
              input.value = text();
              setProblem('');
            } else return;
            e.preventDefault();
            e.stopPropagation();
          }}
        />
        <Show when={text()}>
          <button type="button" class="icon" aria-label={`Copy ${p.label}`} title={copied() ? 'Copied' : 'Copy'} onClick={copy}>
            <svg viewBox="0 0 16 16"><path d={copied() ? 'm3.500 8.500 3 3 6-7' : 'M6 5.500h7.500V14H6zM10 5.500V2.500H2.500v8.500H6'} /></svg>
          </button>
        </Show>
        <select aria-label="Format of positions" title="Format" value={format()} onChange={(e) => {
          setFormat(e.currentTarget.value);
          remember('position', { format: format() });
        }}>
          <For each={known()}>{([id, name]) => <option value={id} selected={id === format()}>{name}</option>}</For>
        </select>
      </div>
      <Show when={problem()}><p class="bad" role="alert">{problem()}</p></Show>
    </div>
  );
}
