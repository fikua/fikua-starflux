package acceptance

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const root = ".."

// step is one step of a job, for one combination of its matrix.
type step struct {
	uses, run, shell, condition string
	with, env                   map[string]string
	rawWith                     map[string]string // with its ${{ }}
	hidesFailure                bool
	script                      script
}

// job is one job for one combination of its matrix. A job that calls a
// workflow of this repository is replaced with the jobs of that workflow.
type job struct {
	id, workflow string
	needs        []string
	conditions   []string
	container    string
	runsOnLabel  string
	values       map[string]string // matrix.* and env.*
	env          map[string]string
	hidesFailure bool
	steps        []step
	external     string // a workflow of another repository, not readable here
}

type workflow struct {
	file string
	on   any
	jobs []job
}

func read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("cannot read %s: %v", name, err)
	}
	return string(data)
}

func readYAML(t *testing.T, name string) map[string]any {
	t.Helper()
	value, err := parseYAML(read(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return asMap(value)
}

func loadWorkflows(t *testing.T) []workflow {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	var all []workflow
	for _, entry := range entries {
		if ext := path.Ext(entry.Name()); ext == ".yml" || ext == ".yaml" {
			all = append(all, loadWorkflow(t, ".github/workflows/"+entry.Name()))
		}
	}
	return all
}

func loadWorkflow(t *testing.T, file string) workflow {
	t.Helper()
	doc := readYAML(t, file)
	w := workflow{file: file, on: doc["on"]}
	jobs := asMap(doc["jobs"])
	for _, id := range slices.Sorted(maps.Keys(jobs)) {
		w.jobs = append(w.jobs, loadJob(t, file, id, asMap(jobs[id]), texts(doc["env"]))...)
	}
	return w
}

func texts(value any) map[string]string {
	result := map[string]string{}
	for key, v := range asMap(value) {
		result[key] = asText(v)
	}
	return result
}

func isTrue(value any) bool { return value != nil && asText(value) != "false" && asText(value) != "" }

func loadJob(t *testing.T, file, id string, data map[string]any, env map[string]string) []job {
	t.Helper()
	base := job{id: id, workflow: file, needs: asList(data["needs"]), hidesFailure: isTrue(data["continue-on-error"])}
	if text := asText(data["if"]); text != "" {
		base.conditions = []string{text}
	}
	if called := asText(data["uses"]); called != "" {
		return calledJobs(t, base, called)
	}
	var result []job
	for _, combination := range combinations(t, asMap(asMap(data["strategy"])["matrix"])) {
		j := base
		j.values = combination
		j.env = map[string]string{}
		for _, source := range []map[string]string{env, texts(data["env"])} {
			for key, value := range source {
				j.env[key] = fill(value, combination, "${}")
				j.values["env."+key] = j.env[key]
			}
		}
		j.container = asText(data["container"])
		if image := asText(asMap(data["container"])["image"]); image != "" {
			j.container = image
		}
		j.container = fill(j.container, j.values, "${}")
		defaults := asText(asMap(asMap(data["defaults"])["run"])["shell"])
		j.runsOnLabel = fill(strings.Join(asList(data["runs-on"]), " "), j.values, "")
		windows := strings.Contains(j.runsOnLabel, "windows")
		if defaults == "" && windows {
			defaults = "pwsh"
		}
		j.steps = loadSteps(t, data["steps"], j, defaults)
		result = append(result, j)
	}
	return result
}

// calledJobs gives the jobs of a workflow called with `uses:`.
func calledJobs(t *testing.T, caller job, called string) []job {
	t.Helper()
	if !strings.HasPrefix(called, "./") {
		caller.external = called
		caller.values = map[string]string{}
		return []job{caller}
	}
	var result []job
	for _, inner := range loadWorkflow(t, strings.TrimPrefix(called, "./")).jobs {
		for i, need := range inner.needs {
			inner.needs[i] = caller.id + "/" + need
		}
		inner.id = caller.id + "/" + inner.id
		inner.workflow = caller.workflow
		inner.needs = append(inner.needs, caller.needs...)
		inner.conditions = append(slices.Clone(caller.conditions), inner.conditions...)
		inner.hidesFailure = inner.hidesFailure || caller.hidesFailure
		result = append(result, inner)
	}
	return result
}

func loadSteps(t *testing.T, value any, j job, defaultShell string) []step {
	t.Helper()
	items, _ := value.([]any)
	var steps []step
	for _, item := range items {
		data := asMap(item)
		s := step{
			uses:         asText(data["uses"]),
			shell:        asText(data["shell"]),
			condition:    asText(data["if"]),
			with:         texts(data["with"]),
			rawWith:      texts(data["with"]),
			env:          texts(data["env"]),
			hidesFailure: isTrue(data["continue-on-error"]),
			run:          asText(data["run"]),
		}
		if strings.HasPrefix(s.uses, "./") {
			action := readYAML(t, strings.TrimPrefix(s.uses, "./")+"/action.yml")
			steps = append(steps, loadSteps(t, asMap(action["runs"])["steps"], j, defaultShell)...)
			continue
		}
		if s.shell == "" {
			s.shell = defaultShell
		}
		for key, v := range s.with {
			s.with[key] = fill(v, j.values, "${}")
		}
		s.script = readScript(t, s, j)
		steps = append(steps, s)
	}
	return steps
}

// readScript reads the commands of a step and of the scripts of the
// repository that it runs.
func readScript(t *testing.T, s step, j job) script {
	t.Helper()
	powershell := s.shell == "pwsh" || s.shell == "powershell"
	result := parseScript(fill(s.run, j.values, "${}"), powershell)
	for _, source := range []map[string]string{j.env, s.env} {
		for key, value := range source {
			result.vars[key] = append(result.vars[key], fill(value, j.values, "${}"))
		}
	}
	for _, c := range slices.Clone(result.commands) {
		for _, word := range c.words[:min(2, len(c.words))] {
			name := path.Clean(word)
			if path.Ext(name) != ".sh" || strings.HasPrefix(name, "..") || path.IsAbs(name) {
				continue
			}
			inner := parseScript(read(t, name), false)
			result.commands = append(result.commands, inner.commands...)
			for key, values := range inner.vars {
				result.vars[key] = append(result.vars[key], values...)
			}
		}
	}
	return result
}

// combinations gives the values of `matrix.*` for each job of a matrix.
func combinations(t *testing.T, matrix map[string]any) []map[string]string {
	t.Helper()
	if _, ok := matrix["exclude"]; ok {
		t.Fatal("the tests do not understand `exclude` in a matrix")
	}
	result := []map[string]string{{}}
	base := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(matrix)) {
		values, isList := matrix[key].([]any)
		if key == "include" || !isList {
			continue
		}
		var next []map[string]string
		for _, previous := range result {
			for _, value := range values {
				combination := maps.Clone(previous)
				flatten("matrix."+key, value, combination)
				next = append(next, combination)
			}
		}
		base["matrix."+key] = true
		result = next
	}
	included, _ := matrix["include"].([]any)
	if len(included) > 0 && len(base) == 0 {
		result = nil
	}
	for _, item := range included {
		extra := map[string]string{}
		flatten("matrix", item, extra)
		result = include(result, extra, base)
	}
	return result
}

func include(all []map[string]string, extra map[string]string, base map[string]bool) []map[string]string {
	extended := false
	for _, combination := range all {
		fits := len(base) > 0
		for key := range base {
			if value, ok := extra[key]; ok && value != combination[key] {
				fits = false
			}
		}
		if fits {
			maps.Copy(combination, extra)
			extended = true
		}
	}
	if !extended {
		all = append(all, extra)
	}
	return all
}

func flatten(prefix string, value any, into map[string]string) {
	if m, ok := value.(map[string]any); ok {
		for key, v := range m {
			flatten(prefix+"."+key, v, into)
		}
		return
	}
	into[prefix] = asText(value)
}

// runsOn reports whether the job runs for the event. When a job that it needs
// failed, failed is true.
func (j job) runsOn(t *testing.T, e event, failed bool) bool {
	t.Helper()
	conditions := j.conditions
	if len(conditions) == 0 {
		conditions = []string{""}
	}
	for _, text := range conditions {
		if !check(t, text, j, e, failed) {
			return false
		}
	}
	return true
}

func (s step) runsOn(t *testing.T, j job, e event, failed bool) bool {
	t.Helper()
	return check(t, s.condition, j, e, failed)
}

func check(t *testing.T, text string, j job, e event, failed bool) bool {
	t.Helper()
	values := e.values()
	maps.Copy(values, j.values)
	result := "success"
	if failed {
		result = "failure"
	}
	for _, need := range j.needs {
		values["needs."+need+".result"] = result
	}
	ok, err := condition(text, context{values: values, failed: failed})
	if err != nil {
		t.Fatalf("%s, job %s: %v", j.workflow, j.id, err)
	}
	return ok
}

// waitsFor reports whether j needs the other job, directly or through others.
func (w workflow) waitsFor(j job, other string) bool {
	for _, need := range j.needs {
		if need == other || strings.HasPrefix(other, need+"/") {
			return true
		}
		for _, middle := range w.jobs {
			if (middle.id == need || strings.HasPrefix(middle.id, need+"/")) && w.waitsFor(middle, other) {
				return true
			}
		}
	}
	return false
}

func action(s step) string {
	name, _, _ := strings.Cut(s.uses, "@")
	return name
}
