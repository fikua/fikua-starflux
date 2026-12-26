//go:build acceptance

package acceptance

import (
	"bufio"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Positions on v_000.fit, from the issue.
var (
	fotodifVariable   = xy{506, 182}
	fotodifComparison = xy{382, 229}
)

var metricNames = []string{
	"fotodif.matched",
	"fotodif.mean_abs_diff",
	"synthetic.depth_error",
	"constant.median_scatter",
	"hatp32.depth_error",
}

// Example 1: the FotoDif series measured with 3 px gives 104 comparable
// measurements, and the mean difference with i2.txt, without the constant
// offset, is at most 0.010 mag.
func TestExample1_VariableMeasuredWith3pxAgreesWithFotoDif(t *testing.T) {
	t.Parallel()
	reference := readFotoDif(t, testdata("period-analysis", "i2.txt"))
	if len(reference) != 104 {
		t.Fatalf("i2.txt has %d measurements, want 104", len(reference))
	}
	rows, err := measure(testdata("fits"), fotodifVariable, []xy{fotodifComparison}, "-aperture", "3")
	if err != nil {
		t.Fatal(err)
	}

	const timeOffset, tolerance = 0.00676, 0.0005 // days
	var diffs []float64
	used := map[string]bool{}
	for _, ref := range reference {
		best := row{jd: math.Inf(1)}
		for _, r := range rows {
			if math.Abs(r.jd+timeOffset-ref.jd) < math.Abs(best.jd+timeOffset-ref.jd) {
				best = r
			}
		}
		if math.Abs(best.jd+timeOffset-ref.jd) <= tolerance && !used[best.file] {
			used[best.file] = true
			diffs = append(diffs, best.mag-ref.mag)
		}
	}
	if len(diffs) != 104 {
		t.Fatalf("%d measurements are comparable with FotoDif, want 104", len(diffs))
	}
	offset := mean(diffs)
	for i := range diffs {
		diffs[i] = math.Abs(diffs[i] - offset)
	}
	got := mean(diffs)
	t.Logf("mean difference with FotoDif: %.4f mag", got)
	if got > 0.010 {
		t.Errorf("mean difference with FotoDif is %.4f mag, want at most 0.010", got)
	}
}

// Example 2: a synthetic series with noise, field drift and a transit of
// 0.020 mag gives a depth of 0.020 +- 0.002 mag.
func TestExample2_SyntheticTransitOf0020MagIsMeasured(t *testing.T) {
	t.Parallel()
	s := newSyntheticSeries(t, 0.020)
	rows, err := measure(s.dir, s.target, s.comps)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(s.start) {
		t.Fatalf("%d images measured, want all %d", len(rows), len(s.start))
	}
	for i, r := range rows {
		if want := julianDate(s.start[i]); math.Abs(r.jd-want) > 1e-5 {
			t.Fatalf("%s: jd is %.6f, want %.6f (start of exposure, UTC)", r.file, r.jd, want)
		}
	}
	depth, stderr, err := s.tr.depth(rows, syntheticExposure.Hours()/24/2)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("depth %.4f +- %.4f mag", depth, stderr)
	if math.Abs(depth-0.020) > 0.002 {
		t.Errorf("depth is %.4f mag, want 0.020 +- 0.002", depth)
	}
}

// Example 3: the 25 brightest stars of the FotoDif field measured with 4 px
// have a median scatter of at most 0.006 mag.
func TestExample3_The25BrightestStarsStayConstant(t *testing.T) {
	t.Parallel()
	// The field drifts up to 25 px and the sky ring reaches 15 px.
	stars := brightestStars(t, testdata("fits", "v_000.fit"), 25, 40)

	scatter := make([]float64, len(stars))
	errs := make([]error, len(stars))
	counts := make([]int, len(stars))
	var wg sync.WaitGroup
	for i, star := range stars {
		others := append(append([]xy(nil), stars[:i]...), stars[i+1:]...)
		wg.Go(func() {
			rows, err := measure(testdata("fits"), star, others, "-aperture", "4")
			if errs[i] = err; err != nil {
				return
			}
			var mags []float64
			for _, r := range rows {
				mags = append(mags, r.mag)
			}
			counts[i], scatter[i] = len(rows), stddev(mags)
		})
	}
	wg.Wait()
	for i, star := range stars {
		if errs[i] != nil {
			t.Fatalf("star at %v: %v", star, errs[i])
		}
		t.Logf("star at %v: %d images, scatter %.4f mag", star, counts[i], scatter[i])
		// Leaving out difficult images must not make the scatter look good.
		if counts[i] < 104 {
			t.Errorf("star at %v: measured on %d images, want at least 104", star, counts[i])
		}
		// Real frames have noise: no scatter means that nothing was measured.
		if scatter[i] < 0.001 {
			t.Errorf("star at %v: scatter %.4f mag is too low to be a real measurement", star, scatter[i])
		}
	}
	got := median(scatter)
	t.Logf("median scatter: %.4f mag", got)
	if !(got <= 0.006) {
		t.Errorf("median scatter is %.4f mag, want at most 0.006", got)
	}
}

// Example 4: the transit of HAT-P-32 b is detected in the EXOTIC series and
// its depth agrees with the published value.
func TestExample4_HATP32bTransitIsDetectedWithThePublishedDepth(t *testing.T) {
	t.Parallel()
	dir := testdata("external", "hatp32")
	if n := len(fitsFiles(t, dir)); n != hatp32Frames {
		t.Fatalf("%s has %d FITS files, want %d", dir, n, hatp32Frames)
	}
	rows, err := measure(dir, xy{424, 286}, []xy{{465, 183}, {512, 263}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no image was measured")
	}

	const (
		epoch, period = 2454420.44637, 2.150008 // published ephemeris, days
		half          = 3.12 / 24 / 2           // half of the published duration
		radiusRatio   = 0.1508                  // published Rp/Rs
		midExposure   = 30.0 / 86400
		tolerance     = 0.005 // mag; an assumption, the issue gives no number
	)
	cycle := math.Round((rows[0].jd - epoch) / period)
	predicted := epoch + cycle*period
	published := -2.5 * math.Log10(1-radiusRatio*radiusRatio)

	// The slopes last 0.41 h. The times are not barycentric: up to 0.1 h.
	tr := transit{mid: predicted, bottomHalf: half - 0.45/24, outsideHalf: half + 0.1/24}
	depth, stderr, err := tr.depth(rows, midExposure)
	if err != nil {
		t.Fatal(err)
	}
	found := deepestBox(rows, midExposure, half)
	t.Logf("depth %.4f +- %.4f mag, published %.4f; found %+.1f min from the prediction",
		depth, stderr, published, (found-predicted)*1440)

	if depth < 5*stderr {
		t.Errorf("transit not detected: depth %.4f mag is under 5 times its error (%.4f)", depth, stderr)
	}
	if math.Abs(found-predicted) > 0.5/24 {
		t.Errorf("the deepest dip is at %.4f, more than 30 minutes from the predicted transit at %.4f", found, predicted)
	}
	if math.Abs(depth-published) > tolerance {
		t.Errorf("depth is %.4f mag, want the published %.4f +- %.3f", depth, published, tolerance)
	}
}

// deepestBox looks for the transit without knowing when it happens: it
// returns the middle of the box that is most significantly fainter than the
// rest of the series.
func deepestBox(rows []row, midExposure, half float64) float64 {
	best, bestMid := math.Inf(-1), math.NaN()
	for mid := rows[0].jd; mid <= rows[len(rows)-1].jd; mid += 1.0 / 1440 {
		var in, out []float64
		for _, r := range rows {
			if math.Abs(r.jd+midExposure-mid) <= half {
				in = append(in, r.mag)
			} else {
				out = append(out, r.mag)
			}
		}
		if len(in) < 20 || len(out) < 20 {
			continue
		}
		score := (mean(in) - mean(out)) / math.Sqrt(1/float64(len(in))+1/float64(len(out)))
		if score > best {
			best, bestMid = score, mid
		}
	}
	return bestMid
}

// Example 5: when a metric is worse than its limit the check that the CI runs
// fails, and says the metric, the value and the limit. A change of the
// measuring code cannot be made from outside, so the limit moves instead: it
// is set just beyond the value of today.
func TestExample5_MetricBeyondItsLimitFailsAndIsNamed(t *testing.T) {
	t.Parallel()
	for name, beyond := range map[string]func(value float64) float64{
		"fotodif.mean_abs_diff": func(v float64) float64 { return v / 2 }, // a maximum
		"fotodif.matched":       func(v float64) float64 { return v + 1 }, // a minimum
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			today := passingCheck(t)[name]
			limits := readLimits(t)
			limits[name] = beyond(today.value)
			data, err := json.Marshal(limits)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "limits.json")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}

			res, err := photobench("check", "-limits", path)
			if err != nil {
				t.Fatal(err)
			}
			if res.exit == 0 {
				t.Errorf("check exits with 0 although %s is beyond its limit", name)
			}
			metrics := parseMetrics(t, res)
			for _, other := range metricNames {
				got, printed := metrics[other]
				if !printed {
					t.Errorf("%s is not printed", other)
				} else if wantOK := other != name; got.ok != wantOK {
					t.Errorf("%s: OK is %v, want %v", other, got.ok, wantOK)
				}
			}
			got := metrics[name]
			if !near(got.value, today.value) || !near(got.limit, limits[name]) {
				t.Errorf("%s: printed value %g and limit %g, want %g and %g", name, got.value, got.limit, today.value, limits[name])
			}
			if t.Failed() {
				t.Log(res)
			}
		})
	}
}

