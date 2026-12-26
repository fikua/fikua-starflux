package main

import (
	"bytes"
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
