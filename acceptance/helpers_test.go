//go:build acceptance

// Package acceptance holds the acceptance tests of issue #7, the automatic
// photometry benchmark. They only use the photobench command line program.
//
// They need testdata/external/hatp32, which is not in git, so they run with:
//
//	go test -tags acceptance ./acceptance/...
//
// Missing data makes them fail. They never skip.
package acceptance

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	fotodifFrames = 108
	hatp32Frames  = 142
)

// xy is a zero-based pixel position on the first image of a series.
type xy struct{ x, y float64 }

func (p xy) String() string { return fmt.Sprintf("%g,%g", p.x, p.y) }

// row is one line of the CSV that `photobench measure` prints.
type row struct {
	file    string
	jd, mag float64
}

var binDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "photobench-acceptance")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binDir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// buildOnce builds the program one time. The error is kept, so every test
// reports it by itself.
var buildOnce = sync.OnceValues(func() (string, error) {
	bin := filepath.Join(binDir, "photobench.exe") // .exe is needed on Windows only
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/photobench")
	cmd.Dir = repoRoot()
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("cannot build ./cmd/photobench: %w\n%s", err, out)
	}
	return bin, nil
})

// slots limits how many copies of the program run at the same time.
var slots = make(chan struct{}, 4)

// repoRoot relies on `go test` running in the folder of the package.
func repoRoot() string {
	root, err := filepath.Abs("..")
	if err != nil {
		panic(err)
	}
	return root
}

func testdata(elem ...string) string {
	return filepath.Join(append([]string{repoRoot(), "testdata"}, elem...)...)
}

type result struct {
	stdout, stderr string
	exit           int
}

func (r result) String() string {
	return fmt.Sprintf("exit code %d\nstdout:\n%s\nstderr:\n%s", r.exit, r.stdout, r.stderr)
}

// photobench runs the program from the root of the repo. The error is only
// for a program that could not be built or started.
func photobench(args ...string) (result, error) {
	bin, err := buildOnce()
	if err != nil {
		return result{}, err
	}
	slots <- struct{}{}
	defer func() { <-slots }()

	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Dir = repoRoot()
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return result{}, err
	}
	return result{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()}, nil
}

// measure runs `photobench measure` and returns its rows.
func measure(dir string, target xy, comps []xy, options ...string) ([]row, error) {
	args := []string{"measure", "-dir", dir, "-target", target.String()}
	for _, c := range comps {
		args = append(args, "-comp", c.String())
	}
	res, err := photobench(append(args, options...)...)
	if err != nil {
		return nil, err
	}
	if res.exit != 0 {
		return nil, fmt.Errorf("photobench %s: %s", strings.Join(args, " "), res)
	}
	return parseRows(res.stdout)
}

func parseRows(out string) ([]row, error) {
	records, err := csv.NewReader(strings.NewReader(out)).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("measure did not print CSV: %w", err)
	}
	if len(records) == 0 || strings.Join(records[0], ",") != "file,jd,mag" {
		return nil, fmt.Errorf("measure did not print the header file,jd,mag:\n%s", out)
	}
	var rows []row
	for _, rec := range records[1:] {
		jd, err1 := strconv.ParseFloat(rec[1], 64)
		mag, err2 := strconv.ParseFloat(rec[2], 64)
		if err := errors.Join(err1, err2); err != nil {
			return nil, fmt.Errorf("row %v: %w", rec, err)
		}
		if math.IsNaN(mag) || math.IsInf(mag, 0) {
			return nil, fmt.Errorf("row %v: the magnitude is not a number", rec)
		}
		rows = append(rows, row{rec[0], jd, mag})
	}
	return rows, nil
}

// metric is one line that `photobench check` prints.
type metric struct {
	value, limit float64
	ok           bool
}

var metricLine = regexp.MustCompile(`(?m)^(\S+) value=(\S+) limit=(\S+) (OK|FAIL)\s*$`)

func parseMetrics(t *testing.T, res result) map[string]metric {
	t.Helper()
	metrics := map[string]metric{}
	for _, m := range metricLine.FindAllStringSubmatch(res.stdout, -1) {
		value, err1 := strconv.ParseFloat(m[2], 64)
		limit, err2 := strconv.ParseFloat(m[3], 64)
		if err := errors.Join(err1, err2); err != nil {
			t.Fatalf("line %q: %v", m[0], err)
		}
		if _, repeated := metrics[m[1]]; repeated {
			t.Fatalf("metric %s is printed twice\n%s", m[1], res)
		}
		metrics[m[1]] = metric{value, limit, m[4] == "OK"}
	}
	return metrics
}

// defaultCheck is `photobench check` with the data and the limits of the repo.
var defaultCheck = sync.OnceValues(func() (result, error) { return photobench("check") })

// passingCheck returns the metrics of the default check, which must be all
// OK: without that, a failure in another run proves nothing.
func passingCheck(t *testing.T) map[string]metric {
	t.Helper()
	res, err := defaultCheck()
	if err != nil {
		t.Fatal(err)
	}
	metrics := parseMetrics(t, res)
	for _, name := range metricNames {
		if m, found := metrics[name]; !found || !m.ok {
			t.Errorf("metric %s must be printed and OK with the data and limits of the repo", name)
		}
	}
	if res.exit != 0 {
		t.Errorf("check must exit with 0 with the data and limits of the repo")
	}
	if t.Failed() {
		t.Fatal(res)
	}
	return metrics
}

func mean(v []float64) float64 {
	var sum float64
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return math.NaN()
	}
	return (s[(n-1)/2] + s[n/2]) / 2
}

func stddev(v []float64) float64 {
	m := mean(v)
	var sum float64
	for _, x := range v {
		sum += (x - m) * (x - m)
	}
	return math.Sqrt(sum / float64(len(v)-1))
}

// transit is where the light curve must be low and where it must be flat, in
// days from the middle. Points between the two (the slopes) are not used.
type transit struct{ mid, bottomHalf, outsideHalf float64 }

// depth returns how much fainter the star is during the transit, in
// magnitudes, and the standard error. A straight line through the points
// outside the transit removes the slow trend of the night.
func (tr transit) depth(rows []row, midExposure float64) (depth, stderr float64, err error) {
	var in, out, inT, outT []float64
	before, after := 0, 0
	for _, r := range rows {
		dt := r.jd + midExposure - tr.mid
		switch {
		case math.Abs(dt) <= tr.bottomHalf:
			in, inT = append(in, r.mag), append(inT, dt)
		case dt < -tr.outsideHalf:
			before++
			out, outT = append(out, r.mag), append(outT, dt)
		case dt > tr.outsideHalf:
			after++
			out, outT = append(out, r.mag), append(outT, dt)
		}
	}
	if len(in) < 20 || before < 15 || after < 15 {
		return 0, 0, fmt.Errorf("the series does not cover the transit: %d points before, %d during, %d after", before, len(in), after)
	}
	mt, mm := mean(outT), mean(out)
	var stt, stm float64
	for i := range out {
		stt += (outT[i] - mt) * (outT[i] - mt)
		stm += (outT[i] - mt) * (out[i] - mm)
	}
	slope := stm / stt
	for i := range out {
		out[i] -= mm + slope*(outT[i]-mt)
	}
	for i := range in {
		in[i] -= mm + slope*(inT[i]-mt)
	}
	noise := stddev(out)
	return mean(in) - mean(out), noise * math.Sqrt(1/float64(len(in))+1/float64(len(out))), nil
}
