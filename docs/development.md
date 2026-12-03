# Development

Practical guide for contributing to Looking Glass: setting up a local environment, the build/test loop, project layout conventions, and the release process.

For an architectural overview, read [architecture.md](./architecture.md) first.

## Prerequisites

| Tool        | Purpose                          | Version            |
| ----------- | -------------------------------- | ------------------ |
| Go          | Backend                          | 1.26.4+            |
| Node.js     | WebUI build / dev server         | 22.17+ (26.x LTS recommended) |
| pnpm        | WebUI package manager (workspace) | 11.x               |
| `buf`       | Protobuf codegen                  | latest             |
| Docker      | (optional) container builds       | any recent version |
| `make`      | Local tasks                       | any                |
| `git`       | Source control                   | any                |

Install Go and Node from your distro / nvm. For everything else:

```bash
# pnpm (pinned in root package.json; Node 25+ dropped Corepack, so install via npm)
npm install -g "$(node -p "require('./package.json').packageManager.split('+')[0]")"

# buf (optional, only needed when regenerating protobuf)
make install-tools     # equivalent to: go install github.com/bufbuild/buf/cmd/buf@latest
```

## One-shot setup

```bash
git clone https://github.com/AS203038/looking-glass.git
cd looking-glass
make install     # Go modules + pnpm workspace + protobuf deps + buf (`install-tools`)
make build       # webui + server + CLI
cp example.config.yaml config.yaml
$EDITOR config.yaml
./looking-glass
```

`make help` always lists every target with one-line descriptions.

## Local development loop

The two surfaces — Go backend and SvelteKit frontend — develop independently. There is no need to rebuild the entire embed pipeline on every edit.

### Backend only (most common)

```bash
make dev-server       # runs: go run ./cmd/server
```

