# clearhop

RF planner for Poland: links and sector coverage from 30 MHz to 100 GHz, on open elevation data. One Go module, `github.com/consi/clearhop`, and one program with two commands: `doctor` for the data and `web` for everything else. README.md is for users. This file is for work on the code.

## Commands

`mise install` gets the tools. `mise tasks` shows all commands.

| Command | Use |
|---|---|
| `mise run build` | Frontend and program |
| `mise run test` | Lint, Go tests, frontend tests. Run it before each commit |
| `mise run test:race` | Data races. It is slow, so set `RIDGELINE_TEST_STORE` |
| `mise run web`, `mise run dev` | Server from the source, and the frontend with live changes |
| `mise run notices` | Licences of the libraries. Run it after a change of the libraries, because the release examines the file |
| `mise run package` | Debian packages in `dist` |

- `RIDGELINE_TEST_STORE=DIR` keeps the test tiles in DIR, because the encoder is slow with `-race`.
- Fuzz targets are in all packages that read files: `go test -run xxx -fuzz FuzzParsePattern -fuzztime 30s ./link`.
- The tests use small servers and synthetic data, so they need no network.
- To update the boundaries: `go run ./ridgeline/internal/packborders A05.shp ridgeline/poland/borders.lpb`. The comment in that file has the address of the source.

## Packages

| Package | Contents |
|---|---|
| `ridgeline` | Storage format: tiles, boundaries, climate, export files. [FORMAT.md](ridgeline/FORMAT.md) |
| `ridgeline/view` | Rasters for the screen. [FORMAT.md](ridgeline/view/FORMAT.md) |
| `propagation` | ITU-R formulas |
| `link` | Link budget, antennas, coverage |
| `area` | Names of areas and points |
| `gugik`, `itu`, `remote` | Download and conversion of the elevation data and the ITU maps |
| `web` | Server, and the frontend in `web/ui`. [PROTOCOL.md](web/PROTOCOL.md) |
| `cmd/clearhop` | The program |

## Rules

- English only, in code, comments, output and documents. Write comments and documents in the style of ASD-STE100: short sentences, simple words, active voice.
- Priorities: small data on disk, fast calculations, little RAM. The data is downloaded one time and used offline.
- `ridgeline` is a library of its own. It must not import or mention other packages of this module. Use GIS terms for the parts of the format.
- `propagation` has only mathematics: no files, no state. Each function names its recommendation.
- Do not repeat a constant or a formula in two packages.
- Do not put the ITU maps, or files made from them, into the repository or the program. Users get them with `doctor climate`. An export file has them, because the user decides about its publication. Boundaries (PRG) are open data, so they are in the program.

## Format

- Version 1 is frozen. `ridgeline/testdata/v1.lpb` and `v1.sum` are the reference; never change them.
- New data goes into a new optional section (lower-case tag). A change that old readers cannot ignore needs a new critical section (upper-case tag). Change FORMAT.md in the same step.
- The tests check two guarantees: the decoded surface is never lower than the source surface, and the terrain error is never larger than the limit of the block.
- Heights are EVRF2007, positions are EPSG:2180.

## Data

- Sources, best first: lidar in EVRF2007, lidar in KRON86 with the official geoid correction, Copernicus GLO-30. GLO-30 is only for the margin of 15 km outside the border. Terrain and surface of a cell always come from the same survey.
- The catalog records what the user wants and what is on disk. `Catalog.Jobs` is the difference, so an interrupted installation continues.
- Each tile is compared with its source raster, then it replaces the old file in one step. So `doctor` can work while the server runs. The server finds the changes without a restart.
- Export files (`.rlef`) are in chapter 12 of FORMAT.md. Never use a part before its checksum is correct, and decode each tile completely before it goes into the store.
- An imported area has tiles but no sheets in the catalog (`AreaEntry.Import`). `Catalog.Jobs` must keep its blocks when other areas change the same tile.
- `ParseAreas` reads the arguments of a command: the longest sequence of words that is a name or a circle is one area. Do not read the arguments one by one.
- The answers of the sheet index stay in `cache/index` for a day (`Client.Index`), so a second `--dry-run` or a stopped `fetch` does not ask again. `update` and `--force` always ask.
- Processes work on one data directory together (`gugik/lock.go`): they share `.lock`, one of them can download (`LockFetch`), a tile has a lock while it changes, and `Catalog.Save` keeps the entries of the others. An export needs no lock. If an import changes a tile after the plan of a fetch, `Installer.Run` plans this tile again.
- The installer deletes the downloads of a sheet after the conversion, and files for later tiles stop at `maxAhead`. `Installer.Needs` calculates the largest disk use from the same rules, so change them together.
- The GUGiK server gives approximately 1 MB/s in total, with any number of connections.

