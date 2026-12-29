# Ridgeline format, LPB1 version 1.0

Status: frozen on 2026-12-28.

Ridgeline stores elevation data for radio line-of-sight calculations. A tile file contains terrain heights, obstacle heights and the source of each height. A boundary file contains administrative boundaries. A climate file contains the climate values that radio models need. The three file types use the same container.

The file `testdata/v1.lpb` is the reference tile. The file `testdata/v1.sum` contains the checksum of its decoded heights. The test `TestFrozenFormat` compares them. Do not change these two files. If a change is not compatible, increase the major version.

## 1. Terms

| Term | Definition |
|---|---|
| Cell | The smallest square of the grid. The usual side is 1 m. |
| Block | A square of 64 x 64 cells. A block is the unit of decoding, as in a tiled GeoTIFF. |
| Tile | One file with W x H blocks. A full tile has 256 x 256 blocks (16 384 m x 16 384 m). |
| Terrain | The height of the bare ground (DTM). |
| Obstacle | The height of an object above the terrain, for example a tree or a building. |
| Surface | Terrain plus obstacle (DSM). The decoded surface is an upper bound. It is never lower than the surface that the encoder received. |
| Post | A terrain height at each 8th cell. |
| Overview | The grid of all posts of a tile. |
| Maximum pyramid | The highest surface of each block and of each 16 x 16 cell square, relative to the trend surface. |
| Trend surface | A plane that follows the slope of a block. |
| Source | The survey from which a height comes (lineage). |
| Precision profile | The maximum errors that the encoder can use for a block. |
| Band | An optional raster with other data, for example tree density. |
| NoData | A source type. It shows that there is no data for a cell. |
| Arc | A part of a boundary between two units. |
| Unit | A cadastral unit, the smallest administrative area in a boundary file. |

## 2. Conventions

- All integers are little-endian.
- `uv` is an unsigned LEB128 integer.
- `text` is a `uv` length and then UTF-8 bytes.
- `deflate` is a raw DEFLATE stream (RFC 1951).
- Heights are in centimetres, unless this document gives a different unit.
- Row 0 is the north row. Column 0 is the west column.
- "Raster order" is row by row from the north-west corner.
- `>>` is an arithmetic shift. It rounds down.
- `x / 2` in section 8 rounds toward zero.

## 3. Container

The header has 40 bytes. The section table follows it, with 16 bytes for each section.

| Offset | Type | Field |
|---|---|---|
| 0 | 4 bytes | `LPB1` |
| 4 | u8 | Major version, 1 |
| 5 | u8 | Minor version, 0. A reader accepts all minor versions. |
| 6 | u16 | W, blocks from west to east |
| 8 | u16 | H, blocks from north to south |
| 10 | u16 | OM, the obstacle threshold in cm (40). Lower obstacles are not in the file. |
| 12 | i32 | Easting of the centre of cell (0, 0), in metres |
| 16 | i32 | Northing of the centre of cell (0, 0), in metres |
| 20 | u32 | File length in bytes |
| 24 | u16 | Cell side in mm (1000) |
| 26 | u8 | Height unit in mm (10) |
| 27 | u8 | Number of sections |
| 28 | u32 | CRC-32 (IEEE) of the header and the section table, without this field |
| 32 | u16 | EPSG code of the horizontal coordinates (2180) |
| 34 | u16 | EPSG code of the heights (9651) |
| 36 | u32 | Reserved, 0 |

Each entry of the section table has these fields:

| Offset | Type | Field |
|---|---|---|
| 0 | 4 bytes | Tag |
| 4 | u32 | Offset from the start of the file |
| 8 | u32 | Length in bytes |
| 12 | u32 | CRC-32 (IEEE) of the section |

The first letter of the tag tells the reader what to do with an unknown section:

- Upper case: the section is critical. The reader must refuse the file.
- Lower case: the section is optional. The reader must ignore it.

The set of critical sections gives the file type. A tile has the sections of chapter 4. A boundary file has the sections of chapter 8. A climate file has the section of chapter 9. In these two file types, W = H = 0. Thus a reader that knows only tiles refuses them.

