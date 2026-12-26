package bench

import (
	"errors"
	"math"
	"math/rand/v2"
	"sync"

	"github.com/fikua/fikua-starflux/internal/config"
	"github.com/fikua/fikua-starflux/internal/fits"
	"github.com/fikua/fikua-starflux/internal/tracking"
)

// The synthetic series imitates an ordinary night: 120 one-minute frames,
// photon and read noise, a drifting field, changing transparency and a
// box-shaped transit of known depth.
const (
	syntheticDepth  = 0.020 // magnitudes
	syntheticFrames = 120
	syntheticSize   = 200 // pixels
	syntheticStart  = 2460000.5
	syntheticHours  = 0.8 // transit duration
	syntheticSeeds  = 5
)

type syntheticStar struct {
	x, y, flux float64 // flux in electrons per frame
}

// syntheticTransit reports the worst depth error over several noise
// realizations, so that one lucky draw cannot hide a regression.
func syntheticTransit() ([]Metric, error) {
	depthErrors := make([]float64, syntheticSeeds)
	errs := make([]error, syntheticSeeds)
	var wg sync.WaitGroup
	for seed := range depthErrors {
		wg.Go(func() {
			series, target, comps := syntheticSeries(uint64(seed + 1))
			points := measure(series, target, comps, config.Default())
			middle := syntheticStart + float64(syntheticFrames)/2/1440
			depth := transitDepth(points, syntheticHours, func(jd float64) float64 { return (jd - middle) * 24 })
			depthErrors[seed] = math.Abs(depth - syntheticDepth)
			errs[seed] = enoughMeasured("synthetic transit", len(points), len(series))
		})
	}
	wg.Wait()
	return []Metric{{Name: SyntheticDepthError, Value: worst(depthErrors)}}, errors.Join(errs...)
}

// worst is the largest value, or NaN if any value is NaN.
func worst(values []float64) float64 {
	w := 0.0
	for _, v := range values {
		w = math.Max(w, v)
	}
	return w
}

func syntheticSeries(seed uint64) (series []*fits.Image, target tracking.Star, comps []tracking.Star) {
	rng := rand.New(rand.NewPCG(seed, 0))
	stars := []syntheticStar{
		{100, 100, 200000}, // the target
		{60, 130, 260000}, {145, 70, 180000}, {130, 150, 220000},
	}
	middle := syntheticStart + float64(syntheticFrames)/2/1440
	for i := range syntheticFrames {
		jd := syntheticStart + float64(i)/1440
		progress := float64(i) / syntheticFrames
		dx := 12*progress + 0.3*rng.NormFloat64()
		dy := -8*progress + 0.3*rng.NormFloat64()
		transparency := 1 - 0.15*progress + 0.02*rng.NormFloat64()
		sigma := 1.5 + 0.2*math.Sin(8*progress) // changing focus

		img := &fits.Image{W: syntheticSize, H: syntheticSize, JD: jd, Included: true, Pixels: make([]float64, syntheticSize*syntheticSize)}
		const sky, readNoise, bias = 300.0, 8.0, 1000.0
		for p := range img.Pixels {
			img.Pixels[p] = sky
		}
		for k, s := range stars {
			flux := s.flux * transparency
			if k == 0 && math.Abs(jd-middle)*24 < syntheticHours/2 {
				flux *= math.Pow(10, -0.4*syntheticDepth)
			}
			addStar(img, s.x+dx, s.y+dy, flux, sigma)
		}
		for p, electrons := range img.Pixels {
			img.Pixels[p] = math.Round(bias + electrons + math.Sqrt(electrons+readNoise*readNoise)*rng.NormFloat64())
		}
		series = append(series, img)
	}
	for _, s := range stars[1:] {
		comps = append(comps, tracking.Star{Name: "C", X: s.x, Y: s.y})
	}
	return series, tracking.Star{Name: "T", X: stars[0].x, Y: stars[0].y}, comps
}

// addStar adds a Gaussian star of the given total flux, integrated over
// each pixel, so the exact flux does not depend on the sub-pixel position.
func addStar(img *fits.Image, cx, cy, flux, sigma float64) {
	fraction := func(pixel int, center float64) float64 {
		scale := 1 / (sigma * math.Sqrt2)
		return (math.Erf((float64(pixel)+0.5-center)*scale) - math.Erf((float64(pixel)-0.5-center)*scale)) / 2
	}
	reach := int(math.Ceil(8 * sigma))
	for y := max(0, int(cy)-reach); y <= min(img.H-1, int(cy)+reach); y++ {
		for x := max(0, int(cx)-reach); x <= min(img.W-1, int(cx)+reach); x++ {
			img.Pixels[y*img.W+x] += flux * fraction(x, cx) * fraction(y, cy)
		}
	}
}
