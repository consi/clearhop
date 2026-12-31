export const TERRAIN = 1, OBJECTS = 2, COVER = 4, QUALITY = 8, BORDERS = 128;
export const MAX_LEVEL = 10;
/** The coarsest level with outlines of buildings and crowns of trees. In coarser levels a cell is larger than most houses. */
export const SHAPE_LEVEL = 2;

export interface Key { level: number; x: number; y: number }
export interface Item extends Key { planes: number }

export const keyText = (k: Key) => `${k.level}/${k.x}/${k.y}`;

/** A decoded tile from a decoder worker. A plane that is null has no data at this place. */
export interface Decoded extends Key {
  planes: number;
  partial: boolean;
  failed: boolean;
  /** height above base, slope to the east, slope to the south, 1 = data; half floats, 258 x 258 */
  terrain?: Uint16Array | null;
  base: number;
  low: number;
  high: number;
  /** height, slope to the east, slope to the south; half floats */
  objects?: Uint16Array | null;
  objectSize: number;
  cover?: Uint8Array | null;
  coverSize: number;
  quality?: Uint8Array | null;
  qualitySize: number;
}

export interface ServerState {
  event: 'state';
  /** version of the program */
  program: string;
  /** version of the data */
  version: string;
  tiles: number;
  ready: number;
  climate: boolean;
  bounds?: [number, number, number, number];
}

export type ToNet =
  | { type: 'start'; url: string; ports: MessagePort[] }
  | { type: 'want' | 'cancel'; items: Item[] }
  | { type: 'call'; text: string };
export type FromNet =
  | { type: 'online' | 'offline' }
  | { type: 'text'; text: string }
  | { type: 'borders'; data: Uint8Array }
  | { type: 'cover'; patch: Patch }
  | { type: 'bytes'; received: number; cached: number };

/** The step of the excess loss in a coverage map, dB. The value 1 is -40 dB, and 0 is no value. */
export const EXCESS_UNIT = 0.02;

/** Some rows of a coverage map: for each place the loss and the elevation, see web/cover.go. */
export interface Patch {
  id: number;
  /** 0 to 2: the complete circle, 3: more places in a part of it */
  pass: number;
  west: number;
  north: number;
  step: number;
  /** receiver threshold for 1 MHz and a signal-to-noise ratio of 0 dB, dBm */
  noise: number;
  /** free space loss at 1 km in dB, and gas loss in dB/km */
  free: number;
  gas: number;
  width: number;
  height: number;
  first: number;
  rows: number;
  /** for each place the excess loss and the elevation, see coverage.ts */
  data: Uint16Array;
}