## 4. Sections of a tile

| Tag | Content |
|---|---|
| `PROF` | Precision profiles |
| `TABS` | Entropy coder tables |
| `SRCE` | Sources and errors |
| `INDX` | Maximum pyramid |
| `NODE` | Overview |
| `BLKS` | Blocks |

### 4.1 PROF: precision profiles

The section starts with the number of profiles as `uv` (1 to 4). Each profile has six `uv` values: E, EO, OT, OQ1, OQ2, OQ3.

- The terrain error is not more than E.
- If the obstacle in a cell is OT or higher, the terrain error in that cell is not more than max(E, EO).
- OQ1, OQ2 and OQ3 are the obstacle height steps for obstacle cells of 2, 4 and 16 cells.

### 4.2 TABS: entropy coder tables

The section contains three table sets, in this sequence: overview, terrain, obstacles. Each set has 32 contexts. A context has a u8 value n, and then n frequencies as `uv`, for symbols 0 to n-1. The sum of the frequencies is 4096. If n is 0, the context is not used.

### 4.3 SRCE: sources and errors

The section is one `deflate` stream. It contains, in this sequence:

1. The number of sources, u8.
2. For each source: the type (u8), and then the year, the grid step (cm), the terrain sigma (cm), the surface sigma (cm) and the height conversion sigma (cm) as `uv`. The identifier and the licence follow as `text`.
3. Three planes of W x H bytes in raster order: the main source, the second source (255 = none), and the error code. Each byte is the difference from the byte of the block to the north, modulo 256. The first row has the values themselves.
4. For each block with a second source, in raster order: a u64 mask. Bit (row x 8 + column) is 1 if the 8 x 8 cell square belongs to the second source.

| Type | Meaning |
|---|---|
| 0 | NoData |
| 1 | Airborne lidar, heights in EVRF2007 |
| 2 | Airborne lidar, heights converted from KRON86 |
| 3 | Photogrammetry |
| 4 | Global elevation model |
| 5 | Water |

The error code gives one sigma of the terrain height in a block: 2^(code / 16) cm. It includes the error of the worse source, the height conversion and the coding loss. The code 255 shows that the error is unknown, because a part of the block has no data.

### 4.4 INDX: maximum pyramid

The section has 13 bytes for each block, in Hilbert order (chapter 5).

| Offset | Type | Field |
|---|---|---|
| 0 | i16 | M: maximum of the surface above the trend surface, in dm |
| 2 | i8 | gx: slope to the east, cm for each cell |
| 3 | i8 | gy: slope to the south, cm for each cell |
| 4 | u8 | S: step in dm |
| 5 | 8 bytes | 16 values v of 4 bits, in raster order, the low half of a byte first |

The trend surface at the cell corner (x, y) is gx * x + gy * y. The maximum in a 16 x 16 cell square is M - S * v. These values can be too high, but never too low.

### 4.5 NODE: overview

The overview has (8W + 1) x (8H + 1) posts. The unit is 10 cm. The posts are in chunks of 16 x 16, in raster order. The section starts with the length of each chunk as u16. The chunk data follows. In a chunk at the east or south edge, the encoder repeats the last post. The prediction is MED (section 7.2).

### 4.6 BLKS: blocks

The section starts with the length of each block as u16, in Hilbert order. The blocks follow in the same order.

## 5. Hilbert order

The curve covers a square with a side of n blocks. n is the smallest power of 2 that is not less than max(W, H). Ignore the positions outside the tile.

## 6. Block

The first byte is the block header:

| Bits | Meaning |
|---|---|
| 0 | Always 0 |
| 1, 2, 3 | 1 if the file contains residuals for the terrain step of 1, 2 or 4 cells |
| 4-5 | Obstacle cells: 0 = no obstacles, 1 = 2 cells, 2 = 4 cells, 3 = 16 cells |
| 6-7 | Number of the precision profile |

One entropy coder stream follows. It contains the terrain residuals and then the obstacle residuals. If there are no residuals, the stream is empty.

### 6.1 Terrain

The decoder works on a grid of 65 x 65 heights. Column 64 and row 64 are common with the adjacent blocks.

