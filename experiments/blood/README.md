# Experimental Blood native CLI

This isolated experiment is **not** a replacement for the existing Go image.
It implements a deliberately narrow, local-only slice of version-1 synthetic
scenarios: sequential ordinary text-only OpenAI Chat Completions and Anthropic
Messages, JSON and buffered SSE-framed replies, token usage, readiness,
models and deterministic state. It refuses unsupported scenario reply fields
before binding. Keep the Go server for tools, reasoning, images, fault/delay
scenarios, progressive streaming, Responses, embeddings and Docker use until
those contracts have native parity tests. No credentials, real input data,
external model calls or outbound provider traffic are needed.

## Build and smoke

Pin Blood 0.0.30, official release: https://github.com/anomalyco/blood/releases/tag/v0.0.30
with the official checksum for the selected platform. The lock pins the
official Blood packages at commit c28f09053cb2fdabfd3bd6ee6aa8222ad3614309.
The HTTP package declares transitive compile-time capabilities (including
TLS); the experiment only uses its plain HTTP loopback server and makes no
outbound request. Do not bind it publicly. From this directory:

```sh
blood pkg fetch
blood --frozen check
blood --frozen lint
blood --frozen test --engine native
mkdir -p target
blood --frozen build llm_fixture.main -o target/llm-fixture-blood
python3 smoke.py target/llm-fixture-blood
```

On Windows use the executable suffix `.exe`. To compare to the unmodified
Go server, build Go 1.25 in the repository root with
`go build -trimpath -o /tmp/llm-fixture-go .` (use a suitable platform path),
then pass the reference binary as the second argument to `smoke.py`. The
same four ordinary synthetic requests compare text, usage, SSE frame
semantics and final state. The Go production build and existing workflows
are unchanged. Both servers are run on 127.0.0.1 only by the smoke script.

Verified on Linux x86_64 in the development environment:
compiler check, zero lint findings, 3/3 native tests, both native builds,
Go test suite and shared actual HTTP comparison. Native binary size
874,904 bytes (Blood default native build) vs 8,719,456 bytes (Go 1.25.0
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
