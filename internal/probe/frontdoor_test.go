package probe

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub applies an issue form's `labels:` only when the person opening the
// issue can triage the repository. An outside submitter's issue arrives with
// no label at all, so the probe workflow cannot gate on the label alone: it
// must recognise a submission by the form's title prefix, and a maintainer
// must be able to queue one by applying the label afterwards.

type issueForm struct {
	Title  string   `yaml:"title"`
	Labels []string `yaml:"labels"`
}

type probeWorkflow struct {
	On struct {
		Issues struct {
			Types []string `yaml:"types"`
		} `yaml:"issues"`
	} `yaml:"on"`
	Jobs map[string]struct {
		If    string `yaml:"if"`
		Steps []struct {
			Run string `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func readYAML(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestFrontDoorProbesSubmissionsFromOutsiders(t *testing.T) {
	var form issueForm
	readYAML(t, "../../.github/ISSUE_TEMPLATE/server-submission.yml", &form)
	var wf probeWorkflow
	readYAML(t, "../../.github/workflows/probe-submission.yml", &wf)

	prefix := strings.TrimSpace(form.Title)
	if prefix == "" {
		t.Fatal("the submission form must set a title prefix the workflow can recognise")
	}
	if len(form.Labels) != 1 {
		t.Fatalf("the submission form must carry exactly one label, got %v", form.Labels)
	}
	label := form.Labels[0]

	types := strings.Join(wf.On.Issues.Types, ",")
	for _, want := range []string{"opened", "labeled"} {
		if !strings.Contains(types, want) {
			t.Errorf("probe workflow must run on issues %q (has %q)", want, types)
		}
	}

	job, ok := wf.Jobs["probe"]
	if !ok {
		t.Fatal("probe workflow has no probe job")
	}
	titleGate := "startsWith(github.event.issue.title, '" + prefix + "')"
	if !strings.Contains(job.If, titleGate) {
		t.Errorf("an outsider's submission has no label, so the job must recognise it by %s; if is %q", titleGate, job.If)
	}
	if !strings.Contains(job.If, "github.event.label.name == '"+label+"'") {
		t.Errorf("applying the %q label must queue a probe; if is %q", label, job.If)
	}

	labels := false
	for _, s := range job.Steps {
		if strings.Contains(s.Run, "--add-label") && strings.Contains(s.Run, label) {
			labels = true
		}
	}
	if !labels {
		t.Errorf("the workflow must apply the %q label itself, so maintainers can find and re-queue submissions", label)
	}
}

// A proposed entry changes the seed counts, and the README states them; the
// propose job must rewrite and commit the README with the entry, or every
// automated pull request ships a README that the seed-count test rejects.
func TestProposeJobUpdatesReadmeCounts(t *testing.T) {
	var wf probeWorkflow
	readYAML(t, "../../.github/workflows/probe-submission.yml", &wf)
	job, ok := wf.Jobs["propose"]
	if !ok {
		t.Fatal("probe workflow has no propose job")
	}
	for _, s := range job.Steps {
		sync := strings.Index(s.Run, "go run ./cmd/seedcounts")
		add := strings.Index(s.Run, "git add servers.yaml README.md")
		commit := strings.Index(s.Run, "git commit")
		if sync >= 0 && add > sync && commit > add {
			return
		}
	}
	t.Error("the propose job must run cmd/seedcounts, then stage README.md with servers.yaml, before it commits")
}
