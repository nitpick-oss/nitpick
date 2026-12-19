package login

import (
	"fmt"
	"strings"
)

// WorkflowOptions say what the generated workflow talks to.
type WorkflowOptions struct {
	// Server is written into the server inputs so every component points at the
	// same nitpick-server deployment.
	Server string
	// OIDCAudience, when set, authenticates the workflow to notary, insights,
	// and (when Gateway is true) the LLM gateway with the job's GitHub Actions
	// identity token instead of stored static tokens.
	OIDCAudience string
	// Gateway routes model requests through nitpick-server's LLM gateway, so
	// the repository needs no LLM_API_KEY secret.
	Gateway bool
}

// serverInputs are the Action inputs that point a run at the server, as the lines of a
// `with:` block at the given indentation.
func serverInputs(o WorkflowOptions, indent string) string {
	var b strings.Builder
	line := func(format string, a ...any) { b.WriteString(indent + fmt.Sprintf(format, a...) + "\n") }
	if o.OIDCAudience != "" {
		line("server-url: %s", o.Server)
		line("oidc-audience: %s", o.OIDCAudience)
		if o.Gateway {
			line("gateway: true")
		}
		return b.String()
	}
	if o.Gateway {
		line("server-url: %s", o.Server)
		line("notary-token: ${{ secrets.NITPICK_NOTARY_TOKEN }}")
		line("insights-token: ${{ secrets.NITPICK_INSIGHTS_TOKEN }}")
		line("gateway: true")
		line("gateway-token: ${{ secrets.NITPICK_GATEWAY_TOKEN }}")
		return b.String()
	}
	line("notary-url: %s", o.Server)
	line("notary-token: ${{ secrets.NITPICK_NOTARY_TOKEN }}")
	line("insights-url: %s", o.Server)
	line("insights-token: ${{ secrets.NITPICK_INSIGHTS_TOKEN }}")
	return b.String()
}

// Snippet is the lines to add to an existing workflow's nitpick step, for a repository
// that already has one. It is printed and not merged: a workflow is a file people have
// edited, and rewriting it risks the edits.
func Snippet(o WorkflowOptions) string { return serverInputs(o, "          ") }

// Workflow is a complete workflow for a repository that has none.
func Workflow(o WorkflowOptions) string {
	perms := "  contents: read\n  pull-requests: write\n"
	if o.OIDCAudience != "" {
		perms += "  id-token: write       # for OIDC authentication to nitpick-server\n"
	}
	apiKeyLine := "          # The model comes from .nitpick.yaml, or set provider and model here.\n"
	if !o.Gateway {
		apiKeyLine += "          api-key: ${{ secrets.LLM_API_KEY }}\n"
	}
	return `name: Review
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]

permissions:
` + perms + `
concurrency:
  # A new push supersedes an in-flight review of the same pull request.
  group: nitpick-${{ github.event.pull_request.number }}
  cancel-in-progress: true

jobs:
  review:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0        # the reviewer needs history to diff against base
      - uses: nitpick-oss/nitpick@v3
        with:
` + apiKeyLine + `          fail-on: none
          dry-run: true         # inspect the job summary, then remove this line
          skip-drafts: true
` + serverInputs(o, "          ")
}

// Secrets are the repository secrets the workflow reads, for a person to be told what to
// create. With both OIDCAudience and Gateway set, the workflow needs zero secrets.
func Secrets(o WorkflowOptions) []string {
	var out []string
	if !o.Gateway {
		out = append(out, "LLM_API_KEY")
	}
	if o.OIDCAudience == "" {
		out = append(out, "NITPICK_NOTARY_TOKEN", "NITPICK_INSIGHTS_TOKEN")
		if o.Gateway {
			out = append(out, "NITPICK_GATEWAY_TOKEN")
		}
	}
	return out
}
