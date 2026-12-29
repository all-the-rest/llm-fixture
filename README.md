# llm-fixture

Deterministic OpenAI-compatible HTTP model fixtures for local and CI integration tests. No real model, credentials, inference, or outgoing provider HTTP calls. This is a deliberately small, standard-library Go test double, not a production model server.

## Quick start

Requires Go 1.25 or Docker. From the repository:

    go test ./...
    go run . -scenario examples/two-turn.json

Use model fixture and a dummy API key (e.g. fixture-only). For Hans, set the OpenAI Chat Completions provider base URL to http://127.0.0.1:8080/v1 (Hans appends /chat/completions), but the Anthropic provider base URL to http://127.0.0.1:8080 (Hans appends /v1/messages). Use the equivalent service names inside a container network. Other clients should use the base path they expect; the actual Anthropic endpoint is /v1/messages. In another terminal:

    curl -fsS http://127.0.0.1:8080/readyz
    curl -sS http://127.0.0.1:8080/v1/models
    curl -sSN http://127.0.0.1:8080/v1/chat/completions \
      -H 'Content-Type: application/json' \
      -H 'Authorization: Bearer fixture-only' \
      -d '{"model":"fixture","stream":true,"messages":[{"role":"user","content":"Check the weather"}]}'
    curl -sS http://127.0.0.1:8080/_fixture/state

The next request in this example must contain the scripted tool result at messages[2]. The fixture only emits the requested tool call; the real harness executes the tool and submits its result. A test should assert both its own outcomes and the fixture state: remaining = 0, mismatches = 0. No request bodies are retained.

### Container

    docker build -t llm-fixture:local .
    docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges \
      -p 127.0.0.1:8080:8080 \
      -v "$PWD/examples/two-turn.json:/fixture/scenario.json:ro" \
      llm-fixture:local

Bind only to loopback on the host. This local CLI defaults to loopback; the container explicitly binds 0.0.0.0:8080 inside its isolated Docker network. **Do not expose it on a public interface.** The fixture intentionally performs no authentication; dummy authorization is ignored. Use only synthetic inputs and fixtures.

For CI, put the fixture and the test harness on a dedicated internal Docker network, disable Internet access for the harness as well, and do not publish model or control ports. For CI the pinned published image is preferred over a local build: pin by version tag AND digest, never `latest` (see Published image below; `examples/compose.yaml` is a complete Compose example using the published image). The following local-build Compose service shows the same service shape:

    services:
      llm-fixture:
        image: llm-fixture:local
        read_only: true
        cap_drop: [ALL]
        security_opt: [no-new-privileges:true]
        volumes:
          - ./examples/two-turn.json:/fixture/scenario.json:ro
        networks: [test-lan]
      # Add the test client on test-lan with its model base URL
      # set to http://llm-fixture:8080/v1 for OpenAI,
      # or http://llm-fixture:8080 for Hans's Anthropic provider.
    networks:
      test-lan:
        internal: true

Poll GET /readyz from the client with a finite deadline after container start. The scratch image has no shell or curl; don't configure a shell-based in-container healthcheck. The Dockerfile pins the Go builder version and uses a static nonroot binary; production/reproducibility-sensitive CI should pin the published fixture image by version tag AND digest, never `latest` (see Published image below). Build-time downloads are separate from isolated test runtime.

### Published image

Published image: `ghcr.io/all-the-rest/llm-fixture`, for platforms `linux/amd64` and `linux/arm64`. It has the same security framing as the local build: the fixture has NO authentication and is a test server only, runs nonroot (65532), with a read-only rootfs, `cap_drop: [ALL]`, `no-new-privileges`, on an internal network with NO published/host port, synthetic data only, and no real providers, credentials, inference, or outgoing provider HTTP calls. Never expose it publicly. A complete Compose example using the published image is in `examples/compose.yaml`; put the test client on the same internal network, with base URL `http://llm-fixture:8080/v1` (OpenAI) or `http://llm-fixture:8080` (Hans Anthropic), and poll `/readyz`.

First release `v0.1.0` (commit `81d93089bbb27bb92fdbf7d1073e055a0ad033ad`, also published as immutable tag `sha-81d93089bbb27bb92fdbf7d1073e055a0ad033ad`):

    docker pull ghcr.io/all-the-rest/llm-fixture:v0.1.0@sha256:a5314b970658b90c84c477268ed421920ac2a8ca8ef56c9149a2e5458a3b4b69

