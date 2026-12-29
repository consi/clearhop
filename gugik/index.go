// Package gugik gets lidar elevation data from the public services of GUGiK and builds ridgeline tiles from it.
package gugik

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/consi/clearhop/remote"
	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

const userAgent = "clearhop/0.1"

// datumSigma is the error in cm that the conversion from KRON86 to EVRF2007 adds. It is the RMS difference that stays after
// the official correction, measured on six sheets that exist in both systems.
const datumSigma = 9

// Raster is one downloadable file: terrain (NMT) or surface (NMPT).
type Raster struct {
	URL    string `json:"url"`
	StepCM int    `json:"step_cm"`
	Sigma  int    `json:"sigma_cm"`
}

// Sheet is a terrain and surface pair from one survey.
type Sheet struct {
	ID      string           `json:"id"` // map sheet number
	KRON    bool             `json:"kron86,omitempty"`
	Year    int              `json:"year"`
	Report  string           `json:"report"` // survey number at GUGiK
	Full    bool             `json:"full"`   // the survey fills the sheet
	Bounds  ridgeline.Bounds `json:"bounds"`
	Terrain Raster           `json:"terrain"`
	Surface Raster           `json:"surface"`
	// Counties has the TERYT codes of the counties that the sheet touches. It selects the land cover packages.
	Counties []string `json:"counties,omitempty"`
}

// Key identifies the survey of a sheet.
func (s *Sheet) Key() string {
	h := "E"
	if s.KRON {
		h = "K"
	}
	return fmt.Sprintf("%s@%d%s/%s", s.ID, s.Year, h, s.Report)
}

// Source returns the description that goes into the tiles.
func (s *Sheet) Source() ridgeline.Source {
	o := ridgeline.Source{Kind: ridgeline.LidarEVRF, Year: s.Year, StepCM: max(s.Terrain.StepCM, s.Surface.StepCM), SigmaTerrain: s.Terrain.Sigma, SigmaSurface: s.Surface.Sigma, ID: s.Report, License: "GUGiK"}
	if s.KRON {
		o.Kind, o.SigmaDatum = ridgeline.LidarKRON, datumSigma
	}
	return o
}

// better reports whether a is the better source. New surveys in EVRF2007 come before the old KRON86 surveys, because trees
// grow and because no height conversion is necessary. Then the smaller error wins, then the newer survey.
func better(a, b *Sheet) bool {
	if a.KRON != b.KRON {
		return !a.KRON
	}
	sa, sb := max(a.Terrain.Sigma, a.Surface.Sigma), max(b.Terrain.Sigma, b.Surface.Sigma)
	if sa != sb {
		return sa < sb
	}
	if a.Year != b.Year {
		return a.Year > b.Year
	}
	return a.Report < b.Report
}

// Client talks to the GUGiK services.
type Client struct {
	HTTP  *http.Client
	Base  string // address of the index services
	Cover string // address of the BDOT10k packages
	DEM   string // address of Copernicus DEM GLO-30

	Index    string                // directory that keeps the answers of the sheet index for indexAge; nothing = do not keep them
	Fresh    bool                  // do not use the kept answers
	Progress func(done, total int) // of Sheets and CoverVersions, from one goroutine at a time; can be nil
}

// indexAge is the time in which an answer of the sheet index is good enough. GUGiK adds surveys some times in a month.
const indexAge = 24 * time.Hour

// indexWorkers is the number of questions at the same time.
const indexWorkers = 6

// NewClient returns a client with sensible timeouts.
func NewClient() *Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost, t.ResponseHeaderTimeout = 16, 90*time.Second
	return &Client{HTTP: &http.Client{Transport: t}, Base: "https://mapy.geoportal.gov.pl/wss/service/PZGIK/", Cover: "https://opendata.geoportal.gov.pl/bdot10k/schemat2021/SHP/", DEM: "https://copernicus-dem-30m.s3.amazonaws.com/"}
}

type series struct {
	surface, kron bool
	from, to      int
}

func (s series) layer(year int) (service, layer string) {
	p, l, h := "NumerycznyModelTerenu", "SkorowidzNMT", "EVRF2007"
	if s.surface {
		p, l = "NumerycznyModelPokryciaTerenu", "SkorowidzNMPT"
	}
	if s.kron {
		h = "KRON86"
	}
	return p + h + "/WFS/Skorowidze", l + strconv.Itoa(year)
}

