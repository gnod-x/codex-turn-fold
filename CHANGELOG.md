# Changelog

## 0.2.5

- Add `compaction_guard_domains` to select summary protection independently of history folding. Omission preserves the existing domain behavior. Guard-only requests retain native history and bypass the processed size cap.
- Add opt-in `trigger_bytes` folding to the shared engine. Freeze deterministic sub-epochs before the turn threshold, preserve a native step, and keep the original chunk algorithm at the turn threshold. Zero preserves existing behavior.
- Retain Rust/Cargo, TypeScript/Node and structured JSON/CLI failure diagnostics within the existing tool-output budget.
- Accept verification and analysis vocabulary in compaction handoffs. Substantive summaries with all three core continuity groups and at least 600 visible characters may omit explicit verification keywords; short, repetitive and incomplete summaries remain rejected.
- Warn once per configuration file state when a selected native Codex auth cannot be mapped for domain filtering. Preserve routing authority and omit credentials, indices and configuration contents from the warning.
- Expand unit, C ABI and dual-mode checks for byte-triggered boundaries, stable archive bytes, tool pairs, research summaries and route warning deduplication. Keep Python bytecode out of the repository.

- 新增默认关闭的 `trigger_bytes`：在轮数阈值前按固定步长归档，保留原生尾部；达到轮数阈值后沿用完整分组。
- 扩展 Rust、TypeScript/Node、JSON 和批量工具失败诊断；摘要保护支持只读研究、架构分析和至少 600 可见字符的核心交接格式。
- 域名路由映射失败时按配置状态去重告警，不记录凭据、索引或配置内容；补齐单测与两个入口的字节一致性验证。

## 0.2.4

- Select folding and summary checks by exact API hostname in the plugin. Recheck each attempt and skip unidentified destinations.
- Add opt-in request size, concurrency and memory controls. Keep model-only filtering and existing limits as the defaults.
- Preserve extended tool results and diagnostic lines in local archives. Omit nested encrypted fields in structured tool results.
- Expand offline tests for tool pairing, configuration reloads and request cancellation.

## 0.2.3

- Add an opt-in CLIProxyAPI compaction-summary guard configured with the client's user-message marker.
- Validate summary text incrementally across SSE events so a long series of small deltas can exceed 1 MiB. Report invalid summaries without exposing response text.
- Validate non-streaming summaries and synthesize the final assistant item when an otherwise valid terminal response omits it.
- Keep the standalone proxy and unmarked plugin requests unchanged. Track in-flight guarded requests and release them through the host lifecycle callback.

## 0.2.2

- Preserve native instruction, tool-definition and encrypted Agent positions by splitting fixed epochs into archive segments.
- Retain diagnostic lines within the existing output cap and quote embedded archive/role delimiters.
- Borrow immutable JSON slices during folding to reduce transient copies.
- Preserve matched native tool call/result pairs across archive, epoch and instruction boundaries, and keep pending tail calls unchanged.
- Match tool call IDs within their tool family, quote unmatched old records, and redact encrypted collaboration arguments in unmatched calls.
- Pass through malformed but non-empty server-side session references.
- Keep both entry points on the shared engine; public defaults and streaming proxy behavior remain unchanged.

## 0.2.1

- Preserve archived developer/system messages and encrypted Agent messages as native items after each archive.
- Omit blank/zero-width assistant placeholders and redact encrypted collaboration message arguments in archives.
- Include turn/epoch and before/after byte counts in the plugin log message.
- Keep the standalone and C ABI entry points on the same updated folding algorithm.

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
