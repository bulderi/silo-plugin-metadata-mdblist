# MDBList Enrichment Plugin

This plugin enriches movies and series in Silo with ratings, content certification, age advisories, and basic title facts from MDBList without ever identifying titles on its own.

## Language

**Primary Provider**:
A metadata provider ranked above this plugin in Silo's library chain that resolves a title's identity and **External ID**s.
_Avoid_: Upstream provider, main provider

**External ID**:
A third-party catalog identifier (`tmdb`, `imdb`, or `tvdb` for series) resolved by a **Primary Provider** and used to run a **Lookup**.
_Avoid_: Provider ID, media ID (when speaking across the domain)

**Lookup**:
A single title query against MDBList for an already-identified movie or series, keyed by an **External ID**.
_Avoid_: Search, match

**Enrichment**:
The set of fill-empty ratings, certification, **Advisory Age**, and basic title facts returned by a **Lookup**; never includes identity, localized prose, or artwork.
_Avoid_: Metadata item, match result

**Rating Source**:
A named rating aggregator (such as Letterboxd, IMDb, or Rotten Tomatoes) normalized onto a 0–100 score scale with an optional vote count.
_Avoid_: Rating provider, score channel

**Advisory Age**:
The minimum recommended viewer age for a title, attributed to either Common Sense Media or MDBList.
_Avoid_: Age rating, content rating (which is the release certification such as PG or TV-MA)

**Batch Window**:
The short wait after the first queued **Lookup** for a route so concurrent **Lookup**s for the same **External ID** type and media type go out in one batch request; shorter on a route that has been idle.
_Avoid_: Debounce timer, flush interval

**Batch Limit**:
The learned maximum number of **External ID**s MDBList accepts in one batch request for a route on the configured account.
_Avoid_: Chunk size, concurrency limit

**Quota Pause**:
A cooldown during which no requests leave the plugin after MDBList reports a spent daily quota or burst limit, lifted automatically at reset time or when a different API key is saved.
_Avoid_: Backoff, circuit breaker

**Repository Index**:
The `index.json` catalog file published for each release so Silo can install and update platform binaries with verified SHA-256 checksums.
_Avoid_: Manifest copy, catalog feed
