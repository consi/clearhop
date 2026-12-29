import type { Point } from '../map/overlay.ts';

export type Noise = 'quiet' | 'rural' | 'residential' | 'city';
/** Man-made noise at the receivers. It is important only below 1 GHz. */
export const noises: [Noise, string][] = [['quiet', 'Quiet'], ['rural', 'Rural'], ['residential', 'Homes'], ['city', 'City']];

/** One end of the link. */
export interface Station { height: number; gain: number; power: number; loss: number }

/** The settings of the calculator. The server has the same names in web/calculate.go. */
export interface Radio {
  a: Station;
  b: Station;
  ghz: number;
  mhz: number;
  snr: number;
  polarization: 'v' | 'h';
  noise: Noise;
  model: 'budget' | 'p1812' | 'p2001';
  time: number;
}

export const usual: Radio = {
  a: { height: 20, gain: 23, power: 20, loss: 1 }, b: { height: 15, gain: 23, power: 20, loss: 1 }, ghz: 5.8, mhz: 40, snr: 20, polarization: 'v', noise: 'rural', model: 'budget', time: 50,
};

/** Examples. They set both sites, but not the heights. */
export const presets: { name: string; radio: Partial<Radio>; site: Partial<Station> }[] = [
  { name: '2 m', radio: { ghz: 0.145, mhz: 0.0125, snr: 10 }, site: { power: 37, gain: 3 } },
  { name: '70 cm', radio: { ghz: 0.435, mhz: 0.0125, snr: 10 }, site: { power: 37, gain: 5 } },
  { name: 'LoRa', radio: { ghz: 0.868, mhz: 0.125, snr: -10 }, site: { power: 14, gain: 3 } },
  { name: '23 cm', radio: { ghz: 1.296, mhz: 0.0125, snr: 10 }, site: { power: 40, gain: 15 } },
  { name: '2.4 GHz', radio: { ghz: 2.4, mhz: 20, snr: 20 }, site: { power: 8, gain: 12 } },
  { name: '5.8 GHz', radio: { ghz: 5.8, mhz: 40, snr: 20 }, site: { power: 20, gain: 23 } },
  { name: '18 GHz', radio: { ghz: 18, mhz: 56, snr: 27 }, site: { power: 18, gain: 38 } },
  { name: '60 GHz', radio: { ghz: 60, mhz: 2160, snr: 8 }, site: { power: 10, gain: 40 } },
];

// Typical signal-to-noise ratios for a bit error rate of 1e-6 with error correction.
export const modulations: [string, number][] = [['QPSK', 8], ['16-QAM', 14], ['64-QAM', 20], ['256-QAM', 27], ['1024-QAM', 33], ['4096-QAM', 39]];

export interface Profile { at: number[]; terrain: number[]; object: number[]; kind: string }

export interface Result {
  distance: number;
  azimuth: [number, number];
  tilt: [number, number];
  height: [number, number];
  /** dBm at site B */
  received: number;
  /** dBm at site A, from B */
  up: number;
  threshold: number;
  margin: number;
  clearance: number;
  worst: number;
  unknown: number;
  sigma: number;
  freeSpace: number;
  diffraction: number;
  foliage: number;
  gas: number;
  modelLoss: number;
  trees: number;
  rain: number;
  fade: number;
  availability: number;
  radius: number;
  profile: Profile;
}

export type Verdict = 'good' | 'weak' | 'bad';

export function verdict(r: Result): Verdict {
  if (r.margin < 0) return 'bad';
  return r.margin < 10 || r.clearance < 0.6 ? 'weak' : 'good';
}

export function query(a: Point, b: Point, r: Radio) {
  const one = (p: Point): Point => [Math.round(p[0] * 10) / 10, Math.round(p[1] * 10) / 10];
  return { ...r, a: { ...r.a, at: one(a) }, b: { ...r.b, at: one(b) } };
}

/** outage writes the unavailable time of a year in words. */
export function outage(availability: number): string {
  const minutes = ((100 - availability) / 100) * 365.25 * 24 * 60;
  if (minutes < 1) return 'less than 1 min a year';
  if (minutes < 120) return `${Math.round(minutes)} min a year`;
  if (minutes < 48 * 60) return `${Math.round(minutes / 60)} h a year`;
  return `${Math.round(minutes / 1440)} days a year`;
}