1. Write the posts to each 8th row and column.
2. Calculate column 64 and row 64 from the posts by interpolation only, with the steps 4, 2 and 1.
3. Do the steps st = 4, 2 and 1 for the other cells. In each step, do all of A and then B for each row:
   - A. Rows y = 0, 2st, 4st, ...: for x = st, 3st, 5st, ..., predict from the cells x - st and x + st.
   - B. Rows y = st, 3st, 5st, ...: first, for x = 0, 2st, 4st, ..., predict from the cells y - st and y + st. Then, for x = st, 3st, 5st, ..., the prediction is (V + Z) >> 1. V is the vertical prediction and Z is the horizontal prediction. If x + st = 64, use V only.

The prediction from two adjacent cells a and b is:

- (9(a + b) - c - d + 8) >> 4, if the cells c and d at a distance of 3st are in the grid.
- (a + b) >> 1 in all other cases.

The height is the prediction plus k * (2E + 1). k is the residual. If the block header has no residuals for the step, k is 0.

The context is 4p + min(3, s). p is 3, 2 or 1 for the step 4, 2 or 1. s is the sum of |k| for the two adjacent cells. For the last cells of B, s is the larger of the vertical and the horizontal sum. For the cells of column 64 and row 64, k is 0.

### 6.2 Obstacles

The obstacle grid has n x n values in raster order. n is 32, 16 or 4. A value is the obstacle height above the decoded terrain, in steps of OQ, rounded up.

The prediction is ((W + N + NW + NE + 2) >> 2 + MED + 1) >> 1. Use these values for cells outside the grid:

- W = N in the first column.
- N = W in the first row.
- NW = N and NE = N.

The prediction of the first value is 0. The context is the MED context. If MED is more than 12, add 20. If MED is from 1 to 12, add 10.

### 6.3 Surface

- If the obstacle value h is more than 0, the surface is terrain + h * OQ.
- If h is 0, the surface is terrain + E + OM.

## 7. Number coding

### 7.1 Entropy coder

The coder is rANS with a 32-bit state and 12-bit frequencies. When the state is less than 2^16, the decoder adds the next 16-bit word to it. A stream contains, in this sequence:

1. The start state, u32.
2. The words, u16, in the reading direction.
3. The raw bits. Read these bytes from the end of the stream backward, and read the lowest bit first.

Change a signed value to an unsigned value u by zigzag: 0, -1, 1, -2, 2 become 0, 1, 2, 3, 4. If u is less than 16, the symbol is u. If not, let e be the position of the highest bit of u. The symbol is 16 + 2(e - 4) + the next lower bit. The other e - 1 bits are raw bits. The largest permitted magnitude is 2^19 - 1.

After the last value, the state is 2^16, and the words and the raw bits have no bytes left between them. A reader must examine this. It finds nearly all damage in a block without a checksum of the full section.

### 7.2 MED prediction

MED is the median edge detector of JPEG-LS. Let a = W, b = N, c = NW.

- If c >= max(a, b), the prediction is min(a, b).
- If c <= min(a, b), the prediction is max(a, b).
- If not, the prediction is a + b - c.

The context is the number of the limits {0, 1, 2, 4, 7, 12, 24, 60, 160} that are less than |a - c| + |b - c| + |NE - b|. In the last column, NE = N. The edges of the grid have special rules:

| Position | Prediction | Context |
|---|---|---|
| First value | 0 | 9 |
| Second value of the first row | W | 4 |
| Other values of the first row | W | From 2 * abs(W - WW) |
| First column | N | From 2 * abs(NE - N), or 0 if the grid has one column |

## 8. Boundary file

A boundary file contains each arc one time, with the unit on its left side and the unit on its right side. Thus two adjacent areas always have the same boundary line.

| Tag | Content |
|---|---|
| `UNIT` | `deflate` text. Each line has an 8-character unit code, a tab and a name. |
| `NAME` | `deflate` text. Each line has a TERYT code, a tab and a name. Codes with 2 digits are voivodeships. Codes with 4 digits are counties. |
| `ARC0` to `ARC4` | The arcs in five levels of detail |

