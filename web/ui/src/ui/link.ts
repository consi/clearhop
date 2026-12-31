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
  trees: Trees;
}

/** What the trees do in the calculation, see Trees in link/loss.go. */
export type Trees = 'model' | 'solid' | 'none';
export const treeModes: [Trees, string][] = [['model', 'Real'], ['solid', 'Solid'], ['none', 'None']];
export const treeHints: Record<Trees, string> = {
  model: 'The wave goes over the trees or through them. The smaller loss counts.', solid: 'Trees stop the wave as the ground does.', none: 'The calculation ignores the trees. Buildings stay.',
};

export const usual: Radio = {
  a: { height: 20, gain: 23, power: 20, loss: 1 }, b: { height: 15, gain: 23, power: 20, loss: 1 }, ghz: 5.8, mhz: 40, snr: 20, polarization: 'v', noise: 'rural', model: 'budget', time: 50, trees: 'model',
};

/** Examples. They set both sites, but not the heights. A sector gets the antenna. */
export const presets: { name: string; radio: { ghz: number; mhz: number; snr: number }; site: { power: number; gain: number }; antenna: string }[] = [
  { name: '2 m', radio: { ghz: 0.145, mhz: 0.0125, snr: 10 }, site: { power: 37, gain: 3 }, antenna: 'Omni 3 dBi' },
  { name: '70 cm', radio: { ghz: 0.435, mhz: 0.0125, snr: 10 }, site: { power: 37, gain: 5 }, antenna: 'Omni 6 dBi' },
  { name: 'LoRa', radio: { ghz: 0.868, mhz: 0.125, snr: -10 }, site: { power: 14, gain: 3 }, antenna: 'Omni 3 dBi' },
  { name: '23 cm', radio: { ghz: 1.296, mhz: 0.0125, snr: 10 }, site: { power: 40, gain: 15 }, antenna: 'Yagi 14 dBi' },
  { name: '2.4 GHz', radio: { ghz: 2.4, mhz: 20, snr: 20 }, site: { power: 8, gain: 12 }, antenna: 'Omni 12 dBi' },
  { name: '5.8 GHz', radio: { ghz: 5.8, mhz: 40, snr: 20 }, site: { power: 20, gain: 23 }, antenna: 'Sector 90°' },
  { name: '18 GHz', radio: { ghz: 18, mhz: 56, snr: 27 }, site: { power: 18, gain: 38 }, antenna: 'Horn 30°' },
  { name: '60 GHz', radio: { ghz: 60, mhz: 2160, snr: 8 }, site: { power: 10, gain: 40 }, antenna: 'Horn 30°' },
];

/** Analog modes. They set the bandwidth too. */
export const modes: { name: string; mhz: number; snr: number }[] = [{ name: 'FM', mhz: 0.0125, snr: 10 }, { name: 'AM', mhz: 0.006, snr: 10 }, { name: 'SSB', mhz: 0.0027, snr: 3 }, { name: 'CW', mhz: 0.0005, snr: 0 }];
/** The analog modes are useful up to this frequency, GHz. */
export const MODES_BELOW = 3;

// Typical signal-to-noise ratios for a bit error rate of 1e-6 with error correction.
export const modulations: [string, number][] = [['QPSK', 8], ['16-QAM', 14], ['64-QAM', 20], ['256-QAM', 27], ['1024-QAM', 33], ['4096-QAM', 39]];

/** channelText describes a channel in a few words: the mode or the modulation, and the bandwidth. */
export function channelText(mhz: number, snr: number): string {
  const name = modes.find((x) => x.mhz === mhz && x.snr === snr)?.name ?? modulations.find((x) => x[1] === snr)?.[0] ?? `${snr} dB`;
  return `${name}, ${mhz < 1 ? `${+(mhz * 1000).toFixed(3)} kHz` : `${mhz} MHz`}`;
}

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
  /** the clearance without the trees */
  bare: number;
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

/** unpack changes the profile from the server, which has differences between whole numbers, to m. */
export function unpack(r: Result): Result {
  const sums = (l: number[], unit: number) => {
    let sum = 0;
    return l.map((v) => (sum += v) / unit);
  };
  const { at, terrain, object, kind } = r.profile;
  return { ...r, profile: { at: sums(at, 1), terrain: sums(terrain, 10), object: sums(object, 10), kind } };
}

export type Verdict = 'good' | 'weak' | 'bad';

export function verdict(r: Result): Verdict {
  if (r.margin < 0) return 'bad';
  return r.margin < 10 ? 'weak' : 'good';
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

/** The largest distance that the range calculation gives, km. It is far behind the horizon. */
const FAR = 500;
/** freeRange returns the distance in km at which a path without obstacles has no margin any more: free is the loss at 1 km in dB, and gas is dB/km. */
export function freeRange(budget: number, free: number, gas: number): number {
  let near = 0, far = FAR;
  for (let i = 0; i < 40; i++) {
    const km = (near + far) / 2;
    if (free + 20 * Math.log10(km) + gas * km < budget) near = km;
    else far = km;
  }
  return near;
}

/** otherBands tells if a list has a frequency that is different from this one. */
export const otherBands = (ghz: number, list: { ghz: number }[]) => list.some((s) => s.ghz !== ghz);
