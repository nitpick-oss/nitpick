package svgset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Completer returns a model's reply to one prompt. It is the whole of what the
// generator needs from a model, so the retry and the extraction can be tested
// without one.
type Completer interface {
	Complete(ctx context.Context, prompt string) (string, error)
}

// attempts is one try and one retry that shows the model what was wrong. A
// third would be paying to hope.
const attempts = 2

// Generate asks the model to draw spec and returns a file that passed
// Validate. A reply that fails is sent back once with the reason.
func Generate(ctx context.Context, c Completer, spec Spec) ([]byte, error) {
	prompt := promptFor(spec)

	var last error
	for range attempts {
		reply, err := c.Complete(ctx, prompt)
		if err != nil {
			return nil, fmt.Errorf("svgset: %s: %w", spec.Name, err)
		}

		svg, err := extractSVG(reply)
		if err == nil {
			err = Validate(svg)
		}
		if err == nil {
			return svg, nil
		}

		last = err
		prompt = promptFor(spec) + "\n\nYour last answer was refused: " + err.Error() +
			"\nAnswer again with one corrected SVG and nothing else."
	}
	return nil, fmt.Errorf("svgset: %s: refused after %d attempts: %w", spec.Name, attempts, last)
}

func promptFor(spec Spec) string {
	return `Draw one SVG image for a code review bot's pull request comments.

` + spec.Brief + `

Rules, all of which are checked by a program and a failing file is thrown away:
- Reply with the SVG only. No code fence, no explanation.
- The root is <svg xmlns="http://www.w3.org/2000/svg" viewBox="..."> and the viewBox matches the size above.
- Use only these elements: svg, g, defs, title, desc, path, rect, circle, ellipse, line, polyline, polygon, text, tspan, linearGradient, radialGradient, stop, clipPath.
- No script, style, image, use, foreignObject or link. No style or on* attributes. No external references: url() may only point at an id in the same file.
- Under ` + fmt.Sprint(MaxBytes) + ` bytes.
- It is shown on both GitHub's light and dark themes: use a filled shape behind any text, or colors that read on either, and no page-sized background.
- Add a <title> and an aria-label that say what it shows.
- Use font-family="system-ui, sans-serif".`
}

// extractSVG takes the first <svg ...>...</svg> out of a reply. Models wrap
// their answer in a fence or a sentence however they are told not to, and the
// validator, not this, decides whether what is inside is acceptable.
func extractSVG(reply string) ([]byte, error) {
	start := strings.Index(reply, "<svg")
	if start < 0 {
		return nil, errors.New("svgset: the reply has no <svg> element")
	}
	end := strings.LastIndex(reply, "</svg>")
	if end < start {
		return nil, errors.New("svgset: the reply has no closing </svg>")
	}
	return []byte(reply[start : end+len("</svg>")]), nil
}

// OpenRouter completes a prompt through OpenRouter's chat completions endpoint.
type OpenRouter struct {
	// Key is the credential. It is sent as a bearer token and never printed.
	Key string

	// Model is the OpenRouter model id. There is no default: ids change, and
	// a guess here would be a guess about what the operator is paying for.
	Model string

	// BaseURL defaults to OpenRouter's API.
	BaseURL string

	// HTTP defaults to a client with a generous timeout, since drawing takes
	// a while.
	HTTP *http.Client
}

// Complete sends prompt as one user message and returns the first choice.
func (o OpenRouter) Complete(ctx context.Context, prompt string) (string, error) {
	if o.Key == "" || o.Model == "" {
		return "", errors.New("openrouter: a key and a model are both required")
	}
	base := o.BaseURL
	if base == "" {
		base = "https://openrouter.ai/api/v1"
	}
	client := o.HTTP
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}

	body, err := json.Marshal(map[string]any{
		"model":    o.Model,
		"messages": []map[string]string{{"role": "user", "content": prompt}},
	})
	if err != nil {
		return "", fmt.Errorf("openrouter: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(base, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("openrouter: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+o.Key)
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("openrouter: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", fmt.Errorf("openrouter: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// The status and a short body, which carry the model-not-found and
		// out-of-credit answers. The request is not echoed: it holds the key's
		// header in some proxies' logs and the operator does not need it.
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		return "", fmt.Errorf("openrouter: HTTP %d: %s", resp.StatusCode, snippet)
	}

	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("openrouter: decode response: %w", err)
	}
	if len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return "", errors.New("openrouter: the reply had no content")
	}
	return out.Choices[0].Message.Content, nil
}
