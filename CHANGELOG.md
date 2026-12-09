# Changelog

## 0.2.0

- Extract one deterministic folding engine shared by both entry points.
- Add a standalone HTTP/SSE proxy with a configurable upstream API base URL.
- Support separate local/upstream credentials through environment variables,
  bounded request bodies and concurrency, cancellation and graceful shutdown.
- Preserve the CLIProxyAPI C ABI plugin, safe model defaults, fixed archive
  epochs, native tails and UTF-8-aware truncation.
- Pass server-side conversation references through without folding.
- Add synthetic HTTP, C ABI and dual-binary parity checks, bilingual usage
  documentation, examples and GitHub CI/draft release workflows.
- Retain upstream licenses and third-party adapter attribution.

## 0.1.0-local.1

- Original local CLIProxyAPI-only interceptor implementation.
