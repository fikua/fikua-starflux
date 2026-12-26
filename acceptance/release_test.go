package acceptance

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The five installers of 0.3.0. The website links to these names.
var installers = []string{
	"starflux-darwin-amd64.dmg",
	"starflux-darwin-arm64.dmg",
	"starflux-linux-amd64.tar.gz",
	"starflux-linux-arm64.tar.gz",
	"starflux-windows-amd64-setup.exe",
}

var versionTag = event{"push", "refs/tags/v9.9.9"}

// Actions that create, publish or change a release by themselves.
var publishingActions = []string{
	"softprops/action-gh-release", "ncipollo/release-action", "actions/create-release",
	"actions/upload-release-asset", "svenstaro/upload-release-action", "goreleaser/goreleaser-action",
}

const releasePlease = "googleapis/release-please-action"

// publishes reports whether the step makes a release public. A draft is not
// public: the website and the download links use the last published release.
func (s step) publishes() bool {
	if slices.Contains(publishingActions, action(s)) {
		return s.with["draft"] != "true"
	}
	return slices.ContainsFunc(s.script.commands, publishesRelease)
}

func publishesRelease(c command) bool {
	switch {
	case c.starts("gh", "release", "create"):
		return !isDraft(c.words)
	case c.starts("gh", "release", "edit"):
		return c.has("--draft=false")
	case c.starts("gh", "api"):
		return slices.ContainsFunc(c.words, func(w string) bool { return strings.Contains(w, "/releases") })
	}
	return false
}

func isDraft(words []string) bool {
	return slices.Contains(words, "--draft") || slices.Contains(words, "--draft=true") || slices.Contains(words, "-d")
}

