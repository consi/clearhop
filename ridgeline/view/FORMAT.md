# View tiles

A view tile is a raster for a screen. It comes from a Ridgeline store (see [../FORMAT.md](../FORMAT.md)), and it exists only between a server and its readers. The format can change with each version of the program.

## 1. Grid

Level L has cells with a side of 2^L m, from L = 0 to L = 10. A tile has 256 x 256 cells. Tile (L, X, Y) has the cells with the centres from X * 256 * 2^L to the east and from Y * 256 * 2^L to the north, in EPSG:2180. Rows start in the north.

## 2. Planes

| Plane | Content | Smallest cell | Margin in cells | Coding |
|---|---|---|---|---|
| 0 | Mean terrain height, cm | 1 m | 2 | Mask, then heights |
| 1 | Mean height of trees and buildings, cm | 2 m | 2 | Heights |
| 2 | Most frequent land cover class | 4 m | 1 | Classes |
| 3 | Terrain error: one sigma is 2^(v / 16) cm, 255 = unknown | 64 m | 0 | Classes |

If the cells of the level are smaller than the smallest cell, the plane has fewer cells on a side. An empty plane has no data. Plane 0 starts with the length of the mask as `uv`. The mask has the classes 0 (no data) and 1, its smallest cell is 8 m, and its length is 0 if all cells have data.

## 3. Streams

A stream has a u32 with one bit for each context in use, one byte for each of these contexts, and one rANS stream (chapter 7 of the Ridgeline format). The byte selects one of the 64 probability tables in `models.bin`.

**Classes** use the class prediction of chapter 10 of the Ridgeline format.

**Heights** start with the largest error E as `uv`. The residuals are multiples of 2E + 1. Let o be the margin.

1. The cells with a position of o modulo 64 on both axes come first, in raster order. The prediction is the cell before, or for the first cell of a row the first cell of the row above. The context is 31.
2. For the steps s = 32, 16, 8, 4, 2, 1, fill the grid between the known cells. First do the known rows, and then, for each new row, the known columns and the new columns. The prediction from two cells is the cubic or linear one of section 6.1 of the Ridgeline format. If only one neighbour exists, use its value. In new rows and new columns, use the mean of the vertical and the horizontal prediction.
3. The context is 6g + a. g is 0 for s >= 16, and 1, 2, 3, 4 for s = 8, 4, 2, 1. a depends on the sum of the residuals of the two neighbours: 0, 1, 2, then 3 to 4, 5 to 8, and more. One neighbour counts twice.

The errors in `tile.go` keep the change of the slope between two cells near 2 % or less, which shading does not show.
