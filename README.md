# clearhop

RF planner for Poland: point-to-point links and sector coverage from 30 MHz to 100 GHz, on the lidar data of GUGiK (terrain, buildings and trees with a 1 m grid). It runs as one program with a map in the browser, and works offline after you get the data.

Designed by Marek Wajdzik SP9UP.

![Sector coverage with a client and the terrain profile of its path](docs/screenshot.webp)

## Install

All files are on the [releases page](https://github.com/consi/clearhop/releases/latest), for `amd64` and `arm64`.

**Debian, Ubuntu**

```sh
sudo apt install ./clearhop_1.2.3_amd64.deb
```

The package starts the server at <http://127.0.0.1:8080>. The data is in `/var/lib/clearhop` and belongs to the user `clearhop`, so become this user before you get data:

```sh
sudo -iu clearhop
clearhop doctor fetch county:1404
```

To open the server for other computers, set `CLEARHOP_LISTEN=:8080` in `/etc/default/clearhop` and run `sudo systemctl restart clearhop`.

**Docker**

```sh
docker run -d --name clearhop -p 127.0.0.1:8080:8080 -v clearhop:/data ghcr.io/consi/clearhop
docker exec -it clearhop clearhop doctor fetch county:1404
```

**macOS, Linux**

```sh
tar xzf clearhop_1.2.3_darwin_arm64.tar.gz
xattr -d com.apple.quarantine clearhop    # only macOS, after a download with a browser
./clearhop doctor fetch county:1404
./clearhop web --open
```

The data goes to `~/.local/share/clearhop`. Use `--data DIR` or `CLEARHOP_DATA` for another place.

## Get the data

Find your area, look at the size, and get it:

```sh
clearhop doctor areas gostynin                   # shows county:1404
clearhop doctor fetch county:1404 --dry-run
clearhop doctor fetch county:1404
```

An area is a `voivodeship:`, `county:` or `municipality:`, a circle such as `52.43,19.46+15km` or `JO92RK+15km`, or `poland`. A name also works, with or without quotes: `clearhop doctor fetch Góra Kalwaria`. If a name has more than one match, the program shows their keys. A locator needs a radius, and its first and last pairs are letters (`KO02OA`, not `KO020A`). You can stop at any time, and the same command continues. The first `fetch` also gets the climate maps from the ITU.

GUGiK sends only approximately 1 MB/s, so start with one county. After the conversion, 1 km² needs approximately 40 KB (all of Poland: 13 GB).

## Share the data with friends

The download and conversion can take hours, but the result is small. One person exports it, and the others import it in a moment:

```sh
clearhop doctor export mazowieckie.rlef voivodeship:mazowieckie
clearhop doctor import mazowieckie.rlef
```

The file can also be on a web server. Import then reads only the areas that you ask for:

```sh
clearhop doctor import --peek https://example.org/poland.rlef        # what is in the file
clearhop doctor import https://example.org/poland.rlef county:1404
```

Imported and fetched data goes together, and the better survey stays. The file also has the climate values from the ITU maps. Before you publish it, make sure that you have the right to do so.

## Take care of the data

| Command | Use |
|---|---|
| `clearhop doctor` | Examine the data, and see what to do next |
| `doctor update` | Get newer surveys, or continue with `--resume` |
| `doctor verify` | Check all files |
| `doctor inspect` | Show what is on the disk |
| `doctor remove AREA` | Delete an area |

The server can run at the same time. It finds the changes without a restart. `import` and `export` also work during a `fetch`. `--help` describes all options.

## Use the map

- **Link** (`l`): select two points. Each site has its own height, gain, power and cable loss. The buttons set usual values for a band, and FM, AM, SSB or CW. Export: KML, CSV, GeoJSON.
- **Coverage** (`s`): put one or many sectors on the map, on the same mast or on new ones. Each sector has its own antenna, azimuth, tilt, height, power and frequency. The map shows the best sector for each place. Load antennas from MSI Planet (`.msi`, `.pln`) or NSMA/TIA-804 (`.adf`) files.
  - A client uses the best sector, or the one that you select for it.
  - A sector without its mark is a draft: it stays in the plan, but the calculations ignore it. On the map, press the number of the selected sector to switch it.
  - Move the pointer over the coverage to read the signal, the signal-to-noise ratio and the margin. Press a place to keep its values on the map. This is not a client. Press the mark to remove it.
  - The summary shows the covered area and the number of covered buildings. A building in the reach of two sectors counts one time. The number is an estimate from the elevation data: buildings that touch each other count as one, and large sheds count too.
  - Under "Colours", the map shows a smooth scale of the margin, the signal or the signal-to-noise ratio, or classes of the margin. You can change the limits and the colours, and save your own palettes. KMZ and PNG files have the same colours.
  - Typical antennas: sectors, omnidirectional antennas, a dipole, a ground plane, Yagis and an isotropic antenna. The Yagis have horizontal elements. For vertical ones, set the skew to 90°.
  - Export: KMZ, GeoTIFF, PNG, CSV. The map does not calculate interference between sectors.
- **Positions:** you can write or paste the position of each site, mast and client, and copy it in the format that you select. The search reads the same formats: degrees (`52.4321, 19.4621`, `52°25'55.56"N 19°27'43.56"E`), EPSG:2180, PL-2000, UTM, a Maidenhead locator (`JO92RK`), or an address from Google Maps or OpenStreetMap.
- **Antenna files** stay in your browser. Under "Loaded files", you can give them another name or remove them.
- **Models:** ITU-R P.530, P.1812 and P.2001, with P.833 for trees.
- **Trees in the calculation:** "Real" uses the smaller loss of two ways, over the trees or through them. "Solid" makes them obstacles like the ground, and "None" ignores them. The layer "Trees and buildings" changes only the picture.

Many users can work with one server. Their settings and plans stay in their browsers. **The server has no passwords**, so use it in your own network or behind a proxy that checks the users and passes WebSockets and the `Host` header.

## Development

[mise](https://mise.jdx.dev) installs Go, Node and the other tools:

```sh
mise install
mise run build      # the program, with the frontend in it
mise run test       # lint, Go tests and frontend tests
mise tasks          # all commands
```

For work on the frontend, use `mise run web` and `mise run dev` in two terminals.

Formats: [tiles and export files](ridgeline/FORMAT.md), [map tiles](ridgeline/view/FORMAT.md), [messages](web/PROTOCOL.md). A tag `vX.Y.Z` makes a release.

## License

[MIT](LICENSE). The data has its own terms: GUGiK (terrain, BDOT10k, PRG), ITU-R (climate), and Copernicus GLO-30 outside the border: © DLR e.V. 2010-2014 and © Airbus Defence and Space GmbH 2014-2018, provided under COPERNICUS by the European Union and ESA; all rights reserved. Libraries and font: [THIRD_PARTY.txt](packaging/THIRD_PARTY.txt).
