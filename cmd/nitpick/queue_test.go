package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMergeQueueActionReviewsTheEventRange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Action runs a POSIX shell script")
	}
	data, err := os.ReadFile("../../action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Runs struct {
			Steps []struct {
				Name string
				Run  string
			}
		}
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	script := ""
	for _, step := range action.Runs.Steps {
		if step.Name == "Review" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("no review step")
	}
	actionPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "nitpick")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CAPTURE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, head := range []string{"beef0002", ""} {
		capture := filepath.Join(t.TempDir(), "args")
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = append([]string{"PATH=" + dir + ":" + os.Getenv("PATH"), "EVENT_NAME=merge_group", "MERGE_BASE=beef0001", "MERGE_HEAD=" + head,
			"CAPTURE=" + capture, "GITHUB_WORKSPACE=" + dir, "GITHUB_OUTPUT=" + filepath.Join(dir, "output")},
			"NITPICK_CONFIG=", "NITPICK_FAIL_ON=", "NITPICK_MAX_ROUNDS=", "NITPICK_STOP_AT=", "NITPICK_INSTRUCTION=", "NITPICK_DRY_RUN=false", "NITPICK_SKIP_DRAFTS=false", "NITPICK_ALLOW_DEGRADED_TRIAGE=false", "NITPICK_COMMAND=review", "PR_NUMBER=", "IS_FORK=false", "NITPICK_ARGS=", "ACTION_PATH="+actionPath)
		output, err := cmd.CombinedOutput()
		if head == "" {
			if err == nil {
				t.Fatal("missing merge-group SHA succeeded")
			}
			continue
		}
		if err != nil {
			t.Fatalf("review step: %v: %s", err, output)
		}
		args, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(args), "-base\nbeef0001\n-head\nbeef0002\n") {
			t.Fatalf("queued range missing: %s", args)
		}
	}
}

