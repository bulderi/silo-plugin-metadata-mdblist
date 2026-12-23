package provider

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// route identifies one MDBList Lookup route: External IDs are only batchable
// with IDs of the same External ID provider and media type.
type route struct {
	idProvider string
	mediaType  string
}

func (r route) label() string {
	return r.idProvider + "/" + r.mediaType
}

// GetMetadata enriches an item another provider already identified.
//
// It returns (nil, nil) when the request carries no usable lookup ID (tmdb or
// imdb, plus tvdb for shows), when the item type is one MDBList does not cover,
// and when MDBList has nothing to say. It returns an error, wrapping one of the
// sentinels in errors.go, when MDBList could not answer: no key, a rejected
// key, a spent quota, an outage, or an unusable answer; and when the caller's
// context ends.
func (c *Client) GetMetadata(ctx context.Context, req Request) (*Result, error) {
	mediaType, ok := mdblistMediaType(req.ContentType)
	if !ok {
		return nil, nil
	}

	idProvider, externalID, ok := lookupID(req.ExternalIDs, mediaType)
	if !ok {
		// Nothing upstream resolved. This plugin never searches, so there is
		// no fallback path from here.
		return nil, nil
	}

	response, err := c.fetchMedia(ctx, route{idProvider: idProvider, mediaType: mediaType}, externalID)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, nil
	}

	return resultFromResponse(response, mediaType), nil
}

// lookupID picks the External ID to query MDBList with. TMDB comes first
// because MDBList's batch endpoint types its IDs as integers: a TMDB ID matches
// that contract, while sending IMDb's tt-prefixed strings relies on behavior
// the schema does not promise. IMDb comes second, and TVDB is a show-only
// fallback for series that lack both TMDB and IMDb IDs; movies never query by
// TVDB. Keys are matched case- and whitespace-insensitively so callers do not
// have to normalize map keys before calling GetMetadata.
func lookupID(externalIDs map[string]string, mediaType string) (idProvider, externalID string, ok bool) {
	if tmdbID := findExternalID(externalIDs, "tmdb", normalizeNumericID); tmdbID != "" {
		return "tmdb", tmdbID, true
	}
	if imdbID := findExternalID(externalIDs, "imdb", normalizeIMDbID); imdbID != "" {
		return "imdb", imdbID, true
	}
	if mediaType == "show" {
		if tvdbID := findExternalID(externalIDs, "tvdb", normalizeNumericID); tvdbID != "" {
			return "tvdb", tvdbID, true
		}
	}
	return "", "", false
}

func findExternalID(externalIDs map[string]string, target string, normalize func(string) string) string {
	if id := normalize(externalIDs[target]); id != "" {
		return id
	}
	var keys []string
	for key := range externalIDs {
		if strings.ToLower(strings.TrimSpace(key)) == target {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		if id := normalize(externalIDs[key]); id != "" {
			return id
		}
	}
	return ""
}

func normalizeIMDbID(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	digits, ok := strings.CutPrefix(value, "tt")
	if !ok || digits == "" {
		return ""
	}
	if _, err := strconv.ParseUint(digits, 10, 64); err != nil {
		return ""
	}
	return value
}

// normalizeNumericID returns a positive integer External ID (TMDB or TVDB) in
// canonical decimal form, so "0578" and "578" are one lookup and a batch
// answer's ids.tmdb or ids.tvdb matches the request.
func normalizeNumericID(value string) string {
	id, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
	if err != nil || id == 0 {
		return ""
	}
	return strconv.FormatUint(id, 10)
}

// encodeBatchIDs formats canonical External IDs for MDBList's batch request
// body: numeric IDs (TMDB and TVDB) as JSON numbers, everything else as strings.
func encodeBatchIDs(r route, ids []string) []any {
	encoded := make([]any, len(ids))
	for i, id := range ids {
		if r.idProvider == "imdb" {
			encoded[i] = id
		} else {
			encoded[i] = json.Number(id)
		}
	}
	return encoded
}

// answeredID extracts a batch element's canonical External ID for r so it can
// be matched against the requested IDs produced by lookupID.
func answeredID(r route, response *mediaResponse) string {
	switch r.idProvider {
	case "imdb":
		return normalizeIMDbID(response.IDs.IMDB)
	case "tmdb":
		return normalizeNumericID(string(response.IDs.TMDB))
	case "tvdb":
		return normalizeNumericID(string(response.IDs.TVDB))
	default:
		return ""
	}
}

// mdblistMediaType maps Silo's item type onto MDBList's path segment. Seasons
// and episodes are absent on purpose: MDBList works at title level only, and
// the manifest's default_priority omits them so the host does not ask.
func mdblistMediaType(itemType string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "movie":
		return "movie", true
	case "series", "show", "tv":
		return "show", true
	default:
		return "", false
	}
}

