// Package bench measures the quality of Starflux's photometry against
// data whose result is known, so that a change can be judged by numbers.
//
// Agreement with FotoDif is only one of the checks. It proves "not worse
// than FotoDif"; the synthetic transit, whose depth is exact, is what can
// prove "better".
package bench

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/fikua/fikua-starflux/internal/fits"
)

// Metric is one measured quality figure.
type Metric struct {
	Name  string
	Value float64
	// Minimum is true when Value must be at least the limit; otherwise it
	// must be at most the limit.
	Minimum bool
}

// Pass reports whether the metric is within limit. A NaN never passes.
func (m Metric) Pass(limit float64) bool {
	if m.Minimum {
		return m.Value >= limit
	}
	return m.Value <= limit
}

// Metric names, as they appear in the limits file.
const (
	FotoDifMatched        = "fotodif.matched"
	FotoDifMeanAbsDiff    = "fotodif.mean_abs_diff"
	SyntheticDepthError   = "synthetic.depth_error"
	ConstantMedianScatter = "constant.median_scatter"
	HATP32DepthError      = "hatp32.depth_error"
)

var metricNames = []string{FotoDifMatched, FotoDifMeanAbsDiff, SyntheticDepthError, ConstantMedianScatter, HATP32DepthError}

// LoadLimits reads the limits file. It must hold exactly the known metrics:
// a metric without a limit would never fail, and a misspelt one would look
// like a limit that is in force.
func LoadLimits(path string) (map[string]float64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("bench: read limits: %w", err)
	}
	limits, err := decodeLimits(data)
	if err != nil {
		return nil, fmt.Errorf("bench: parse %s: %w", path, err)
	}
	known := make(map[string]bool, len(metricNames))
	var errs []error
	for _, name := range metricNames {
		known[name] = true
		if _, ok := limits[name]; !ok {
			errs = append(errs, fmt.Errorf("bench: %s has no limit for %s", path, name))
		}
	}
	for name := range limits {
		if !known[name] {
			errs = append(errs, fmt.Errorf("bench: %s has a limit for the unknown metric %s", path, name))
		}
	}
	return limits, errors.Join(errs...)
}

// decodeLimits reads a flat JSON object of numbers. encoding/json would turn
// a null into 0 and keep the last of two equal keys, and both can relax a
// limit without anyone noticing.
func decodeLimits(data []byte) (map[string]float64, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("want a JSON object")
	}
	limits := make(map[string]float64)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name := key.(string) // the decoder only returns strings as object keys
		if _, repeated := limits[name]; repeated {
			return nil, fmt.Errorf("%s appears twice", name)
		}
		value, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		number, ok := value.(float64)
		if !ok {
			return nil, fmt.Errorf("the limit of %s is not a number", name)
		}
		limits[name] = number
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("unexpected content after the object")
	}
	return limits, nil
}

// Run computes every metric from the data under testdata. A benchmark whose
// data is missing or incomplete contributes an error, never a silent gap;
// the other benchmarks still run.
func Run(testdata string) ([]Metric, error) {
	var metrics []Metric
	var errs []error
	collect := func(m []Metric, err error) {
		metrics = append(metrics, m...)
		if err != nil {
			errs = append(errs, err)
		}
	}

	if series, err := loadSeries(filepath.Join(testdata, "fits"), fotoDifFrames); err != nil {
		collect(nil, err)
	} else {
		collect(fotoDif(series, filepath.Join(testdata, "period-analysis", "i2.txt")))
		collect(constantStars(series))
	}
	collect(syntheticTransit())
	collect(hatP32(filepath.Join(testdata, "external", "hatp32")))
	return metrics, errors.Join(errs...)
}

// loadSeries loads a folder that must hold exactly want readable images.
func loadSeries(dir string, want int) ([]*fits.Image, error) {
	series, loadErrs, err := fits.LoadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("bench: dataset %s: %w", dir, err)
	}
	if len(loadErrs) > 0 {
		return nil, fmt.Errorf("bench: dataset %s: %d unreadable file(s), first: %w (Git LFS content not downloaded?)", dir, len(loadErrs), loadErrs[0])
	}
	if len(series) != want {
		return nil, fmt.Errorf("bench: dataset %s is incomplete: %d images, want %d", dir, len(series), want)
	}
	for _, img := range series {
		if img.JD == 0 {
			return nil, fmt.Errorf("bench: dataset %s: %s has no readable date", dir, filepath.Base(img.Path))
		}
		img.Included = true
	}
	return series, nil
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), values...)
	sort.Float64s(s)
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

// robustScatter is the standard deviation estimated from the median
// absolute deviation, so a few cloudy frames do not dominate it.
func robustScatter(values []float64) float64 {
	center := median(values)
	deviations := make([]float64, len(values))
	for i, v := range values {
		deviations[i] = math.Abs(v - center)
	}
	return 1.4826 * median(deviations)
}
