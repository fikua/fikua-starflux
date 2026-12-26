//go:build acceptance

package acceptance

import (
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"codeberg.org/astrogo/fitsio"
)

const syntheticExposure = 60 * time.Second

// syntheticSeries is a made-up night where the depth of the transit is known.
type syntheticSeries struct {
	dir    string
	target xy
	comps  []xy
	start  []time.Time // start of the exposure of each frame
	tr     transit
}

// newSyntheticSeries writes 100 frames with photon and read noise, a field
// that drifts about 12 px, changes in the transparency of the sky, and a
// transit of the given depth in magnitudes. The seed is fixed, so the frames
// are always the same.
func newSyntheticSeries(t *testing.T, depth float64) syntheticSeries {
	t.Helper()
	const (
		w, h      = 320, 260
		frames    = 100
		cadence   = 150 * time.Second
		sky       = 400.0 // electrons per pixel
		readNoise = 8.0   // electrons
		sigma     = 1.6   // width of the stars, px
	)
	type star struct{ x, y, flux float64 }
	stars := []star{ // the first is the target, the next three the comparisons
		{150, 130, 330000}, {85, 90, 420000}, {225, 165, 380000}, {110, 195, 350000},
		{205, 70, 90000}, {60, 150, 60000}, {255, 110, 45000}, {170, 210, 30000}, {130, 55, 25000},
	}
	s := syntheticSeries{dir: t.TempDir(), target: xy{stars[0].x, stars[0].y}}
	for _, c := range stars[1:4] {
		s.comps = append(s.comps, xy{c.x, c.y})
	}

	first := time.Date(2026, 3, 10, 21, 0, 0, 0, time.UTC)
	mid := time.Duration(frames-1) * cadence / 2
	const bottom, outside = 45 * time.Minute, 65 * time.Minute // half durations
	days := func(d time.Duration) float64 { return d.Hours() / 24 }
	s.tr = transit{
		mid:         julianDate(first.Add(mid + syntheticExposure/2)),
		bottomHalf:  days(bottom),
		outsideHalf: days(outside),
	}

	rng := rand.New(rand.NewSource(7))
	for i := range frames {
		at := time.Duration(i) * cadence
		progress := float64(i) / (frames - 1)
		dx := 10*progress + 0.3*rng.NormFloat64()
		dy := -7*progress + 0.3*rng.NormFloat64()
		if i == 0 {
			dx, dy = 0, 0 // the positions are given on the first image
		}
		transparency := 0.95 + 0.05*math.Sin(9*progress)

		// 1 at the bottom of the transit, 0 outside, a straight slope between.
		from := (at - mid).Abs()
		eclipse := math.Min(1, math.Max(0, float64(outside-from)/float64(outside-bottom)))

		electrons := make([]float64, w*h)
		for p := range electrons {
			electrons[p] = sky
		}
		for n, st := range stars {
			flux := st.flux * transparency
			if n == 0 {
				flux *= math.Pow(10, -0.4*depth*eclipse)
			}
			cx, cy := st.x+dx, st.y+dy
			for y := int(cy) - 12; y <= int(cy)+12; y++ {
				for x := int(cx) - 12; x <= int(cx)+12; x++ {
					electrons[y*w+x] += flux * pixelShare(float64(x)-cx, sigma) * pixelShare(float64(y)-cy, sigma)
				}
			}
		}
		pixels := make([]int32, w*h)
		for p, e := range electrons {
			// Photon noise is Gaussian at these levels.
			pixels[p] = int32(math.Round(e + math.Sqrt(e+readNoise*readNoise)*rng.NormFloat64()))
		}
		start := first.Add(at)
		s.start = append(s.start, start)
		writeFITS(t, filepath.Join(s.dir, fmt.Sprintf("s_%03d.fits", i)), w, h, pixels, start)
	}
	return s
}

// pixelShare is the part of a Gaussian of unit area that falls in the pixel
// centred at distance d.
func pixelShare(d, sigma float64) float64 {
	k := sigma * math.Sqrt2
	return (math.Erf((d+0.5)/k) - math.Erf((d-0.5)/k)) / 2
}

func julianDate(t time.Time) float64 {
	return 2440587.5 + float64(t.UnixMilli())/86400000
}

func writeFITS(t *testing.T, path string, w, h int, pixels []int32, start time.Time) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	file, err := fitsio.Create(f)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	img := fitsio.NewImage(32, []int{w, h})
	defer img.Close()
	err = img.Header().Append(
		fitsio.Card{Name: "DATE-OBS", Value: start.Format("2006-01-02T15:04:05"), Comment: "start of exposure, UTC"},
		fitsio.Card{Name: "EXPTIME", Value: syntheticExposure.Seconds(), Comment: "seconds"},
		fitsio.Card{Name: "INSTRUME", Value: "Synthetic", Comment: "not a real observation"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := img.Write(pixels); err != nil {
		t.Fatal(err)
	}
	if err := file.Write(img); err != nil {
		t.Fatal(err)
	}
}
