# MDBList Ratings Plus for Silo

> [!WARNING]
> This is an unofficial fork of the official
> [MDBList plugin](https://github.com/Silo-Server/silo-plugin-metadata-mdblist),
> not made or endorsed by Silo, MDBList, or any rating service. It fetches
> ratings with your own MDBList API key, and the rating services' terms apply
> to how you use them.

Adds Letterboxd, Metacritic, Roger Ebert and MyAnimeList ratings to Silo's
title pages, with logos for the web app, and stores every other rating MDBList
has, from the IMDb or TMDB ID (or TVDB ID for series) your primary metadata
provider already matched. It runs below TMDB in a library's metadata provider
chain and fills only what TMDB left empty.

## Ratings

| Rating | Scale | Official plugin |
|---|---|---|
| IMDb | 10 | Yes |
| TMDB | 10 | Yes |
| **Letterboxd** | 5, like `Letterboxd 4.0` | No |
| Rotten Tomatoes critics | % | Yes |
| Rotten Tomatoes audience | % | Yes |
| Metacritic critics (Metascore) | 100 | No |
| Metacritic users | 10 | No |
| Roger Ebert | 4 stars | No |
| MyAnimeList | 10 | No |
| MDBList score | 100 | Yes |

A title page shows IMDb and TMDB, then the ratings an administrator turns on
under **Settings > Library & Metadata > Ratings**, each only when the title has
it. The others are stored and stay hidden. Trakt's rating is left out: Trakt
has blocked MDBList's API access, so MDBList's figure is stale or missing.

The plugin also fills in the release certification, the Common Sense Media
minimum age, and year, release date, runtime (movies only), original language,
genres, and show status.

## How it differs from the official plugin

Checked against the official 0.5.2.

- **More ratings.** It stores Letterboxd, Metacritic critics and users, Roger
  Ebert, and MyAnimeList as well, and declares eight rating sources to Silo,
  Letterboxd first. The official plugin declares three: the two Rotten Tomatoes
  scores and MDBList's.
- **Rating logos and all enabled ratings in the web app.**
  `extras/silo-rating-logos.js` shows logos for IMDb, the rating sources this
  build declares, and AniList in the web app, and lifts Silo's three-rating cap
  on web title pages so every enabled source appears (see
  [Rating logos](#rating-logos)).
- **TVDB lookup fallback for series.** When a series lacks both TMDB and IMDb
  IDs, the plugin falls back to its TVDB ID instead of skipping it. Movies still
  require a TMDB or IMDb ID.
- **Its own plugin.** Its plugin ID is `bulderi.mdblist-plus`, it has its
  own version numbers, and its links point to this fork, so Silo
  lists it under **Other sources**, separately from the official plugin.
- **Its own releases.** Silo installs and updates it from this repository's
  `index.json`. Releases are signed by this repository's workflow instead of
  Silo's shared release workflow.

## Install

1. In Silo, open the administrator **Plugins** page, select **Catalog**, and
   click **Add repository** with this URL:

   ```text
   https://raw.githubusercontent.com/bulderi/silo-plugin-metadata-mdblist/main/index.json
   ```

2. If the official **MDBList Ratings** plugin is installed, remove it. Both
   declare the same rating sources, so run only one.
3. Find **MDBList Ratings Plus** by bulderi under **Other sources** and click
   **Install**.

New releases show up as updates in Silo. Binaries are published for Linux
amd64, Linux arm64, macOS arm64, FreeBSD amd64, and FreeBSD arm64.

### Moving from an earlier build

Before 0.5.2-plus this build was the Letterboxd build, with the ID
`bulderi.mdblist-letterboxd`, and before 0.5.1-letterboxd it used the official
plugin's ID, `silo.mdblist`. Silo treats the current one as a new plugin:

1. Remove the installed `bulderi.mdblist-letterboxd` or `silo.mdblist` plugin.
2. Install this one from the catalog, as above.
3. Paste your MDBList API key into its settings again.
4. Check its place in each library's provider chain, as under [Setup](#setup).

Ratings already stored stay, because Silo keeps them per rating source, not per
plugin.

## Setup

1. Create an API key in your [MDBList](https://mdblist.com) preferences.
2. Paste it into the plugin's settings. Without a key the plugin stays idle.
3. Check that **MDBList** sits *below* the primary provider, such as TMDB, in
   each movie and series library's metadata provider chain. Silo usually puts
   it there on install.
4. Turn on **Letterboxd** under **Settings > Library & Metadata > Ratings**
   (turn on only Letterboxd unless you also load `extras/silo-rating-logos.js`
   in the web app; see [Good to know](#good-to-know)).
5. Run **Bulk Metadata Enrichment** under the admin's scheduled tasks, or wait
   for its hourly run, to look up the titles already in your libraries.

## Good to know

- **Silo's server caps title pages at three ratings.** The server returns IMDb,
  TMDB, then turned-on sources in declaration order, up to three total. Silo's
  built-in NFO provider comes first and declares Rotten Tomatoes, Metacritic,
  Trakt, and TheTVDB ahead of Letterboxd, so turning on any of them can push
  Letterboxd off the page. Loading `extras/silo-rating-logos.js` lifts that cap
  on web title pages (see [Rating logos](#rating-logos)); native Apple and
  Android clients still follow the server's three-rating limit.
- **It never identifies a title.** It looks titles up by the IMDb or TMDB ID
  another provider matched (or the TVDB ID for series), and returns nothing
  without one. Its search always returns no results.
- **It only fills blanks.** Silo keeps the first provider's value for each
  field. Keywords and countries are never sent, because Silo adds list fields
  from every provider together instead of filling a blank.
- **The free tier goes a long way.** MDBList allows 1000 requests a day for
  free. Lookups that arrive together go out as one request for up to 200
  titles.
- **A spent quota pauses the plugin, not Silo.** It stops asking MDBList until
  the quota resets (00:00 UTC for the daily quota), and Silo looks those titles
  up again later. A metadata refresh never fails because of MDBList.
- **A 0% Rotten Tomatoes score shows as no score.** Silo treats zero as unrated.
- **Showing Letterboxd needs a Silo server from 2026-10-01 or later** (the
  `latest` image). An older server stores the ratings but shows only IMDb and
  Rotten Tomatoes.

## Rating logos

`extras/silo-rating-logos.js` replaces rating text marks with embedded SVG
logos wherever Silo shows a rating: title pages, the home hero, the Watch
Tonight card, and the Watch Together picker. On web title pages it also shows
every rating source turned on under **Settings > Library & Metadata > Ratings**,
beyond the server's three-rating limit. Wordmarks match TMDB's height
(`0.625rem` on title pages, `0.5rem` on small ratings); compact icons draw
taller (`0.875rem` and `0.6875rem`) so every logo feels balanced and scales
with Silo's text-size settings.

On the title page of a movie or series in your library, the ratings form a
**Reception** block: a heading, scores with their scale (`7.2/10`), and the
number of votes behind each score, or of reviews for Tomatometer, Metacritic
critics and Roger Ebert. The counts come from the title's `rating_sources`; a
source that reports none shows only its score. A source the script has no logo
for, such as TheTVDB, shows no scale. Episodes keep Silo's own rating line. The
block's own words are English whatever language Silo shows.

| Mark | Logo |
| --- | --- |
| IMDb | IMDb's primary logo |
| Letterboxd | Letterboxd's three dots |
| RT | Tomatometer fresh tomato (60%+) or rotten splat (<60%) |
| RT Audience | Popcornmeter upright popcorn (60%+) or spilled popcorn (<60%) |
| Metacritic | Metacritic's square icon, with green (61+), yellow (40–60), or red (<40) score |
| MC Users | Metacritic's circular icon, with green (6.1+), yellow (4.0–6.0), or red (<4.0) score |
| Roger Ebert | Roger Ebert's RE thumbs-up mark |
| MAL | MyAnimeList's icon |
| MDBList | MDBList's icon |
| AniList | AniList's AL icon (when declared by a companion plugin such as `bulderi.anime-metadata`) |

`extras/silo-rating-logos.js` embeds every SVG inside the file and makes zero
external network requests. On web title pages, it wraps same-origin `fetch`
calls to `/api/v2/catalog/items/<id>` and appends missing enabled sources from
the response's `rating_sources` array in `/api/v2/capabilities/ratings` order.
If you open a title page directly before Silo loads capabilities, the script
makes one same-origin GET to `/api/v2/capabilities/ratings`. On any error it
falls back to Silo's untouched response. Only exact source names get logos, so
partial marks such as "RT Top Critics" and unknown sources stay in Silo's native
text, weight, and hero shadow. Screen readers and copy-paste still see the
original names, and if Silo changes its markup the plain text shows again. The
logos are their owners' trademarks, taken from the owners' own sites for
personal use; the source files are in `extras/logos`.

Load the file in one of these ways:

- **Your reverse proxy** serves `extras/silo-rating-logos.js` on the same
  origin and loads it in Silo's page, for every user and across Silo updates.
  Stock Caddy can do it without plugins via the block below; proxies that
  rewrite HTML, such as nginx with `sub_filter`, can inject
  `<script defer src="/silo-custom/rating-logos.js"></script>` before
  `</head>`. Silo's Content-Security-Policy (`script-src 'self'`,
  `style-src 'self' 'unsafe-inline'`, `img-src ... data:`) allows a same-origin
  script file, its inline `<style>`, and its embedded SVG data URIs while
  continuing to block inline and third-party scripts.
- **A browser userscript manager** such as Tampermonkey, Violentmonkey, or
  Safari Userscripts: install or paste `extras/silo-rating-logos.js` directly
  and change `@match` to your Silo address (for example
  `https://silo.example.com/*`). The script declares `@grant none` and needs no
  privileged APIs. It runs only in browsers where you install it.

### Reverse proxy examples

Put `extras/silo-rating-logos.js` at `/etc/caddy/silo-custom/rating-logos.js`
(Caddy) or `/etc/nginx/silo-custom/rating-logos.js` (nginx).

**Stock Caddy** (no plugins or custom `xcaddy` build needed):

Silo preloads one `vendor-react-<hash>.js` chunk on startup that has only named
exports. Caddy wraps that URL with a two-line ES module that re-exports Silo's
bundle and dynamically imports the logos script, leaving Silo's HTML, headers,
and Brotli compression untouched:

```caddy
silo.example.com {
	handle /silo-custom/rating-logos.js {
		header Cache-Control "no-cache"
		root * /etc/caddy
		file_server
	}

	@vendor_react_js {
		path_regexp ^/assets/vendor-react-[A-Za-z0-9_-]+\.js$
		not query orig=1
	}
	handle @vendor_react_js {
		header Content-Type "text/javascript; charset=utf-8"
		header Cache-Control "public, max-age=3600"
		respond `export * from "{re.vendor_react_js.0}?orig=1";
import("/silo-custom/rating-logos.js").catch(Function.prototype);
` 200
	}

	handle {
		reverse_proxy silo:8080
	}
}
```

Keep `{re.vendor_react_js.0}` (the cleaned match rather than raw request text)
and `Function.prototype` (a no-op error handler without `{}` braces that Caddy
would read as a placeholder), so Silo still starts normally if
`rating-logos.js` is missing. Do not widen the regexp to `index-*.js`: Vite
also emits lazy page chunks named `index-<hash>.js` with default exports, which
`export *` does not re-export. Silo marks its bundles `immutable`, so browsers
that already cached `vendor-react` pick up the logos after a hard reload or the
next Silo build; if Silo renames that chunk, the plain text marks return.

**nginx** (`ngx_http_sub_module`, included in standard nginx builds):

```nginx
location = /silo-custom/rating-logos.js {
    alias /etc/nginx/silo-custom/rating-logos.js;
    default_type text/javascript;
    add_header Cache-Control "no-cache";
}

location ~ ^/(assets|api)/ {
    proxy_pass http://silo:8080;
}

location / {
    proxy_pass http://silo:8080;
    proxy_set_header Accept-Encoding "";
    sub_filter '</head>' '<script defer src="/silo-custom/rating-logos.js"></script></head>';
    sub_filter_once on;
}
```

Clearing `Accept-Encoding` only on HTML routes lets `sub_filter` match
`</head>` while keeping Silo's precompressed Brotli responses on `/assets/` and
`/api/`.

---

## For developers

- **Plugin ID:** `bulderi.mdblist-plus`
- **Capability:** `metadata_provider.v1`, id `mdblist`, with
  `lookup_provider_ids: ["imdb", "tmdb", "tvdb"]` and `bulk_lookup_limit: 200`
- Builds against `silo-plugin-sdk` (pinned in `go.mod`) and starts through
  `runtime.ServeManifestWithOptions`, which validates the manifest, stamps the
  version and the binary's checksum, and answers `plugin manifest`.
- Showing declared rating sources needs
  [Silo-Server/silo-server#1697](https://github.com/Silo-Server/silo-server/pull/1697)
  and [#1698](https://github.com/Silo-Server/silo-server/pull/1698). A server
  that ignores `lookup_provider_ids` never calls the plugin, and one without
  the bulk enrichment pass logs a warning per lookup while the key is missing
  or rejected, the quota is spent, or MDBList is down.

### What it maps

| MDBList | Silo |
| --- | --- |
| `ratings[source=imdb]` | `rating_imdb` (0-10) |
| `ratings[source=tmdb]` | `rating_tmdb` (0-10) |
| `ratings[source=tomatoes]` | `rating_rt_critic` (0-100) |
| `ratings[source=popcorn\|tomatoesaudience\|audience]` | `rating_rt_audience` (0-100) |
| every source above plus Letterboxd, Metacritic, Roger Ebert and MyAnimeList, and the top-level `score` | `ratings.sources` (0-100 with vote counts) |
| `certification` | content rating |
| `age_rating` + `commonsense` | `advisory_age` / `advisory_source` |
| `year` | year |
| `released` | release date (movies) or first air date (shows) |
| `runtime` | runtime (movies only; a show's figure is not per episode) |
| `language` | original language |
| `genres` | genres |
| `status` | show status (shows only; the host normalises the spelling) |

Nothing else. Titles, overviews, taglines, artwork, trailers, and external IDs
belong to the primary provider: MDBList's text is English only, the host keeps
every provider's trailers, and an enrichment-only provider must not hand the
host identity it did not verify. MDBList's `ids` object is read only to match
batch answers to requests. Its keywords are slugs mixed with MDBList's own
tags, such as `has-trailer` and `2k-blu-ray`.

MDBList reports each rating twice: `value` on the source's own scale and
`score` normalised to 0-100. The scales are not uniform (IMDb's `value` is out
of 10, TMDB's, Rotten Tomatoes' and Metacritic's out of 100, Roger Ebert's out
of 4, and Letterboxd's has shifted between 0-10 and 0-5), so `score` is the
input wherever it is present, and `value` fallback is used only for sources
whose scale is pinned to `provider/testdata/movie_jaws.json`.

The ratings Struct carries the four flat keys plus a `sources` object:

```json
{
  "imdb": 8.1, "tmdb": 7.6, "rt_critic": 97,
  "sources": {
    "imdb":       {"score": 81, "votes": 673852},
    "tmdb":       {"score": 76, "votes": 10114},
    "rt_critic":  {"score": 97, "votes": 102},
    "letterboxd": {"score": 80, "votes": 876082},
    "metacritic": {"score": 87, "votes": 21},
    "rogerebert": {"score": 100},
    "mdblist":    {"score": 86}
  }
}
```

Keys are `imdb`, `tmdb`, `letterboxd`, `rt_critic`, `rt_audience`,
`metacritic`, `metacritic_user`, `rogerebert`, `myanimelist`, and `mdblist`.
Every `score` is 0-100, and `votes` is omitted when MDBList has no count. Silo
names IMDb and TMDB itself and keeps another key only if the capability
declares it under `rating_sources`, with the short name clients show, a label,
and its scale. Eight is the most Silo keeps per capability. Servers that
predate per-source storage skip `sources`. The Common Sense age rides in the
free-form metadata map under `advisory_age` and `advisory_source`.

### Rate limits and failures

MDBList meters requests per day (1000 free, then 10k, 25k, 100k, and 250k by
paid tier, resetting at 00:00 UTC) and caps every tier at 1000 reads per fixed
five-minute window.

- **Batching.** Lookups for the same route (TMDB or IMDb for movies and shows,
  or TVDB for shows) that arrive within 250 ms go out as one request to
  MDBList's batch endpoint, up to 200 IDs. A lookup with no partner uses the
  single-title request. On a route that has had no lookup for 5 seconds the wait
  is 25 ms, so refreshing one title stays quick. If MDBList refuses a batch, the plugin retries it in
  halves and, when both halves go through, remembers the smaller limit for that
  route. Lookups prefer TMDB (whose integer IDs match the batch endpoint's
  schema), fall back to IMDb, and use TVDB only for shows that lack both.
- **Quota pause.** After a 429 the plugin sends nothing until `Retry-After`,
  or 00:00 UTC for the daily quota. After `X-RateLimit-Remaining: 0` it pauses
  until `X-RateLimit-Reset`. Saving a different API key lifts the pause.
- **Pacing.** A client-side limiter keeps requests at three a second, under the
  five-minute cap.

A title MDBList does not know is an empty answer. Every other failure is a gRPC
status, so Silo can tell "nothing to find" from "ask again later":

| Failure | Status |
|---|---|
| Quota or burst limit spent, including while paused | `RESOURCE_EXHAUSTED` |
| No API key configured | `FAILED_PRECONDITION` |
| Key rejected (HTTP 401 or 403) | `UNAUTHENTICATED` |
| Outage: unreachable, HTTP 5xx, an error body answering a batch | `UNAVAILABLE` |
| MDBList refused or garbled one title's answer, including an error body | `INTERNAL` |

The plugin logs each failed request, and a quota pause once when it begins. It
does not log a missing key.

### Build and test

```sh
make test        # go test -race ./...
make build       # host platform
make build-all   # dist/ binaries for linux/amd64, linux/arm64, darwin/arm64, freebsd/amd64, freebsd/arm64
```

The build takes its version from `manifest.json`, so Silo's plugin admin shows
which build is installed. [CONTRIBUTING.md](CONTRIBUTING.md) lists the checks
to run before a pull request.

`make logos` rebuilds `extras/silo-rating-logos.js` with `extras/build.py`
using only the Python 3 standard library. It reads declared rating source names,
scales, and percent flags from `manifest.json` alongside built-in and companion
plugin sources in `extras/build.py`, prepares the source SVGs in `extras/logos`
as `data:image/svg+xml` URIs, and bundles them with `extras/runtime.js` (a
`MutationObserver` that stamps `data-srl-*` attributes without deleting,
replacing, or reparenting React's DOM nodes, a `<style>` block drawing logos on
`::before`, and a fail-open same-origin `fetch` wrapper that appends enabled
`rating_sources` beyond Silo's three-rating cap on title pages).
`make logos-check` verifies that the committed script matches `manifest.json`,
`extras/runtime.js`, and `extras/logos`, runs `extras/test_build.py`, and runs
the runtime tests in `extras/test_runtime.mjs` with Node.js.

### Release

Bump `version` in `manifest.json`, add the changes to
[CHANGELOG.md](CHANGELOG.md), and push a matching tag, `v` plus the version;
there is no automatic version bump. The release workflow takes the release
notes from the version's CHANGELOG section, runs the CI checks, builds every
platform, signs the binaries with a GitHub build provenance attestation, and
publishes them with `checksums.txt`, the signature bundle
`plugin.sigstore.json`, and `index.json`, written by `cmd/genindex`. It then
commits that `index.json` to `main`, which is the file the install URL serves.

From 1.0.0 this build has its own semantic version, which Silo compares to
offer updates: a fix raises the patch number, a feature the minor number, and a
change an administrator has to act on the major number.

Each release from 0.5.2-letterboxd on is signed. Silo verifies that this
repository's release workflow built the binary from the version's tag and shows
the installation as verified. To check a download yourself:

```sh
gh attestation verify plugin-linux-amd64 \
  --repo bulderi/silo-plugin-metadata-mdblist \
  --source-ref refs/tags/v<version>
```

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

## License

AGPL-3.0-only.
