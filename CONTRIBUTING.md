# Contributing to poof

Thanks for helping. poof is small on purpose: one Go binary, a plain-JS ui, no database, nothing saved about anyone.

## Before you start

- Open an issue first for anything bigger than a bug fix, so we can agree on the approach.
- Keep it generic. poof must work for any question, any site and any provider. Fixes that special-case one product,
  website or API ("if the question mentions github…") won't be merged; find the general mechanism instead
  (better search queries, link following, the classifier's fields, the prompt).
- Settings belong in `poof.yaml`, secrets in the environment (`${NAME}` in the file). No new hardcoded keys, urls or model ids in Go.
- Privacy is a feature: never log questions, answers or ips, and never add storage that outlives the process.

## Develop

```sh
# a throwaway searxng with json enabled
docker run -d --name searxng -p 8888:8080 -v "$PWD/deploy/searxng:/etc/searxng" -e SEARXNG_SECRET=dev docker.io/searxng/searxng

make run     # http://localhost:8080, answers through a free keyless provider out of the box
make test    # go vet, go tests, ui tests (node --test)
make fmt
```

Open `web/index.html` from disk (or add `?demo`) to work on the ui without a backend.

## Common changes

**Add a model provider.** Any OpenAI-compatible chat completions API works. Add it under `providers:` in `poof.yaml`:

```yaml
providers:
  myprovider:
    base_url: https://api.example.com/v1
    api_key: ${MYPROVIDER_API_KEY}   # skipped when the variable is empty
    usage: true                      # if it reports token usage in the stream
```

Then use `myprovider:<model id>` in a chain. If it spells "thinking off" differently, set `options.nothink` to the
request fields it expects.

**Change which model answers a mode.** Edit its chain under `chains:`. The first tier (before the first `"|"`) should hold
the single best model for that job; say why in a comment, with the benchmark or score it rests on. `poof bench` measures
candidates on real poof prompts.

**Add or change a mode.** Add an entry under `modes:` (search engines, pages read, style, chain) and, if auto should pick
it, map a classifier kind to it under `routing.kinds`. The ui lists whatever modes the server has.

## Pull requests

- `make test` passes and `gofmt` is clean (CI checks both).
- New behavior comes with a test. Tests never call real models or search engines; use the fakes in the `_test.go` files.
- Comments say why, not what.