The basic coordinate unit is 50 cm. Each level has a grid that is a multiple of this unit:

| Level | Grid | Web map zoom |
|---|---|---|
| `ARC0` | 100 (50 m) | 7 and less |
| `ARC1` | 20 (10 m) | 8-9 |
| `ARC2` | 6 (3 m) | 10-11 |
| `ARC3` | 2 (1 m) | 12-13 |
| `ARC4` | 1 (0.5 m) | 14 and more |

A level contains, in this sequence:

1. Seven u32 values: the number of the first arc of each rank, and then the number of all arcs.
2. One table set (section 4.2).
3. The length of the directory as u32, and then the directory as a `deflate` stream.
4. The streams of the arcs, one after the other.

The ranks are: 0 country, 1 voivodeship, 2 county, 3 municipality, 4 city, 5 district. The arcs are in the sequence of their ranks. Thus a reader can skip the ranks that it does not need.

The directory has seven columns, one after the other. Each value is a zigzag `uv`. Do all calculations modulo 2^16.

| Column | Content | Stored as |
|---|---|---|
| 0, 1 | West and south limit of the arc, in units of 16 m | Difference from the previous arc |
| 2, 3 | East and north limit, in units of 16 m | Difference from columns 0 and 1 |
| 4 | Length of the stream in bytes | The value |
| 5 | Unit on the left side | Difference from the previous arc |
| 6 | Unit on the right side | Difference from column 5 |

The unit number is the line number in `UNIT`, from 0. The value 65535 shows the area outside the country.

A stream contains these values, in units of the level grid:

1. The number of points, with context 15.
2. The first point, relative to the south-west limit of the arc: x and then y, with context 31.
3. For each subsequent point: dx - dx' / 2 and then dy - dy' / 2. dx' and dy' are the previous differences, and they are 0 at the start.

Let bits(v) be the number of bits of v, but not more than 13. Let m = max(|dx'|, |dy'|). The context for dx is bits(m). The context for dy is 16 + bits(max(m, |dx|)).

To find the unit at a point, go east from the point to the nearest arc. If the arc goes north there, the answer is its left unit. If the arc goes south, the answer is its right unit.

## 9. Climate file

The file has one critical section, `CLIM`. It is one `deflate` stream with one or more fields on a common grid. It contains, in this sequence:

1. The latitude of the north row, the longitude of the west column and the grid step, as i32 in 0.000001 degrees.
2. The number of columns and the number of rows, as u16.
3. The number of fields, u8.
4. For each field: the name, the unit and the origin as `text`, the scale as `uv`, and then the values in raster order.

A value is stored as value * scale, rounded to an integer. The file contains the difference from the value to the west, as a zigzag `uv`. In the first column, it is the difference from the value to the north. The first value has no prediction.

| Name | Unit | Meaning |
|---|---|---|
| `rain001` | mm/h | Rain rate that is exceeded for 0.01 % of the average year |
| `dn65` | N/km | Refractivity gradient in the lowest 65 m, not exceeded for 1 % of the year |
| `dn50` | N/km | Median refractivity gradient in the lowest 1 km |
| `dndz` | N/km | The same as `dn65`, but from the older map that ITU-R P.2001 uses |
| `dnsup`, `dnsub` | N/km | Slopes of the gradient in the lowest 1 km, for less and for more than 50 % of the time (ITU-R P.2001) |
| `rain6h` | % | Probability of rain in a period of 6 hours |
| `rainyear` | mm | Mean rain in a year |
| `rainconv` | - | Part of the rain that is convective |
| `isotherm` | km | Mean height of the 0 degree isotherm |
| `vapour` | g/m3 | Median water vapour density at the surface |
| `foes01`, `foes1`, `foes10`, `foes50` | MHz | Critical frequency of sporadic E, exceeded for 0.1, 1, 10 and 50 % of the year |
| `tropo` | - | Troposcatter climate zone: 0 = sea, 1 to 6. Use the nearest value |

A reader must ignore fields that it does not know. Between the grid points, use bilinear interpolation, but not for class numbers such as `tropo`.

