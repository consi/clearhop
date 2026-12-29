import { createEffect, createMemo, onCleanup, onMount, Show } from 'solid-js';
import type { Theme } from '../map/themes.ts';
import { Frame } from './Frame.tsx';
import type { Result } from './link.ts';

interface Props { result: Result; ghz: number; /** the calculation ignores the trees */ bare: boolean; theme: Theme; hover?: number; onHover(t?: number): void }

const PAD = { left: 46, right: 18, top: 16, bottom: 24 };

// The ground has the curve of the Earth, so the direct line is straight.
const bulge = (r: Result, d: number) => (d * (r.distance * 1000 - d)) / (2 * r.radius * 1000);
const ray = (r: Result, d: number) => r.height[0] + ((r.height[1] - r.height[0]) * d) / (r.distance * 1000);
const fresnel = (r: Result, ghz: number, d: number) => Math.sqrt((Math.max(0, d * (r.distance * 1000 - d)) * 299.792458) / (ghz * 1000) / (r.distance * 1000));

/** sample finds the interval of the profile for a part of the path. */
function sample(r: Result, t: number): number {
  const i = r.profile.at.findIndex((v) => v >= t * r.distance * 1000);
  return i < 0 ? r.profile.at.length - 1 : i;
}

function describe(r: Result, ghz: number, bare: boolean, t: number): string {
  const i = sample(r, t), { at, terrain, object, kind } = r.profile;
  const parts = [`${(at[i] / 1000).toFixed(2)} km`];
  if (kind[i] === '-') return `${parts[0]}, no data`;
  const free = ray(r, at[i]) - terrain[i] - (bare && kind[i] === 't' ? 0 : object[i]) - bulge(r, at[i]), zone = fresnel(r, ghz, at[i]);
  const what = { t: 'trees', b: 'building', w: 'water' }[kind[i]];
  parts.push(`ground ${terrain[i].toFixed(0)} m`);
  if (what) parts.push(object[i] ? `${what} ${object[i].toFixed(0)} m` : what);
  parts.push(`${Math.abs(free).toFixed(1)} m ${free < 0 ? 'above' : 'below'} the line`);
  if (zone > 0.05) parts.push(`zone radius ${zone.toFixed(1)} m`);
  return parts.join(', ');
}

/** Profile is the window with the terrain between the sites. */
export function Profile(p: Props) {
  const text = createMemo(() => (p.hover === undefined ? `${p.result.distance.toFixed(2)} km` : describe(p.result, p.ghz, p.bare, p.hover)));
  return (
    <Frame id="profile" name="the profile" class="dock" label="Terrain profile">
      {({ grip, fold, folded }) => <>
        <header>{grip}<h2>Profile</h2><span class="reading">{text()}</span>{fold}</header>
        <Show when={!folded()}><Chart {...p} /></Show>
      </>}
    </Frame>
  );
}