// resultFromResponse maps one MDBList body onto the fields Silo can store.
//
// It deliberately contributes no identity. MDBList's "ids" object is a
// Trakt-derived, community-edited mapping, and the host merges whatever a
// provider returns into the item's durable identity set; an enrichment-only
// provider inventing an IMDb or TVDB ID the request never carried would send
// lower-priority providers off to resolve a title nobody verified.
//
// Title, overview and artwork are left out for the same reason in a weaker
// form: they are the primary provider's, localised, and MDBList's are English
// only, so filling a blank with them would put English text on an item whose
// library asked for another language.
//
// Keywords and countries are left out too. The host adds list fields from
// every provider together rather than filling a blank, so MDBList's keywords,
// which are slugs such as "parent-child-relationship" mixed with MDBList's own
// tags such as "has-trailer" and "2k-blu-ray", would pile up on top of TMDB's
// keywords on every title, and its countries on top of TMDB's.
//
// mediaType is the route the lookup used ("movie" or "show"). A body that
// answers with the other type means the external ID resolved to a different
// kind of title, so nothing from it is safe to attach.
func resultFromResponse(response *mediaResponse, mediaType string) *Result {
	if responseType := strings.ToLower(strings.TrimSpace(response.Type)); responseType != "" && responseType != mediaType {
		return nil
	}

	result := &Result{
		ContentRating:    cleanText(response.Certification),
		OriginalLanguage: strings.ToLower(cleanText(response.Language)),
		Genres:           cleanLabels(response.Genres),
	}

	if response.Year > 0 {
		result.Year = response.Year
	}
	released := releaseDate(response.Released)
	if mediaType == "show" {
		result.FirstAirDate = released
		result.ShowStatus = cleanText(response.Status)
	} else {
		result.ReleaseDate = released
		// A show's runtime is not a per-episode figure, so only a movie's
		// is safe to put in the runtime column.
		if response.Runtime > 0 {
			result.Runtime = response.Runtime
		}
	}

	result.Ratings, result.RatingSources = extractRatings(response)

	if response.AgeRating != nil && *response.AgeRating > 0 {
		result.AdvisoryAge = *response.AgeRating
		result.AdvisorySource = AdvisorySourceMDBList
		if response.Commonsense {
			result.AdvisorySource = AdvisorySourceCommonSense
		}
	}

	return result
}

// releaseDate keeps a date only in the host's YYYY-MM-DD form. PostgreSQL has no
// year 0, which Go accepts.
func releaseDate(value string) string {
	value = strings.TrimSpace(value)
	if date, err := time.Parse(time.DateOnly, value); err != nil || date.Year() == 0 {
		return ""
	}
	return value
}

const (
	maxTextBytes = 100 // longest descriptive value kept
	maxLabels    = 50  // genres kept for one title
)

// cleanText trims a descriptive value and drops one Silo's database would
// refuse: PostgreSQL stores no NUL and indexes no overlong text, and a refused
// value fails the write of the whole title, other providers' data included.
func cleanText(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > maxTextBytes || strings.ContainsFunc(value, unicode.IsControl) {
		return ""
	}
	return value
}

// cleanLabels cleans each value, drops empties and case-insensitive duplicates,
// and keeps at most maxLabels.
func cleanLabels(values []string) []string {
	var labels []string
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if len(labels) == maxLabels {
			break
		}
		value = cleanText(value)
		key := strings.ToLower(value)
		if value == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, value)
	}
	return labels
}

// ratingSpec defines how one MDBList rating source maps onto Silo's canonical
// RatingSource key, optional 0-100 fallback scale, and optional flat Ratings
// column. All rating-source knowledge lives in ratingSpecs below.
//
// Each entry in MDBList's response carries "value" (on the source's own scale)
// and "score" (normalised to 0-100). Because "value" scales vary across sources
// (imdb 8.1/10, tmdb 76/100, rogerebert 4/4) and have shifted over time
// (letterboxd moved from 0-10 to 0-5), "score" is the primary input and "value"
// is used only when valueScale is pinned to testdata/movie_jaws.json. A source
// with valueScale == 0 (Rotten Tomatoes audience, Letterboxd, Metacritic users,
// MyAnimeList) requires "score".
//
// Trakt's rating is omitted: Trakt has blocked MDBList's API access, so its
// figure is stale or missing, and Silo keeps at most eight declared sources per
// capability.
type ratingSpec struct {
	key        string
	aliases    []string
	valueScale float64
	// applyFlat takes the normalized 0-100 score, and the positive native
	// value or 0 when absent.
	applyFlat func(ratings *Ratings, score, value float64)
}