type feature struct {
	ID     string `xml:"godlo"`
	Step   string `xml:"char_przestrz"`
	Sigma  string `xml:"blad_sr_wys"`
	Full   string `xml:"czy_ark_wypelniony"`
	Report string `xml:"nr_zglosz"`
	Format string `xml:"format"`
	CRS    string `xml:"uklad_xy"`
	Origin string `xml:"zrodlo_danych"`
	URL    string `xml:"url_do_pobrania"`
	Lower  string `xml:"boundedBy>Envelope>lowerCorner"`
	Upper  string `xml:"boundedBy>Envelope>upperCorner"`

	year          int
	surface, kron bool
}
type collection struct {
	XMLName xml.Name
	Members []struct {
		F feature `xml:",any"`
	} `xml:"member"`
	Exception string `xml:"Exception>ExceptionText"`
}

const pageSize = 1000

// Sheets returns all usable lidar pairs that touch b, the best survey first for each sheet number.
func (c *Client) Sheets(ctx context.Context, b ridgeline.Bounds) (map[string][]Sheet, error) {
	type job struct {
		s    series
		year int
		b    ridgeline.Bounds
	}
	if c.Index != "" {
		cleanIndex(c.Index)
	}
	last := time.Now().Year()
	var jobs []job
	for _, s := range []series{{false, false, 2018, last}, {true, false, 2019, last}, {false, true, 2010, 2019}, {true, true, 2010, 2019}} {
		for y := s.from; y <= s.to; y++ {
			// large areas are split, so that one answer stays small
			for e := b.MinE; e < b.MaxE || e == b.MinE; e += 80000 {
				for n := b.MinN; n < b.MaxN || n == b.MinN; n += 80000 {
					jobs = append(jobs, job{s, y, ridgeline.Bounds{MinE: e, MinN: n, MaxE: min(e+80000, b.MaxE), MaxN: min(n+80000, b.MaxN)}})
				}
			}
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var mu sync.Mutex
	seen := map[string]bool{}
	var all []feature
	done := 0
	ch := make(chan job)
	var wg sync.WaitGroup
	for range indexWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				f, err := c.features(ctx, j.s, j.year, j.b)
				if err != nil {
					cancel(err)
					return
				}
				mu.Lock()
				for _, x := range f {
					if !seen[x.URL] {
						seen[x.URL] = true
						all = append(all, x)
					}
				}
				done++
				c.progress(done, len(jobs))
				mu.Unlock()
			}
		}()
	}
loop:
	for _, j := range jobs {
		select {
		case ch <- j:
		case <-ctx.Done():
			break loop
		}
	}
	close(ch)
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	m, err := poland.Borders()
	if err != nil {
		return nil, err
	}
	o := pairs(all)
	for _, l := range o {
		var codes []string
		for _, u := range m.UnitsIn(l[0].Bounds) {
			if k := u.Code[:4]; len(codes) == 0 || codes[len(codes)-1] != k {
				codes = append(codes, k)
			}
		}
		sort.Strings(codes)
		for i := range l {
			l[i].Counties = slices.Compact(codes)
		}
	}
	return o, nil
}

func (c *Client) progress(done, total int) {
	if c.Progress != nil {
		c.Progress(done, total)
	}
}

// features returns the sheets of one year, from the kept answers if they are new. A problem of the disk is not important here.
func (c *Client) features(ctx context.Context, s series, year int, b ridgeline.Bounds) (o []feature, err error) {
	file := ""
	if c.Index != "" {
		svc, layer := s.layer(year)
		key := sha256.Sum256(fmt.Appendf(nil, "%s%s %s %.0f,%.0f,%.0f,%.0f", c.Base, svc, layer, b.MinE, b.MinN, b.MaxE, b.MaxN))
		file = filepath.Join(c.Index, fmt.Sprintf("%x.json.gz", key[:12]))
		if !c.Fresh && readIndex(file, &o) == nil {
			return mark(o, s, year), nil
		}
	}
	if o, err = c.ask(ctx, s, year, b); err == nil && file != "" {
		writeIndex(file, o)
	}
	return mark(o, s, year), err
}

// mark adds the values that are not in the answer.
func mark(l []feature, s series, year int) []feature {
	for i := range l {
		l[i].year, l[i].surface, l[i].kron = year, s.surface, s.kron
	}
	return l
}

