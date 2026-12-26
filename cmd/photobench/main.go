// Command photobench measures image series without the desktop interface
// and checks the photometry against data whose result is known.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/fikua/fikua-starflux/internal/bench"
	"github.com/fikua/fikua-starflux/internal/config"
	"github.com/fikua/fikua-starflux/internal/fits"
	"github.com/fikua/fikua-starflux/internal/timeseries"
	"github.com/fikua/fikua-starflux/internal/tracking"
)

const usage = `usage:
  photobench measure -dir DIR -target X,Y -comp X,Y [-comp X,Y ...] [-aperture R] [-annulus RIN,ROUT] [-centroid N]
  photobench check [-testdata DIR] [-limits FILE]`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "measure":
		return runMeasure(args[1:], stdout, stderr)
	case "check":
		return runCheck(args[1:], stdout, stderr)
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}

func runMeasure(args []string, stdout, stderr io.Writer) error {
	cfg := config.Default()
	var target tracking.Star
	var comps []tracking.Star

	flags := flag.NewFlagSet("measure", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "folder with the FITS series")
	flags.Func("target", "target star `X,Y` on the first image", func(s string) (err error) {
		target.Name = "target"
		target.X, target.Y, err = parsePair(s)
		return err
	})
	flags.Func("comp", "comparison star `X,Y` on the first image (repeatable)", func(s string) error {
		x, y, err := parsePair(s)
		comps = append(comps, tracking.Star{Name: fmt.Sprintf("comp%d", len(comps)+1), X: x, Y: y})
		return err
	})
	flags.Float64Var(&cfg.Aperture.R, "aperture", cfg.Aperture.R, "aperture radius in pixels")
	flags.Func("annulus", "sky annulus `RIN,ROUT` in pixels", func(s string) (err error) {
		cfg.Aperture.RIn, cfg.Aperture.ROut, err = parsePair(s)
		return err
	})
	flags.IntVar(&cfg.CentroidHalfWidth, "centroid", cfg.CentroidHalfWidth, "half-width of the centroid box in pixels")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q\n%s", flags.Arg(0), usage)
	}
	if *dir == "" || target.Name == "" || len(comps) == 0 {
		return fmt.Errorf("-dir, -target and at least one -comp are required\n%s", usage)
	}
	if a := cfg.Aperture; !(a.R > 0 && a.RIn >= a.R && a.ROut > a.RIn) {
		return fmt.Errorf("radii must satisfy 0 < aperture <= inner annulus < outer annulus, got %v, %v, %v", a.R, a.RIn, a.ROut)
	}

	series, loadErrs, err := fits.LoadDir(*dir)
	if err != nil {
		return err
	}
	for _, e := range loadErrs {
		fmt.Fprintln(stderr, e)
	}
	for _, img := range series {
		img.Included = true
	}

	result := tracking.MeasureSeries(series, target, comps, cfg)
	for _, o := range result.Outcomes {
		if o.Err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", filepath.Base(o.Image.Path), o.Err)
		}
	}
	measured := 0
	fmt.Fprintln(stdout, "file,jd,mag")
	for i, obs := range result.Observations {
		name := filepath.Base(result.Attempted[i].Path)
		point, err := timeseries.DifferentialMagnitude(obs)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", name, err)
			continue
		}
		fmt.Fprintf(stdout, "%s,%.6f,%.6f\n", name, point.JD, point.DiffMag)
		measured++
	}
	if measured == 0 {
		return fmt.Errorf("no image of %s could be measured", *dir)
	}
	return nil
}

func runCheck(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	testdata := flags.String("testdata", "testdata", "folder with the reference data")
	limitsPath := flags.String("limits", "", "limits file (default TESTDATA/limits.json)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *limitsPath == "" {
		*limitsPath = filepath.Join(*testdata, "limits.json")
	}
	limits, err := bench.LoadLimits(*limitsPath)
	if err != nil {
		return err
	}

	metrics, runErr := bench.Run(*testdata)
	failed := 0
	for _, m := range metrics {
		verdict := "OK"
		if !m.Pass(limits[m.Name]) {
			verdict = "FAIL"
			failed++
		}
		fmt.Fprintf(stdout, "%s value=%.6g limit=%g %s\n", m.Name, m.Value, limits[m.Name], verdict)
	}
	if failed > 0 {
		runErr = errors.Join(runErr, fmt.Errorf("%d metric(s) outside their limit", failed))
	}
	return runErr
}

func parsePair(s string) (a, b float64, err error) {
	first, second, ok := strings.Cut(s, ",")
	if !ok {
		return 0, 0, fmt.Errorf("want two numbers separated by a comma, got %q", s)
	}
	a, errA := strconv.ParseFloat(strings.TrimSpace(first), 64)
	b, errB := strconv.ParseFloat(strings.TrimSpace(second), 64)
	return a, b, errors.Join(errA, errB)
}