// The notary and insights inputs reach the binary as flags, and the credential
// reaches it as the variable the CLI reads, through the step action.yml defines
// and not through a copy of its logic.
func TestActionPassesNotaryAndInsightsInputsToTheBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Action runs a POSIX shell script")
	}
	data, err := os.ReadFile("../../action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Runs struct {
			Steps []struct {
				Name string
				Run  string
				Env  map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	var script string
	var declared map[string]string
	for _, step := range action.Runs.Steps {
		if step.Name == "Review" {
			script, declared = step.Run, step.Env
		}
	}
	if script == "" {
		t.Fatal("no review step")
	}
	actionPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "nitpick")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CAPTURE\"\nenv | grep -E '^(NITPICK_NOTARY_TOKEN|NITPICK_INSIGHTS_TOKEN|NITPICK_OBSERVABILITY_|LANGFUSE_)' > \"$CAPTURE.env\"; exit 0\n"
	if err := os.WriteFile(binary, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(set ...string) (string, string, string, error) {
		capture := filepath.Join(t.TempDir(), "args")
		// Every variable the step declares exists on a real runner, empty when
		// its input is, so start from that and set what the case names.
		env := []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "CAPTURE=" + capture, "GITHUB_WORKSPACE=" + dir,
			"GITHUB_OUTPUT=" + filepath.Join(dir, "output"), "EVENT_NAME=workflow_dispatch", "PR_NUMBER=7",
			"NITPICK_COMMAND=review", "NITPICK_DRY_RUN=false", "ACTION_PATH=" + actionPath}
		for name := range declared {
			if !strings.HasPrefix(name, "NITPICK_IN_") {
				continue
			}
			env = append(env, name+"=")
		}
		for _, name := range []string{"NITPICK_CONFIG", "NITPICK_FAIL_ON", "NITPICK_MAX_ROUNDS", "NITPICK_STOP_AT", "NITPICK_INSTRUCTION",
			"NITPICK_SKIP_DRAFTS", "NITPICK_ALLOW_DEGRADED_TRIAGE", "NITPICK_ARGS", "IS_FORK"} {
			env = append(env, name+"=")
		}
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = slices.Concat(env, set)
		out, err := cmd.CombinedOutput()
		args, _ := os.ReadFile(capture)
		vars, _ := os.ReadFile(capture + ".env")
		return string(args), string(vars), string(out), err
	}

	args, vars, out, err := run("NITPICK_IN_NOTARY_URL=https://np.example", "NITPICK_IN_NOTARY_TOKEN=npt_n",
		"NITPICK_IN_REQUIRE_NOTARY=true", "NITPICK_IN_INSIGHTS_URL=https://np.example", "NITPICK_IN_INSIGHTS_TOKEN=npt_i",
		"NITPICK_IN_OBS_EXPORTER=langfuse", "NITPICK_IN_LANGFUSE_PUBLIC_KEY=pk", "NITPICK_IN_LANGFUSE_SECRET_KEY=sk")
	if err != nil {
		t.Fatalf("review step: %v: %s", err, out)
	}
	for _, want := range []string{"-notary\nhttps://np.example\n", "-require-notary\n", "-insights\nhttps://np.example\n"} {
		if !strings.Contains(args, want) {
			t.Errorf("args lack %q:\n%s", want, args)
		}
	}
	for _, want := range []string{"NITPICK_NOTARY_TOKEN=npt_n", "NITPICK_INSIGHTS_TOKEN=npt_i", "NITPICK_OBSERVABILITY_EXPORTER=langfuse", "LANGFUSE_SECRET_KEY=sk"} {
		if !strings.Contains(vars, want) {
			t.Errorf("environment lacks %q:\n%s", want, vars)
		}
	}
	if strings.Contains(args, "npt_n") || strings.Contains(args, "sk") {
		t.Errorf("a credential reached the command line: %s", args)
	}

	// With nothing set the binary sees what it saw before these inputs existed.
	args, vars, out, err = run()
	if err != nil {
		t.Fatalf("review step: %v: %s", err, out)
	}
	if strings.Contains(args, "-notary") || strings.Contains(args, "-insights") || vars != "" {
		t.Errorf("empty inputs changed the run:\nargs: %s\nenv: %s", args, vars)
	}

	// An input that cannot work stops the step before the binary runs.
	_, _, out, err = run("NITPICK_IN_NOTARY_URL=https://np.example")
	if err == nil || !strings.Contains(out, "notary-url needs notary-token") {
		t.Errorf("a notary URL with no credential did not stop the step: %v: %s", err, out)
	}
}

func TestActionAutoAnalyzersSelectsWorkflowAndHTMLTools(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Action runs a POSIX shell script")
	}
	data, err := os.ReadFile("../../action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Runs struct {
			Steps []struct {
				Name string
				Run  string
			}
		}
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	script := ""
	for _, step := range action.Runs.Steps {
		if step.Name == "Decide which analyzers to install" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("missing analyzer selection step in action.yml")
	}

	repo := t.TempDir()
	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitRun("init")
	gitRun("config", "user.email", "test@example.com")
	gitRun("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "README.md")
	gitRun("commit", "-m", "base")
	base := gitRun("rev-parse", "HEAD")

	if err := os.MkdirAll(filepath.Join(repo, ".github/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".github/workflows/ci.yml"), []byte("name: ci\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "index.html"), []byte("<html></html>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "-A")
	gitRun("commit", "-m", "add workflow and html")
	head := gitRun("rev-parse", "HEAD")

	ghOut := filepath.Join(t.TempDir(), "output")
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"WANT=auto",
		"BASE_SHA=" + base,
		"HEAD_SHA=" + head,
		"GITHUB_WORKSPACE=" + repo,
		"GITHUB_OUTPUT=" + ghOut,
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("analyzer selection step failed: %v: %s", err, out)
	}
	raw, err := os.ReadFile(ghOut)
	if err != nil {
		t.Fatal(err)
	}
	var wantLine string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if after, ok := strings.CutPrefix(line, "want="); ok {
			wantLine = after
		}
	}
	got := strings.Split(wantLine, ",")
	for _, tool := range []string{"yamllint", "actionlint", "zizmor", "htmlhint", "gitleaks"} {
		if !slices.Contains(got, tool) {
			t.Errorf("auto analyzers = %v, missing %q", got, tool)
		}
	}
}