// publisher finds the only job that publishes, and its workflow.
func publisher(t *testing.T) (workflow, job) {
	t.Helper()
	var found []job
	var in workflow
	for _, w := range loadWorkflows(t) {
		for _, j := range w.jobs {
			if startsOn(w.on, versionTag) && slices.ContainsFunc(j.steps, step.publishes) {
				found, in = append(found, j), w
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one job that publishes the release for a v* tag, found %d", len(found))
	}
	return in, found[0]
}

// builders gives the jobs whose files the publisher downloads.
func builders(t *testing.T, w workflow, p job) []job {
	t.Helper()
	var result []job
	for _, j := range w.jobs {
		if j.id != p.id && slices.ContainsFunc(j.steps, func(s step) bool {
			return action(s) == "actions/upload-artifact" && s.runsOn(t, j, versionTag, false) && downloads(t, p, s.with["name"])
		}) {
			result = append(result, j)
		}
	}
	if len(result) == 0 {
		t.Fatal("no job gives its files to the job that publishes")
	}
	return result
}

func downloads(t *testing.T, p job, artifact string) bool {
	t.Helper()
	return slices.ContainsFunc(p.steps, func(s step) bool {
		if action(s) != "actions/download-artifact" || !s.runsOn(t, p, versionTag, false) {
			return false
		}
		pattern := s.with["pattern"]
		if pattern == "" {
			pattern = s.with["name"]
		}
		return pattern == "" || overlap(pattern, artifact)
	})
}

// overlap compares two names that may have a `*` or an unknown value.
func overlap(a, b string) bool {
	a, b = strings.ReplaceAll(a, "${}", "*"), strings.ReplaceAll(b, "${}", "*")
	forward, _ := path.Match(a, b)
	backward, _ := path.Match(b, a)
	return forward || backward
}

// Example 3: 0.3.1 has the same five installers as 0.3.0.
func TestExample3_TheReleaseBuildsTheSameFiveInstallers(t *testing.T) {
	w, p := publisher(t)
	checkBuildsTheFive(t, builders(t, w, p), versionTag)
}

func checkBuildsTheFive(t *testing.T, jobs []job, e event) {
	t.Helper()
	var names []string
	for _, j := range jobs {
		if !j.runsOn(t, e, false) {
			t.Errorf("job %s does not run for %s: its installers are missing", j.id, e)
			continue
		}
		if !j.packages(t, e) {
			t.Errorf("job %s does not run `fyne package`: it does not make the application", j.id)
		}
		names = append(names, installerNames(t, j, e)...)
	}
	for _, want := range installers {
		if !slices.ContainsFunc(names, func(name string) bool { return overlap(name, want) }) {
			t.Errorf("no job makes %s for %s; the names found are %v", want, e, names)
		}
	}
}

// packages reports whether the job makes the application for the event.
func (j job) packages(t *testing.T, e event) bool {
	t.Helper()
	return slices.ContainsFunc(j.steps, func(s step) bool {
		return s.runsOn(t, j, e, false) && slices.ContainsFunc(s.script.commands, packagesTheApp)
	})
}

func packagesTheApp(c command) bool {
	isFyne := func(w string) bool {
		return strings.EqualFold(path.Base(strings.Trim(w, "${}")), "fyne")
	}
	at := slices.Index(c.words, "package")
	return at > 0 && slices.ContainsFunc(c.words[:at], isFyne)
}

// installerNames gives the file names of installers that the commands and the
// uploads of a job use.
func installerNames(t *testing.T, j job, e event) []string {
	t.Helper()
	var names []string
	vars := map[string][]string{}
	for _, s := range j.steps {
		if !s.runsOn(t, j, e, false) {
			continue
		}
		for key, values := range s.script.vars {
			vars[key] = append(vars[key], values...)
		}
		words := strings.Fields(s.with["path"])
		for _, c := range s.script.commands {
			words = append(words, c.words...)
			names = append(names, innoSetupOutput(t, c)...)
		}
		for _, word := range words {
			for _, value := range expand(word, vars) {
				if name := path.Base(value); strings.HasPrefix(name, "starflux-") && isInstaller(name) {
					names = append(names, name)
				}
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func isInstaller(name string) bool {
	return strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".dmg") || strings.HasSuffix(name, ".exe")
}

// innoSetupOutput gives the name that the Inno Setup script of a command
// writes.
func innoSetupOutput(t *testing.T, c command) []string {
	t.Helper()
	if !strings.Contains(strings.ToLower(c.words[0]), "iscc") {
		return nil
	}
	for _, word := range c.words {
		name := strings.ReplaceAll(word, `\`, "/")
		if path.Ext(name) != ".iss" {
			continue
		}
		for _, line := range strings.Split(read(t, name), "\n") {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "OutputBaseFilename="); ok {
				return []string{value + ".exe"}
			}
		}
	}
	return nil
}

// Example 8: one of the five installers fails and nothing is published.
func TestExample8_NothingIsPublishedWhenTheJobOfAnInstallerFails(t *testing.T) {
	w, p := publisher(t)
	if !p.runsOn(t, versionTag, false) {
		t.Fatalf("job %s does not run for a v* tag even when everything works", p.id)
	}
	for _, j := range builders(t, w, p) {
		if !w.waitsFor(p, j.id) {
			t.Errorf("job %s publishes without waiting for %s", p.id, j.id)
		}
		if j.canHideFailure() {
			t.Errorf("job %s has continue-on-error: when its installer fails, the release goes on", j.id)
		}
	}
	if p.runsOn(t, versionTag, true) {
		t.Errorf("job %s also publishes when a job that it needs failed", p.id)
	}
}

// Example 8, with the real script of the job that publishes: the installers
// that arrive are real files, and `gh` only writes down what it is asked.
func TestExample8_NothingIsPublishedUnlessTheFiveInstallersArrive(t *testing.T) {
	_, p := publisher(t)
	t.Run("the five arrive", func(t *testing.T) {
		got := runPublisher(t, p, installers)
		if !got.published {
			t.Fatalf("the release is not published:\n%s", got.output)
		}
		if !slices.Equal(got.files, installers) {
			t.Errorf("published files = %v, want exactly %v", got.files, installers)
		}
		if got.tag != versionTag.refName() {
			t.Errorf("published tag = %q, want %q", got.tag, versionTag.refName())
		}
	})
	for i, missing := range installers {
		t.Run("without "+missing, func(t *testing.T) {
			if got := runPublisher(t, p, slices.Delete(slices.Clone(installers), i, i+1)); got.published {
				t.Errorf("a release without %s is published, with %v", missing, got.files)
			}
		})
	}
}

// Example 8: the job may run again, by hand or after a failure half way.
func TestExample8_RunningTheReleaseAgainIsSafe(t *testing.T) {
	_, p := publisher(t)
	t.Run("a published version is not touched", func(t *testing.T) {
		got := runPublisherOn(t, p, "published", installers, installers)
		if got.failed {
			t.Errorf("the job fails:\n%s", got.output)
		}
		for _, c := range got.calls {
			if !c.starts("gh", "release", "view") && !c.starts("gh", "release", "list") {
				t.Errorf("it changes a published release: %s", c)
			}
		}
	})
	for _, present := range [][]string{installers[:1], installers[2:4], installers} {
		t.Run("a draft with "+strings.Join(present, " "), func(t *testing.T) {
			got := runPublisherOn(t, p, "draft", present, installers)
			if got.failed || !got.published {
				t.Fatalf("the release is not finished:\n%s", got.output)
			}
			if !slices.Equal(got.files, installers) {
				t.Errorf("published files = %v, want exactly %v", got.files, installers)
			}
		})
	}
}

// Example 3: the website shows the latest release, so the one that has just
// been published has to be it.
func TestExample3_TheNewVersionIsTheLatestRelease(t *testing.T) {
	_, p := publisher(t)
	got := runPublisher(t, p, installers)
	if !got.published {
		t.Fatalf("the release is not published:\n%s", got.output)
	}
	if !got.publishing.has("--latest") && !got.publishing.has("--latest=true") {
		t.Errorf("the version is published without `--latest`: %s", got.publishing)
	}
	if got.publishing.has("--prerelease") || got.publishing.has("--prerelease=true") || got.publishing.has("-p") {
		t.Errorf("a pre-release is never the latest: %s", got.publishing)
	}
	if len(releasePleaseSteps(t)) > 0 && releasePleaseOption(t, "prerelease") {
		t.Error("release-please prepares a pre-release, which is never the latest")
	}
}

type publication struct {
	published, failed bool
	tag               string
	files             []string // the files of the release when it became public
	calls             []command
	publishing        command // the call that made it public
	output            string
}

// fakeGH behaves like `gh` for one release (absent, draft or published) and
// writes every call to a file.
const fakeGH = `#!/bin/sh
for word in "$@"; do printf '%s\n' "$word" >> "$FAKE/calls"; done
printf '\036\n' >> "$FAKE/calls"
state=$(cat "$FAKE/state")
all=" $* "
add() {
  for file in "$@"; do
    case "$file" in
    *.tar.gz | *.dmg | *.exe)
      name=$(basename "$file")
      case "$all" in *" --clobber "*) ;; *)
        if [ -f "$FAKE/assets/$name" ]; then
          echo "asset under the same name already exists: $name" >&2
          exit 1
        fi ;;
      esac
      touch "$FAKE/assets/$name" ;;
    esac
  done
}
case "$1 $2" in
"release list") exit 0 ;;
"release create")
  if [ "$state" != absent ]; then echo "a release with the same tag name already exists" >&2; exit 1; fi
  add "$@"
  case "$all" in
  *" --draft "* | *" --draft=true "* | *" -d "*) echo draft > "$FAKE/state" ;;
  *) echo published > "$FAKE/state" ;;
  esac
  exit 0 ;;
esac
if [ "$state" = absent ]; then echo "release not found" >&2; exit 1; fi
case "$1 $2" in
"release view")
  draft=false
  if [ "$state" = draft ]; then draft=true; fi
  case "$all" in
  *isDraft*--jq* | *isDraft*" -q "* | *--jq*isDraft* | *" -q "*isDraft*) echo "$draft" ;;
  *isDraft*) echo "{\"isDraft\":$draft}" ;;
  *assets*) ls "$FAKE/assets" ;;
  esac ;;
