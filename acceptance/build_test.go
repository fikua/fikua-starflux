package acceptance

import (
	"slices"
	"strings"
	"testing"
)

// Go fixes its last two versions. For each version line, the first release
// without a known vulnerability of the standard library on 2026-12-26
// (vuln.go.dev). A later line passes: this is a floor, so time alone does not
// break it, and Renovate keeps go.mod up to date.
var goFloor = map[string]string{"1.26": "1.26.12", "1.27": "1.27.5"}

// Example 4: the version of Go of the installers still gets fixes.
func TestExample4_TheGoVersionStillGetsFixes(t *testing.T) {
	mod := goModFiles(t)["go.mod"]
	version := mod.goVersion
	if mod.toolchain != "" && compareVersions(mod.toolchain, version) > 0 {
		version = mod.toolchain
	}
	if compareVersions(version, "1.26.0") < 0 {
		t.Fatalf("go.mod asks for Go %s, want 1.26.12 or later, with its three numbers: older versions get no fixes", version)
	}
	numbers := strings.SplitN(version, ".", 3)
	if floor := goFloor[numbers[0]+"."+numbers[1]]; floor != "" && compareVersions(version, floor) < 0 {
		t.Errorf("go.mod asks for Go %s, which has known vulnerabilities; the first fixed version is %s", version, floor)
	}
}

// Example 4: the five installers are built with the Go of go.mod.
func TestExample4_EveryInstallerIsBuiltWithTheGoVersionOfGoMod(t *testing.T) {
	w, p := publisher(t)
	for _, j := range builders(t, w, p) {
		if j.container != "" && !strings.Contains(j.container, "@sha256:") {
			t.Errorf("job %s runs in the image %s, which is not pinned by digest", j.id, j.container)
		}
		checkGoOfBuilder(t, j)
	}
}

func checkGoOfBuilder(t *testing.T, j job) {
	t.Helper()
	ready := false
	for _, s := range j.steps {
		if !s.runsOn(t, j, versionTag, false) {
			continue
		}
		if action(s) == "actions/setup-go" {
			if s.with["go-version-file"] != "go.mod" || s.with["go-version"] != "" {
				t.Errorf("job %s installs a Go that is not the one of go.mod: %v", j.id, s.with)
			}
			ready = true
		}
		if strings.HasPrefix(s.uses, "docker://") && !strings.Contains(s.uses, "@sha256:") {
			t.Errorf("job %s uses the image %s, which is not pinned by digest", j.id, s.uses)
		}
		if values := s.script.vars["GOTOOLCHAIN"]; slices.ContainsFunc(values, func(v string) bool { return v != "local" && v != "auto" }) {
			t.Errorf("job %s changes the version of Go with GOTOOLCHAIN=%v", j.id, values)
		}
		for _, c := range s.script.commands {
			if bringsItsOwnGo(c) {
				t.Errorf("job %s takes Go from somewhere else, not from go.mod: %s", j.id, c)
			}
			if !ready && (c.words[0] == "go" || packagesTheApp(c)) {
				t.Errorf("job %s runs %q before it installs the Go of go.mod", j.id, c)
			}
		}
	}
	if !ready {
		t.Errorf("job %s does not install the Go of go.mod", j.id)
	}
}

func bringsItsOwnGo(c command) bool {
	contains := func(part string) bool {
		return slices.ContainsFunc(c.words, func(w string) bool { return strings.Contains(w, part) })
	}
	switch {
	case contains("fyne-cross"):
		return true // it compiles inside its own image
	case c.starts("docker"), c.starts("podman"):
		usesImage := c.has("run") || c.has("pull") || c.has("build") || c.has("create")
		return usesImage && !contains("@sha256:")
	case c.has("install") && c.words[0] != "go":
		return slices.ContainsFunc(c.words, func(w string) bool {
			return w == "go" || strings.HasPrefix(w, "golang") || strings.HasPrefix(w, "go@")
		})
	}
	return false
}

var pullRequest = event{"pull_request", "refs/pull/1/merge"}

// testJobs gives the jobs that run every Go test for a pull request.
func testJobs(t *testing.T) []job {
	t.Helper()
	var result []job
	for _, w := range loadWorkflows(t) {
		if !startsOn(w.on, pullRequest) || !everyPullRequest(asMap(asMap(w.on)["pull_request"])) {
			continue
		}
		for _, j := range w.jobs {
			if !j.hidesFailure && j.runsOn(t, pullRequest, false) && testStep(t, j) >= 0 {
				result = append(result, j)
			}
		}
	}
	return result
}

// testStep gives the position of the step that runs every test, or -1.
func testStep(t *testing.T, j job) int {
	t.Helper()
	return slices.IndexFunc(j.steps, func(s step) bool {
		return !s.hidesFailure && s.runsOn(t, j, pullRequest, false) && slices.ContainsFunc(s.script.commands, runsEveryTest)
	})
}

// everyPullRequest reports whether the filters let through a change of go.mod
// in a new pull request and in each of its updates.
func everyPullRequest(filters map[string]any) bool {
	types := asList(filters["types"])
	if len(types) > 0 && !(slices.Contains(types, "opened") && slices.Contains(types, "synchronize")) {
		return false
	}
	return filters["paths"] == nil && filters["paths-ignore"] == nil
}

func runsEveryTest(c command) bool {
	isFilter := func(w string) bool {
		return strings.HasPrefix(w, "-run") || strings.HasPrefix(w, "-skip") || strings.HasPrefix(w, "-short")
	}
	hidden := c.next == "||" || c.next == "|"
	return c.starts("go", "test") && c.has("./...") && !slices.ContainsFunc(c.words, isFilter) && !hidden
}

// Example 7: an update that breaks the tests is not merged. Each pull request
// runs every test, and a broken one makes the check fail.
func TestExample7_EachPullRequestRunsEveryTest(t *testing.T) {
	if len(testJobs(t)) == 0 {
		t.Error("no job runs `go test ./...` for each pull request and fails with it")
	}
}

// Never: an update changes the magnitudes and no test sees it. The images of
// the test are in Git LFS: they have to arrive before `go test`.
func TestNever_ThePullRequestTestsRunWithoutTheRealImages(t *testing.T) {
	jobs := testJobs(t)
	if len(jobs) == 0 {
		t.Fatal("no job runs every test for a pull request")
	}
	for _, j := range jobs {
		before := j.steps[:testStep(t, j)]
		if !slices.ContainsFunc(before, func(s step) bool { return s.runsOn(t, j, pullRequest, false) && bringsTheImages(s) }) {
			t.Errorf("job %s runs `go test` without the images of testdata/fits: the checkout before it needs `lfs: true`", j.id)
		}
	}
}

func bringsTheImages(s step) bool {
	if action(s) == "actions/checkout" && s.with["lfs"] == "true" {
		return true
	}
	return slices.ContainsFunc(s.script.commands, func(c command) bool { return c.starts("git", "lfs", "pull") })
}
