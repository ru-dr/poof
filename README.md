# poof

private one-off finder. fast ai answers from the web, with sources. no accounts, no history, nothing saved.

## layout

```
poof.yaml            every setting: providers, model chains, modes, routing, search, site text (built in as the default)
cmd/poof/            main: config, http server, graceful shutdown
internal/
  config/            reads poof.yaml, fills ${ENV} references, checks it
  modes/             answer modes and the auto router, built from the config
  search/            searxng client
  fetch/             page download (public addresses only) + html → text
  answer/            gathers sources (and follows a pasted page's own links), builds the prompt
  llm/               any openai-compatible api: streaming + model fallback chain
  server/            routes, /api/ask sse stream, static ui, security headers
  limit/ session/    per-visitor rate limit, turnstile bot-check cookie
  cache/ fund/       in-memory answer cache, funding meter
web/                 the ui (embedded into the binary)
  index.html
  assets/            app.js, lib.js, app.css, fonts/, vendor/ (marked, dompurify, highlight.js)
  tests/             node tests for lib.js
deploy/              compose.yml (poof + searxng + cloudflared), searxng/settings.yml, .env.example
design/              source for the share image
```

## run locally

```sh
# a throwaway searxng with json enabled
docker run -d --name searxng -p 8888:8080 -v "$PWD/deploy/searxng:/etc/searxng" -e SEARXNG_SECRET=dev docker.io/searxng/searxng

make run          # http://localhost:8080 · works without any key through a free keyless provider
GROQ_API_KEY=... make run          # or bring any provider's key
```

## contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). In short: keep it generic, keep settings in `poof.yaml`, keep nothing about anyone.

## configure

Everything lives in [`poof.yaml`](poof.yaml), which is built into the binary as the default. To change it, copy it
and point `POOF_CONFIG` at the copy (a `poof.yaml` in the working directory is picked up too):

```sh
cp poof.yaml my-poof.yaml
POOF_CONFIG=my-poof.yaml make run
```

- **providers**: any OpenAI-compatible chat completions API (OpenAI, Groq, OpenRouter, Gemini, Workers AI, a local
  Ollama or llama.cpp, …). Give it a `base_url` and an `api_key: ${YOUR_KEY_ENV}`; a provider whose key is empty is skipped.
- **chains**: ordered `provider:model` lists, `|` splits tiers. The fastest healthy model in a tier goes first.
- **modes**: add, remove or retune modes: search engines, pages read, answer style, chain. The ui lists whatever the server has.
- **routing**: which mode auto picks, as ordered regex rules, plus an optional classifier.
- **site** and **fund**: the name, public url, what the model says about itself, donation links and running costs.

Secrets stay in the environment: `${NAME}` in the file is replaced by the variable, `${NAME:-fallback}` uses a fallback.
The config is checked at startup: an unknown mode, chain, provider or a bad regex stops the server with the reason.

Open `web/index.html` straight from disk (or add `?demo`) to see the ui with canned answers and no backend.

## how a question is answered

1. **classify** (`internal/router`): a system-one model (Cloudflare clairic-flash, ~0.35s) reads the question, and the
   earlier turn for follow-ups. It returns the kind of question, whether it needs the web, whether to open a specific
   page, whether the answer must be current, and a search query. Without it, regex rules in `poof.yaml` stand in.
2. **pick a mode** (`internal/modes`): the kind maps to a mode in `poof.yaml`, which sets search engines, pages read,
   answer style and the model chain.
3. **gather** (`internal/answer`): search SearXNG and read the best pages. A pasted link is read directly, and its
   site's own links (a repo's files, a docs section) are followed when the question is about them.
4. **answer** (`internal/llm`): the mode's chain is tried in order. Its first tier is the best model for that job;
   a model that is silent, thinks too long or is rate limited gives way to the next one, invisibly.

## deploy

```sh
cp deploy/.env.example deploy/.env  # fill in keys, POOF_SITE_URL and the tunnel token
make up
```

In Cloudflare Zero Trust, point the tunnel's public hostname (your domain) at `http://poof:8080`. No port is published on the vps.
To deploy with your own `poof.yaml`, mount it into the container and set `POOF_CONFIG` (see `deploy/compose.yml`).

## api

`POST /api/ask` `{ "q": "...", "mode": "auto or any mode id from the config", "context": { "q": "...", "a": "...", "thread": [{ "q": "...", "a": "..." }] } }`  (thread: earlier turns of a follow-up chain, oldest first, up to 4)
returns `text/event-stream`, one json object per event:

| type | fields |
|---|---|
| mode | `mode`, `auto` |
| status | `text` |
| sources | `sources: [{url, title}]` |
| token | `text` |
| done | `model`, `usage.output_tokens` (when the provider reports it) |
| error | `message` |

Errors before the stream starts use http status: 400 bad input, 401 bot check needed, 413 too long, 429 rate limited (`Retry-After`), 503 busy.

Also: `POST /api/session` (turnstile token → cookie), `GET /api/config` (modes, providers, links, costs), `GET /api/fund`, `GET /healthz`.

## privacy, as built

- logs hold method, path, status and duration. never questions, never ips.
- rate limiting keys visitors by an hmac of the ip with a per-process random key, in memory.
- answers to repeated questions stay in memory for `server.cache_ttl` (10 min). follow-ups and answers cut off at a
  length limit are never cached.
- the classifier's decisions for a question stay in memory for 10 min, keyed by a hash of what it read.
- page fetches only reach public addresses on ports 80/443, checked after dns resolution.
- the page loads nothing third-party except cloudflare turnstile; csp enforces it.

## model ids

Providers rename models often. Chains live in `poof.yaml` under `chains:`; edit your copy and restart. A provider without
a key is skipped, so a chain can list models from every provider you might use.

## tests

```sh
make test
```

## license

MIT, see [LICENSE](LICENSE).
