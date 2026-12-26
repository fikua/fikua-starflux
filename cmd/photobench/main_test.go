package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRun_rejectsBadInput(t *testing.T) {
	measure := func(extra ...string) []string {
		return append([]string{"measure", "-dir", t.TempDir(), "-target", "1,1", "-comp", "2,2"}, extra...)
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no command", nil, "usage"},
		{"unknown command", []string{"fly"}, "unknown command"},
		{"no comparison star", []string{"measure", "-dir", "x", "-target", "1,1"}, "required"},
		{"half a position", measure("-target", "12"), "separated by a comma"},
		{"position not a number", measure("-target", "a,b"), "invalid"},
		{"aperture larger than the annulus", measure("-aperture", "12"), "radii"},
		{"NaN aperture", measure("-aperture", "NaN"), "radii"},
		{"infinite position", measure("-target", "Inf,182"), "usable"},
		{"huge position", measure("-target", "1e300,1"), "usable"},
		{"NaN position", measure("-comp", "NaN,NaN"), "usable"},
		{"infinite annulus", measure("-annulus", "10,Inf"), "usable"},
		{"centroid zero", measure("-centroid", "0"), "-centroid"},
		{"target as comparison", measure("-comp", "1,1"), "also a comparison"},
		{"stray argument in check", []string{"check", "more"}, "unexpected argument"},
		{"stray argument", measure("more"), "unexpected argument"},
		{"folder without images", measure(), ""},
		{"missing limits file", []string{"check", "-testdata", t.TempDir()}, "limits"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := run(c.args, &stdout, &stderr)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// writeStars writes a 80x80 FITS image with two stars; the second one has a
// constant flux and the first one the given flux.
func writeStars(t *testing.T, path, date string, flux float64) {
	t.Helper()
	const size = 80
	header := ""
	for _, card := range []string{"SIMPLE  =                    T", "BITPIX  =                   16", "NAXIS   =                    2",
		"NAXIS1  =                   80", "NAXIS2  =                   80", "DATE-OBS= '" + date + "'", "END"} {
		header += fmt.Sprintf("%-80s", card)
	}
	pixels := make([]byte, 0, 2*size*size)
	for y := range size {
		for x := range size {
			star := func(cx, cy, flux float64) float64 {
				r2 := (float64(x)-cx)*(float64(x)-cx) + (float64(y)-cy)*(float64(y)-cy)
				return flux / (2 * math.Pi * 2.25) * math.Exp(-r2/4.5)
			}
			value := math.Round(100 + star(25, 25, flux) + star(55, 55, 100000))
			pixels = binary.BigEndian.AppendUint16(pixels, uint16(value))
		}
	}
	padding := make([]byte, (2880-len(pixels)%2880)%2880)
	data := append([]byte(fmt.Sprintf("%-2880s", header)), append(pixels, padding...)...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRun_measureWritesTheLightCurve(t *testing.T) {
	dir := t.TempDir()
	writeStars(t, filepath.Join(dir, "a.fits"), "2000-01-01T12:00:00", 100000)
	writeStars(t, filepath.Join(dir, "b.fits"), "2000-01-01T18:00:00", 100000*math.Pow(10, -0.4*0.1)) // 0.1 mag fainter
	writeStars(t, filepath.Join(dir, "c.fits"), "no date", 100000)
	if err := os.WriteFile(filepath.Join(dir, "d.fits"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := run([]string{"measure", "-dir", dir, "-target", "25,25", "-comp", "55,55", "-aperture", "7", "-annulus", "10,15", "-centroid", "6"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 3 || lines[0] != "file,jd,mag" {
		t.Fatalf("output = %q, want the header and two images", stdout.String())
	}
	mags := make([]float64, 2)
	for i, want := range []string{"a.fits,2451545.000000,", "b.fits,2451545.250000,"} {
		rest, ok := strings.CutPrefix(lines[i+1], want)
		if !ok {
			t.Fatalf("line %q, want it to start with %q", lines[i+1], want)
		}
		if mags[i], err = strconv.ParseFloat(rest, 64); err != nil {
			t.Fatal(err)
		}
	}
	if math.Abs(mags[0]) > 0.001 || math.Abs(mags[1]-mags[0]-0.1) > 0.001 {
		t.Errorf("magnitudes = %v, want 0 and 0.1", mags)
	}
	for _, name := range []string{"c.fits", "d.fits"} {
		if !strings.Contains(stderr.String(), name) {
			t.Errorf("stderr %q does not say why %s has no magnitude", stderr.String(), name)
		}
	}
}

func TestRun_checkFailsWithoutData(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run([]string{"check", "-testdata", t.TempDir(), "-limits", "../../testdata/limits.json"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "hatp32") {
		t.Errorf("error = %v, want one that names the missing dataset", err)
	}
	if !strings.Contains(stdout.String(), "synthetic.depth_error value=") {
		t.Errorf("stdout = %q, want the benchmark that needs no data", stdout.String())
	}
}
