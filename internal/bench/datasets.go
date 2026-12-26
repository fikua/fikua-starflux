package bench

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/fikua/fikua-starflux/internal/config"
	"github.com/fikua/fikua-starflux/internal/fits"
	"github.com/fikua/fikua-starflux/internal/photometry"
	"github.com/fikua/fikua-starflux/internal/timeseries"
	"github.com/fikua/fikua-starflux/internal/tracking"
)

const (
	fotoDifFrames = 108
	hatP32Frames  = 142
)

// measure returns the light curve of target, using the app's own path.
func measure(series []*fits.Image, target tracking.Star, comps []tracking.Star, cfg config.Config) []timeseries.Point {
	result := tracking.MeasureSeries(series, target, comps, cfg)
	points, _ := timeseries.SeriesWithObservations(result.Observations)
	return points
}

// fotoDif compares the series of FotoDif's manual with i2.txt, the output
// of FotoDif 3.84 for the same images. The aperture is 3 px, which suits
// this faint star; FotoDif's own aperture and comparison stars are unknown.
func fotoDif(series []*fits.Image, referencePath string) ([]Metric, error) {
	reference, err := readFotoDif(referencePath)
	if err != nil {
		return nil, err
	}
	cfg := config.Default()
	cfg.Aperture.R = 3
	points := measure(series,
		tracking.Star{Name: "V2", X: 506, Y: 182},
		[]tracking.Star{{Name: "COMP", X: 382, Y: 229}}, cfg)

	diffs := differences(points, reference)
	center := median(diffs)
	sum := 0.0
	for _, d := range diffs {
		sum += math.Abs(d - center)
	}
	return []Metric{
		{Name: FotoDifMatched, Value: float64(len(diffs)), Minimum: true},
		{Name: FotoDifMeanAbsDiff, Value: sum / float64(len(diffs))},
	}, nil
}

// fotoDifTimeOffset is FotoDif's time minus the start of the exposure, in
// days: FotoDif writes heliocentric dates and Starflux the frame's start.
const fotoDifTimeOffset = 0.00676

// differences pairs each reference row with the measured point of the same
// frame and returns measured minus reference magnitudes.
func differences(points, reference []timeseries.Point) []float64 {
	const tolerance = 0.0005 // days; frames are 0.0023 days apart
	var diffs []float64
	for _, ref := range reference {
		for _, p := range points {
			if math.Abs(p.JD+fotoDifTimeOffset-ref.JD) < tolerance {
				diffs = append(diffs, p.DiffMag-ref.DiffMag)
				break
			}
		}
	}
	return diffs
}

// readFotoDif reads the date and magnitude columns of a FotoDif report.
func readFotoDif(path string) ([]timeseries.Point, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("bench: FotoDif reference: %w", err)
	}
	defer f.Close()

	var points []timeseries.Point
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		jd, jdErr := strconv.ParseFloat(fields[0], 64)
		mag, magErr := strconv.ParseFloat(fields[1], 64)
		if jdErr != nil || magErr != nil {
			continue // title, column names or program version
		}
		points = append(points, timeseries.Point{JD: jd, DiffMag: mag})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("bench: FotoDif reference %s: %w", path, err)
	}
	if len(points) == 0 {
		return nil, fmt.Errorf("bench: FotoDif reference %s has no measurements", path)
	}
	return points, nil
}

// constantStarPositions are the 25 brightest stars of v_000.fit that stay
// inside the frame during the whole series. They are fixed here, not
// detected on each run, so a change in detection cannot change what this
// metric measures.
var constantStarPositions = [][2]float64{
	{447, 281}, {370, 373}, {544, 399}, {473, 232}, {512, 331},
	{197, 363}, {292, 64}, {242, 277}, {124, 323}, {319, 120},
	{259, 160}, {550, 137}, {330, 344}, {449, 91}, {277, 352},
	{161, 193}, {221, 187}, {525, 214}, {273, 218}, {489, 371},
	{203, 139}, {613, 302}, {665, 252}, {452, 230}, {237, 352},
}

