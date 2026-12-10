# Contributing to MDBList Ratings Plus

The [Silo contribution guide](https://github.com/Silo-Server/.github/blob/main/CONTRIBUTING.md)
covers project-wide coordination, focused changes, evidence, AI disclosure, and
pull request expectations. Those requirements apply here; this guide adds the
plugin-specific workflow.

## Before you start

This repository is an independent fork of
[`Silo-Server/silo-plugin-metadata-mdblist`](https://github.com/Silo-Server/silo-plugin-metadata-mdblist)
and is maintained directly here — including the MDBList lookup client, rating
sources, web rating logos script and SVGs in `extras/`, and its repository index
(`index.json`, written by `cmd/genindex` from `internal/catalogindex`). Plugin
contracts still belong in
[`silo-plugin-sdk`](https://github.com/Silo-Server/silo-plugin-sdk), and host
metadata merging and rating display belong in
[`silo-server`](https://github.com/Silo-Server/silo-server). Read
[GLOSSARY.md](GLOSSARY.md) for this repository's domain terms.

Open an [issue](https://github.com/bulderi/silo-plugin-metadata-mdblist/issues)
before changing which rating sources the plugin reports or declares, their
order, or the advertised capability. Silo keeps at most eight declared rating
sources per capability and shows them in declaration order, and
`extras/silo-rating-logos.js` draws a logo only for a source whose name matches
an entry built by `extras/build.py`.

## Development setup

Use the Go version declared in `go.mod`, and install `jq` for the `Makefile`
build targets. A local `go.work` may point at a sibling
SDK checkout while developing both repositories, but committed code and CI must
resolve the tagged SDK dependency with `GOWORK=off`. Never commit real MDBList
API keys, deployment URLs, captured responses from a private library, or a
local filesystem `replace` directive.

## Validate your change

```sh
GOWORK=off go test -race ./...
GOWORK=off go vet ./...
GOWORK=off go build ./...
GOWORK=off go run . manifest >/dev/null
gofmt -l .
golangci-lint run ./...
```

The manifest command must exit successfully, and `gofmt -l .` and
`golangci-lint` must report nothing. After changing `extras/build.py`,
`extras/runtime.js`, `extras/logos`, or `rating_sources` in `manifest.json`,
run `make logos` and `make logos-check`, and commit the regenerated script. A
new rating
source needs a mapping in `provider/provider.go`, a declaration in
`manifest.json` (the manifest test fails when the two disagree), and a pinned
value scale if MDBList sends it
without a score.

## Cutting a release

Rerun the validation above. Before tagging a release, raise `manifest.json`'s
version by semantic versioning (a fix raises the patch number, a feature the
minor number, and a change an administrator has to act on the major number),
and add the release to `CHANGELOG.md`: its section becomes the release notes,
and the release workflow refuses a tag without one. Never edit `index.json` by
hand: the release workflow writes it from the published binaries, and
`TestCommittedIndex` checks it.

## Open the pull request

Use a Conventional Commit title, explain any change to which ratings Silo
stores or shows, and paste the actual validation results. Read the
[AI-assisted contribution policy](https://github.com/Silo-Server/silo-server/blob/main/docs/ai-contributions.md)
and include its disclosure block.
