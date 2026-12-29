import type { Camera } from './camera.ts';

export type ClimateId = 'rain' | 'k' | 'fading';

/** Climate values on a grid of the server, see web/climate.go. */
export interface Climate { west: number; north: number; step: number; width: number; fields: { id: ClimateId; unit: string; values: number[] }[] }

/** ClimateView is one value, ready to draw. */
export interface ClimateView { image: HTMLCanvasElement; west: number; north: number; step: number; low: number; high: number; unit: string; css: string }

export const climates: { id: ClimateId; name: string; text: string }[] = [
  { id: 'rain', name: 'Rain', text: 'Rain rate that is exceeded for 0.01 % of the year. More rain makes more outage above 10 GHz.' },
  { id: 'k', name: 'Curve', text: 'Median k-factor: the radius of the Earth for radio waves, divided by the real one. A larger value gives more clearance.' },
  { id: 'fading', name: 'Fading', text: 'Refractivity gradient that is exceeded for 1 % of the year. A larger value gives more multipath fading.' },
];

// From low to high, with an even change of lightness.
const ramps = { light: ['#f3ecd2', '#a9d3b5', '#4fa3a8', '#2f6c97', '#33356f'], dark: ['#33356f', '#2f6c97', '#4fa3a8', '#a9d3b5', '#f3ecd2'] };

/** prepareClimate paints one pixel for each grid value. The browser makes the smooth change between them. */
export function prepareClimate(c: Climate, id: ClimateId, dark: boolean): ClimateView | undefined {
  const f = c.fields.find((x) => x.id === id);
  if (!f) return;
  const low = Math.min(...f.values), high = Math.max(...f.values), ramp = dark ? ramps.dark : ramps.light;
  const parts = ramp.map((q) => [1, 3, 5].map((i) => parseInt(q.slice(i, i + 2), 16)));
  const image = document.createElement('canvas');
  image.width = c.width;
  image.height = f.values.length / c.width;
  const g = image.getContext('2d')!, d = g.createImageData(image.width, image.height);
  f.values.forEach((v, i) => {
    const t = (high > low ? (v - low) / (high - low) : 0) * (parts.length - 1), k = Math.min(parts.length - 2, Math.floor(t));
    for (let j = 0; j < 3; j++) d.data[4 * i + j] = parts[k][j] + (parts[k + 1][j] - parts[k][j]) * (t - k);
    d.data[4 * i + 3] = 255;
  });
  g.putImageData(d, 0, 0);
  return { image, west: c.west, north: c.north, step: c.step, low, high, unit: f.unit, css: `linear-gradient(90deg, ${ramp.join(', ')})` };
}

export function drawClimate(g: CanvasRenderingContext2D, cam: Camera, ratio: number, v: ClimateView) {
  // The value is in the middle of a pixel of the image.
  const [x, y] = cam.toScreen(v.west - v.step / 2, v.north + v.step / 2), k = (v.step / cam.scale) * ratio;
  g.globalAlpha = 0.6;
  g.imageSmoothingEnabled = true;
  g.imageSmoothingQuality = 'high';
  g.drawImage(v.image, x * ratio, y * ratio, v.image.width * k, v.image.height * k);
  g.globalAlpha = 1;
}

/** valueAt mixes the four values around a place. */
export function valueAt(c: Climate, id: ClimateId, e: number, n: number): number | undefined {
  const f = c.fields.find((q) => q.id === id), w = c.width;
  if (!f) return;
  const h = f.values.length / w, x = (e - c.west) / c.step, y = (c.north - n) / c.step, i = Math.floor(x), j = Math.floor(y);
  if (i < 0 || j < 0 || i >= w - 1 || j >= h - 1) return;
  const p = x - i, q = y - j, at = (a: number, b: number) => f.values[(j + b) * w + i + a];
  return (at(0, 0) * (1 - p) + at(1, 0) * p) * (1 - q) + (at(0, 1) * (1 - p) + at(1, 1) * p) * q;
}