// constantStars measures bright stars of the FotoDif field against each
// other. Nearly all of them are constant, so the scatter of a typical one
// is the noise that Starflux adds. The median does not see a few bad stars,
// so losing any star is an error of its own.
func constantStars(series []*fits.Image) ([]Metric, error) {
	stars := make([]tracking.Star, len(constantStarPositions))
	for i, p := range constantStarPositions {
		stars[i] = tracking.Star{Name: fmt.Sprintf("S%d", i+1), X: p[0], Y: p[1]}
	}

	// These are the settings the limit was set with. The app's default
	// centroid box and annulus give more scatter on this crowded field.
	cfg := config.Default()
	cfg.CentroidHalfWidth = 4
	cfg.Aperture = photometry.Aperture{R: 4, RIn: 12, ROut: 20}
	scatters := make([]float64, len(stars))
	errs := make([]error, len(stars))
	var wg sync.WaitGroup
	for i := range stars {
		wg.Go(func() {
			comps := append(append([]tracking.Star(nil), stars[:i]...), stars[i+1:]...)
			points := measure(series, stars[i], comps, cfg)
			scatters[i] = robustScatter(magnitudes(points))
			errs[i] = enoughMeasured("constant star "+stars[i].Name, len(points), len(series))
		})
	}
	wg.Wait()
	return []Metric{{Name: ConstantMedianScatter, Value: median(scatters)}}, errors.Join(errs...)
}

// enoughMeasured fails when a benchmark loses frames: the rest could still
// give a good number and hide the loss.
func enoughMeasured(what string, measured, total int) error {
	const minFraction = 0.95
	if float64(measured) < minFraction*float64(total) {
		return fmt.Errorf("bench: %s: only %d of %d images measured", what, measured, total)
	}
	return nil
}

func magnitudes(points []timeseries.Point) []float64 {
	mags := make([]float64, len(points))
	for i, p := range points {
		mags[i] = p.DiffMag
	}
	return mags
}

// hatP32 measures the transit of HAT-P-32 b of 2017-12-20 in the EXOTIC
// sample data, with the app's default configuration.
func hatP32(dir string) ([]Metric, error) {
	series, err := loadSeries(dir, hatP32Frames)
	if err != nil {
		return nil, fmt.Errorf("%w (run scripts/fetch-testdata.sh)", err)
	}
	points := measure(series,
		tracking.Star{Name: "HAT-P-32", X: 424, Y: 286},
		[]tracking.Star{{Name: "C1", X: 465, Y: 183}, {Name: "C2", X: 512, Y: 263}},
		config.Default())

	// Hartman et al. 2011 (ApJ 742, 59): ephemeris, duration and Rp/Rs.
	const (
		epoch         = 2454420.44637
		period        = 2.150008
		durationHours = 3.12
		radiusRatio   = 0.1508
		halfExposure  = 30.0 / 86400
	)
	// The barycentric correction (under 9 minutes) is left out: the depth
	// only uses points well inside and well outside the transit.
	depth := transitDepth(points, durationHours, func(jd float64) float64 {
		phase := (jd + halfExposure - epoch) / period
		return (phase - math.Round(phase)) * period * 24
	})
	published := -2.5 * math.Log10(1-radiusRatio*radiusRatio)
	return []Metric{{Name: HATP32DepthError, Value: math.Abs(depth - published)}},
		enoughMeasured("HAT-P-32 b", len(points), len(series))
}

// transitDepth is the median magnitude inside a transit minus the median
// outside, after removing the straight line that fits the points outside
// (airmass and drift tilt a real night). hoursFromCenter gives a point's
// distance to mid-transit. Points near ingress and egress are on the slope
// and are not used.
func transitDepth(points []timeseries.Point, durationHours float64, hoursFromCenter func(jd float64) float64) float64 {
	const (
		insideHalves  = 0.7 // of half the duration
		outsideHalves = 1.1
	)
	var inside, outside []timeseries.Point
	for _, p := range points {
		h := hoursFromCenter(p.JD)
		p.JD = h // hours keep the fit accurate; full Julian Dates do not
		switch {
		case math.Abs(h) < insideHalves*durationHours/2:
			inside = append(inside, p)
		case math.Abs(h) > outsideHalves*durationHours/2:
			outside = append(outside, p)
		}
	}
	slope, intercept, err := timeseries.FitBaseline(outside, [][2]float64{{math.Inf(-1), math.Inf(1)}})
	if err != nil {
		return math.NaN() // never passes a limit
	}
	residuals := func(points []timeseries.Point) []float64 {
		values := make([]float64, len(points))
		for i, p := range points {
			values[i] = p.DiffMag - (slope*p.JD + intercept)
		}
		return values
	}
	return median(residuals(inside)) - median(residuals(outside))
}
