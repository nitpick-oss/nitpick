package llm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// EnvTraceDir selects an operator-owned directory for JSONL model call traces.
const EnvTraceDir = "NITPICK_TRACE_DIR"

// TraceRecord captures one model call and its response for offline evaluation
// and training data extraction.
type TraceRecord struct {
	Timestamp   time.Time             `json:"timestamp"`
	Provider    string                `json:"provider"`
	Model       string                `json:"model"`
	Role        string                `json:"role"`
	Cached      bool                  `json:"cached,omitempty"`
	Messages    []llms.Message        `json:"messages"`
	Tools       []llms.Tool           `json:"tools,omitempty"`
	ToolChoice  *llms.ToolChoice      `json:"tool_choice,omitempty"`
	Temperature *float64              `json:"temperature,omitempty"`
	MaxTokens   *int                  `json:"max_tokens,omitempty"`
	Reasoning   *llms.ReasoningConfig `json:"reasoning,omitempty"`
	Response    *llms.Response        `json:"response,omitempty"`
	DurationMS  int64                 `json:"duration_ms"`
	Error       string                `json:"error,omitempty"`
}

var traceDumpMu sync.Mutex

func recordTraceDump(ctx context.Context, provider, model string, cached bool, msgs []llms.Message, opts []llms.CallOption, resp *llms.Response, started time.Time, callErr error) {
	dir := strings.TrimSpace(os.Getenv(EnvTraceDir))
	if dir == "" {
		return
	}
	applied := llms.ApplyOptions(opts...)
	rec := TraceRecord{
		Timestamp:   started.UTC(),
		Provider:    provider,
		Model:       model,
		Role:        CallRole(ctx),
		Cached:      cached,
		Messages:    msgs,
		Tools:       applied.Tools,
		ToolChoice:  applied.ToolChoice,
		Temperature: applied.Temperature,
		MaxTokens:   applied.MaxTokens,
		Reasoning:   applied.Reasoning,
		Response:    resp,
		DurationMS:  time.Since(started).Milliseconds(),
	}
	if callErr != nil {
		rec.Error = callErr.Error()
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')

	traceDumpMu.Lock()
	defer traceDumpMu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "traces.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(line)
	_ = f.Close()
}
