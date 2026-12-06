package login

import (
	"fmt"
	"strings"
)

// WorkflowOptions say what the generated workflow talks to.
type WorkflowOptions struct {
	// Server is written into both the notary and the insights inputs, so the two cannot
	// point at different servers.
	Server string
	// OIDCAudience, when set, authenticates the notary with the job's own identity token
	// for this audience instead of a stored token. The server must be set to accept it.
	OIDCAudience string
}

// serverInputs are the Action inputs that point a run at the server, as the lines of a
// `with:` block at the given indentation. The notary credential is the only part that
// differs between the two ways of authenticating.
func serverInputs(o WorkflowOptions, indent string) string {
	var b strings.Builder
	line := func(format string, a ...any) { b.WriteString(indent + fmt.Sprintf(format, a...) + "\n") }
	line("notary-url: %s", o.Server)
	if o.OIDCAudience != "" {
		line("notary-oidc-audience: %s", o.OIDCAudience)
	} else {
		line("notary-token: ${{ secrets.NITPICK_NOTARY_TOKEN }}")
	}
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
		perms += "  id-token: write       # for notary-oidc-audience\n"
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
      - uses: nitpick-oss/nitpick@v1
        with:
          # The model comes from .nitpick.yaml, or set provider and model here.
          api-key: ${{ secrets.LLM_API_KEY }}
          fail-on: none
          dry-run: true         # inspect the job summary, then remove this line
          skip-drafts: true
` + serverInputs(o, "          ")
}

// Secrets are the repository secrets the workflow reads, for a person to be told what to
// create. The notary token is not one when the job authenticates with its identity.
func Secrets(o WorkflowOptions) []string {
	out := []string{"LLM_API_KEY"}
	if o.OIDCAudience == "" {
		out = append(out, "NITPICK_NOTARY_TOKEN")
	}
	return append(out, "NITPICK_INSIGHTS_TOKEN")
}
