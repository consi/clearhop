export type Rgb = [number, number, number];

export interface Theme {
  id: string;
  name: string;
  dark: boolean;
  /** colours of the ground: height in m and colour. A local ramp covers only the heights on the screen. */
  ramp: [number, string][];
  local: boolean;
  /** colour and strength for each land cover class: unknown, open, forest, shrub, building, built-up, water, bare */
  cover: [string, number][];
  trees: [string, string]; // low and high
  building: string;
  shadow: string;
  light: string;
  contour: string;
  empty: string; // places without data
  border: string;
  halo: string;
  ink: string;
}

// The relief themes follow the tints of printed topographic maps. The accent of the interface is the magenta that such maps use
// for information printed over the terrain.
export const themes: Theme[] = [
  {
    id: 'survey', name: 'Survey', dark: false, local: false,
    ramp: [[-5, '#cfdccb'], [20, '#dce5d0'], [100, '#e8ead4'], [180, '#f0ead2'], [300, '#ecdcbb'], [600, '#dfc49c'], [1200, '#c9a682'], [2500, '#f3f0ec']],
    cover: [['#000000', 0], ['#eef0dc', 0.25], ['#a9c99b', 0.85], ['#c3d6a8', 0.75], ['#8b7f78', 0.9], ['#e3d8cf', 0.75], ['#8fbfdc', 1], ['#e2d6bd', 0.7]],
    trees: ['#9cc08e', '#4f8a5b'], building: '#6f625c', shadow: '#26313f', light: '#fffdf2', contour: '#a8693a', empty: '#e9edeb', border: '#6b4f77', halo: '#fbfcfa', ink: '#1c2622',
  },
  {
    id: 'relief', name: 'Relief', dark: false, local: false,
    ramp: [[-5, '#e6e9ea'], [150, '#eceeed'], [500, '#f1f1ef'], [2500, '#ffffff']],
    cover: [['#000000', 0], ['#ffffff', 0], ['#ccd5cf', 0.55], ['#d7ddd6', 0.5], ['#7e8a90', 0.9], ['#dcdfe1', 0.7], ['#a9c4d4', 1], ['#e6e4df', 0.6]],
    trees: ['#c6d0c9', '#8fa297'], building: '#57646c', shadow: '#1f2c3a', light: '#ffffff', contour: '#7d8c95', empty: '#dfe4e6', border: '#5a6b78', halo: '#f8fafa', ink: '#1b252c',
  },
  {
    id: 'night', name: 'Night', dark: true, local: false,
    ramp: [[-5, '#142022'], [100, '#1a2726'], [250, '#24312c'], [600, '#36403a'], [1200, '#4d5149'], [2500, '#7d7c72']],
    cover: [['#000000', 0], ['#1d2a28', 0.2], ['#1d3a30', 0.85], ['#26402f', 0.7], ['#93857a', 0.9], ['#302f30', 0.75], ['#123449', 1], ['#34342e', 0.6]],
    trees: ['#1f4034', '#3f7a5c'], building: '#b3a08e', shadow: '#030808', light: '#cfe6da', contour: '#5f8f80', empty: '#0d1415', border: '#8d7fb0', halo: '#0b1112', ink: '#dbe7e1',
  },
  {
    id: 'height', name: 'Height', dark: false, local: true,
    ramp: [[0, '#1f4e79'], [18, '#2f8f9d'], [38, '#7cc18a'], [58, '#e9d978'], [78, '#dd8a4b'], [92, '#a8433f'], [100, '#f4e9e6']],
    cover: [['#000000', 0], ['#ffffff', 0], ['#ffffff', 0], ['#ffffff', 0], ['#3a3a3a', 0.6], ['#ffffff', 0], ['#1b3f66', 0.8], ['#ffffff', 0]],
    trees: ['#6d8f6a', '#2f5a44'], building: '#33302f', shadow: '#10182a', light: '#ffffff', contour: '#23303a', empty: '#e4e8ea', border: '#2c2540', halo: '#ffffff', ink: '#141c22',
  },
  {
    id: 'obstacles', name: 'Obstacles', dark: true, local: false,
    ramp: [[-5, '#23282b'], [200, '#2b3134'], [800, '#3a4042'], [2500, '#5a6062']],
    cover: [['#000000', 0], ['#000000', 0], ['#2c3a35', 0.4], ['#2c3a35', 0.3], ['#ff9f5a', 0.9], ['#3a3532', 0.5], ['#16303f', 1], ['#000000', 0]],
    trees: ['#2d6f64', '#d9f26b'], building: '#ff9457', shadow: '#05090b', light: '#dfe9ea', contour: '#6d7f86', empty: '#15191b', border: '#9aa3b8', halo: '#111618', ink: '#e4eaec',
  },
  {
    id: 'blueprint', name: 'Blueprint', dark: true, local: false,
    ramp: [[-5, '#0f3a6b'], [150, '#144478'], [400, '#1d5288'], [1000, '#33699d'], [2500, '#7fa6c9']],
    cover: [['#000000', 0], ['#000000', 0], ['#0f3f6f', 0.6], ['#12447a', 0.5], ['#e6f1fb', 0.85], ['#2a5f96', 0.5], ['#08264a', 1], ['#000000', 0]],
    trees: ['#1f5a8e', '#4a8abd'], building: '#e6f1fb', shadow: '#04162c', light: '#d3e8fb', contour: '#9cc7ea', empty: '#0a2a50', border: '#ffffff', halo: '#0a2748', ink: '#edf5fc',
  },
];

export const rgb = (c: string): Rgb => [1, 3, 5].map((i) => parseInt(c.slice(i, i + 2), 16) / 255) as Rgb;

export interface Layers {
  relief: boolean;
  objects: boolean;
  cover: boolean;
  contours: boolean;
  borders: boolean;
  names: boolean;
  quality: boolean;
}