func readIndex(file string, o *[]feature) error {
	i, err := os.Stat(file)
	if err != nil {
		return err
	}
	if age := time.Since(i.ModTime()); age < 0 || age > indexAge {
		return errors.New("too old")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return err
	}
	var l []feature
	if err := json.NewDecoder(z).Decode(&l); err != nil {
		return err
	}
	*o = l
	return nil
}

func writeIndex(file string, l []feature) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if errors.Join(json.NewEncoder(z).Encode(l), z.Close()) == nil {
		ridgeline.WriteFileAtomic(file, b.Bytes())
	}
}

// cleanIndex deletes the answers that are too old.
func cleanIndex(dir string) {
	l, _ := os.ReadDir(dir)
	for _, x := range l {
		if i, err := x.Info(); err == nil && i.Mode().IsRegular() && strings.HasSuffix(x.Name(), ".json.gz") && time.Since(i.ModTime()) > indexAge {
			os.Remove(filepath.Join(dir, x.Name()))
		}
	}
}

func (c *Client) ask(ctx context.Context, s series, year int, b ridgeline.Bounds) (o []feature, err error) {
	svc, layer := s.layer(year)
	for start := 0; ; start += pageSize {
		q := url.Values{"SERVICE": {"WFS"}, "VERSION": {"2.0.0"}, "REQUEST": {"GetFeature"}, "TYPENAMES": {"gugik:" + layer}, "COUNT": {strconv.Itoa(pageSize)}, "STARTINDEX": {strconv.Itoa(start)},
			"BBOX": {fmt.Sprintf("%.0f,%.0f,%.0f,%.0f,urn:ogc:def:crs:EPSG::2180", b.MinN, b.MinE, b.MaxN, b.MaxE)}}
		var page collection
		err := retry(ctx, 5, func() error {
			page = collection{}
			body, err := c.get(ctx, c.Base+svc+"?"+q.Encode())
			if err != nil {
				return err
			}
			defer body.Close()
			if err := xml.NewDecoder(io.LimitReader(body, 256<<20)).Decode(&page); err != nil {
				return err
			}
			// A server under maintenance can answer with a web page. That must not look like "no surveys".
			if n := page.XMLName.Local; n != "FeatureCollection" && n != "ExceptionReport" {
				return fmt.Errorf("the server sent <%s> and not a sheet index", n)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("sheet index %s: %w", layer, err)
		}
		if page.Exception != "" {
			if strings.Contains(page.Exception, "doesn't exist") { // no surveys in this year yet
				return o, nil
			}
			return nil, fmt.Errorf("sheet index %s: %s", layer, strings.TrimSpace(page.Exception))
		}
		for _, m := range page.Members {
			o = append(o, m.F)
		}
		if len(page.Members) < pageSize {
			return o, nil
		}
	}
}

type statusError struct {
	code int
	url  string
}

func (e *statusError) Error() string { return fmt.Sprintf("HTTP %d for %s", e.code, e.url) }

// ErrMissing tells that the server does not have a file that is in the sheet index.
var ErrMissing = errors.New("the server does not have the file")

func (e *statusError) Is(target error) bool {
	return target == ErrMissing && (e.code == http.StatusNotFound || e.code == http.StatusGone)
}

// final reports whether the server refuses a request, so that a new attempt gives the same answer.
func (e *statusError) final() bool {
	return e.code >= 400 && e.code < 500 && e.code != http.StatusTooManyRequests
}

func (c *Client) get(ctx context.Context, u string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	r, err := remote.Do(c.HTTP, req, stallLimit)
	if err != nil {
		return nil, err
	}
	// The index sends status 400 for a layer that does not exist, with an explanation in XML.
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusBadRequest {
		r.Body.Close()
		return nil, &statusError{r.StatusCode, u}
	}
	return r.Body, nil
}

// retry calls f until it succeeds, waiting longer each time. Client errors (4xx) and errors of the local
// disk are final.
func retry(ctx context.Context, n int, f func() error) (err error) {
	for i := range n {
		if err = f(); err == nil || ctx.Err() != nil || remote.LocalError(err) {
			return err
		}
		if s, ok := errors.AsType[*statusError](err); ok && s.final() {
			return err
		}
		if i == n-1 {
			break
		}
		select {
		case <-time.After(time.Duration(i+1) * retryDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

var retryDelay = 3 * time.Second

func number(s string) float64 {
	f := strings.Fields(strings.ReplaceAll(s, ",", "."))
	if len(f) == 0 {
		return math.NaN()
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return math.NaN()
	}
	return v
}

// pairs joins terrain and surface files of the same survey. Only lidar with a grid of 1 m or finer is accepted.
func pairs(all []feature) map[string][]Sheet {
	type half struct{ asc, zip *feature }
	type key struct {
		id, report string
		year       int
		kron       bool
	}
	m := map[key]*[2]half{}
	for i := range all {
		f := &all[i]
		st := number(f.Step)
		if !strings.HasPrefix(f.Origin, "Skan") || !(st > 0 && st <= 1) || f.CRS != "PL-1992" || !(number(f.Sigma) >= 0) {
			continue
		}
		k := key{f.ID, f.Report, f.year, f.kron}
		if m[k] == nil {
			m[k] = &[2]half{}
		}
		h := &m[k][b2i(f.surface)]
		switch {
		case strings.HasPrefix(f.Format, "ARC") && strings.HasSuffix(f.URL, ".asc"):
			h.asc = f
		case strings.Contains(f.Format, "XYZ") && strings.HasSuffix(f.URL, ".zip"):
			h.zip = f // the same grid, less than half the size
		}
	}
	o := map[string][]Sheet{}
	for k, h := range m {
		pick := func(h half) *feature {
			if h.zip != nil {
				return h.zip
			}
			return h.asc
		}
		t, s := pick(h[0]), pick(h[1])
		if t == nil || s == nil {
			continue
		}
		b, ok := envelope(t)
		if !ok {
			continue
		}
		file := func(f *feature) Raster {
			return Raster{f.URL, int(math.Round(number(f.Step) * 100)), max(1, int(math.Round(number(f.Sigma)*100)))}
		}
		o[k.id] = append(o[k.id], Sheet{ID: k.id, KRON: k.kron, Year: k.year, Report: k.report, Full: t.Full == "TAK" && s.Full == "TAK", Bounds: b, Terrain: file(t), Surface: file(s)})
	}
	for _, l := range o {
		sort.Slice(l, func(i, j int) bool { return better(&l[i], &l[j]) })
	}
	return o
}
func envelope(f *feature) (b ridgeline.Bounds, ok bool) {
	lo, hi := strings.Fields(f.Lower), strings.Fields(f.Upper)
	if len(lo) != 2 || len(hi) != 2 {
		return
	}
	b = ridgeline.Bounds{MinE: number(lo[1]), MinN: number(lo[0]), MaxE: number(hi[1]), MaxN: number(hi[0])} // axis order: north, east
	return b, b.MaxE > b.MinE && b.MaxN > b.MinN && b.MaxE-b.MinE < 20000 && b.MaxN-b.MinN < 20000
}
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Choose keeps the best survey of a sheet. Weaker surveys stay only to fill the holes of a survey that is not complete.
func Choose(l []Sheet) []Sheet {
	for i := range l {
		if l[i].Full {
			return l[:i+1]
		}
	}
	return l
}

// coverURL returns the address of a land cover package.
func (c *Client) coverURL(county string) string {
	return c.Cover + county[:2] + "/" + county + "_SHP.zip"
}

// CoverVersions asks for the date of the land cover package of each county.
func (c *Client) CoverVersions(ctx context.Context, counties []string) (map[string]string, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	o := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	room := make(chan struct{}, indexWorkers)
	for _, k := range counties {
		select {
		case room <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-room }()
			date, err := c.coverDate(ctx, k)
			if err != nil {
				cancel(fmt.Errorf("land cover of county %s: %w", k, err))
				return
			}
			mu.Lock()
			defer mu.Unlock()
			o[k] = date
			c.progress(len(o), len(counties))
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return o, nil
}

func (c *Client) coverDate(ctx context.Context, county string) (date string, err error) {
	err = retry(ctx, 5, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.coverURL(county), nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", userAgent)
		r, err := c.HTTP.Do(req)
		if err != nil {
			return err
		}
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			return &statusError{r.StatusCode, c.coverURL(county)}
		}
		d, err := http.ParseTime(r.Header.Get("Last-Modified"))
		if err != nil {
			return fmt.Errorf("%s has no date", c.coverURL(county))
		}
		date = d.UTC().Format("20060102T150405")
		return nil
	})
	return date, err
}
