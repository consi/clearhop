import { createSignal, onCleanup, onMount, type JSX } from 'solid-js';
import { recall, remember } from './store.ts';

interface Saved { x: number; y: number; folded: boolean }

let front = 1;

/** Grip moves a window: drag it, use the arrow keys, or press it two times to put the window back. */
export function Grip(p: { name: string }) {
  return (
    <button type="button" class="grip" data-grip aria-label={`Move ${p.name}`} title="Drag to move. Double-click to put it back.">
      <svg viewBox="0 0 10 16"><path d="M3 4h.01M7 4h.01M3 8h.01M7 8h.01M3 12h.01M7 12h.01" /></svg>
    </button>
  );
}

export function Fold(p: { name: string; folded: boolean; onClick(): void }) {
  return (
    <button type="button" class="icon" aria-expanded={!p.folded} aria-label={`${p.folded ? 'Unfold' : 'Fold'} ${p.name}`} onClick={p.onClick}>
      <svg viewBox="0 0 16 16"><path d={p.folded ? 'm4 6 4 4 4-4' : 'm4 10 4-4 4 4'} /></svg>
    </button>
  );
}

/**
 * Frame is a window over the map. The children get the grip and the fold button for their header. The position is relative to the
 * usual place, so a window at the right edge stays there when the size of the browser changes.
 */
export function Frame(p: { id: string; name: string; class: string; label: string; children(tools: { grip: JSX.Element; fold: JSX.Element; folded: () => boolean }): JSX.Element }) {
  let box!: HTMLElement;
  const saved = recall<Saved>(`window.${p.id}`, { x: 0, y: 0, folded: false });
  const [at, setAt] = createSignal({ x: saved.x, y: saved.y });
  const [moved, setMoved] = createSignal(saved.x !== 0 || saved.y !== 0);
  const [folded, setFolded] = createSignal(saved.folded);
  const [order, setOrder] = createSignal(1);
  const wide = matchMedia('(min-width: 821px)');
  const keep = () => remember(`window.${p.id}`, { ...at(), folded: folded() });

  /** move keeps the header on the screen. */
  function move(x: number, y: number) {
    const r = box.getBoundingClientRect(), { x: x0, y: y0 } = at();
    const room = box.parentElement!.getBoundingClientRect();
    const left = r.left - x0 + x, top = r.top - y0 + y;
    const bar = 30, side = Math.min(70, r.width);
    setAt({
      x: Math.round(x + Math.min(0, room.width - side - left) + Math.max(0, side - r.width - left)),
      y: Math.round(y + Math.min(0, room.height - bar - 46 - top) + Math.max(0, -top)),
    });
  }

  /** leave takes the window from its usual place. That place can depend on other windows, but a moved window must stay where it is. */
  function leave() {
    if (moved()) return;
    const a = box.getBoundingClientRect();
    setMoved(true);
    const b = box.getBoundingClientRect();
    setAt({ x: at().x + a.left - b.left, y: at().y + a.top - b.top });
  }
  function back() {
    setAt({ x: 0, y: 0 });
    setMoved(false);
    keep();
  }

  let start: { x: number; y: number; px: number; py: number } | undefined;
  const isGrip = (e: Event) => wide.matches && e.target instanceof Element && (e.target.closest('[data-grip]') || (e.target.closest('header') && !e.target.closest('button, input, label, ul')));
  let last = 0;
  const down = (e: PointerEvent) => {
    setOrder(++front);
    if (e.button !== 0 || !isGrip(e)) return;
    // The window catches the pointer, so there is no usual double click on the grip.
    if (e.timeStamp - last < 350) {
      back();
      last = 0;
      return;
    }
    last = e.timeStamp;
    start = { ...at(), px: e.clientX, py: e.clientY };
    box.setPointerCapture(e.pointerId);
  };
  const drag = (e: PointerEvent) => {
    if (!start) return;
    if (Math.hypot(e.clientX - start.px, e.clientY - start.py) > 3) last = 0;
    if (!moved()) {
      if (last) return; // only a press until now
      leave();
      start = { ...start, ...at() };
    }
    move(start.x + e.clientX - start.px, start.y + e.clientY - start.py);
  };
  const up = () => {
    if (start) keep();
    start = undefined;
  };
  const key = (e: KeyboardEvent) => {
    if (!(e.target instanceof Element && e.target.closest('[data-grip]'))) return;
    const d = { ArrowLeft: [-20, 0], ArrowRight: [20, 0], ArrowUp: [0, -20], ArrowDown: [0, 20] }[e.key];
    if (e.key === 'Home') back();
    else if (d) {
      leave();
      move(at().x + d[0], at().y + d[1]);
      keep();
    } else return;
    e.preventDefault();
    e.stopPropagation();
  };
  onMount(() => {
    const fit = () => move(at().x, at().y);
    fit();
    addEventListener('resize', fit);
    onCleanup(() => removeEventListener('resize', fit));
  });
  return (
    <section
      ref={box} class={`panel ${p.class}`} classList={{ folded: folded(), moved: moved() }} aria-label={p.label}
      style={{ '--x': `${at().x}px`, '--y': `${at().y}px`, 'z-index': order() }}
      onPointerDown={down} onPointerMove={drag} onPointerUp={up} onPointerCancel={up} onKeyDown={key}
    >
      {p.children({
        grip: <Grip name={p.name} />,
        fold: <Fold name={p.name} folded={folded()} onClick={() => {
          setFolded(!folded());
          keep();
        }} />,
        folded,
      })}
    </section>
  );
}
