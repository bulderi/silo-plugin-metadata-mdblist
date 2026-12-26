# Changelog

Notable changes to MDBList Ratings Plus, an unofficial build of the MDBList
plugin, called the Letterboxd build before 0.5.2-plus. Versions follow
`version` in `manifest.json`, and each release is tagged `v<version>`. From
1.0.0 the build has its own semantic version. Before that, a version was the
official version plus `-plus` (`-letterboxd` before 0.5.2-plus), then `.1`, `.2` and so
on for releases with only this build's changes. Changes to the official
plugin are listed in its [releases](https://github.com/Silo-Server/silo-plugin-metadata-mdblist/releases).

## 1.4.2 — 2026-12-26

Based on the official 0.5.2.

- One odd answer from MDBList no longer costs up to 90 extra requests, or leaves
  the other titles of the same batch without an answer.
- An empty (`null`) batch answer is treated as an outage. Before, every title in
  the batch counted as unknown to MDBList, and Silo waits 30 days before it asks
  about such a title again.
- Silo no longer records a person as not found because of this plugin.
- The API key is removed from error text and log lines even when a server sends
  it back with its characters encoded differently.

The rating logos script (2.3.1):

- Title pages in your library show the ratings as a **Reception** block, with the
  scale and the number of votes behind each score.
- A title page no longer hangs when Silo does not answer which ratings are turned
  on. It shows Silo's own ratings after five seconds.
- Trakt and TVDB scores from NFO files are shown when they are turned on.
- A rating source turned on or off can take up to a minute to show on an open
  page. Reload the page to see it at once.

## 1.4.1 — 2026-12-23

Based on the official 0.5.2.

Security hardening. Each problem needed MDBList itself, or someone in control of
its answers, to send malformed data. None exposed the API key.

- A batch answer with millions of tiny elements could make the plugin allocate
  gigabytes of memory and write millions of log lines. An answer with more than
  400 elements is now treated as an outage.
- A certification, language, status, genre or date that Silo's database cannot
  store made Silo lose the whole update of that title, other providers' data
  included. Such values are now dropped, and a title keeps at most 50 genres.
- Error text from MDBList is cut at 500 bytes in log lines and in replies to
  Silo.
- Line breaks and other control characters in that text become spaces, so an
  answer cannot forge entries in Silo's log.

## 1.4.0 — 2026-12-23

Based on the official 0.5.2.

- Batch requests now carry up to 200 titles, the most MDBList documents, up from
  100. Silo's bulk enrichment uses half as many requests of the daily quota. If
  MDBList refuses a batch, the plugin still splits it and remembers the smaller
  size for a day.
- A title refreshed on its own now waits 25 ms for other lookups instead of
  250 ms. Lookups that keep arriving still get the full wait, so library scans
  share requests as before.
- Decoding a batch takes about half the time and memory, and unused checks and
  conversions were removed.
- The rating logos script (2.2.1) refreshes outdated rating settings while a
  title page loads instead of after it.

## 1.3.1 — 2026-12-20

Based on the official 0.5.2.

- Changing the MDBList API key now clears the old account's quota pause and
  batch limits even when requests are still in flight. Late responses from the
  old key can no longer reinstate those limits.
- Pending lookups in a split batch continue with the new key if the old key
  hits a rate limit or is rejected. Titles already sent keep their own results.
- Repeated quota errors in a batch now produce one log entry for the longest
  pause. Late quota errors from a previous key are logged once per response.

## 1.3.0 — 2026-12-13

Based on the official 0.5.2.

- Added AniList rating logo and expansion support in `extras/`
  (`extras/silo-rating-logos.js`, built from `extras/logos/anilist-icon.svg`)
  for companion plugins declaring AniList ratings, without changing MDBList's
  eight-source `manifest.json` cap.
- Built with Go 1.27.5 and updated dependencies (`silo-plugin-sdk` v0.40.0,
  `google.golang.org/grpc` v1.86.0, `google.golang.org/protobuf` v1.36.12,
  `golang.org/x/net` v0.65.0, `golang.org/x/sys` v0.51.0, and `golang.org/x/text`
  v0.45.0), resolving Go standard library and `x/net` security advisories.
- Hardened the HTTP client and response parsing: fail-closed response body
  limits with unified bounded draining for non-429 error statuses, single-pass
  raw/escaped/in-flight API key redaction (preserving delimiter keys and
  redaction markers across concurrent key rotation), redirect userinfo
  confinement, `Retry-After` and vote-count overflow guards, `os.OpenRoot` in
  `catalogindex`, bounds-checked `int32` conversions, and parser fuzz and
  security tests.
- Hardened CI and release workflows with `govulncheck`, `golangci-lint` v2
  configuration, `actionlint`, `zizmor`, Dependabot, a `go.mod`-aligned Go
  toolchain with `GOTOOLCHAIN=local` on `ubuntu-latest`, and isolated
  cold-`GOCACHE` reproducible Sigstore-verified releases.

## 1.2.0 — 2026-12-11

- Added TVDB as a show-only third lookup fallback after TMDB and IMDb, and
  declared `"tvdb"` in `manifest.json`'s `lookup_provider_ids`. Series matched
  in Silo with only a TVDB ID are now enriched via `GET /tvdb/show/{id}` and
  `POST /tvdb/show/`, while movies continue to require a TMDB or IMDb ID.
- Normalised TVDB IDs as positive integers alongside TMDB, encoded TVDB batch
  IDs as JSON numbers to match MDBList's batch schema, and decoded `ids.tvdb`
  leniently (numbers or strings) for batch correlation while keeping the
  enrichment-only rule of never returning external IDs to Silo.

## 1.1.0 — 2026-12-10

The plugin itself is unchanged from 1.0.3; this release updates the web rating
logos companion in `extras/`.

- Replaced the ligature-font stylesheet (`extras/silo-rating-logos.css`) with
  the self-contained offline script `extras/silo-rating-logos.js`. It embeds
  every SVG as a `data:image/svg+xml` URI with zero external network requests,
  watches Silo's rating spans with a `MutationObserver` without replacing React
  DOM nodes, and works through a reverse proxy (Caddy or nginx) or a browser
  userscript manager.
- Added full enabled rating sources on web title pages beyond Silo's
  three-rating server cap via a fail-open same-origin `fetch` wrapper, skipping
  unrated zero scores for built-in IMDb and TMDB.
- Added Roger Ebert's SVG mark, transparent Letterboxd dots, score-aware
  Tomatometer (fresh/rotten) and Popcornmeter (upright/spilled) icons, and
  Metacritic's square critic and circular user icons with official score
  colors.
- Deepened `extras/build.py` and `extras/runtime.js` onto a single resolved
  rating-source catalog, unified in-flight capabilities caching with non-JSON
  body cancellation, and aligned the Python and Node test suites to module
  seams.

## 1.0.3 — 2026-12-10

- Control fields (`error`, `response`, `type`) are now decoded strictly
  before title fields, so an earlier mistyped data field cannot hide a
  mistyped control field or an in-band quota error on a batch response.
- String TMDB IDs in batch answers (including leading zeros or spaces) now
  normalise through the same canonical rule as requests instead of falling
  back to single-title lookups.
- Batch chunking and halving now stop immediately on a rejected API key,
  exhausted quota, cleared key, or expired batch budget, and a failed
  single-lookup fallback inside a batch half no longer lowers the route's
  batch limit.
- The rating logo font builder now reads declared rating source names from
  `manifest.json` and adds automated drift, shaping, and CSS freshness
  checks.

## 1.0.2 — 2026-12-05

- Letterboxd ratings now require MDBList's normalised `score` instead of
  converting its `value` field, which MDBList changed from a 0–10 scale to
  0–5 stars.
- HTTP redirects are restricted to `https://api.mdblist.com`, and every
  `apikey` parameter is redacted from transport and request-build errors.
- Mistyped control fields (`error`, `response`, `type`) in a JSON response
  now report an unusable answer instead of being ignored as an empty title.
- Single-lookup fallbacks after an unmatched batch answer now stop early on
  quota exhaustion, rejected keys, cleared keys, or budget expiry instead of
  sending doomed requests for the remaining titles.

## 1.0.1 — 2026-11-22

Based on the official 0.5.2. The plugin itself is unchanged; this release
updates the logo CSS in `extras/`.

- The logos show again in current Silo builds. Silo now draws a rating's
  source name in Medium instead of faded SemiBold, so the CSS stopped
  matching and the names showed as text. The font is now Plus Jakarta Sans
  Medium, so marks without a logo keep Silo's weight.
- Logos sit centred on the score beside them. Before, they drew about a
  pixel above the digits.

## 1.0.0 — 2026-11-20

Based on the official 0.5.2.

- The build has its own semantic version from now on, starting at 1.0.0.
  Silo offers it as an update to 0.5.2-plus.
- A title keeps its ratings when MDBList sends one field with an unexpected
  type, such as a quoted year. Only that field is left empty.
- When a batch answer cannot be matched to a requested ID, the titles left
  unanswered are looked up one by one. Before, Silo recorded them as unknown
  to MDBList and did not ask again for weeks.
- A batch size lowered after MDBList refused a batch now resets after a day.
  Before, a passing refusal could turn batching off until the plugin
  restarted, which multiplied the requests a library costs.

## 0.5.2-plus — 2026-11-19

Based on the official 0.5.2.

- The build is now MDBList Ratings Plus: plugin ID `bulderi.mdblist-plus` and
  versions ending in `-plus`, because it adds more than Letterboxd. Silo
  treats it as a new plugin: follow "Moving from an earlier build" in the
  README.

## 0.5.2-letterboxd.1 — 2026-11-19

Based on the official 0.5.2. The plugin itself is unchanged; this release
updates the logo CSS in `extras/`.

- `extras/silo-rating-logos.css` draws the logos with a font instead of by
  position: Silo's own Plus Jakarta Sans, in which "IMDb" and "Letterboxd"
  are ligatures drawn as the logos. Each logo now lands on its own rating
  whichever ratings are turned on, and other sources keep their text.
- The logo CSS also draws Rotten Tomatoes (critics and audience), Metacritic
  (critics and users), MyAnimeList and MDBList. Audience and user scores show
  the brand's logo followed by "Audience" or "Users". A logo replaces only a
  whole source name. Compact icons draw taller than the wordmarks, so every
  logo looks about the same size. A browser without colour fonts draws each
  logo's outline instead of a solid shape.

## 0.5.2-letterboxd — 2026-11-19

Based on the official 0.5.2.

- Binaries for FreeBSD amd64 and arm64, from the official plugin.
- Releases are signed with a GitHub build provenance attestation, and
  `index.json` lists the bundle, so Silo shows the installation as verified.
  The official plugin's signed release workflow signs as Silo-Server and needs
  its catalog secret, so this build signs with its own.
- A release's notes are its section of this changelog, and a tag without one
  is not released.
- Builds against `silo-plugin-sdk` v0.35.0, up from v0.24.0.

## 0.5.1-letterboxd — 2026-11-09

- The plugin ID is now `bulderi.mdblist-letterboxd`, so Silo lists this build
  under **Other sources** and installs it from the catalog. Silo treats it as a
  new plugin: follow "Moving from a build with the ID `silo.mdblist`" in the
  README.
- The README explains how to load `extras/silo-rating-logos.css`: through your
  reverse proxy, with a block for stock Caddy, or a browser extension, instead
  of Admin > Appearance.
- Install from a plugin repository: `index.json` lists each platform binary
  with its SHA-256, so Silo installs the right binary and offers updates.
  Releases generate it and publish it on `main`.
- Releases run the CI checks first, use actions pinned to commit SHAs, and only
  publish from a tag that matches `manifest.json`.
- Added `SECURITY.md` and `CODEOWNERS`.

## 0.5.0-letterboxd — 2026-10-10

First release of this build, based on the official 0.5.0.

- Stores every rating MDBList has except Trakt's: Letterboxd, Metacritic
  critics and users, Roger Ebert and MyAnimeList besides the official
  plugin's IMDb, TMDB, Rotten Tomatoes and MDBList score, and declares the
  eight Silo can keep, Letterboxd first.
- `extras/silo-rating-logos.css` shows the IMDb and Letterboxd logos in the
  web app.
- Its own version suffix, publisher, and links; it keeps the plugin ID
  `silo.mdblist`, so it replaces the official plugin.
