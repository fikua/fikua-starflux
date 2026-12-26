// Package acceptance has the approved examples of
// fikua/fikua-platform-assurance#48 as tests: Starflux without vulnerable
// dependencies, and releases that are complete or not published at all.
package acceptance

import (
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The alerts that GitHub had open on 2026-12-26 in go.mod and tools/go.mod.
// Without a fixed version, the only way out is not to depend on the module.
var alerts = []struct {
	module, advisory, fixed string
}{
	{"golang.org/x/net", "GHSA-qxp5-gwg8-xv66", "v0.36.0"},
	{"golang.org/x/net", "GHSA-vvgc-356p-c3xw", "v0.38.0"},
	{"golang.org/x/net", "GHSA-5cv4-jp36-h3mw", "v0.55.0"},
	{"golang.org/x/oauth2", "GHSA-6v2p-p543-phr9", "v0.27.0"},
	{"golang.org/x/image", "GHSA-44p7-9xx4-hf2g", "v0.38.0"},
	{"golang.org/x/image", "GHSA-q675-qj96-32m9", "v0.41.0"},
	{"github.com/ulikunitz/xz", "GHSA-jc7w-c686-c4v9", "v0.5.15"},
	{"github.com/moby/spdystream", "GHSA-pc3f-x583-g7j2", "v0.5.1"},
	{"github.com/klauspost/compress", "GHSA-259r-337f-4rfw", "v1.18.7"},
	{"github.com/klauspost/compress", "GHSA-fpmh-frq8-7rj8", "v1.20.2"},
	{"github.com/mholt/archiver", "GHSA-rhh4-rh7c-7r5v", ""},
	{"github.com/mholt/archiver", "GHSA-7vpp-9cxj-q8gv", ""},
	{"github.com/nwaples/rardecode", "GHSA-rwvp-r38j-9rgg", ""},
}

// Example 1: when this is finished, GitHub has no open alert in
// fikua-starflux.
func TestExample1_NoDependencyHasAKnownVulnerability(t *testing.T) {
	files := goModFiles(t)
	for _, alert := range alerts {
		t.Run(alert.module+"/"+alert.advisory, func(t *testing.T) {
			for name, mod := range files {
				for module, version := range mod.requires {
					if module != alert.module && !strings.HasPrefix(module, alert.module+"/v") {
						continue
					}
					if alert.fixed == "" {
						t.Errorf("%s depends on %s %s, and no version of it is fixed", name, module, version)
					} else if compareVersions(version, alert.fixed) < 0 {
						t.Errorf("%s depends on %s %s; the first fixed version is %s", name, module, version, alert.fixed)
					}
				}
			}
		})
	}
}

type goMod struct {
	goVersion, toolchain string
	requires             map[string]string
}

// goModFiles reads every go.mod of the repository, wherever the build tools
// are declared.
func goModFiles(t *testing.T) map[string]goMod {
	t.Helper()
	files := map[string]goMod{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		if entry.Name() == "go.mod" {
			relative, _ := filepath.Rel(root, name)
			relative = filepath.ToSlash(relative)
			files[relative] = parseGoMod(t, relative)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files["go.mod"].requires) == 0 {
		t.Fatal("go.mod has no dependencies: the test cannot read it")
	}
	return files
}

func parseGoMod(t *testing.T, name string) goMod {
	t.Helper()
	mod := goMod{requires: map[string]string{}}
	replaced := map[string][]string{}
	block := ""
	for _, line := range strings.Split(read(t, name), "\n") {
		line, _, _ = strings.Cut(line, "//")
		words := strings.Fields(line)
		switch {
		case len(words) == 0:
			continue
		case words[0] == ")":
			block = ""
			continue
		case len(words) == 2 && words[1] == "(":
			block = words[0]
			continue
		case block != "":
			words = append([]string{block}, words...)
		}
		switch {
		case words[0] == "go" && len(words) == 2:
			mod.goVersion = words[1]
		case words[0] == "toolchain" && len(words) == 2:
			mod.toolchain = strings.TrimPrefix(words[1], "go")
		case words[0] == "require" && len(words) == 3:
			mod.requires[strings.Trim(words[1], `"`)] = words[2]
		case words[0] == "replace":
			_, target, _ := strings.Cut(strings.Join(words, " "), "=> ")
			replaced[words[1]] = strings.Fields(target)
		}
	}
	// What is compiled is the replacement, not the module it replaces.
	for module, target := range replaced {
		delete(mod.requires, module)
		if len(target) == 2 {
			mod.requires[target[0]] = target[1]
		}
	}
	return mod
}

// compareVersions compares two versions like v1.2.3 or 1.26.12. A missing
// number counts as lower than 0, and a pre-release as lower than its release.
func compareVersions(a, b string) int {
	left, right := versionNumbers(a), versionNumbers(b)
	for i := range left {
		if left[i] != right[i] {
			if left[i] < right[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func versionNumbers(version string) [4]int {
	numbers := [4]int{-1, -1, -1, 1}
	version, _, _ = strings.Cut(strings.TrimPrefix(version, "v"), "+")
	version, _, preRelease := strings.Cut(version, "-")
	if preRelease {
		numbers[3] = 0
	}
	for i, part := range strings.SplitN(version, ".", 3) {
		if n, err := strconv.Atoi(part); err == nil {
			numbers[i] = n
		}
	}
	return numbers
}
