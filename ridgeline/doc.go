// Package ridgeline reads and writes the Ridgeline elevation format (LPB1). The format stores terrain heights and obstacle
// heights on a 1 m grid. It is made for radio line-of-sight calculations. It also stores administrative
// boundaries and climate values.
//
// The file FORMAT.md in this directory is the specification of the format.
//
// # Reading
//
// A [Store] is a directory of tiles. It memory-maps files on demand, keeps a bounded number open and a bounded cache of
// decoded blocks. A Store is safe for concurrent use. Each goroutine takes its own [Cursor], which owns all scratch memory:
//
//	st, err := ridgeline.Open(dir, ridgeline.Options{})
//	defer st.Close()
//	c := st.Cursor()
//	defer c.Close()
//	for s, err := range c.Profile(ctx, a, b, 1) { ... }   // stream along a path
//	for b, err := range c.Blocks(ctx, bounds) { ... }     // stream over an area
//	v, err := c.Clearance(ctx, path)                      // clear / blocked / uncertain, usually ~1 block decoded
//
// Streams are Go iterators. They hold no goroutines, so leaving a loop early releases everything. Values passed to the loop
// body are valid only until the next step, unless stated otherwise.
//
// # Coordinates
//
// Horizontal coordinates are metres in EPSG:2180 (PUWG 1992), heights are centimetres in EVRF2007 (EPSG:9651).
package ridgeline