var ratingSpecs = []ratingSpec{
	{
		key:        RatingSourceIMDB,
		aliases:    []string{"imdb"},
		valueScale: 10, // fixture: value 8.1 -> score 81
		applyFlat: func(r *Ratings, score, value float64) {
			// Value leads for the flat column because it keeps the decimal
			// MDBList's integer score rounds away (e.g. value 8.1, score 81).
			if value > 0 && value <= 10 {
				r.IMDB = value
				return
			}
			r.IMDB = score / 10
		},
	},
	{
		key:        RatingSourceTMDB,
		aliases:    []string{"tmdb"},
		valueScale: 1, // fixture: value 76 -> score 76 -> flat 7.6
		applyFlat:  func(r *Ratings, score, _ float64) { r.TMDB = score / 10 },
	},
	{
		key:        RatingSourceRTCritic,
		aliases:    []string{"tomatoes"},
		valueScale: 1, // fixture: value 97 -> score 97 -> flat 97
		applyFlat:  func(r *Ratings, score, _ float64) { r.RTCritic = math.Round(score) },
	},
	{
		// MDBList spells the Rotten Tomatoes audience score three ways across
		// endpoints; its native "value" scale is unobserved so score is required.
		key:       RatingSourceRTAudience,
		aliases:   []string{"audience", "popcorn", "tomatoesaudience"},
		applyFlat: func(r *Ratings, score, _ float64) { r.RTAudience = math.Round(score) },
	},
	{
		// MDBList changed Letterboxd's native "value" scale from 0-10 to 0-5
		// stars while always supplying "score", so require "score" rather than
		// guessing a scale.
		key:     RatingSourceLetterboxd,
		aliases: []string{"letterboxd"},
	},
	{
		key:        RatingSourceMetacritic,
		aliases:    []string{"metacritic"},
		valueScale: 1, // fixture: value 87 -> score 87
	},
	{
		key:     RatingSourceMetacriticUser,
		aliases: []string{"metacriticuser"},
	},
	{
		key:        RatingSourceRogerEbert,
		aliases:    []string{"rogerebert"},
		valueScale: 25, // fixture: value 4 (out of 4 stars, no score) -> score 100
	},
	{
		key:     RatingSourceMyAnimeList,
		aliases: []string{"myanimelist", "mal"},
	},
}

var ratingSpecsByAlias = func() map[string]*ratingSpec {
	byAlias := make(map[string]*ratingSpec, len(ratingSpecs))
	for i := range ratingSpecs {
		spec := &ratingSpecs[i]
		for _, alias := range spec.aliases {
			byAlias[alias] = spec
		}
	}
	return byAlias
}()

// RatingSourceKeys lists, sorted, every key extractRatings can report: the
// canonical keys in ratingSpecs plus MDBList's own aggregate score. The
// manifest must declare each of them except imdb and tmdb, which Silo names
// itself.
func RatingSourceKeys() []string {
	keys := make([]string, 0, len(ratingSpecs)+1)
	keys = append(keys, RatingSourceMDBList)
	for _, spec := range ratingSpecs {
		keys = append(keys, spec.key)
	}
	slices.Sort(keys)
	return keys
}

// extractRatings populates Silo's four flat rating columns and the per-source
// 0-100 ratings map in a single pass over response.Ratings, plus MDBList's
// top-level aggregate score. Unrecognized, unrated, and out-of-range entries
// are skipped from both outputs.
func extractRatings(response *mediaResponse) (Ratings, map[string]RatingSource) {
	var ratings Ratings
	sources := make(map[string]RatingSource)

	for _, entry := range response.Ratings {
		spec := ratingSpecsByAlias[strings.ToLower(strings.TrimSpace(entry.Source))]
		if spec == nil {
			continue
		}

		value, hasValue := positive(entry.Value)
		score, hasScore := positive(entry.Score)
		if !hasScore {
			if !hasValue || spec.valueScale == 0 {
				continue
			}
			score = value * spec.valueScale
		}
		if score > 100 {
			// A figure past the top of its scale means the scale guess is wrong
			// for this title; storing it would be worse than storing nothing.
			continue
		}

		var votes int64
		if count, ok := positive(entry.Votes); ok && count < math.Exp2(63) {
			votes = int64(count)
		}
		sources[spec.key] = RatingSource{Score: math.Round(score*10) / 10, Votes: votes}
		if spec.applyFlat != nil {
			spec.applyFlat(&ratings, score, value)
		}
	}

	if score, ok := positive(response.Score); ok && score <= 100 {
		sources[RatingSourceMDBList] = RatingSource{Score: math.Round(score*10) / 10}
	}

	if len(sources) == 0 {
		return ratings, nil
	}
	return ratings, sources
}

// positive reports a rating figure MDBList actually supplied.
//
// Zero doubles as the absent sentinel, so a genuine 0% Tomatometer is dropped
// rather than stored. That is a host limitation, not a choice made here: the
// host's own merge skips a zero source value and only writes the column when
// the value is above zero, so emitting a bare 0 would be discarded anyway.
// Distinguishing the two needs nullable rating fields host side.
func positive(value *float64) (float64, bool) {
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) || *value <= 0 {
		return 0, false
	}
	return *value, true
}
