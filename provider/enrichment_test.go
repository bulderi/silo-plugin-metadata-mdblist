package provider_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"testing/synctest"

	"github.com/Silo-Server/silo-plugin-metadata-mdblist/provider"
)

// TestAudienceSourceSpellings pins every name MDBList has been seen to use for
// the Rotten Tomatoes audience score. Matching only one of them is how the
// audience column stayed empty before.
func TestAudienceSourceSpellings(t *testing.T) {
	t.Parallel()

	for _, source := range []string{"audience", "popcorn", "tomatoesaudience", "Popcorn"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()

			body := ratingsBody(`[{"source":"` + source + `","value":85,"score":85}]`)
			result := lookupBody(t, "movie", body)
			if got, want := result.Ratings.RTAudience, float64(85); got != want {
				t.Fatalf("RTAudience = %v, want %v", got, want)
			}
			if got, want := result.RatingSources[provider.RatingSourceRTAudience], (provider.RatingSource{Score: 85}); got != want {
				t.Fatalf("RatingSources[rt_audience] = %+v, want %+v", got, want)
			}
		})
	}
}

// TestRatingSourcesPinnedToJawsFixture fixes the common 0-100 scale per source
// against the captured response. The fixture also rates Trakt, so the exact
// match proves that one is dropped.
func TestRatingSourcesPinnedToJawsFixture(t *testing.T) {
	t.Parallel()

	result := lookupBody(t, "movie", jawsFixture(t))

	want := map[string]provider.RatingSource{
		provider.RatingSourceIMDB:     {Score: 81, Votes: 673852},
		provider.RatingSourceRTCritic: {Score: 97, Votes: 102},
		provider.RatingSourceTMDB:     {Score: 76, Votes: 10114},
		// Letterboxd's 4.0 stars, which MDBList reports as value 8 of 10.
		provider.RatingSourceLetterboxd: {Score: 80, Votes: 876082},
		provider.RatingSourceMetacritic: {Score: 87, Votes: 21},
		// Roger Ebert's 4 of 4 stars; the fixture has no score, so the
		// pinned scale converts the value.
		provider.RatingSourceRogerEbert: {Score: 100},
		// The response's top-level aggregate.
		provider.RatingSourceMDBList: {Score: 86},
	}
	if !reflect.DeepEqual(result.RatingSources, want) {
		t.Fatalf("RatingSources = %+v, want %+v", result.RatingSources, want)
	}
}

func TestRatingSourcesConversionRules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		ratings  string
		want     map[string]provider.RatingSource
		wantFlat provider.Ratings
	}{
		{
			// Unpinned or shifted "value" scales (audience, letterboxd) count
			// only with a score.
			name:    "an unpinned scale is used only with a score",
			ratings: `[{"source":"audience","value":4.5,"score":null},{"source":"letterboxd","value":3.9,"score":null}]`,
			want:    nil,
		},
		{
			name: "a pinned scale converts a value without a score",
			ratings: `[{"source":"tomatoes","value":91,"score":null},{"source":"tmdb","value":72},{"source":"imdb","value":6.4},` +
				`{"source":"metacritic","value":66},{"source":"rogerebert","value":3.5}]`,
			want: map[string]provider.RatingSource{
				provider.RatingSourceRTCritic:   {Score: 91},
				provider.RatingSourceTMDB:       {Score: 72},
				provider.RatingSourceIMDB:       {Score: 64},
				provider.RatingSourceMetacritic: {Score: 66},
				provider.RatingSourceRogerEbert: {Score: 87.5},
			},
			wantFlat: provider.Ratings{IMDB: 6.4, TMDB: 7.2, RTCritic: 91},
		},
		{
			name: "a figure past the top of its scale is dropped rather than stored",
			ratings: `[{"source":"imdb","value":10.5},{"source":"tmdb","value":120},` +
				`{"source":"tomatoes","score":105},{"source":"audience","score":101}]`,
			want: nil,
		},
		{
			name:    "an out-of-range score drops the entry from both flat and per-source ratings",
			ratings: `[{"source":"imdb","value":8.1,"score":105}]`,
			want:    nil,
		},
		{
			name:    "unknown sources are skipped",
			ratings: `[{"source":"someday","value":50,"score":50}]`,
			want:    nil,
		},
		{
			// Trakt has blocked MDBList, so its figure is stale or missing,
			// and Silo keeps at most eight declared sources per capability.
			name:    "Trakt is skipped even with a score",
			ratings: `[{"source":"trakt","value":78,"score":78}]`,
			want:    nil,
		},
		{
			name: "every other aggregated source is kept",
			ratings: `[{"source":"metacritic","value":87,"score":87},` +
				`{"source":"metacriticuser","value":7.9,"score":79},` +
				`{"source":"letterboxd","value":8,"score":80},` +
				`{"source":"rogerebert","value":4,"score":100},` +
				`{"source":"mal","value":8.4,"score":84}]`,
			want: map[string]provider.RatingSource{
				provider.RatingSourceMetacritic:     {Score: 87},
				provider.RatingSourceMetacriticUser: {Score: 79},
				provider.RatingSourceLetterboxd:     {Score: 80},
				provider.RatingSourceRogerEbert:     {Score: 100},
				provider.RatingSourceMyAnimeList:    {Score: 84},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := lookupBody(t, "movie", ratingsBody(tt.ratings))
			if !reflect.DeepEqual(result.RatingSources, tt.want) {
				t.Fatalf("RatingSources = %+v, want %+v", result.RatingSources, tt.want)
			}
			if result.Ratings != tt.wantFlat {
				t.Fatalf("Ratings = %+v, want %+v", result.Ratings, tt.wantFlat)
			}
		})
	}
}

