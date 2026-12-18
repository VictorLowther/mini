# testdata

Fixtures. Every test that reads this directory is offline and
read-only: `git status --porcelain testdata/` must stay clean after
`go test ./...`.

|Item|What it is|Regenerate with|
|---|---|---|
|`sushi/*.sse`|Hand-written OpenAI-style SSE scripts (one turn per file) with sushi's exact frame shapes: keepalive comments, `finish_reason` `length`/`error`, a complete tool call in one delta, a fragmented one, parallel calls, an `include_usage` chunk with `timings`.|edit by hand; `testdata/fakesushi` replays them byte-for-byte|
|`fakesushi/main.go`|Replays those streams over HTTP so the window and the model client can be exercised with no GPU. Also answers `GET /v1/models` like sushi, including the `context_length` fields mini reads at startup; `-context-length 0` omits them, which is a plain OpenAI list and makes mini fall back to its config for the window. `package main` under `testdata/` is invisible to `./...`, so it never ships.|`go run ./testdata/fakesushi -addr :8009 -delay 150ms -keepalive -context-length 131072`|

Use the fake server with the desktop window, in one terminal:

```bash
go run ./testdata/fakesushi -addr :8009 -delay 150ms -keepalive &
mini --url http://127.0.0.1:8009 -m test-model
```

The window then behaves as it does against a real sushi server. Start a session with
whatever task you like and use the menus to exercise the same paths the tests cover:
Run ▸ Mode (Alt+1/2/3) to skip confirmations, View ▸ Show thinking for the model's
reasoning, Run ▸ Compact now (Alt+4), and Session ▸ Export when you want the
trajectory on disk. From a terminal, `mini sessions export -o FILE` rebuilds the same
kind of document from the store.

No GPU or model download is involved: `fakesushi` replays the `sushi/*.sse` scripts
byte-for-byte and answers `GET /v1/models` from the fixtures, including the
`-context-length 0` case that makes mini fall back to its config. It is a manual dev
server driven by no test, and `package main` under `testdata/` keeps it out of `./...`.
