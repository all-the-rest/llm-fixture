# Experimental Blood native CLI

This isolated experiment is **not** a replacement for the existing Go image.
It implements ordinary synthetic OpenAI Chat Completions and Anthropic
Messages with JSON, progressive chunked SSE (including bounded chunk delays),
thinking/reasoning, tool-call argument fragments, finish/stop reasons, token
usage, readiness, models, deterministic float/base64 embeddings and state.
Responses JSON and progressive typed events support `previous_response_id`.
A per-server set records completed IDs (not payloads), bounded by the 1024
scenario steps. Only literal `store:false` opts out. Incomplete replies,
scripted errors, EOF and hang faults never publish IDs. Continuations require an
exact known ID and echo it in the initial and final response objects.

**Delivery limitation:** HTTP v0.0.30 has no synchronous terminal-flush
acknowledgment. Stored JSON as well as SSE uses a live Pull (chunked on
HTTP/1.1) with an initial yield, because buffered replies can invoke close
before socket writes. IDs publish only after terminal output and a `.Closed`
callback, not on reported peer disconnects or I/O errors. An abort that the
runtime does not observe before clean close may still leave an ID available;
a concurrent continuation may also be rejected after the client reads the
terminal bytes but before the reactor delivers close. This does not reproduce
Go's serialized flush and cancellation checks. The 16-flight limit covers
active Pull responses, not all requests from admission through body read and
final write as in Go. See the pinned implementation in
[exchange.blood](https://github.com/anomalyco/blood/blob/v0.0.30/pkg/http/server/exchange.blood)
and [app_service.blood](https://github.com/anomalyco/blood/blob/v0.0.30/pkg/http/server/app_service.blood).
Intentional `fault: "eof"` scripts close the HTTP stream normally after the
ordinary nonterminal frames, without chat finish/usage/[DONE], Anthropic
message_delta/message_stop, or the Responses final status event. Nonstream
requests cannot consume a fault step; the matched stream consumes it once.
`fault: "hang"` waits up to 30 seconds after the nonterminal frames.
`delayMS` delays only the body (including scripted errors): Pull sends the
head immediately. Reported disconnects release pending waits.
Matched ordinary scripted HTTP error replies use bounded status codes and
Retry-After with protocol-specific JSON; they consume exactly one step.
Ordinary capability switches control APIs, streaming and tool-shaped
synthetic inputs before step reservation. The image-input flag enables
opaque supplied image metadata shapes in Chat, Anthropic and
Responses. This is equivalent fixture validation only: no image decoding,
file access, URL fetching or vision model is implemented.
An opt-in `decision: true` capability accepts only synthetic label-only
`POST /v1/systemone` scenarios with a fixed `decisionLabel` and optional
`decisionTokens`. Requests require an opaque string state and an explicit choice
question containing only label keys mapped to null. The response is scripted;
there are no tool-choice questions, executable actions, model inference, or
external calls. The flag is fixture-scenario-only, not advertised in the
existing Go-compatible `/_fixture/capabilities` response. This experimental
extension is not a Go parity claim.
Embeddings use public deterministic fixture math (not a model), accept bounded
string batches, and never consume sequential scenario steps. Fixtures emit tool calls
but never execute any of them. Unsupported scenario features are refused
before binding. Keep Go for delayed response
headers, strict continuation delivery guarantees, and
Docker use until complete native parity is established. This is not a full
replacement. No real input, credentials or provider calls are needed.

## Build and smoke

Pin Blood 0.0.30, official release: https://github.com/anomalyco/blood/releases/tag/v0.0.30
with the official checksum for the selected platform. The lock pins the
official Blood packages at commit c28f09053cb2fdabfd3bd6ee6aa8222ad3614309.
The HTTP package declares transitive compile-time capabilities (including
TLS); the experiment only uses its plain HTTP server and makes no
outbound request. Do not bind it publicly.

The native executable accepts `-scenario FILE` and optional
`-listen 127.0.0.1:PORT` (default 8080), including single/double-dash flags
and separate/equals values in either order. The standalone `-h`,
`-help`, and `--help` print usage and exit 0. Missing scenario and
unreadable/invalid/unsupported scenario files exit 1 with fixed diagnostics;
unknown, malformed, duplicate or positional arguments exit 2. Unlike Go's
more permissive flag parser, this intentionally rejects duplicates,
positional operands and port 0. Only literal `127.0.0.1` and explicit
`0.0.0.0:PORT` are supported. The latter listens on **all IPv4 interfaces**;
use only inside an isolated test network, never on a public interface. Use the equals form for a path starting with a dash.
File reads remain bounded regular-file nofollow reads.
No argument or scenario path is echoed in error diagnostics.

From this directory:

```sh
blood pkg fetch
blood --frozen check
blood --frozen lint
blood --frozen test --engine native
mkdir -p target
blood --frozen build llm_fixture.main -o target/llm-fixture-blood
python3 startup_smoke.py target/llm-fixture-blood
python3 smoke.py target/llm-fixture-blood
python3 tools_smoke.py target/llm-fixture-blood
python3 anthropic_tools_smoke.py target/llm-fixture-blood
python3 embeddings_smoke.py target/llm-fixture-blood
python3 responses_smoke.py target/llm-fixture-blood
python3 errors_smoke.py target/llm-fixture-blood
python3 capabilities_smoke.py target/llm-fixture-blood
python3 images_smoke.py target/llm-fixture-blood
python3 eof_smoke.py target/llm-fixture-blood
python3 delay_hang_smoke.py target/llm-fixture-blood
python3 decision_smoke.py target/llm-fixture-blood
```

On Windows use the executable suffix `.exe`. To compare to the unmodified
Go server, build Go 1.25 in the repository root with
`go build -trimpath -o /tmp/llm-fixture-go .` (use a suitable platform path),
then pass the reference binary as the second argument to each smoke script.
These compare ordinary text, usage, parsed SSE frames, follow-up, final
state, and real inter-frame timing for both scripted tool protocols. The
embedding smoke compares exact float32 bits and Base64, UTF-8 input,
configured dimensions, ordinary invalid parameters and unchanged step state. Responses smoke
compares complete parsed JSON/SSE frames, sequence numbers and inter-frame
timing, continuation, early and foreign IDs, SSE headers and incomplete reasons. The scripted
error smoke compares exact JSON, HTTP status, Retry-After and step state.
Capability smoke compares the snapshot, HTTP status and error code/type for
ordinary disabled calls and confirms they leave the scenario state untouched.
The Decision smoke checks the opt-in synthetic label-only extension, exact
JSON/usage, disabled and invalid requests without consumption, then ordinary
chat state. It accepts only the Blood binary (not a Go comparison).
The opaque-image smoke compares synthetic supplied metadata in chat,
Anthropic, Responses and function-result content; no actual images are read. The Go production build and existing workflows
are unchanged. Both servers are run on 127.0.0.1 only by the smoke script.

Historical measurements before these changes on Linux x86_64:
compiler check, zero lint findings, 10/10 native tests, both native builds,
Go test suite and shared actual HTTP comparison. Native binary size
1,112,472 bytes (Blood experimental native build) vs 8,719,456 bytes (Go 1.25.0
`-trimpath`, not size-tuned). The measured functionality differs; do not
interpret this as a full-parity or optimized size comparison.

## Native artifacts

A separate experimental CI matrix builds native binaries from official
checksum-pinned toolchains on the target operating system. It uploads
workflow artifacts only after native tests and loopback smoke pass. It
does not publish GitHub Release assets or alter the existing Docker image.
The intended eventual release matrix is Linux x86_64 and ARM64, macOS ARM64,
and Windows x86_64; compiler availability is not proof of HTTP runtime
support on that platform. Only successfully built/smoked target artifacts
should be published. Intel macOS lacks a pinned official compiler archive.

## Pinned consumer wire comparison

The Linux x86_64 experimental CI now also runs `consumer_wire_smoke.py` after
the ordinary Go wire comparisons, using pinned consumer checkouts without
executing their scripts. The same test can be run locally and compares the actual Blood and Go
executables against the unchanged synthetic scenario corpus from Hans v0.21.0
(commit `52989e5369e5343ed91fb7ced0e12f2abb30b35f`) and the single-step
scenario defined in OpenChat commit
`591209da83f77ab64d2c22386e9a7ecbe8ace0e8`. Supply the three local
source files from those checkouts and the two already built executables:

```sh
python3 consumer_wire_smoke.py \
  --hans-openai /path/to/hans/tests/fixtures/llm-fixture/openai.json \
  --hans-anthropic /path/to/hans/tests/fixtures/llm-fixture/anthropic.json \
  --openchat-run /path/to/openchat/deploy/test/llm-fixture/run.sh \
  --blood target/llm-fixture-blood --go /tmp/llm-fixture-go
```

The source SHA-256 values are pinned in the smoke script; altered sources
are refused. It never executes the OpenChat shell script, fetches URLs,
decodes image payloads or executes tool calls. Each server runs only on
loopback, with proxy redirects disabled, and is terminated after its test.
The request shapes reconstruct the exact pinned match predicates, filling
unspecified fields with inert synthetic placeholders. The two Hans stream
calls whose match predicates omit the stream flag are marked as streaming
in the test. Every step must be consumed exactly once, with zero mismatches;
HTTP status, media type, Retry-After, and parsed JSON/SSE frames (including
terminal markers where applicable) must agree. On Linux x86_64 the initial
comparison passed 16/16 Hans steps per provider and 1/1 OpenChat step per
provider (34 total).

This tests fixture wire compatibility, **not** the unchanged Hans Rust
adapter/session test or the OpenChat cross-process BFF test. In particular,
it does not verify how those real clients consume stream events, persist
messages, or handle tool results. Their existing isolated Docker pipelines
still pin the Go fixture and must be run independently against a candidate
replacement before claiming consumer integration parity. This smoke also
does not exercise the strict Responses delivery, initial delay or
hang/cancellation contracts.
