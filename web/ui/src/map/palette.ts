/** A scale of the coverage map. web/paint.go has the same rules for files. */
export type Mode = 'classes' | 'margin' | 'signal' | 'snr';
export type Scale = Exclude<Mode, 'classes'>;
/** Stop is one colour of a smooth scale. The colours between two stops are a mix. */
export interface Stop { at: number; color: string }
/** Paint is a scale, ready to draw: 256 colours. The number 0 is no colour, and the number 1 is the value `low`. */
export interface Paint { mode: Mode; low: number; /** colours for 1 dB */ steps: number; ramp: Uint8Array }

/** The classes of the margin. web/export.go has the same colours. */
export const classes: { from: number; name: string; color: string }[] = [
  { from: 20, name: '20 dB or more', color: '#5b2a86' },
  { from: 10, name: '10 to 20 dB', color: '#d0417e' },
  { from: 0, name: '0 to 10 dB', color: '#f7a541' },
];

export const scales: Record<Scale, { name: string; unit: string; min: number; max: number; low: number; high: number }> = {
  margin: { name: 'Margin', unit: 'dB', min: -100, max: 150, low: 0, high: 40 },
  signal: { name: 'Signal', unit: 'dBm', min: -200, max: 50, low: -120, high: -50 },
  snr: { name: 'Signal to noise', unit: 'dB', min: -100, max: 150, low: 0, high: 40 },
};

/** The usual palettes, from low to high. */
export const palettes: { name: string; colors: string[] }[] = [
  { name: 'Viridis', colors: ['#440154', '#3b528b', '#21918c', '#5ec962', '#fde725'] },
  { name: 'Heat', colors: ['#2b0a3d', '#8a1c7c', '#e0475b', '#f98e52', '#fbe8a6'] },
  { name: 'Rainbow', colors: ['#2b4bd8', '#17b5c9', '#3ecf4a', '#f5e12c', '#f0512a', '#b3001b'] },
];
export const MOST_STOPS = 20;
const STEPS = 254;

const rgb = (c: string) => [1, 3, 5].map((i) => parseInt(c.slice(i, i + 2), 16));

/** spread puts colours at equal distances between two values. */
export const spread = (colors: string[], low: number, high: number): Stop[] => colors.map((color, i) => ({ at: Math.round((low + ((high - low) * i) / (colors.length - 1)) * 10) / 10, color }));

/** rescale moves the stops to new limits. */
export function rescale(stops: Stop[], low: number, high: number): Stop[] {
  const a = stops[0].at, b = stops[stops.length - 1].at;
  return stops.map((s) => ({ ...s, at: Math.round((low + ((s.at - a) / (b - a)) * (high - low)) * 10) / 10 }));
}

/** valid reports whether stops from the store of the browser or from the form make a scale. */
export function valid(stops: unknown): stops is Stop[] {
  return Array.isArray(stops) && stops.length >= 2 && stops.length <= MOST_STOPS && stops.every((s, i) => Number.isFinite(s?.at) && /^#[0-9a-f]{6}$/i.test(s.color) && (!i || s.at >= stops[i - 1].at)) && stops[stops.length - 1].at > stops[0].at;
}

function colorAt(stops: Stop[], v: number): number[] {
  let k = 1;
  while (k < stops.length - 1 && v >= stops[k].at) k++;
  const a = stops[k - 1], b = stops[k], t = b.at > a.at ? Math.max(0, Math.min(1, (v - a.at) / (b.at - a.at))) : 1;
  const x = rgb(a.color), y = rgb(b.color);
  return x.map((c, i) => Math.round(c + (y[i] - c) * t));
}

/** colorOf returns the colour of a value as text. */
export const colorOf = (stops: Stop[], v: number) => `#${colorAt(stops, v).map((c) => c.toString(16).padStart(2, '0')).join('')}`;

/** paintOf prepares a scale. The classes are a scale from 0 dB with 4 colours for 1 dB. */
export function paintOf(mode: Mode, stops: Stop[]): Paint {
  const ramp = new Uint8Array(1024);
  if (mode === 'classes') {
    for (let i = 1; i < 256; i++) ramp.set([...rgb(classes.find((c) => (i - 1) / 4 >= c.from)!.color), 255], 4 * i);
    return { mode, low: 0, steps: 4, ramp };
  }
  const low = stops[0].at, high = stops[stops.length - 1].at;
  for (let i = 1; i < 256; i++) ramp.set([...colorAt(stops, low + ((i - 0.5) / STEPS) * (high - low)), 255], 4 * i);
  return { mode, low, steps: STEPS / (high - low), ramp };
}

/** gradient is a scale as a CSS image. */
export function gradient(stops: Stop[]): string {
  const a = stops[0].at, b = stops[stops.length - 1].at;
  return `linear-gradient(90deg, ${stops.map((s) => `${s.color} ${(((s.at - a) / (b - a)) * 100).toFixed(1)}%`).join(', ')})`;
}
