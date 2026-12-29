# codex-turn-fold

[简体中文](README.md)

A local history tool for long personal Codex sessions. It turns earlier messages
and tool results into deterministic text archives and keeps recent turns in
their native Responses format. Folding needs no extra model calls or database.

With the defaults, the first 65 of 80 model output blocks become an archive.
The latest 15 stay intact. Archives are lossy, so keep the original session.

Run the standalone program on your computer or load the CLIProxyAPI plugin.
Both use the same folding engine. The program listens on loopback by default
and sends the processed request to the Responses API you configure over HTTP/SSE.

## Local setup

Download a standalone archive from [Releases](https://github.com/gnod-x/codex-turn-fold/releases),
or build with Go 1.26.10+:

```bash
make build
./dist/codex-turn-fold -upstream https://api.openai.com/v1
```

Point your client at `http://127.0.0.1:8186/v1`. In this minimal mode, client
Authorization is forwarded and the default folding allowlist is `[gpt-6.1-sol]`.
Use [examples/proxy.yaml](examples/proxy.yaml) to select other models, set a fixed
upstream API key through an environment variable, or configure a separate local
access key. Explicit `models: []` enables all models except `skip_models`.

```bash
cp examples/proxy.yaml config.yaml
./dist/codex-turn-fold -config config.yaml -check
./dist/codex-turn-fold -config config.yaml
```

The example reads `OPENAI_API_KEY` from the environment. API keys do not belong
in the YAML file. Optional `-client-key-env TURN_FOLD_PROXY_KEY` authenticates
clients locally and keeps that credential separate from the upstream API key.
Non-loopback listeners require local authentication.

The upstream URL includes its API prefix. For example, `/v1/responses` maps to
`https://api.openai.com/v1/responses` without duplicating `/v1`.
See the [Codex provider example](examples/codex.toml) and the
[systemd user service](examples/codex-turn-fold.service).

## CLIProxyAPI plugin

Download a matching plugin release, or run `make plugin` with a C compiler.
Install `dist/codex-turn-fold.so` in the host plugin directory and merge
[examples/cliproxyapi.yaml](examples/cliproxyapi.yaml) into the existing host
configuration. Restart according to your deployment procedure.
See [plugin integration](docs/cliproxyapi.md). Use one folding entry point per
request chain to keep its boundaries predictable.

The plugin optionally accepts exact hostnames in `upstream_domains`. Omit the
list to fold before authentication. An empty list disables folding.
Set `compaction_guard_domains` to select summary protection independently.
Omitting it inherits `upstream_domains`, and an empty list disables summary
protection. With a list, selection for that feature runs after authentication
on each attempt.
This mode reads the host working directory's `config.yaml` (up to 2 MiB)
to match native Codex entries by the host's selected index. Only the index
and hostname are cached. Unresolved destinations are skipped.

Optional limits default to zero (off). `max_request_bytes` applies to all
requests, while `max_processed_request_bytes` applies only to requests selected
for folding, including short histories. A route selected only for summary
protection retains the original history. Oversize bodies return 413. `max_large_in_flight`
limits simultaneous requests of at least 1 MiB until completion (schema 2+,
503 when full). `memory_limit_mib` sets a soft Go runtime target up to 4096 MiB.

For clients that request handoffs through the regular Responses API, set
`compaction_guard_prefix` under `plugins.configs.codex-turn-fold` to the start
of the client's compaction prompt. The default is an empty string (off).
For example, if the prompt starts with the following sentence, use

```yaml
compaction_guard_prefix: "You are performing a CONTEXT CHECKPOINT COMPACTION."
```

The model filters still apply. The last `input` item must be a user message
whose text starts with the marker after leading whitespace. This check applies
even below the folding threshold. The host must supply unique request IDs,
response and stream interception, and request completion callbacks (schema 2+).

Only use this option for English or Chinese handoffs with a goal, progress,
test evidence and next steps. The last assistant message needs at least 160
visible characters and varied text. These checks cannot verify facts.
The plugin compares text across events, then emits the verified final
`response.output_item.done` and the original `response.completed`. It accepts
one JSON payload per SSE data line, up to 1 MiB per line and 256 KiB of
summary text, with no cumulative SSE size limit. It tracks up to eight requests.
An invalid summary returns `invalid_compaction_summary`. Clients should retain
the original history on errors and interrupted streams.

## Behavior and limitations

At 80 contiguous model-output blocks, the first 65 blocks become a frozen text
archive. The most recent 15 blocks remain native. At 144 blocks one archive is
kept, with a 79-block native tail; at 145 blocks there are two archives and a
15-block native tail. Consecutive assistant, reasoning and tool-call items form
one model-output block. Tool results and other non-model items end that block.

Archives preserve readable tool calls/results, stable prefixes, and UTF-8-safe
head/tail truncation. Default limits are 16 KiB per old tool input/output and
64 KiB per old message. Encrypted reasoning is discarded from old archives;
images and binary payloads become placeholders. Blank/zero-width/BOM-only
assistant placeholders are omitted but still count toward the original turns.
Old system/developer, additional_tools and encrypted Agent messages retain their
position between archive segments. One logical epoch may contain multiple archive
messages. Diagnostic lines share the tool-output byte budget with head/tail text.
Embedded archive tags and role-like lines are quoted; this is no absolute defense
against prompt injection. Ordinary Agent messages enter the archive;
encrypted collaboration message arguments become omission markers while other
arguments and the native tail remain intact. This is lossy and controls native
turn count: it does not guarantee fewer tokens or a larger context window.

Paired tool calls and results are matched by tool family and call ID, and remain
native together across archive, epoch, and instruction boundaries. Unmatched
old history is quoted as text, while pending calls in the native tail keep their
original JSON. Non-empty malformed conversation and previous-response references
pass through unchanged.

- Folding applies only to POST Responses requests with a complete `input` array.
  Invalid JSON, excluded models and short histories pass through unchanged.
- `previous_response_id` and `conversation` requests pass through unchanged;
  server-side history cannot be reconstructed by this proxy.
- The standalone proxy supports HTTP JSON and SSE, including prompt flushing, terminal events,
  upstream errors, response trailers and downstream cancellation. Generation
  requests are not retried at the application layer.
- WebSocket upgrades return 501; compressed Responses request bodies return 415.
- The standalone proxy passes other `/v1/*` APIs through, including
  `/v1/responses/compact`.
- `/healthz` reports local process health, not upstream model readiness.
- The standalone proxy and ordinary plugin requests pass responses through unchanged.
- The standalone proxy does not perform PII redaction. Check the order of any
  redaction plugins when filtering by destination.

The default listener is `127.0.0.1:8186`. Requests are limited to 32 MiB and four
in-flight requests, including the lifetime of SSE streams. Timeouts for reading
requests and waiting for response headers default to two minutes. SSE streams
have no overall write timeout. Standard HTTP proxy environment variables work.
Logs contain counts and generic errors, not credentials or request bodies.

## Development and releases

Dependencies are vendored. `make check` runs vet and race tests; `make all`
builds both modes. Standalone builds use CGO=0 and do not import the host SDK.
Python 3 synthetic ABI and dual-mode checks are available in `scripts/`.

GitHub Actions builds standalone archives for Linux/macOS/Windows amd64 and
arm64, and Linux amd64/arm64 plugin archives using Debian Bookworm. Tag workflows
verify the project before creating a draft release with licenses and checksums.
See [release instructions](docs/releasing.md).

[MIT license](LICENSE). Dependency and adapter notices are in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