## Map

- `ridgeline/view` makes tiles of 256 x 256 cells at 11 levels (1 m to 1024 m). Levels 0 to 3 come from the blocks, level 4 from packs, and levels 5 to 10 from overviews. Packs and overviews are in `DATA/overview`. The server makes them in the background, and they can be deleted.
- The builder of the overviews has its own store, and a store also remembers files that do not exist. So the builder calls `Refresh` after each change of the data, and `examine` refuses an empty overview of a tile with data.
- An overview also has the relief of its tile (`ridgeline/relief.go`): cells of 32 m with the terrain, the top of solid objects, the crowns and the part of trees. Only coverage uses it.
- An overview also has the number of buildings in each cell of 32 m (`ridgeline.CountBuildings`). `web/homes.go` sends them for the circles of a plan, and `Coverage.reached` counts the ones with a link. The summary uses only the area in the range of the radio (`SectorView.reach`), so the radius does not change it.
- Buildings and trees at the levels 0 to 2: `shape.worker.ts` joins the heights of a tile with 128 m of the tiles around it, and `shapes.ts` makes outlines and crowns from this window. So an object is equal in all tiles that it touches, and no edge is visible (a test compares them). Only a building larger than 128 m can have small differences. `baker.ts` draws the shapes of a tile one time on the graphics processor, with the size that the tile has on the screen. Do not paint them on the CPU: it was 10 times slower.
- The relief of the ground stays visible on trees (`renderer.ts`). Without it, a mountain with a forest looks flat.
- The data has only heights in cells of 2 m and land cover in cells of 4 m, so the outlines are a reconstruction for the eye, and no calculation uses them.
- `codec.go` and `web/ui/src/map/codec.ts` must stay equal. After a change of the codec run `go test ./ridgeline/view -vectors` and `npm test`. After a change of the limits or the codec, change the last byte of `packMagic` and `overviewMagic`.
- All traffic that depends on the view goes over one WebSocket. Only the download of a ready export file is an HTTP request (`/files/`).
- The main thread of the browser only draws, and a frame must stay below 8 ms. Network and IndexedDB are in `net.worker.ts`, decoding is in `decode.worker.ts`, and the shapes are in `shape.worker.ts`.
- IndexedDB keeps encoded tiles with the version of the data as key. Settings and plans are in `localStorage`, because many users can share a server.
- The frontend is SolidJS with its own WebGL 2 renderer, because the data is in EPSG:2180 and map libraries need Web Mercator.
- `web/dist` is the build of `web/ui`. It is in the repository and in the program (`go:embed`), so `go install` needs no Node. Build it again after each change in `web/ui`.

## Calculations

- Trees: the loss is the smallest one of three ways. Over the trees: diffraction with the trees as obstacles. Through the trees: diffraction without them, plus P.833 for the length of the path in the crowns. Through the wood at a site, and over the others. The limit of P.833 is only for the wood that contains a site (`engine.scan`), so a higher antenna never has much more loss (`TestTreesAtSite`). Without land cover, all obstacles are solid. `Radio.Trees` can also make all trees solid or ignore them, and `Result.Bare` is the clearance without them.
- The sea is found from water at sea level. Coastal zones know only the coast on the path.
- All antennas become a `link.Pattern`. In it, vertical angles are positive downward, as in MSI files. NSMA files are positive upward. An MSI gain without a unit is in dBd.

## Positions

`area/point.go` reads and writes all formats of positions, for the browser and for `doctor`. The browser asks the server (`locate`, `forms`), so there is no projection in TypeScript. If you add a format, `ParsePoint` must read what `Forms` writes, because `TestForms` compares them.

## Coverage

