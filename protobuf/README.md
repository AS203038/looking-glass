# Looking Glass Protobuf API (`lookingglass.v0`)

Protobuf and ConnectRPC service contract for [Looking Glass](https://github.com/AS203038/looking-glass), exposing `lookingglass.v0.LookingGlassService` for router catalogue discovery, ping, traceroute, BGP lookups (summary, route, standard/large community, AS-path, per-peer routes), and BGP community definition search.

## Protocols & Microversioning

Every Looking Glass instance serves `lookingglass.v0.LookingGlassService` over:

- **gRPC** (`application/grpc`)
- **gRPC-Web** (`application/grpc-web`)
- **Connect** (`application/json` / `application/proto`)

The service uses [`buf.build/f0o-dev/version-intercept`](https://buf.build/f0o-dev/version-intercept) microversion routing (`min: "1.0"`, `max: "1.1"`):

- `Api-Version: lookingglass 1.0`: unary operational RPCs (`Ping`, `Traceroute`, `BGPSummary`, `BGPRoute`, `BGPCommunity`, `BGPLargeCommunity`, `BGPASPath`, `BGPPeerRoutes`) plus `GetInfo`, `GetRouters`, and `ListCommunityDefinitions`.
- `Api-Version: lookingglass 1.1` (default when omitted): adds server-streaming `*Stream` variants while retaining the `1.0` unary methods (`Deprecation: true`).

## Adopting This Contract

### Depend on this module in `buf.yaml`

```yaml
version: v2
deps:
  - buf.build/as203038/looking-glass
```

### Generate client/server bindings locally

```bash
buf generate buf.build/as203038/looking-glass
# Or pin to a specific BSR label (e.g. main, next, or a release tag):
buf generate buf.build/as203038/looking-glass:main
```

### BSR Generated SDKs

Pre-built Go, TypeScript/JS, and other language SDKs are also published via BSR Generated SDKs at:

- <https://buf.build/as203038/looking-glass/sdks>

## Published Labels

| Label | Meaning |
| --- | --- |
| `main` | Latest stable GitHub Release |
| `<tag>` | Specific tagged GitHub Release (e.g. `v2.0.0`, `2.0.0-rc.5`) |
| `next` | Latest pre-release or rolling `next` branch build |

## Links

- Source repository: <https://github.com/AS203038/looking-glass>
- API Reference: <https://as203038.github.io/looking-glass/api/>

## License

GPL-3.0-or-later. See [`LICENSE`](./LICENSE).