// near allows for the rounding of the printed numbers.
func near(a, b float64) bool { return math.Abs(a-b) <= 1e-4 }

// Must never happen (1): a limit is relaxed so that a test passes. The limits
// in the repo, and those that the check applies, are never looser than the
// approved ones.
func TestNever1_LimitsAreNotLooserThanApproved(t *testing.T) {
	t.Parallel()
	limits := readLimits(t)
	if limits["fotodif.matched"] < 104 {
		t.Errorf("fotodif.matched: limit %g is under the approved minimum 104", limits["fotodif.matched"])
	}
	for name, approved := range map[string]float64{
		"fotodif.mean_abs_diff":   0.010,
		"synthetic.depth_error":   0.002,
		"constant.median_scatter": 0.006,
		"hatp32.depth_error":      0.005, // an assumption, the issue gives no number
	} {
		if limit, found := limits[name]; !found || limit > approved {
			t.Errorf("%s: limit %g (present: %v), want at most the approved %g", name, limit, found, approved)
		}
	}
	for name, m := range passingCheck(t) {
		if !near(m.limit, limits[name]) {
			t.Errorf("%s: the check applies the limit %g, limits.json says %g", name, m.limit, limits[name])
		}
	}
}

// Must never happen (3): a benchmark is skipped in silence because its data
// is missing. Never (2), tuning for one series only, cannot be seen from
// outside.
func TestNever3_MissingDataFailsAndIsNamed(t *testing.T) {
	t.Parallel()
	hatp32 := filepath.Join("external", "hatp32")
	for name, tc := range map[string]struct {
		damage func(t *testing.T, dir string)
		named  string // regular expression for the name of the data
	}{
		"HAT-P-32 series missing": {
			func(t *testing.T, dir string) { remove(t, filepath.Join(dir, hatp32)) }, `hatp32`},
		"HAT-P-32 series without one frame": {
			func(t *testing.T, dir string) { remove(t, fitsFiles(t, filepath.Join(dir, hatp32))[70]) }, `hatp32|HATP-32`},
		"FotoDif series without one frame": {
			func(t *testing.T, dir string) { remove(t, filepath.Join(dir, "fits", "v_050.fit")) }, `\bfits\b|v_050|(?i:fotodif)`},
		"FotoDif frames are Git LFS pointers": {
			func(t *testing.T, dir string) {
				for _, f := range fitsFiles(t, filepath.Join(dir, "fits")) {
					remove(t, f)
					pointer := "version https://git-lfs.github.com/spec/v1\noid sha256:0\nsize 786240\n"
					if err := os.WriteFile(f, []byte(pointer), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}, `\bfits\b|v_\d+|(?i:fotodif)`},
		"FotoDif result missing": {
			func(t *testing.T, dir string) { remove(t, filepath.Join(dir, "period-analysis", "i2.txt")) }, `i2\.txt`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			passingCheck(t)
			dir := cloneTestdata(t)
			tc.damage(t, dir)
			res, err := photobench("check", "-testdata", dir, "-limits", testdata("limits.json"))
			if err != nil {
				t.Fatal(err)
			}
			if res.exit == 0 {
				t.Errorf("check exits with 0 although data is missing\n%s", res)
			}
			// The metric names contain the names of the series, so the lines
			// of the metrics do not count as naming the missing data.
			text := metricLine.ReplaceAllString(res.stdout+"\n"+res.stderr, "")
			if !regexp.MustCompile(tc.named).MatchString(text) {
				t.Errorf("no message names the missing data (%s)\n%s", tc.named, res)
			}
		})
	}
}

// readFotoDif reads the measurements of a FotoDif result file.
func readFotoDif(t *testing.T, path string) []row {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []row
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 {
			continue
		}
		jd, err1 := strconv.ParseFloat(fields[0], 64)
		mag, err2 := strconv.ParseFloat(fields[1], 64)
		if err1 == nil && err2 == nil && jd > 2400000 {
			rows = append(rows, row{jd: jd, mag: mag})
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

func readLimits(t *testing.T) map[string]float64 {
	t.Helper()
	data, err := os.ReadFile(testdata("limits.json"))
	if err != nil {
		t.Fatal(err)
	}
	var limits map[string]float64
	if err := json.Unmarshal(data, &limits); err != nil {
		t.Fatalf("limits.json: %v", err)
	}
	return limits
}

// fitsFiles returns the paths of the FITS files of a folder, sorted by name.
func fitsFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".fit", ".fits", ".fts":
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files
}

// cloneTestdata makes a complete copy of the benchmark data that a test can
// damage. The files are hard links when the disk allows it.
func cloneTestdata(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	hatp32 := filepath.Join("external", "hatp32")
	files := map[string][]string{
		"fits":            fitsFiles(t, testdata("fits")),
		hatp32:            fitsFiles(t, testdata(hatp32)),
		"period-analysis": {testdata("period-analysis", "i2.txt")},
	}
	if a, b := len(files["fits"]), len(files[hatp32]); a != fotodifFrames || b != hatp32Frames {
		t.Fatalf("testdata has %d FotoDif and %d HAT-P-32 frames, want %d and %d", a, b, fotodifFrames, hatp32Frames)
	}
	for sub, paths := range files {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o750); err != nil {
			t.Fatal(err)
		}
		for _, from := range paths {
			to := filepath.Join(dir, sub, filepath.Base(from))
			if os.Link(from, to) != nil {
				copyFile(t, from, to)
			}
		}
	}
	return dir
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}