/** Chart draws the terrain, the direct line and the first Fresnel zone. */
function Chart(p: Props) {
  let box!: HTMLDivElement, canvas!: HTMLCanvasElement;
  function draw() {
    const r = p.result, ratio = window.devicePixelRatio || 1;
    const w = box.clientWidth, h = box.clientHeight;
    if (!w || !h) return;
    canvas.width = w * ratio;
    canvas.height = h * ratio;
    const g = canvas.getContext('2d')!;
    g.scale(ratio, ratio);
    const css = getComputedStyle(box), ink = css.getPropertyValue('--ink-2'), rule = css.getPropertyValue('--rule'), accent = css.getPropertyValue('--accent');
    const length = r.distance * 1000, { at, terrain, object, kind } = r.profile;
    let low = Infinity, high = Math.max(...r.height);
    at.forEach((d, i) => {
      if (kind[i] === '-') return;
      const t = terrain[i] + bulge(r, d);
      low = Math.min(low, t);
      high = Math.max(high, t + object[i], ray(r, d) + fresnel(r, p.ghz, d));
    });
    const room = Math.max(8, high - low) * 0.06;
    low -= room;
    high += room;
    const X = (d: number) => PAD.left + (d / length) * (w - PAD.left - PAD.right);
    const Y = (m: number) => h - PAD.bottom - ((m - low) / (high - low)) * (h - PAD.top - PAD.bottom);
    g.font = '11.5px "Overpass Variable", sans-serif';
    g.textBaseline = 'middle';
    const step = nice((high - low) / 4);
    for (let m = Math.ceil(low / step) * step; m < high; m += step) {
      g.strokeStyle = rule;
      g.lineWidth = 1;
      g.beginPath();
      g.moveTo(PAD.left, Math.round(Y(m)) + 0.5);
      g.lineTo(w - PAD.right, Math.round(Y(m)) + 0.5);
      g.stroke();
      g.fillStyle = ink;
      g.textAlign = 'right';
      g.fillText(`${Math.round(m)} m`, PAD.left - 7, Y(m) + 1);
    }
    g.textAlign = 'center';
    const along = nice(length / Math.max(3, w / 130));
    for (let d = 0; d <= length; d += along) {
      if (X(d) < w - 40 || d === 0) g.fillText(along >= 1000 ? `${d / 1000} km` : along >= 100 && length > 2000 ? `${(d / 1000).toFixed(1)} km` : `${d} m`, Math.max(X(d), PAD.left + 8), h - 10);
    }
    g.save();
    g.beginPath();
    g.rect(PAD.left, PAD.top - 8, w - PAD.left - PAD.right, h - PAD.top - PAD.bottom + 8);
    g.clip();
    const zone = (k: number) => {
      g.beginPath();
      for (let i = 0; i <= 120; i++) g.lineTo(X((length * i) / 120), Y(ray(r, (length * i) / 120) + k * fresnel(r, p.ghz, (length * i) / 120)));
      for (let i = 120; i >= 0; i--) g.lineTo(X((length * i) / 120), Y(ray(r, (length * i) / 120) - k * fresnel(r, p.ghz, (length * i) / 120)));
      g.closePath();
    };
    g.fillStyle = accent;
    g.globalAlpha = 0.13;
    zone(1);
    g.fill();
    g.globalAlpha = 1;
    const colors: Record<string, string> = { t: p.theme.trees[1], b: p.theme.building };
    // Each sample is the highest place of its interval, so its bar covers the interval.
    const from = (i: number) => (i ? (X(at[i - 1]) + X(at[i])) / 2 : X(0));
    const bar = (i: number) => (i + 1 < at.length ? from(i + 1) : X(length)) - from(i) + 0.5;
    at.forEach((d, i) => {
      const color = colors[kind[i]];
      if (!color || object[i] <= 0) return;
      const t = terrain[i] + bulge(r, d);
      g.fillStyle = color;
      g.globalAlpha = p.bare && kind[i] === 't' ? 0.25 : 1;
      g.fillRect(from(i), Y(t + object[i]), bar(i), Y(t) - Y(t + object[i]) + 1);
    });
    g.globalAlpha = 1;
    g.beginPath();
    g.moveTo(X(0), h);
    let last = terrain[0];
    at.forEach((d, i) => {
      if (kind[i] !== '-') last = terrain[i];
      g.lineTo(X(d), Y(last + bulge(r, d)));
    });
    g.lineTo(X(length), h);
    g.closePath();
    g.fillStyle = p.theme.dark ? '#3b4a44' : '#b9ae95';
    g.fill();
    g.strokeStyle = p.theme.dark ? '#7d9388' : '#7c6f55';
    g.lineWidth = 1.3;
    g.stroke();
    g.fillStyle = p.theme.dark ? '#3d8ab5' : '#4b93c0';
    at.forEach((d, i) => kind[i] === 'w' && g.fillRect(from(i), Y(terrain[i] + bulge(r, d)) - 1, bar(i), 3));
    g.fillStyle = css.getPropertyValue('--bad');
    g.globalAlpha = 0.3;
    at.forEach((_, i) => kind[i] === '-' && g.fillRect(from(i), PAD.top, bar(i), h));
    g.globalAlpha = 1;
    g.restore();
    g.strokeStyle = accent;
    g.lineWidth = 2;
    g.beginPath();
    g.moveTo(X(0), Y(r.height[0]));
    g.lineTo(X(length), Y(r.height[1]));
    g.stroke();
    for (const [d, i, name] of [[0, 0, 'A'], [length, at.length - 1, 'B']] as const) {
      g.strokeStyle = ink;
      g.lineWidth = 2;
      g.beginPath();
      g.moveTo(X(d), Y(terrain[i]));
      g.lineTo(X(d), Y(r.height[i ? 1 : 0]));
      g.stroke();
      g.fillStyle = accent;
      g.beginPath();
      g.arc(X(d), Y(r.height[i ? 1 : 0]), 4, 0, 7);
      g.fill();
      g.font = '700 12px "Overpass Variable", sans-serif';
      g.fillText(name, X(d) + (i ? -13 : 13), Y(r.height[i ? 1 : 0]) - 10);
    }
    if (p.hover !== undefined) {
      const x = X(at[sample(r, p.hover)]);
      g.strokeStyle = ink;
      g.lineWidth = 1;
      g.setLineDash([3, 3]);
      g.beginPath();
      g.moveTo(x, PAD.top);
      g.lineTo(x, h - PAD.bottom);
      g.stroke();
    }
  }
  onMount(() => {
    const o = new ResizeObserver(draw);
    o.observe(box);
    onCleanup(() => o.disconnect());
  });
  createEffect(draw);
  const move = (e: PointerEvent) => {
    const r = box.getBoundingClientRect(), t = (e.clientX - r.left - PAD.left) / (r.width - PAD.left - PAD.right);
    p.onHover(t >= -0.01 && t <= 1.01 ? Math.min(1, Math.max(0, t)) : undefined);
  };
  return (
    <div class="profile" ref={box} onPointerMove={move} onPointerDown={move} onPointerLeave={() => p.onHover()}>
      <canvas ref={canvas} role="img" aria-label={`Terrain profile, ${p.result.distance.toFixed(2)} km`} />
    </div>
  );
}

function nice(v: number) {
  const k = 10 ** Math.floor(Math.log10(v)), m = v / k;
  return Math.max(1, (m <= 1 ? 1 : m <= 2 ? 2 : m <= 5 ? 5 : 10) * k);
}