"release upload") add "$@" ;;
"release edit")
  case "$all" in *" --draft=false "*) echo published > "$FAKE/state" ;; esac ;;
esac
`

// runPublisher runs the job that publishes, for a v* tag, with these
// installers as the downloaded files and the release as release-please
// leaves it.
func runPublisher(t *testing.T, p job, files []string) publication {
	t.Helper()
	state := "absent"
	if skip, draft := releasePleaseMode(t); draft && !skip {
		state = "draft"
	}
	return runPublisherOn(t, p, state, nil, files)
}

// runPublisherOn does the same with a release in another state, which already
// has the files in present.
func runPublisherOn(t *testing.T, p job, state string, present, files []string) publication {
	t.Helper()
	box := newSandbox(t, p, versionTag, map[string]string{"gh": fakeGH})
	write(t, filepath.Join(box.tools, "calls"), "", 0o600)
	write(t, filepath.Join(box.tools, "state"), state+"\n", 0o600)
	write(t, filepath.Join(box.tools, "assets", ".keep"), "", 0o600)
	for _, name := range present {
		write(t, filepath.Join(box.tools, "assets", name), "", 0o600)
	}
	box.onAction = func(s step) {
		switch {
		case slices.Contains(publishingActions, action(s)):
			t.Fatalf("the test cannot run %s: publish with `gh release`", s.uses)
		case action(s) == "actions/download-artifact":
			placeFiles(t, box.dir, s, files)
		}
	}
	box.runJob(t)
	calls, err := os.ReadFile(filepath.Join(box.tools, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	result := readCalls(string(calls), present)
	result.output, result.failed = box.output.String(), box.failed
	return result
}

func write(t *testing.T, name, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func linkRepository(t *testing.T, dir string) {
	t.Helper()
	source, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.Symlink(filepath.Join(source, entry.Name()), filepath.Join(dir, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

func placeFiles(t *testing.T, dir string, s step, files []string) {
	t.Helper()
	for _, name := range files {
		folder := filepath.Join(dir, s.with["path"])
		if s.with["merge-multiple"] != "true" && s.with["name"] == "" {
			// Each artifact has its own folder.
			folder = filepath.Join(folder, strings.TrimSuffix(name, path.Ext(name)))
		}
		write(t, filepath.Join(folder, name), "installer", 0o600)
	}
}

// readCalls follows the calls to `gh` until the release is public. The release
// already had the files in present.
func readCalls(log string, present []string) publication {
	result := publication{files: slices.Clone(present)}
	for _, call := range strings.Split(log, "\x1e\n") {
		words := strings.Split(strings.TrimSuffix(call, "\n"), "\n")
		if len(words) < 2 {
			continue
		}
		c := command{words: append([]string{"gh"}, words...)}
		result.calls = append(result.calls, c)
		if result.published {
			continue
		}
		if c.starts("gh", "release", "create") || c.starts("gh", "release", "upload") {
			for _, word := range c.words[3:] {
				file, _, _ := strings.Cut(word, "#")
				if isInstaller(file) {
					result.files = append(result.files, path.Base(file))
				}
			}
		}
		if publishesRelease(c) {
			result.published, result.publishing = true, c
			if at := slices.IndexFunc(c.words, func(w string) bool { return strings.HasPrefix(w, "v") }); at >= 0 {
				result.tag = c.words[at]
			}
		}
	}
	slices.Sort(result.files)
	result.files = slices.Compact(result.files)
	return result
}

// Example 8: merging the pull request of release-please creates the tag and
// the release before any installer exists. That release has to be a draft, or
// not exist.
func TestExample8_ReleasePleaseDoesNotPublishAnEmptyRelease(t *testing.T) {
	skip, draft := releasePleaseMode(t)
	if !skip && !draft {
		t.Fatal("release-please publishes the release when its pull request is merged, without installers: it needs `draft` or `skip-github-release`")
	}
	if draft && !skip && !releasePleaseOption(t, "force-tag-creation") {
		t.Error("a draft has no tag until it is published, and the installers start from the tag: release-please needs `force-tag-creation`")
	}
}

// Example 8: GitHub starts no workflow from a tag that GITHUB_TOKEN creates.
// With that token the draft would wait for its installers for ever.
func TestExample8_TheTagOfReleasePleaseStartsTheRelease(t *testing.T) {
	if skip, _ := releasePleaseMode(t); skip {
		return // release-please creates no tag
	}
	for _, s := range releasePleaseSteps(t) {
		token := strings.ToLower(s.rawWith["token"])
		switch {
		case token == "":
			t.Error("release-please has no `token`: by default it uses GITHUB_TOKEN, and its tag starts no workflow")
		case strings.Contains(token, "github_token"), strings.Contains(token, "github.token"):
			t.Errorf("release-please uses %s: its tag starts no workflow", s.rawWith["token"])
		case !strings.Contains(token, "secrets.") && !strings.Contains(token, "steps."):
			t.Errorf("the test cannot see which token %s is", s.rawWith["token"])
		}
	}
}

// releasePleaseMode says if release-please creates no release at all (skip)
// or a draft.
func releasePleaseMode(t *testing.T) (skip, draft bool) {
	t.Helper()
	skip = true
	for _, s := range releasePleaseSteps(t) {
		skip = skip && s.with["skip-github-release"] == "true"
	}
	if skip {
		return true, false
	}
	return releasePleaseOption(t, "skip-github-release"), releasePleaseOption(t, "draft")
}

func releasePleaseSteps(t *testing.T) []step {
	t.Helper()
	var steps []step
	for _, w := range loadWorkflows(t) {
		for _, j := range w.jobs {
			for _, s := range j.steps {
				if action(s) == releasePlease {
					steps = append(steps, s)
				}
			}
		}
	}
	return steps
}

// releasePleaseOption reads an option of the configuration that the action
// uses. The value of the package wins over the general one.
func releasePleaseOption(t *testing.T, name string) bool {
	t.Helper()
	for _, s := range releasePleaseSteps(t) {
		if s.with["release-type"] != "" {
			return false // with this input the action does not read the file
		}
		file := s.with["config-file"]
		if file == "" {
			file = "release-please-config.json"
		}
		var config map[string]any
		if err := json.Unmarshal([]byte(read(t, file)), &config); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		value, _ := config[name].(bool)
		for _, pkg := range asMap(config["packages"]) {
			if own, ok := asMap(pkg)[name].(bool); ok {
				value = own
			}
		}
		if !value {
			return false
		}
	}
	return true
}

// Never: Renovate publishes a version by itself. Its pull requests and their
// merge to main must not reach anything that publishes or creates a tag.
func TestNever_AReleaseIsPublishedWithoutAVersionTag(t *testing.T) {
	publisher(t) // a v* tag does publish
	for _, w := range loadWorkflows(t) {
		for _, e := range eventsWithoutVersion(w.on) {
			if !startsOn(w.on, e) {
				continue
			}
			for _, j := range w.jobs {
				if j.runsOn(t, e, false) {
					checkDoesNotPublish(t, j, e)
				}
			}
		}
	}
}

func checkDoesNotPublish(t *testing.T, j job, e event) {
	t.Helper()
	if strings.Contains(j.external, "release") {
		t.Errorf("%s: %s runs %s, and the test cannot see if it publishes", j.workflow, e, j.external)
	}
	for _, s := range j.steps {
		if s.runsOn(t, j, e, false) && (s.publishes() || slices.ContainsFunc(s.script.commands, startsARelease)) {
			t.Errorf("%s: %s publishes a version or creates its tag in job %s", j.workflow, e, j.id)
		}
	}
}

// startsARelease reports whether a command creates a tag or merges a pull
// request, such as the one of release-please.
func startsARelease(c command) bool {
	mentionsTags := func(w string) bool {
		return strings.Contains(w, "tags") || strings.Contains(w, "git/refs") || strings.HasPrefix(w, "v")
	}
	switch {
	case c.starts("gh", "pr", "merge"):
		return true
	case c.starts("git", "tag"):
		return len(c.words) > 2 && !c.has("-l") && !c.has("--list")
	case c.starts("git", "push"), c.starts("gh", "api"):
		return slices.ContainsFunc(c.words[2:], mentionsTags)
	}
	return false
}

// eventsWithoutVersion gives everything that may start the workflow and is
// not a v* tag.
func eventsWithoutVersion(on any) []event {
	events := []event{
		{"push", "refs/heads/main"}, {"push", "refs/heads/renovate/go-modules"}, {"push", "refs/heads/v2"},
		{"push", "refs/tags/nightly"}, {"pull_request", "refs/pull/1/merge"},
	}
	names := asList(on)
	for name := range asMap(on) {
		names = append(names, name)
	}
	for _, name := range names {
		if name != "push" && name != "pull_request" && name != "workflow_call" {
			events = append(events, event{name, "refs/heads/main"}, event{name, "refs/heads/v2"})
		}
	}
	return events
}