Manifest digest `sha256:a5314b970658b90c84c477268ed421920ac2a8ca8ef56c9149a2e5458a3b4b69` (multiarch index: `linux/amd64` + `linux/arm64`, with provenance/SBOM attestation manifests). The package is public: the release workflow's verification job pulled it anonymously (by digest and by version tag, no login) and ran the synthetic HTTP smokes against it by digest, and the package settings show it as public. For CI, pin the published image by version tag AND digest, never `latest` (this repository never pushes a `latest` tag).

Release process: `.github/workflows/release.yml` runs only on a push of a semver tag (`v*.*.*`) or by manual `workflow_dispatch` with a required `version` input (strict `vMAJOR.MINOR.POINT`; manual runs must be from `main` only and fail otherwise). Publishing is gated on the existing container smoke CI: the release workflow reuses `.github/workflows/container-smoke.yml` via `workflow_call`, and the publish job needs both version resolution and that smoke test to pass. The publish job's token has `packages: write` only (plus `contents: read`); OCI metadata labels (source/revision/version) come from `docker/metadata-action`, and no fake license label is added. Tags are immutable — the full semver tag and the `sha-<full commit>` tag — and the workflow refuses to overwrite either if it already exists (bump the version instead); `latest` is never pushed. The multiarch image is published with provenance and SBOM attestations. A post-publish verification job on a fresh runner (contents: read only, no login) proves anonymous pull by digest and by version tag, checks the manifest contains both `linux/amd64` and `linux/arm64`, and runs the internal-network synthetic HTTP smokes against the published image BY DIGEST.

Visibility note: the `all-the-rest/llm-fixture` package was created public, which the verification job proved via anonymous pull. In general a new GHCR package can be created private, and visibility can only be changed by an organization/package admin in the web UI PACKAGE settings (there is no API for this); the post-publish verification job's anonymous-pull proof fails until a package is public — that is intended. If that ever happens, make it public in the package settings, then use "Re-run failed jobs" on the release run (not re-run all, which the immutability guard blocks) to re-verify.

## Scenario version 1

The read-only JSON file is loaded and checked at startup. Fields are shown in lower camelCase; Go's case-insensitive struct field matching also accepts their original field names. Unknown struct fields are rejected. Each scenario names one model and contains a sequential list of named steps. Each step matches exact values through JSON Pointers evaluated against the current request. All predicates must match; object keys and array indices are supported, missing and null are distinct, and numeric equality uses the exact JSON number spelling. Select only relevant paths so incidental request fields do not break a test.

    {
      "version": 1,
      "model": "fixture",
      "capabilities": {
        "streaming": true,
        "tools": true,
        "imageInput": true
      },
      "steps": [
        {
          "name": "first-answer",
          "match": {
            "/messages/0/content": "hello"
          },
          "reply": {
            "text": ["Hello", " there"],
            "usage": {"prompt": 4, "completion": 2}
          }
        }
      ]
    }

A successful match reserves/consumes the step before any delay or stream. A mismatch or exhausted sequence returns 409 and increments a counter without consuming a step. Invalid request syntax, unsupported content/capabilities, or request capacity errors return errors before matching; no step is consumed. Errors include no submitted content. Failed/cancelled responses still consume their matched step; script the retry explicitly.

Supported reply fields:
- text: ordered string fragments.
- reasoning: optional synthetic reasoning_content extension (client support varies). Emitted before text.
- tools: array of {id, name, args}; args is an array of string fragments which concatenate to one JSON object. Tool starts and fragments are distinct SSE chunks. The non-streaming response assembles arguments into one JSON string.
- finish: stop, tool_calls, length, or content_filter; defaults to tool_calls when tools are present, otherwise stop.
- usage: optional prompt/completion counts; streamed as final usage-only chunk if requested via stream_options.include_usage, otherwise only included in non-streaming responses.
- delayMS: before first response, 0 to 30,000.
- chunkDelayMS: between SSE delta/finish frames, 0 to 1,000. A scenario whose conservative total scripted delay (including framing and hang) exceeds 210 seconds is rejected at startup.
- status: exclusive scripted HTTP failure, 400 to 599; retryAfter optionally adds a Retry-After header in seconds.
- fault: eof (ends the stream without finish or [DONE]) or hang (holds stream until client cancellation, capped at 30 seconds; only for streaming). Valid tool arguments are required; malformed wire bytes are not synthesized.

See examples/two-turn.json and examples/vision.json.

## Startup capability selection