The first run also creates an empty `cmd/server/dist/` (so the `//go:embed all:dist` directive doesn't fail). The WebUI won't be served via the embed in this mode — you either don't need it or you're running the Vite dev server in parallel.

Edit Go code, hit Ctrl-C, rerun. There is no built-in hot-reload; use [`air`](https://github.com/air-verse/air) or [`reflex`](https://github.com/cespare/reflex) if you want one:

```bash
go install github.com/air-verse/air@latest
air -c .air.toml     # if you write one; the project doesn't ship a default
```

### Frontend only

```bash
make dev-webui       # pnpm --dir webui run dev
```

Vite serves the UI on <http://localhost:5173/> with HMR. `vite dev` does not read `config.yaml` or proxy `/_app/env.js`; configure the backend URL via `PUBLIC_GRPC_URL` in your shell or `webui/.env`:

```bash
PUBLIC_GRPC_URL=http://localhost:8080 pnpm --dir webui dev
```

(`web.grpc_url` in `config.yaml` only applies to the embedded WebUI served by the Go binary.)

CORS is permissive for development (the server's CORS middleware allows `*` by default), so cross-origin gRPC-Web requests from `localhost:5173` to `localhost:8080` work out of the box.

### Full-stack dev

Run both servers side by side, in different terminals:

```bash
# Terminal 1
make dev-server

# Terminal 2
make dev-webui
```

Open <http://localhost:5173/> for the dev UI. The embedded UI at <http://localhost:8080/> will be empty/stale until you `make build-webui` — that's fine, the dev server gives you the latest.

### Producing a final artefact

```bash
make build           # webui → cmd/server/dist → go build → ./looking-glass + ./lg-cli
./looking-glass
```

A clean source tree should always produce a working binary with `make build`. CI runs the same command path.

## Protobuf workflow

The single source of truth is [`protobuf/lookingglass/v0/lookingglass.proto`](https://github.com/AS203038/looking-glass/blob/next/protobuf/lookingglass/v0/lookingglass.proto).

```bash
make proto           # regenerate Go + TS clients
make proto-lint      # buf lint
make proto-format    # buf format -w (in-place)
make proto-breaking  # buf breaking against BUF_BREAKING_AGAINST (default: .git#branch=next,subdir=protobuf)
make proto-push      # push module to buf.build (extra flags via BUF_PUSH_ARGS="...")
```

`make proto` runs `cd protobuf && buf generate` which produces:

* `protobuf/lookingglass/v0/lookingglass.pb.go`
* `protobuf/lookingglass/v0/lookingglassconnect/lookingglass.connect.go`
* `protobuf/lookingglass/v0/lookingglass_pb.ts` (messages **and** the service descriptor `LookingGlassService` — protobuf-es v2 collapsed the separate `_connect.ts` from v1 into the same module)
* `protobuf/versionintercept/annotations/v1/annotations_pb.ts` (emitted via `include_imports: true` in `buf.gen.yaml`)

The TS output is consumed by the WebUI workspace via the `@as203038/lg-protobuf` workspace link (`workspace:*` in `webui/package.json`). The module metadata (`protobuf/buf.yaml`, `protobuf/README.md`, and `protobuf/LICENSE`) defines `buf.build/as203038/looking-glass` for publishing to the Buf Schema Registry, and the `buf` job in [`.github/workflows/pr.yaml`](https://github.com/AS203038/looking-glass/blob/next/.github/workflows/pr.yaml) runs `bufbuild/buf-action@v1` (`format`, `lint`, and `FILE`-level `breaking` checks against the PR base commit with `pr_comment: false`; re-run failed jobs after adding a `buf skip breaking` or `buf skip lint` label, or run `make proto-breaking` locally).

**Comments propagate**: any prose you write on a `service`, `rpc`, `message`, or field in the `.proto` file becomes godoc on the generated Go and TSDoc on the generated TS. Treat the `.proto` as the API documentation.

When you change the proto:

1. Edit the `.proto`.
2. `make proto`.
3. Update server (`pkg/http/grpc/service.go`) and consumers (`webui/src/lib/stores/query.ts`, `cmd/cli/cmd_*.go`) as needed.
4. Run `make check` to catch type / lint errors across the whole tree.

The service stays at `v0` — we treat it as field-additive indefinitely. Removing or renaming fields is a breaking change that needs a `v1` package; introduce it explicitly when the time comes.

## Testing

```bash
make test            # Runs Go standard tests, all fuzzers sequentially and the webui tests
make test-fuzz       # Runs all Go fuzzers sequentially
make test-cover      # Runs Go standard tests with coverage (writes coverage.out)
```

By default, each Go fuzzer runs for `250000x` executions during `make test` or `make test-fuzz`. You can customize this budget using an execution count or duration by setting the `FUZZTIME` variable (e.g., `make test FUZZTIME=50000x` or `make test-fuzz FUZZTIME=5s`). In CI, PR checks restore the generated fuzz corpus (`$(go env GOCACHE)/fuzz`) read-only from the corpus saved by [`.github/workflows/fuzz.yaml`](https://github.com/AS203038/looking-glass/blob/next/.github/workflows/fuzz.yaml), which runs a nightly deep-fuzz sweep at `2000000x` per target.

The test suite covers both Go (`*_test.go` unit and fuzz tests) and the WebUI (`*.test.ts` Vitest tests). When adding tests:

* Keep them next to the file they cover (`foo.go` → `foo_test.go`).
* Don't network. Use `iotest` / fakes / interfaces.
* For SSH-dependent paths, factor the SSH-execution into an interface and stub it (the `utils.Router` interface is already a natural seam).
* Use the standard `testing` package; no third-party assertion library is required.

### Frontend checks

```bash
make check-webui     # svelte-check (TypeScript + Svelte)
make lint-webui      # prettier + eslint
make test-webui      # vitest component tests (jsdom)
make format-webui    # prettier in-place
```

Keep a component test next to the component (`Foo.svelte` → `Foo.test.ts`). Mount the component with `@testing-library/svelte` and give it real protobuf messages made with `fromJson`.

`pnpm check` returns `0 errors, 0 warnings` on a clean tree. The build itself (`make build-webui`) is the final source of truth: if adapter-static can't render the routes, the tree is broken.

### CI parity

The full pre-push sequence is `make check`, which runs `make fmt-check lint test` (`gofmt`/`buf format` checks, `go vet`, WebUI lint + `svelte-check`, `buf lint`, and all Go, fuzz, and WebUI tests). Match what CI runs locally by sticking with `make` targets.

```bash
make check           # fmt-check + lint + test
```

On pull requests, `.github/workflows/pr.yaml` filters changed paths and runs only the affected jobs (`buf` with `pr_comment: false`, `lint` including `actionlint` on workflow changes, `webui`, parallel `test-go` + `fuzz`, `build`, `docker`, and `docs` via `mkdocs build --strict`), aggregated by the single required `CI Pass` (`ci-pass`) check — which also maintains the sole reused summary comment on the PR with all job statuses, Go test coverage, and a link to the workflow run. `.github/workflows/docs.yaml` deploys the built docs to GitHub Pages on pushes to `next`.

## Project layout

```
cmd/
├── server/          # `looking-glass` daemon — main.go (~70 LoC) + runtime.go
└── cli/             # `lg-cli` — one file per cobra subcommand

pkg/
├── bmp/             # RFC 7854 BMP collector & Redis RIB store
├── communities/     # BGP community decoder (draft-10), IANA, RPKI CDR & .well-known
├── errs/            # Sentinel errors (one file per concern)
├── http/            # HTTP/2 listener + middleware chain
│   ├── grpc/        # ConnectRPC service, versioning, cache, communities & health checker
│   └── webui/       # /_app/env.js & /site.webmanifest runtime injectors
├── logging/         # Component-tagged log/slog wrapper
├── routers/         # Template registry, bundled vendor *.yml & parse/ parsers
└── utils/           # Config, IP/CIDR, SSH, NETCONF, sanitize, TLS, version

protobuf/            # buf-managed proto + generated Go/TS clients

webui/
├── src/
│   ├── env.ts       # SvelteKit 3 defineEnvVars schema for PUBLIC_* vars
│   ├── lib/         # Reusable building blocks
│   │   ├── stores/  # Svelte stores (routers, query, history, communities, sheet)
│   │   ├── workers/ # Web Workers (diff.worker.ts)
│   │   ├── components/  # Visual components (CommandDock, ResultsSheet, …)
│   │   ├── env.ts   # Wraps $app/env/public with defaults
│   │   └── grpc.ts  # Singleton ConnectRPC client
│   ├── routes/      # SvelteKit pages and layouts (layout.css theme tokens)
│   ├── hooks.client.ts  # Sentry lazy-init
│   └── app.html     # HTML shell (pre-paint theme script lives here)
├── static/          # Favicons, manifest, robots.txt
├── vite.config.ts   # sveltekit() + adapter-static → ../cmd/server/dist
└── package.json     # workspace:* to ../protobuf

docs/                # ← this documentation
example.config.yaml  # Annotated reference config
public_index.yaml    # Registry of public LG instances
Makefile             # Local tasks
Dockerfile           # Multi-stage build
go.mod               # Single Go module: github.com/AS203038/looking-glass
```

## Coding conventions

### Go

* **godoc on every exported identifier.** Start the comment with the identifier name. Package-level comments live on the first Go file in the package (or a `doc.go` if you prefer).
* **`go fmt` strictly.** `make fmt-go` runs `gofmt -s -w cmd pkg`.
* **No third-party logging.** Standard library structured logging via `log/slog` (`pkg/logging` with `logging.Component(...)`) is the only logger; no `zap`, `logrus`, or `zerolog`. Operator log lines should be greppable (one line per event, fixed-shape attributes like `op`, `router`, `stage`).
* **Sentinel errors over typed errors.** Add new entries to `pkg/errs/` rather than introducing struct-typed errors that carry sensitive data.
* **No panics outside startup.** `init()` and `register()` fail fast via `slog.Error` + `os.Exit` (and `GenerateSelfSignedPair` panics only if TLS self-sign fails at startup); nothing reachable from a request handler may panic.
* **Stateless handlers.** No package-level mutable globals in request paths. The legitimate process-wide state is confined to the router registry (`_routers`), Redis clients (`healthRedis`/`rpcCacheClient`), `Health`, `commResolver`, SSH connection pools, and Sentry (initialised once).
* **Concurrency:** explicit goroutines are fine; channels are preferred over mutexes; sync.Mutex is a last resort.

### TypeScript / Svelte

* **Svelte 5 runes.** Use `$state`, `$derived`, `$effect` in new components; the legacy reactive-statement style is deprecated.
* **Stores own all cross-component state.** Components subscribe; components do not write to other components' stores.
* **Singleton ConnectRPC client.** `webui/src/lib/grpc.ts` exports the only client. Don't construct your own.
* **Tailwind utility classes**, not raw CSS. Theme tokens are CSS custom properties; refer to them via `bg-(--color-bg)` rather than mode-specific colour names. `webui/src/routes/layout.css` defines the Latte (light) palette in `@theme` and Mocha (dark) overrides in `.dark`.
* **Icons:** per-icon tree-shaken imports from `@lucide/svelte` (`import Foo from "@lucide/svelte/icons/foo"`). Lucide doesn't ship every brand mark; use `Code` as a fallback.
* **Prettier + ESLint.** `make lint-webui` is the gate.

### YAML (router templates)

See [router-templates.md § Style guide](./router-templates.md#style-guide).

### Commits & PRs

* One concern per commit. Keep changes focused.
* Commit messages: imperative mood, ≤72 chars subject, blank line, body wrapped at 72 chars. Reference issues in the body.
* PRs that touch the WebUI must rebuild and commit `cmd/server/dist/`? **No.** `cmd/server/dist/` is `.gitignore`d and built by CI. The only thing the embed needs at PR time is a placeholder; the Makefile creates `cmd/server/dist/.gitkeep` automatically.
* **AI-generated contributions** are accepted on a case-by-case basis but are *not* the primary workflow. If a change was produced or substantially shaped by an AI assistant, say so in the PR description — the maintainers will review with appropriate scrutiny. Human review and the usual quality bar (`make check && make build`, sensible commit history, no hallucinated APIs) still apply.

## Versioning

`utils.Version()` returns `<release>` when built with `-X .../release=<tag>`, or `"untracked+<unix-nanos-hex>"` for untagged dev builds:

```bash
go build -ldflags "-X github.com/AS203038/looking-glass/pkg/utils.release=v1.2.3" \
  -o looking-glass ./cmd/server
```

The Makefile does this automatically using `git describe` output (`-trimpath` and `-ldflags="-s -w …"`, override `GO_LDFLAGS=""` for debug symbols); override the version with `make build VERSION=v1.2.3`. The Dockerfile takes the version as a build arg.

The CLI's `lg-cli version` subcommand reads `main.Version`, set via `-X main.Version=v1.2.3`. The Makefile handles both.

## Releasing

This project uses GitHub Actions and GoReleaser for immutable releases. Read [`.goreleaser.yaml`](https://github.com/AS203038/looking-glass/blob/next/.goreleaser.yaml), [`.github/workflows/release.yaml`](https://github.com/AS203038/looking-glass/blob/next/.github/workflows/release.yaml), and [`.github/workflows/next.yaml`](https://github.com/AS203038/looking-glass/blob/next/.github/workflows/next.yaml) for the authoritative configuration:

1. Tag and push a semver tag (e.g. `git tag -a 2.0.0-rc.5 -m "2.0.0-rc.5" && git push origin 2.0.0-rc.5`).
2. On the tag push, `release.yaml`'s `package-release` job runs GoReleaser (`goreleaser release --clean`), which generates protobuf bindings (`make generate`), builds the WebUI (`make build-webui`), cross-compiles `looking-glass` and `lg-cli` across supported `GOOS/GOARCH` targets with `{{ .Tag }}` baked in via `-ldflags`, packages archives with `LICENSE` (and `example.config.yaml` for the server), generates Syft SPDX JSON SBOMs (`*.spdx.json`) and `checksums.txt`, and creates a **draft** GitHub Release pre-filled via GitHub's native release notes API (with `prerelease: auto`).
3. Review/edit the draft release notes in the GitHub UI (adjusting the **Previous tag** dropdown and clicking **Generate release notes** if needed for RCs or major releases), then click **Publish release**. Publishing locks the immutable release with all assets attached.
4. Publishing the release triggers `release.yaml`'s `docker-release` job (`release: types: [published]`), which builds and pushes multi-arch `ghcr.io/as203038/looking-glass:<release-tag>` images with `VERSION=<release-tag>` (plus SBOM and provenance attestations), `:latest` for stable releases, or `:next` for pre-releases. It also triggers `release.yaml`'s `buf-release` job, which lints and pushes `buf.build/as203038/looking-glass` to the Buf Schema Registry with `<release-tag>` plus `main` (for stable releases) or `next` (for pre-releases). If a transient registry outage interrupts either step, re-run Docker and/or BSR publishing for an existing tag via **Actions → Release → Run workflow** (`workflow_dispatch`).
5. Rolling `next` branch builds in `next.yaml` publish `ghcr.io/as203038/looking-glass:next` with `VERSION=next-<short-sha>` and push `buf.build/as203038/looking-glass` with label `next` on pushes to `next` (and via `workflow_dispatch`). Both BSR publishing jobs require the `BUF_TOKEN` GitHub Actions repository secret.
6. To dry-run a release build locally (requires `goreleaser` and `syft`), run `goreleaser release --snapshot --clean`.

There is no separate npm publish for the `@as203038/lg-protobuf` workspace package — the WebUI bundles it directly, while third-party consumers can adopt the contract or BSR Generated SDKs via [`buf.build/as203038/looking-glass`](https://buf.build/as203038/looking-glass).

## Common workflows

### Adding a new gRPC method

1. Edit `protobuf/lookingglass/v0/lookingglass.proto`: add `rpc Foo(...) returns (...)` and any new messages.
2. `make proto`.
3. Implement the method on `pkg/http/grpc/service.go`. Follow the existing pattern: router lookup → input sanitisation → template render → SSH exec → response assembly → coarse sentinel errors.
4. If the operation needs a new template section, extend `pkg/routers/yaml.go` (`Yaml.Template`, `_tpl_data`, `_tpl` switch case, new method) and update every bundled `*.yml`.
5. Add a CLI subcommand in `cmd/cli/cmd_*.go`. Use the existing `client.Bar` calls as a template.
6. Add a WebUI button + store dispatch in `webui/src/lib/stores/query.ts` and `CommandDock.svelte`.
7. Run `make check`.

### Adding a new bundled router template

See [router-templates.md § Authoring a new template](./router-templates.md#authoring-a-new-template). Drop the file in `pkg/routers/<vendor>_<model>.yml` instead of `$ROUTER_DIR` so it ends up in the binary.

### Changing the WebUI runtime env

1. Add the field to `pkg/http/webui/webui.go`'s `EnvJS` struct (with the `PUBLIC_*` JSON tag).
2. Wire it from `utils.WebConfig` (you'll likely need to add a new YAML key too).
3. Register the variable in `webui/src/env.ts` (`defineEnvVars` from `@sveltejs/kit/env`).
4. Add the matching field to `webui/src/lib/env.ts` (`PublicEnv` interface + `defaults` object + any coercion).
5. Use it in the WebUI.
6. Document the new YAML key in [configuration.md](./configuration.md).

### Tweaking middleware behaviour

Everything lives in `pkg/http/http.go`. Middleware is composed bottom-up in `ListenAndServe`; insertion order matters. The existing structure (`mux → cors → securityHeaders → logging → sentry`) reflects a deliberate choice — see [architecture.md](./architecture.md) (RPC caching lives in `pkg/http/grpc/cache.go`).

When adding new middleware:

* Keep it idempotent (anything reasonable for HTTP).
* Don't read/write shared state without explanation.
* Emit structured `slog` records using `logging.Component(...)` like the rest of the codebase.

## Reviewing your changes locally

Before opening a PR, the closest-to-CI sequence is:

```bash
make generate        # if you touched the proto
make check           # lint + test
make build           # full build
```

A green `make check && make build` is the bar.

## Where to ask questions

* GitHub Issues / Discussions: <https://github.com/AS203038/looking-glass>
* The demo instance at <https://lg.as203038.net/> is run by the primary maintainer; production-shaped questions can include references to its behaviour.

If you're stuck on a router template, the maintainer can often be persuaded to provide read-only access to the AS203038 demo routers — file an issue.

## License

GPL-3.0-or-later. By contributing, you agree to license your work under the same terms.