## 10. Bands

The tag of a band starts with a lower-case letter. The tag is also the name of the band. A band starts with these fields:

1. The codec, u8.
2. The number of values on the side of a block, u8, from 1 to 64.
3. The length of the unit name, u8, and then the unit name.
4. One table set (section 4.2).

| Codec | Prediction | Use |
|---|---|---|
| 1 | MED | Only for old files. It has no block map: the length of each block follows as u16, and then the blocks. An empty block contains only zeros. |
| 2 | Class | Values without an order, for example land cover |
| 3 | MED | Values with an order, for example a density |

For the codecs 2 and 3, these fields follow:

1. The length of the block map as u32, and then the block map as a `deflate` stream. It has one byte for each block. A value from 0 to 254 is the value of the full block. The value 255 shows a mixed block.
2. The length of each mixed block as u16.
3. The data of the mixed blocks.

All sequences are in raster order. A reader gets the value of a block that is not mixed from the block map, without decoding.

**Class prediction.** The prediction has a first and a second candidate, P and Q. A stream value is a zigzag number u: 0 is P, 1 is Q, and u - 2 is the class in all other cases. Let W, N, NW and NE be the adjacent values. In the last column, NE = N. Let d = 1 if N and NE are different, and 0 if not.

| Position or condition | P | Q | Context |
|---|---|---|---|
| First value | 0 | 0 | 0 |
| First row | W | W | 1 |
| First column, N = NE | N | N | 2 |
| First column, N and NE different | N | NE | 3 |
| W = N = NW | W | NE | 4 + d |
| W = N, NW different | W | NE | 6 + d |
| W and N different, NW = W | N | W | 8 + d |
| W and N different, NW = N | W | N | 10 + d |
| W, N and NW all different | W | N | 12 + d |

**Standard bands:**

| Tag | Codec | Values on a block side | Meaning |
|---|---|---|---|
| `clas` | 2 | 16 | Land cover: 0 unknown, 1 open, 2 forest, 3 shrub, 4 building, 5 built-up, 6 water, 7 bare |
| `dens` | 3 | 8 | Part of the area that has objects of 2 m or more, in steps of 1/7. The value 8 shows that the band does not store the density. |

If the density is 8, the block has obstacle cells of 2 m. Count the cells with an obstacle of 2 m or more in the 8 x 8 m square. There are 16 cells. This table gives the density. It comes from measurements, and its typical error is 0.12.

| Cells | 0-1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10 | 11 | 12 | 13 | 14 | 15 | 16 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| Density | 0 | 0.01 | 0.05 | 0.08 | 0.11 | 0.15 | 0.19 | 0.24 | 0.26 | 0.31 | 0.36 | 0.42 | 0.46 | 0.53 | 0.62 | 0.86 |

## 11. Store

A store is a directory. The tile with the number (E, N) is the file `base/E/N.lpb`. E and N are the coordinates of its south-west corner divided by 16384. The boundary file is `borders.lpb`. The climate file is `climate.lpb`. These two files are optional.

## 12. Export file

An export file (`.rlef`) moves tiles between stores. It has the data of many tiles, but it is cut along the boundaries of municipalities. Thus a reader can get one area with a few range requests, and it can put the parts of different files together.

| Part | Size | Content |
|---|---|---|
| Preamble | 64 bytes | See below |
| Index | From the preamble | `deflate` stream |
| Frames | From the index | One for each tile |
| Segments | From the index | One for each tile and set of municipalities |
| Files | From the index | The climate file and the boundary file |

**Preamble**, little-endian:

| Offset | Type | Value |
|---|---|---|
| 0 | 4 bytes | `RLEF` |
| 4 | u16 | Version, 1 |
| 6 | u16 | 0 |
| 8 | u32 | Length of the index in the file |
| 12 | u64 | Length of the complete file |
| 20 | 12 bytes | 0 |
| 32 | 32 bytes | SHA-256 of the bytes 0 to 19 and the index |

**Index:** it contains, in this sequence (`uv` is an unsigned varint):

