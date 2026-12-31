# Messages between the browser and the server

The WebSocket is at `/ws`. Numbers are little-endian. `uv` is an unsigned varint, `sv` is a zigzag varint.

## Binary messages from the browser

One byte with the type, then items of 6 bytes: planes (u8), level (u8), X (u16), Y (u16).

| Type | Meaning |
|---|---|
| 1 | Send these tiles. The items of the last message come first. |
| 2 | Do not send these tiles, if they still wait. |

Planes is a set of bits for the planes of a view tile ([FORMAT.md](../ridgeline/view/FORMAT.md)). The value 128 asks for a boundary tile, which has 1024 x 1024 cells.

## Binary messages from the server

**Type 1, tiles.** Records follow until the end. Each one has planes, level, X, Y as in the request, and flags (u8): 1 = the overviews are not ready, so ask again after the next state; 2 = the server cannot read the tile. For each plane, the length as `uv` and the data follow.

**Type 2, boundaries.** Level, X, Y, and then lines until the end: rank (u8, 0 = country to 5 = district), the number of points as `uv`, and the differences of x and y as `sv`. A tile has 4096 units on a side, and y goes to the south.

**Type 3, coverage.** Some rows of a map of the path loss. After the type byte:

| Field | Type |
|---|---|
| Number of the `cover` or `detail` message | u32 |
| Pass: 0 = 8 steps, 1 = 2 steps, 2 = 1 step, 3 = detail | u8 |
| Easting and northing of the first place, step in m | 3 x f64 |
| Threshold of the receiver for 1 MHz and a signal-to-noise ratio of 0 dB, dBm | f64 |
| Free space loss at 1 km in dB, gas loss in dB/km, step of the excess loss in dB | 3 x f64 |
| Width and height of the map, index of the first row (0 = north), number of rows | 4 x u16 |
| Number (u32) and pass (u8) of the base, a map that the browser already has; 0 = no base | u32, u8 |
| For all places without the places of the base: high bytes of the excess loss, low bytes of it, high bytes of the elevation, low bytes of it | deflate |

The browser copies the places that are also in the base, from the rows that it has. The server thus sends only the new places after a movement. The base is one of the last five detail maps on this connection with the same step of the excess loss, because a map with a smaller step must not get the rounding of an older one. So the browser keeps the last six. The messages of a `cover` or `detail` that stopped never come after the first message of the next one, and all numbers on a connection are different.

Each value is the difference d to the place in the west, also if this place comes from the base, as the number 2d for d ≥ 0 and -2d - 1 for d < 0. In a row, the first place has no difference. Excess loss: 0 = no value, 1 = -40 dB, and then the step of the message. The complete loss is the excess loss + the free space loss at 1 km + 20 log(km) + the gas loss, with the distance on the map. Elevation from the sector to the client: 512 = horizontal, and a value v is 90 x ((v - 512) / 511)² degrees, positive upward above 512 and negative below it. The loss is for isotropic antennas. The browser applies the pattern, azimuth, tilt, skew, power and threshold.

**Type 4, a long answer.** The text of an answer (see below) with more than 8 KB, as deflate.

## Text messages

The browser sends `{"id", "method", "params"}`. The server answers `{"id", "result"}` or `{"id", "error"}`.

| Method | Parameters | Result |
|---|---|---|
| `point` | `at` [E, N] | Height, object, error, survey and names |
| `locate` | `text` in a form of `area.PointHelp` | [E, N] |
| `forms` | `at` [E, N] | The position as text in each format: `id`, `name` and `text` |
| `link` | Sites and radio, see `linkQuery` | Budget and profile, see `linkResult` |
| `antennas` | - | Typical antennas |
| `homes` | `circles` with `site` and `radius` in m | The cells with buildings, see `homesResult` |
| `antenna` | `text` and `name` of a file: MSI Planet or NSMA WG16.99.050 | One antenna |
| `cover` | Place, heights, radius, frequency, model, trees, see `coverQuery` | Messages of type 3, then the step and the time |
| `detail` | As `cover`, with `window` (west, south, east, north) and `step` in m | Messages of type 3 with pass 3 |
| `stop` | - | No answer. The calculations of `cover` and `detail` stop |
| `export` | See below | `url`, `name` and `size` of the file |
| `cancel` | Number of an `export` message | No answer to this message. The export gets the error "canceled" |
| `climate` | - | Rain, k-factor and fading on a grid, see `climateGrid` |

In the profile of a link, `at` has whole metres, and `terrain` and `object` have units of 0.1 m. Each value is the difference to the value before.

An antenna has the name, the gain in dBi, two beam widths, and the cuts `h` and `v`. A cut is base64 with one byte for each degree: the loss in steps of 0.2 dB. In `h`, angles are positive to the right. In `v`, they are positive downward.

In `link`, `cover` and `export`, `trees` is `model` (over the trees or through them), `solid` or `none`.

The browser asks for the sectors of a plan one after the other. Sectors with the same place, height, radius, frequency and polarization need only one map. A new `cover` or `detail` stops the last one, which then gets the error "replaced". A new `cover` also stops the detail map. The answer of `cover` has `rough` if the map is only a first look: then a detail map is better at each zoom. It also has the free space loss at 1 km (`free`, dB) and the gas loss (`gas`, dB/km), for the range on a free path.

During `cover`, `detail` and `export`, the server sends `{"event": "progress", "id", "done"}`. The value of `done` is from 0 to 1, or -1 while the call waits for the calculations of other users.

The server also sends `{"event": "state"}` at the start and after each change: version of the program (`program`), version of the data (`version`), number of store tiles, number of tiles with an overview, climate, and the area that has data.

## Export

The method `export` has `format` and one of these:

- `link`, as in the method `link`: `kml`, `csv` or `geojson`.
- `cover`, see `exportQuery`: `kmz`, `tif`, `png` or `csv`. It has a list of `sectors`, and each place gets the values of the sector with the largest margin. `step` is the resolution in m, and `window` limits the area. `paint` is the scale of `kmz` and `png`: `mode` is `classes`, `margin`, `signal` or `snr`, and `stops` has the colours from low to high, each with `at` and `color`. With a smooth scale, each place has the sector with the largest value of this scale.

The calculation can need some minutes. The answer has an address under `/files/`. The browser gets the file there with `GET`, one time, in five minutes.
