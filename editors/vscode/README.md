# nitpick for VS Code

Local code review, security scanning, and deterministic AI-slop checks inside VS Code, powered by the `nitpick` CLI.

## Prerequisites

Install the `nitpick` CLI on your `PATH` (or configure `nitpick.binaryPath`):

```bash
curl -fsSL https://nitpick-oss.github.io/nitpick/install.sh | sh
```

## Features

- **Inline Diagnostics**: maps `nitpick review`, `nitpick security`, and `nitpick slop` findings onto native VS Code squiggles (`Error`, `Warning`, `Information`, `Hint`).
- **Findings Sidebar**: groups active findings by file with click-to-jump navigation.
- **Quick Fixes**: offers `CodeAction` quick fixes whenever a finding includes a `suggestion` block.
- **Honest Status Bar**: distinguishes a complete clean run (`0 findings`) from an incomplete or errored run (`incomplete` / `error`).
- **Optional Save Hook**: set `nitpick.runSlopOnSave` to run offline, zero-credential AI-slop tell checks when saving a file.

## Commands

- `nitpick: Review Working Tree`
- `nitpick: Review Against Base Branch`
- `nitpick: Run Security Scan`
- `nitpick: Check AI Slop (No Model)`
- `nitpick: Clear Diagnostics`

## Development

```bash
cd editors/vscode
npm install
npm run typecheck
npm run build
npm test
```