1. A length as `uv` and a JSON object: `created` (RFC 3339), `program`, `areas` (`key`, `name`, `code`) and `notices`, the copyright notices.
2. The number of municipalities. For each one: the TERYT code as 6 bytes, the number of blocks in the file, and the number of all blocks of the municipality.
3. The number of tiles. For each one: E, N and the length of the frame.
4. The number of segments. For each one: the tile number, the number of municipalities, the municipality numbers as differences, the number of blocks, and the length.
5. For each frame and then for each segment: the first 8 bytes of the SHA-256 of its bytes in the file.

6. The number of files. For each one: the length of the name and the name, the length, and the first 8 bytes of the SHA-256. The files are `climate.lpb` and `borders.lpb`, complete and without changes. If the index ends before this number, the export has no files.

There are no offsets. The frames start immediately after the index, the segments follow, then the files, and the offsets are the sums of the lengths. The index has the checksums of all parts, and the preamble has the checksum of the index. Thus the first 16 bytes of the SHA-256 identify the complete content. A reader must examine the checksum of a part before it uses the part.

**Segments:** each block with data is in exactly one segment. The segment of a block is the set of municipalities that the block touches. To get an area, read all segments with a municipality of the area. Blocks at a boundary are then complete for both sides, and the file has them one time. A block outside Poland belongs to the nearest municipality. The segments are in the sequence of the county of their first municipality, then of the tile (Hilbert, 256 x 256), then of the set.

**Frame:** a `deflate` stream with: the obstacle limit and the cell side from the tile header as `uv`; the `PROF` section, the table for the posts of the segments, and the terrain and obstacle tables of `TABS`, each with its length; the number of sources (u8) and the sources as in `SRCE`; the number of bands (u8) and for each band the tag and, with its length, the start of the band section up to the end of its tables.

**Segment:** the length of a `deflate` stream as `uv`, the stream, and then the data bytes. The stream contains:

1. The number of blocks, and their raster numbers as pairs: the gap after the last pair, and the number of consecutive blocks.
2. For each block the main source, the second source and the error code, as three rows of bytes. Then the masks of the blocks that have a second source, as u64.
3. The number of data bytes of the posts. The data bytes are one rANS stream.
4. The lengths of the blocks. The data bytes are the blocks as in `BLKS`.
5. For each band: the block map values, and the lengths of the mixed blocks. The data bytes are the blocks of the band.

The posts of a segment are all posts that its blocks use, 9 x 9 for each block, in raster order. If the posts to the west, north and north-west are in the segment, the prediction is MED (chapter 7), and the context is the number of bits of |W - NW| + |N - NW|, 13 maximum. With only the west post, the prediction is that post and the context is 14. With only the north post, the context is 15. In all other cases the prediction is the last value, with the context 16. The first value has the prediction 0.

The maximum pyramid is not in the file. The reader calculates it from the decoded blocks, and the result is equal to the pyramid of the original tile.

**To join tiles:** each block comes from the tile with fewer places without data, then with the smaller error, then with the newer survey. The blocks keep their values. If neighbours from different surveys do not agree on a common post, the block of the tile that is added is encoded again with the posts of its neighbour. At these posts the terrain error can be larger than the limit of the block, but the surface is never too low.

## 13. Changes and compatibility

| Change | Method | Old reader |
|---|---|---|
| A newer survey, or a different source | New source in `SRCE`; encode the changed blocks again | Reads the file |
| Better height accuracy | Precision profile with a smaller E | Reads the file |
| Grid of 0.5 m or 0.25 m | Cell side in the header; a block is then 32 m or 16 m | Reads the file, if it uses the cell side |
| New data, for example trees or land cover | New band | Ignores the band |
| New block coding | New critical section | Refuses the file |

## 14. Limits

| Item | Limit |
|---|---|
| Precision profiles in a tile | 4 |
| Sources in a tile | 254, plus NoData |
| Sources in a block | 2 |
| Length of a block | 65 535 bytes |
| Size of a tile | 4096 x 4096 blocks |
| Units in a boundary file | 65 535 |
| Terrain height | From -500 m |
| Surface height | To 3000 m, because the maximum pyramid uses i16 values in dm |