All implemented capabilities are enabled by default. Set any of capabilities.streaming, capabilities.tools, capabilities.imageInput to false in the scenario to disable the feature. Disabled features are rejected by the fixture rather than silently simulated. A scenario that scripts disabled tools or stream faults is rejected at startup. GET /_fixture/capabilities reports the active settings.

Image inputs accept Chat Completions message content arrays using text and image_url objects (http/https or data:image/ URL-shaped strings). URLs and data are treated as opaque metadata, never fetched, decoded, analyzed, or logged. Match on paths such as /messages/0/content/1/type to assert the presence of the intended image part. The returned answer still comes exclusively from the scenario. It does NOT prove that the visual content was understood.

## Isolation and limits

One process/container = one scenario execution. Concurrent caller allocation is mutex-protected but ordering follows actual arrival; for reproducible parallel tests start a separate instance/port per worker and use separate synthetic scenario files. No runtime reset API; to reset, restart the instance. Observability is aggregate counts only, not a log of potentially sensitive message bodies. The scenario and individual request bodies have a 1 MiB maximum each, at most 1,024 steps and 128 chunks per reply, 16 simultaneous completion calls, bounded request time, header size, and delay. The fixture has no persistent storage. Mount synthetic files read-only, run nonroot and use an internal network; the caller must explicitly configure its provider Base URL and prevent fallback to real providers.

## Additional wire adapters

Use the optional step api selector ("chat", "responses", or "anthropic") to restrict a scripted response to one protocol, keeping JSON Pointers on that API's actual request shape. Without it any enabled generation API can consume a matching step. Embeddings are independent of generation steps.

- POST /v1/messages: Anthropic Messages requires a positive integer max_tokens (fixture limit 10,000,000) and supports JSON and named SSE events: message_start, content blocks for text, thinking and tool_use, per-block argument deltas, message_delta, and message_stop. Uses the Anthropic error envelope and stop reasons. Test tool results via tool_result content blocks and synthetic image inputs via image source metadata. No actual provider calls or model-specific signatures.
- POST /v1/responses: supports string input or arrays of message/function-call input items, text, synthetic reasoning summary, function calls and argument deltas, usage, and named SSE completion/incomplete events. previous_response_id is accepted only if the corresponding ID has been seen completing in this instance and store was not false. IDs are deterministic, scoped to this process (optionally set top-level instance to a distinct worker name, at most 32 ASCII alphanumeric, dash or underscore characters), and history is bounded by the maximum scenario length; the fixture remembers completed IDs, not user data or actual conversational history. Assert previous_response_id and any appended input using scenario JSON Pointer matches. Responses GET/delete, conversation objects, background execution and WebSockets are not supported. An actual model process would reconstruct conversation history; this fixture intentionally only validates wire semantics.
- POST /v1/embeddings: string or up to 64 strings, returns deterministic float32 arrays (encoding_format float, the API default) or base64-encoded little-endian float32 bytes (encoding_format base64, commonly used by SDKs), derived from SHA-256 of input and dimension block index. Startup capabilities.embeddingDimensions defaults to 8, max 1024; a request may select dimensions at most the configured value. Inputs are never retained. Synthetic usage is zero. This is a repeatable vector fixture, not a semantic embedding model; do not benchmark relevance or retrieval quality with it. Token arrays and encoding formats other than float/base64 are unsupported.

All these endpoints are enabled by default. Set capabilities.chatCompletions, capabilities.responses, capabilities.anthropic or capabilities.embeddings to false to reject requests to the associated API. Global streaming, tools and imageInput settings also constrain generation endpoints.

## Protocol scope

Implemented:
- GET /readyz, /v1/models, /_fixture/state, /_fixture/capabilities
- POST /v1/chat/completions JSON and SSE (one assistant choice); real wire text/reasoning and fragmented tool arguments, usage, synthetic HTTP errors and truncated streams.
- Cancellation of request delays or held SSE streams via HTTP request context.
- Anthropic Messages and Responses subsets described above, and deterministic embeddings.

Not implemented: Responses WebSocket transport, full Responses persistence, actual reasoning or image understanding, semantic embeddings, files, authentication, rate limiting beyond fixture concurrency limits, arbitrary malformed byte streams, provider-specific reasoning semantics, or general OpenAI conformance. Further protocol adapters can share matcher/state once tested against actual consumer needs.

Inspired by OpenCode v1.3.15 TestLLMServer and its scripted request/response matching, not copied from it. Existing Hans provider unit fakes and OpenChat FakeBackend remain useful; this utility adds a real HTTP boundary for cross-project integration tests.