- The server sends only the path loss and the elevation for isotropic antennas (`web/cover.go`). The browser adds the antenna, power and threshold in a shader, so a turn of the antenna needs no calculation.
- A map has only the excess loss, and the browser adds free space and gas for each pixel. The step of the values depends on the map (`excessStep`): 0.6 dB for the first look, 0.02 dB after a zoom. Do not send larger steps, and not the complete loss: on open land the loss changes by 0.6 dB in 100 m or more, so the edges of the colours became large squares. The cuts of the antennas have steps of 0.01 dB for the same reason.
- A plan has many sectors. `Coverage` has one `Grid` for each different path loss, and sectors on the same mast share it. The shader keeps the largest margin of all sectors (`gl.MAX`) and then paints the classes. `coverGrid.join` does the same for files, and `TestPlan` compares it with links.
- Drafts (`off`) keep their grids in the browser, but nothing else uses them.
- The formula for azimuth, tilt and skew is in `link.Mounted` and in `map/coverage.ts` (shader and `shares`). Change all of them together. The code of the elevation is in `angleCode` (`web/cover.go`) and `elevation` (`coverage.ts`). The colours of the classes are in `palette.ts` and `export.go`, and the rules of the smooth scales are in `palette.ts` and `paint.go`. `TestSector` compares the map, the export and `link.Evaluate`.
- The profile of each path has 800 samples for the usual map, 2000 for a detail map (after a zoom) and 3000 for a file. If they would be 4 m apart or more, the profile comes from sketches (`ridgeline/sketch.go`) with a sample each 4 m. Do not use larger distances: they miss obstacles, and the result is up to 4 dB too good.
- On the screen, paths of 2 km or more read the relief, and the sketches in the first 1000 m and the last 150 m (`worker.long`). Up to 8 km they also read the sketches at each place where an object can come near the ray, because in flat land single houses decide the result. `link/verify_test.go` compares this with exact profiles. A circle of 50 km needs 1 to 2 s and not minutes. The number of places does not depend on the radius, so 200 km (`mostRadius` is 250 km) need only 4 times more. The first two maps, and all maps above `roughRadius`, use the relief also at the receivers (`Area.Rough`). Then the answer has `rough`, and the browser asks for a detail map at each zoom. Files use the careful profiles of `worker.long` for all lengths (`Area.Careful`): as good as reading all blocks, but up to 7 times faster.
- Grids with a different number of samples, or with and without `Rough`, must not mix, because the errors are different. The steps of detail maps are the usual step divided by 2, 4, 8 and so on, so the server uses places again.
- The browser keeps the finished detail maps of each `Grid` up to `MOST_PLACES`, and `Coverage.recall` shows one again after a zoom or a movement. The session on the server keeps its last grids too, so a new detail map calculates only new places. The messages also have only the new places (`sendCover`, `map/rows.ts`): the browser copies the others from a map that it has.
- The shader changes the largest margin, signal or signal-to-noise ratio to a number from 1 to 255, and `Paint.ramp` has the colours. `Coverage.probe` reads the same maps for the values under the pointer.
- A complete map decides where the data ends. Do not show a coarser map there, because its large places go over the edge.
- `link.Cover` calculates squares of 4 to 8 places, not complete rows. Neighbouring paths use the same blocks, so each block is decoded few times. Measure long maps (15 km) after a change here.
- Rooms in `web.Server` limit the calculations at the same time. The first coarse map has its own room, so it does not wait for the long calculations of other users. A call that waits sends the progress -1.

## Release

A tag `vX.Y.Z` starts `.github/workflows/release.yml`: programs for Linux and macOS, Debian packages, a Docker image on ghcr.io and the release. The version goes into `main.version`, and from there to the command line, the server and the About window. The Debian package runs the server as the user `clearhop` with the data in `/var/lib/clearhop`.

## Known limits

- P.2001 has no reference program in the tests, only limits, trends and a comparison with P.1812. P.1812 agrees with Py1812 to 0.02 dB.
- P.833 has no data above 30 GHz, and its limit for a site in the woods comes from 0.1 to 2.1 GHz.
- P.530 multipath uses the method for quick planning, because the roughness map is not installed.
- Coverage calculates with isotropic antennas and adds the pattern later. P.2001 uses the antenna gains for troposcatter, so its coverage is an approximation there.
- GLO-30 is a surface model, so the margin outside the border has trees and buildings in the terrain height. It is also too low at sharp peaks: 30 to 50 m in the Tatra Mountains.
- Coverage does not calculate interference between sectors.
- A profile has no width, so a tower or another narrow object near a mast gives a shadow that is too deep (15 to 20 dB at 145 MHz, 5 to 15 dB at 5.8 GHz), in a sector of some degrees.
- For clients in the woods, coverage at 5.8 GHz is approximately 5 dB too good. In flat land, it is 1 to 2 dB too good at more than 8 km.
- Power lines and other thin objects are not in the data.
