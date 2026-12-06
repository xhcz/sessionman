# Contributing to SessionMan

Thank you for helping make coding-agent workflows simpler without weakening their native tools.

## Before opening a change

Use an issue for a user-visible behavior change or a new agent capability. Small correctness, documentation, and maintenance fixes can go directly to a pull request.

A capability proposal should include native evidence: the exact CLI help, stable local file, or documented protocol that SessionMan would use. SessionMan does not infer model catalogs, credential state, or session behavior.

## Development setup

Requirements:

- Go 1.25
- The native agent CLI needed by any live integration you are changing

```bash
git clone https://github.com/<OWNER>/sessionman.git
cd sessionman
make verify
```

`make verify` formats the Go source, runs static checks and tests, audits protocol consistency, builds `bin/sm`, and exercises smoke commands. It is the required local check before a pull request.

`make smoke-transcript-cross-live` runs all 12 ordered conversion directions among Claude, Codex, Pi and agy with real model turns: the six original Claude↔Codex, Claude↔Pi and Codex↔Pi directions, plus the six agy↔Claude, agy↔Codex and agy↔Pi directions. Each source generates a unique token; each destination must retrieve that exact token after conversion without tools or a repeated token in the retrieval prompt. This check also runs under `make smoke-live` and requires all four agents' credentials and available quota. Override models with `AX_CROSS_CLAUDE_MODEL` (default `haiku`), `AX_CROSS_CODEX_MODEL` (Codex default), and `AX_CROSS_PI_MODEL` (default `deepseek/deepseek-flash`), and `AX_CROSS_AGY_MODEL` (default `gemini-3.8-flash-low`). Raw command inputs, outputs, and the result matrix are saved in the reported temporary evidence directory; a failed source or target fails the check.

## Design rules

- Preserve native configuration, credential, and session stores as facts.
- Prefer deleting duplicated concepts over adding translation layers.
- Keep drivers orthogonal; do not grow a single adapter with unrelated optional methods.
- Add a shared command only when the underlying agents share a real workflow and semantics.
- Pass native arguments after `--` without reinterpretation.
- Log raw external input, output, and errors only through the opt-in debug protocol.
- Do not add compatibility behavior unless the current design requires it.

See [product principles](docs/product-principles.md) and [architecture](docs/architecture.md) for the rationale.

## Pull requests

- Keep each change focused on one user outcome.
- Update user-facing documentation with behavior changes.
- Add or update tests for implementation changes.
- Record native evidence when a driver or capability changes.
- Confirm `make verify` passes.

By participating, you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md).
