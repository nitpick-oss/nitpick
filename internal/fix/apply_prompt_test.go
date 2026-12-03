package fix

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
)

// recordingLLM answers every request with one canned reply and keeps what it was sent.
type recordingLLM struct {
	mu     sync.Mutex
	system []string
	reply  string
}

func (m *recordingLLM) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, msg := range msgs {
		if msg.Role == llms.RoleSystem {
			m.system = append(m.system, msg.Content)
		}
	}
	return &llms.Response{Content: m.reply}, nil
}

func (m *recordingLLM) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, errors.New("not supported")
}
func (m *recordingLLM) Provider() llms.Provider { return "recording" }
func (m *recordingLLM) Model() string           { return "recording" }

// A model that is never told a finding can be wrong has no reason to decline one. The model
// answers whatever it is sent, so asserting on what it returns would pass with the sentence gone.
func TestApplyTellsTheModelAFindingCanBeWrongAndThatDecliningIsAllowed(t *testing.T) {
	model := &recordingLLM{reply: `{"files":[],"skipped":[{"path":"a.go","reason":"the code already does this"}]}`}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "openai", Model: "m"})
	res, err := Apply(t.Context(), client, Request{
		Findings: []Finding{{Path: "a.go", Line: 1, Body: "wrong claim", Fingerprint: "aa11bb22cc33"}},
		Files:    map[string]string{"a.go": "package a\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(model.system) != 1 {
		t.Fatalf("the model saw %d system messages, want 1", len(model.system))
	}
	sys := model.system[0]
	for _, want := range []string{"can be wrong", "confirm from the code", "put the finding in skipped"} {
		if !strings.Contains(sys, want) {
			t.Errorf("the system prompt does not say %q", want)
		}
	}
	if !strings.Contains(sys, "Guessing is worse than declining") {
		t.Error("the sentence replaced the existing instruction to decline rather than guess")
	}
	if len(res.Edits) != 0 || res.Skipped["a.go"] != "the code already does this" {
		t.Errorf("a decline came back as edits=%v skipped=%v", res.Edits, res.Skipped)
	}
}

// The sentence is the last text of the prompt because that is where the study measured it.
func TestTheSentenceUnderMeasurementEndsTheShippedPrompt(t *testing.T) {
	if !strings.HasSuffix(system, findingCanBeWrong) {
		t.Fatal("the shipped prompt does not end with the sentence the study measured")
	}
}

// apply is the seam a study uses to compare prompts. If it ignored its argument, both arms would send
// the same text and the study would report no difference, which reads as a finding and is the
// instrument being blind.
func TestApplySendsTheInstructionItIsGivenAndApplyTheShippedOne(t *testing.T) {
	req := Request{
		Findings: []Finding{{Path: "a.go", Line: 1, Body: "claim", Fingerprint: "aa11bb22cc33"}},
		Files:    map[string]string{"a.go": "package a\n"},
	}
	sent := func(call func(*llm.Client) error) string {
		t.Helper()
		model := &recordingLLM{reply: `{"files":[],"skipped":[]}`}
		client := llm.NewClientForTest(model, config.ModelSpec{Provider: "openai", Model: "m"})
		if err := call(client); err != nil {
			t.Fatal(err)
		}
		if len(model.system) != 1 {
			t.Fatalf("the model saw %d system messages, want 1", len(model.system))
		}
		return model.system[0]
	}
	custom := sent(func(c *llm.Client) error { _, err := apply(t.Context(), c, req, "SENTINEL INSTRUCTION"); return err })
	if !strings.HasPrefix(custom, "SENTINEL INSTRUCTION") || strings.Contains(custom, "applying code review findings") {
		t.Errorf("apply did not send the instruction it was given: %.80q", custom)
	}
	shipped := sent(func(c *llm.Client) error { _, err := Apply(t.Context(), c, req); return err })
	if !strings.HasPrefix(shipped, system) {
		t.Errorf("Apply did not send the shipped prompt: %.80q", shipped)
	}
}
