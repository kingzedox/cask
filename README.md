# Cask

**Cask turns Gno.land realm source into typed TypeScript clients and a live integration workbench.** Built for the Gnome Tavern Hackathon on `onyx-1`.

## Why Cask

Apps integrating a Gno realm need to understand its public functions, serialize calls, decode query results, and interpret emitted events. Cask reads the realm source and generates a typed client, while its SDK and browser playground provide a path to try the integration.

## What's here

- **Gno packages (`/gno`)**: the address namespace `p/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/wire` provides typed event attribute helpers and event schema JSON. The `r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory` realm is an on-chain registry for realm metadata and event schemas.
- **CLI (`/cmd/cask`)**: `inspect`, `gen`, `eval`, and `render` work against a local source directory or an Onyx RPC/gnoweb endpoint.
- **Generator (`/internal/parser`, `/internal/codegen`)**: extracts exported structs, functions, and recognizable `chain.Emit` / `wire.Emit` declarations, then generates a TypeScript client and optional React hooks.
- **SDK (`/packages/sdk`)**: Amino JSON decoding, query helpers, wallet adapters, and an SSE client.
- **Playground (`/web`)**: inspect a realm, view generated TypeScript, try read calls, submit writes through Adena, and view streamed events.
- **HTTP API (`/internal/server`)**: serves the playground and `/api/health`, `/api/inspect`, `/api/generate`, `/api/eval`, `/api/render`, and `/api/events`.
- **Webhook tester**: sends a user-triggered sample event to an HTTPS Discord or Slack incoming webhook.

## Run the playground

Requires Go and Node.js/npm. Install workspace dependencies once:

```sh
npm install
```

Build the browser app, then start the API and serve the built playground from the repository root:

```sh
npm run build:web
go run ./cmd/cask serve --addr 127.0.0.1:8090
```

Open [http://127.0.0.1:8090](http://127.0.0.1:8090). The server serves the compiled app from `web/dist` by default. To use a different node, pass `--rpc` and optionally `--gnoweb`.

The event feed and live webhook delivery poll the network's transaction indexer (Onyx GraphQL indexer by default) and require indexed realm package path attributes. The chain RPC is used for realm source and read queries; it does not provide transaction search. To use another network, configure both `--rpc` and `--indexer` (or `CASK_RPC` and `CASK_INDEXER`). In the playground, enter a Discord or Slack incoming webhook URL, send a test alert, then enable live alerts for the inspected realm. Cask forwards newly observed matching events while the server is running; subscriptions are held in memory and disappear when the server restarts. Read calls and generation do not require a wallet. Writes require the Adena browser extension connected to Onyx.

For frontend development with Vite, keep the Go API running and run `npm run dev:web` in another terminal. Open the Vite URL it prints; browser API requests go to `http://127.0.0.1:8090`.

## Onyx deployment

Cask is deployed on Onyx under the address namespace of the `cask-dev` key:

- Wire package: `gno.land/p/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/wire`
- Directory realm: `gno.land/r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory`

The directory contains a Cask listing. Check deployment status with:

```powershell
gnokey query vm/qpkgmeta_json -data "gno.land/p/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/wire" -remote "https://rpc.onyx.testnets.gno.land:443"
gnokey query vm/qpkgmeta_json -data "gno.land/r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory" -remote "https://rpc.onyx.testnets.gno.land:443"
```

If you deploy a new version at a new path, deploy `wire` before `directory` and estimate gas for each `addpkg` using `-simulate only`. Gas requirements can change with source and network state. See the [official deployment guide](https://docs.gno.land/users/interact-with-gnokey/) for current transaction flags and status details.

## CLI examples

```sh
go run ./cmd/cask inspect gno.land/r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory
go run ./cmd/cask gen --out ./generated gno.land/r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory
go run ./cmd/cask eval gno.land/r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory 'Count()'
```

To parse local `.gno` files instead of fetching source:

```sh
go run ./cmd/cask inspect --local ./gno/r/cask/directory gno.land/r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory
```

## Current scope

The generator uses Go's AST parser and is intentionally source-based. It does not resolve every Gno type or infer arbitrary event schemas; unsupported external types are represented conservatively. The live feed and webhook watcher query the configured transaction indexer (Onyx's GraphQL indexer by default). Live Discord/Slack subscriptions are held in server memory and are cleared when Cask restarts. Webhook destinations are limited to Discord and Slack incoming webhooks.
