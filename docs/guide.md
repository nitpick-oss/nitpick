# Guide overview

nitpick runs static analyzers and LLM review agents against your changes using the provider and policy you configure. Every run reports both findings and coverage so you can tell a clean pass from an incomplete one.

| Goal | Start here |
|---|---|
| Run your first local review | [First review](getting-started.md) |
| Pick between fast, default, deep, swarm, or full review | [Reviewing changes](guide/reviewing-changes.md) and [Swarm review](swarm-review.md) |
| Automate PR comments and merge checks in CI | [GitHub Actions & CI](ci.md) |
| Tune models, routing, severity, and personas | [Configuration](configuration.md) and [Providers](providers.md) |
| Connect Claude Code, Cursor, Codex, or Gemini CLI | [Agents & MCP](guide/agents-and-mcp.md) |
| Run security scans, slop checks, or repo standards | [All workflows](usage.md) |
| Understand untrusted PR config and data boundaries | [Trust model](trust-model.md) |
| Look up exact commands, flags, or YAML keys | [CLI reference](reference/cli.md) and [Configuration reference](configuration-reference.md) |
