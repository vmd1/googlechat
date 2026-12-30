# mautrix-googlechat
A Matrix-Google Chat puppeting bridge.

## About this fork
A fork of [mautrix/googlechat](https://github.com/mautrix/googlechat), continuing
upstream's unfinished Go rewrite (the `megabridge` branch) on the current
mautrix-go bridgev2 framework, with login through the provisioning API. It is
not supported by upstream. Image: `ghcr.io/vmd1/googlechat`.

**It has been tested against an imitation of Google Chat only, never against
Google.** Start with a fresh database: nothing is migrated from the Python
bridge. See [ROADMAP.md](ROADMAP.md) for what is implemented.

Tests: `go test ./...`. The licence is unchanged (`LICENSE`,
`LICENSE.exceptions`).

## Documentation
All setup and usage instructions are located on
[docs.mau.fi](https://docs.mau.fi/bridges/go/googlechat/index.html).
Some quick links:

* [Bridge setup](https://docs.mau.fi/bridges/go/setup.html?bridge=googlechat)
  (or [with Docker](https://docs.mau.fi/bridges/general/docker-setup.html?bridge=googlechat))
* Basic usage: [Authentication](https://docs.mau.fi/bridges/go/googlechat/authentication.html)

### Features & Roadmap
[ROADMAP.md](ROADMAP.md)
contains a general overview of what is supported by the bridge.

## Discussion
Matrix room: [`#googlechat:maunium.net`](https://matrix.to/#/#googlechat:maunium.net)