// TestGetMetadataMapsEveryRatingSource verifies rating-source normalization
// through the public Client.GetMetadata seam using a TMDB External ID.
func TestGetMetadataMapsEveryRatingSource(t *testing.T) {
	t.Parallel()
	fixture := jawsFixture(t)
	synctest.Test(t, func(t *testing.T) {
		transport := newStaticTransport(http.StatusOK, fixture)
		client := transport.client("test-key")

		result, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"tmdb": "578"},
			ContentType: "movie",
		})
		synctest.Wait()
		if err != nil {
			t.Fatalf("GetMetadata() returned error: %v", err)
		}
		wantFlat := provider.Ratings{IMDB: 8.1, TMDB: 7.6, RTCritic: 97}
		if result.Ratings != wantFlat {
			t.Fatalf("Ratings = %+v, want %+v", result.Ratings, wantFlat)
		}
		if got, want := result.RatingSources[provider.RatingSourceLetterboxd], (provider.RatingSource{Score: 80, Votes: 876082}); got != want {
			t.Fatalf("Letterboxd = %+v, want %+v", got, want)
		}
	})
}

func TestFillFieldsForAMovie(t *testing.T) {
	t.Parallel()

	result := lookupBody(t, "movie", jawsFixture(t))

	if got, want := result.Year, 1975; got != want {
		t.Fatalf("Year = %d, want %d", got, want)
	}
	if got, want := result.ReleaseDate, "1975-06-20"; got != want {
		t.Fatalf("ReleaseDate = %q, want %q", got, want)
	}
	if result.FirstAirDate != "" || result.ShowStatus != "" {
		t.Fatalf("FirstAirDate %q / ShowStatus %q set on a movie", result.FirstAirDate, result.ShowStatus)
	}
	if got, want := result.Runtime, 124; got != want {
		t.Fatalf("Runtime = %d, want %d", got, want)
	}
	if got, want := result.OriginalLanguage, "en"; got != want {
		t.Fatalf("OriginalLanguage = %q, want %q", got, want)
	}
}

func TestFillFieldsForAShow(t *testing.T) {
	t.Parallel()

	body := `{"type":"show","year":2008,"released":"2008-01-20","runtime":2700,"status":"Ended","language":"EN","country":"us, gb"}`
	result := lookupBody(t, "series", body)

	if got, want := result.FirstAirDate, "2008-01-20"; got != want {
		t.Fatalf("FirstAirDate = %q, want %q", got, want)
	}
	if result.ReleaseDate != "" {
		t.Fatalf("ReleaseDate = %q, want empty for a show", result.ReleaseDate)
	}
	if result.Runtime != 0 {
		t.Fatalf("Runtime = %d, want 0: a show's runtime is not per episode", result.Runtime)
	}
	if got, want := result.ShowStatus, "Ended"; got != want {
		t.Fatalf("ShowStatus = %q, want %q", got, want)
	}
	if got, want := result.OriginalLanguage, "en"; got != want {
		t.Fatalf("OriginalLanguage = %q, want %q", got, want)
	}
}

func TestFillFieldsRejectMalformedValues(t *testing.T) {
	t.Parallel()

	body := `{"type":"movie","year":0,"released":"June 1975","runtime":-5,"language":"  "}`
	result := lookupBody(t, "movie", body)

	if result.Year != 0 || result.ReleaseDate != "" || result.Runtime != 0 || result.OriginalLanguage != "" {
		t.Fatalf("malformed fields leaked through: %+v", result)
	}
}

// TestGenresDecodeEitherShape covers the {"id", "title"} objects the live API
// sends and plain strings.
func TestGenresDecodeEitherShape(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		body       string
		wantGenres []string
	}{
		{
			name:       "objects with a title",
			body:       `{"type":"movie","genres":[{"id":1,"title":"Thriller"},{"id":2,"title":"Horror"},{"id":3,"title":"thriller"}]}`,
			wantGenres: []string{"Thriller", "Horror"},
		},
		{
			name:       "plain strings",
			body:       `{"type":"movie","genres":["Thriller"," "]}`,
			wantGenres: []string{"Thriller"},
		},
		{
			name: "an unexpected shape is dropped without losing the body",
			body: `{"type":"movie","certification":"PG","genres":{"1":"Thriller"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := lookupBody(t, "movie", tt.body)
			if !reflect.DeepEqual(result.Genres, tt.wantGenres) {
				t.Fatalf("Genres = %v, want %v", result.Genres, tt.wantGenres)
			}
		})
	}
}
