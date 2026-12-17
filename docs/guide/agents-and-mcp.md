# Agents and MCP

`nitpick mcp` exposes nitpick's review, security, slop, and inspection tools over Model Context Protocol (stdio). It uses the repository's `.nitpick.yaml` and provider environment without posting to GitHub, returning structured results directly to the coding agent.

## Install into an MCP client

Register nitpick automatically across every detected client on your machine:

```bash
nitpick setup -dry-run   # preview files to edit
nitpick setup            # write client entries
```

Or configure a single client:

```bash
nitpick mcp clients                        # list supported clients and paths
nitpick mcp install claude-code -print     # preview entry
nitpick mcp install claude-code            # write project entry
```

### Supported client locations

| Client | Project config | User config (`-user`) |
|---|---|---|
| Claude Code | `.mcp.json` | Supported |
| Cursor | `.cursor/mcp.json` | Supported |
| VS Code | `.vscode/mcp.json` | Supported |
| OpenCode | `opencode.json` | Supported |
| Gemini CLI | `.gemini/settings.json` | Supported |
| Claude Desktop | User only | Supported |
| Windsurf | User only | Supported |
| Codex | User only | Supported |

Run `nitpick mcp install <client> -h` for exact paths and flags. Reinstalling updates only the nitpick command and arguments while keeping other MCP servers, environment variables, timeouts, and disabled state intact.

## Timeouts and progress heartbeats

- **Server deadline**: `review` defaults to a 30-minute total deadline. Override per call with `timeout_seconds` (`1` to `86400`; `0` keeps the default).
- **Client timeout**: must exceed the server deadline because a review makes multiple model requests. For Codex, `nitpick mcp install` sets `tool_timeout_sec = 3600` when unset.
- **Progress heartbeats**: clients sending an MCP progress token receive stage updates and a 30-second heartbeat showing elapsed time.
- **Deadline errors**: cancellation and deadlines propagate to model requests and credential commands. A timeout returns an error, never a clean review.

For very large local runs that exceed an editor's MCP timeout, run `nitpick review -dry-run` directly in a terminal.

## Exposed MCP tools

| Tool | Purpose |
|---|---|
| `review` | Review uncommitted changes or a git range; returns findings, analyzer outcomes, gate status, and `complete` / `failed_stages`. |
| `full_review` | Review a full repository or named paths with coverage breakdown (`covered`, `unreviewed`, `unbudgeted`, `skipped`). |
| `repo_score` | Whole-tree review plus normalized per-kloc scorecard. |
| `code_smell` | Maintainability, readability, and slop audit for given paths. |
| `ai_slop` | Slop detector; pass `no_model: true` for deterministic checks only. |
| `security_scan` | Required deterministic security scanners plus optional model pass. |
| `explain_config` | Return resolved configuration and provenance for the repository. |

## Manual stdio invocation

Start the server manually only if your client requires an explicit command:

```bash
nitpick mcp -repo .
```

Standard output is reserved for MCP JSON-RPC framing. Pass `-v` to write diagnostic logs to standard error. See [All workflows](../usage.md#starting-a-repository-off) for standalone CLI usage.
