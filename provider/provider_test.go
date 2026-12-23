package provider_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Silo-Server/silo-plugin-metadata-mdblist/provider"
)

// Documented timing contracts checked through Client.GetMetadata so accidental
// drift in the implementation's internal constants breaks tests.
const (
	documentedBatchWindow   = 250 * time.Millisecond
	documentedIdleWindow    = 25 * time.Millisecond // after 5 s without a lookup on the route
	documentedBatchLimitTTL = 24 * time.Hour
	documentedMaxCooldown   = 25 * time.Hour
)

// jawsFixturePath is a real captured MDBList response. Every rating-scale
// expectation in this file is pinned to it rather than to a hand-written
// sample, because a wrong scale silently corrupts every rating in a library.
const jawsFixturePath = "testdata/movie_jaws.json"

func jawsFixture(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(jawsFixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", jawsFixturePath, err)
	}
	return string(data)
}

// ratingsBody wraps a raw "ratings" array in an otherwise minimal response, so
// the table cases below go through the same JSON decode as a live answer and
// therefore exercise lenient media decoding and nullable rating fields.
func ratingsBody(ratings string) string {
	return `{"title":"Test","type":"movie","ratings":` + ratings + `}`
}

// lookupBody runs one Lookup through Client.GetMetadata against an in-memory
// mock transport, ensuring every enrichment and rating test exercises JSON
// decoding, type checks, and rating normalization across the public interface.
func lookupBody(t *testing.T, contentType, body string) *provider.Result {
	t.Helper()

	var result *provider.Result
	synctest.Test(t, func(t *testing.T) {
		transport := newStaticTransport(http.StatusOK, body)
		client := transport.client("test-key")

		var err error
		result, err = client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0073195"},
			ContentType: contentType,
		})
		synctest.Wait()
		if err != nil {
			t.Fatalf("GetMetadata() returned error: %v", err)
		}
	})
	return result
}

// recordedRequest is one HTTP request observed by the mock transport.
type recordedRequest struct {
	method    string
	path      string
	query     string
	apiKey    string
	accept    string
	userAgent string
	ids       []any
	appended  []string
	at        time.Time
}

// mockResponse is what a scripted transport handler returns.
type mockResponse struct {
	status  int
	headers http.Header
	body    string
	err     error
}

// mockTransport is an in-memory http.RoundTripper stand-in for MDBList.
type mockTransport struct {
	mu       sync.Mutex
	requests []recordedRequest
	handle   func(req recordedRequest) mockResponse
}

func newStaticTransport(status int, body string) *mockTransport {
	return newScriptedTransport(func(recordedRequest) mockResponse {
		return mockResponse{status: status, body: body}
	})
}

func newScriptedTransport(handle func(req recordedRequest) mockResponse) *mockTransport {
	return &mockTransport{handle: handle}
}

func (m *mockTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	recorded := recordedRequest{
		method:    r.Method,
		path:      r.URL.Path,
		query:     r.URL.RawQuery,
		apiKey:    r.URL.Query().Get("apikey"),
		accept:    r.Header.Get("Accept"),
		userAgent: r.Header.Get("User-Agent"),
		at:        time.Now(),
	}
	if r.Method == http.MethodPost && r.Body != nil {
		var body struct {
			IDs              []any    `json:"ids"`
			AppendToResponse []string `json:"append_to_response"`
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		recorded.ids = body.IDs
		recorded.appended = body.AppendToResponse
	}

	m.mu.Lock()
	m.requests = append(m.requests, recorded)
	m.mu.Unlock()

	resp := m.handle(recorded)
	if resp.err != nil {
		return nil, resp.err
	}
	status := resp.status
	if status == 0 {
		status = http.StatusOK
	}
	headers := resp.headers.Clone()
	if headers == nil {
		headers = make(http.Header)
	}
	if headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "application/json")
	}
	return &http.Response{
		StatusCode: status,
		Header:     headers,
		Body:       io.NopCloser(strings.NewReader(resp.body)),
		Request:    r,
	}, nil
}

func (m *mockTransport) seen() []recordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]recordedRequest(nil), m.requests...)
}

func (m *mockTransport) pathsAndKeys() (paths, keys []string) {
	seen := m.seen()
	paths = make([]string, len(seen))
	keys = make([]string, len(seen))
	for i, req := range seen {
		paths[i] = req.path
		keys[i] = req.apiKey
	}
	return paths, keys
}

func (m *mockTransport) client(apiKey string, opts ...provider.Option) *provider.Client {
	allOpts := append([]provider.Option{provider.WithTransport(m)}, opts...)
	client := provider.NewClient(allOpts...)
	client.SetAPIKey(apiKey)
	return client
}

// TestRatingsPinnedToJawsFixture is the most important test in the repo: it
// fixes the per-source scale conversion against a real response.
//
// Pinned from testdata/movie_jaws.json:
//
//	imdb      value 8.1  score 81  -> rating_imdb        8.1  (Silo scale 0-10)
//	tmdb      value 76   score 76  -> rating_tmdb        7.6  (Silo scale 0-10)
//	tomatoes  value 97   score 97  -> rating_rt_critic   97   (Silo scale 0-100)
//	audience  not present          -> rating_rt_audience unset
//
// IMDb publishes out of 10 so its "value" passes straight through, while
// TMDB's "value" is already a percentage and has to be divided by ten. The
// fixture also carries metacritic 87, trakt 78, letterboxd 8/80 and
// rogerebert 4, which Silo has no column for; asserting each of the four
// fields exactly is therefore also the check that none of those leaked into a
// column that is not theirs.
func TestRatingsPinnedToJawsFixture(t *testing.T) {
	t.Parallel()

	result := lookupBody(t, "movie", jawsFixture(t))

	if result == nil {
		t.Fatal("GetMetadata() = nil, want a result for a decoded MDBList response")
	}

	want := provider.Ratings{
		IMDB:       8.1,
		TMDB:       7.6,
		RTCritic:   97,
		RTAudience: 0,
	}
	if result.Ratings != want {
		t.Fatalf("Ratings = %+v, want %+v", result.Ratings, want)
	}
}

func TestRatingScaleConversionPerSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		ratings string
		want    provider.Ratings
	}{
		{
			name:    "imdb value is native 0-10 and passes through",
			ratings: `[{"source":"imdb","value":8.1,"score":81}]`,
			want:    provider.Ratings{IMDB: 8.1},
		},
		{
			name:    "imdb without a value falls back to score divided by ten",
			ratings: `[{"source":"imdb","value":null,"score":81}]`,
			want:    provider.Ratings{IMDB: 8.1},
		},
		{
			name:    "tmdb value is a percentage and is divided by ten",
			ratings: `[{"source":"tmdb","value":76,"score":76}]`,
			want:    provider.Ratings{TMDB: 7.6},
		},
		{
			name:    "tmdb without a value falls back to score divided by ten",
			ratings: `[{"source":"tmdb","value":null,"score":76}]`,
			want:    provider.Ratings{TMDB: 7.6},
		},
		{
			name:    "tomatoes is the rotten tomatoes critic score out of 100",
			ratings: `[{"source":"tomatoes","value":97,"score":97}]`,
			want:    provider.Ratings{RTCritic: 97},
		},
		{
			name:    "audience is the rotten tomatoes audience score out of 100",
			ratings: `[{"source":"audience","value":89,"score":89}]`,
			want:    provider.Ratings{RTAudience: 89},
		},
		{
			// The score-only path for the 0-100 columns, matching the cases
			// above that cover it for imdb and tmdb.
			name:    "rotten tomatoes scores fall back to score when value is null",
			ratings: `[{"source":"tomatoes","value":null,"score":97},{"source":"audience","value":null,"score":89}]`,
			want:    provider.Ratings{RTCritic: 97, RTAudience: 89},
		},
		{
			// No captured MDBList response contains an "audience" entry, so
			// the scale of its "value" is unobserved. Reading it would risk
			// writing a star figure into a percentage column, so an audience
			// entry with no score contributes nothing and the column is left
			// for another provider. Every other source here is pinned by the
			// fixture and may fall back to value.
			name:    "an audience entry with no score is skipped rather than guessed",
			ratings: `[{"source":"audience","value":4.5}]`,
			want:    provider.Ratings{},
		},
		{
			// rating_rt_critic and rating_rt_audience are integer columns, so a
			// fractional percentage is rounded rather than truncated.
			name:    "fractional rotten tomatoes scores round to the nearest whole percent",
			ratings: `[{"source":"tomatoes","value":96.5,"score":96.5},{"source":"audience","value":88.4,"score":88.4}]`,
			want:    provider.Ratings{RTCritic: 97, RTAudience: 88},
		},
		{
			name:    "source names are matched case and whitespace insensitively",
			ratings: `[{"source":" IMDb ","value":8.1,"score":81},{"source":"TMDB","value":76,"score":76}]`,
			want:    provider.Ratings{IMDB: 8.1, TMDB: 7.6},
		},
		{
			// Silo has no column for these, and the host drops any ratings key
			// it does not recognise, so they must not be mapped anywhere.
			name: "sources silo cannot store are ignored entirely",
			ratings: `[{"source":"metacritic","value":87,"score":87},` +
				`{"source":"metacriticuser","value":null,"score":null},` +
				`{"source":"trakt","value":78,"score":78},` +
				`{"source":"letterboxd","value":8,"score":80},` +
				`{"source":"rogerebert","value":4,"score":null},` +
				`{"source":"myanimelist","value":null,"score":null}]`,
			want: provider.Ratings{},
		},
		{
			name:    "all four columns fill from one response",
			ratings: `[{"source":"imdb","value":8.1,"score":81},{"source":"tmdb","value":76,"score":76},{"source":"tomatoes","value":97,"score":97},{"source":"audience","value":90,"score":90}]`,
			want:    provider.Ratings{IMDB: 8.1, TMDB: 7.6, RTCritic: 97, RTAudience: 90},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := lookupBody(t, "movie", ratingsBody(tt.ratings))
			if result.Ratings != tt.want {
				t.Fatalf("Ratings = %+v, want %+v", result.Ratings, tt.want)
			}
		})
	}
}

// TestUnratedEntriesAreSkippedNotZeroed covers the case that matters for
// fill-empty merging host side: an entry a source has not rated must leave the
// column untouched, never write a zero that looks like a real rating.
func TestUnratedEntriesAreSkippedNotZeroed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		ratings string
		want    provider.Ratings
	}{
		{
			name:    "null value and null score",
			ratings: `[{"source":"imdb","value":null,"score":null},{"source":"tmdb","value":null,"score":null},{"source":"tomatoes","value":null,"score":null},{"source":"audience","value":null,"score":null}]`,
			want:    provider.Ratings{},
		},
		{
			name:    "value and score fields absent altogether",
			ratings: `[{"source":"imdb"},{"source":"tmdb"},{"source":"tomatoes"},{"source":"audience"}]`,
			want:    provider.Ratings{},
		},
		{
			// Zero is the absent sentinel at every layer, host side included,
			// so a genuine 0% Tomatometer is indistinguishable from unrated.
			// This pins the current host limitation, not a desired semantic:
			// emitting a bare 0 would be dropped by the host's merge anyway.
			name:    "explicit zeros are treated as unrated",
			ratings: `[{"source":"imdb","value":0,"score":0},{"source":"tomatoes","value":0,"score":0}]`,
			want:    provider.Ratings{},
		},
		{
			name:    "an empty ratings array yields no ratings",
			ratings: `[]`,
			want:    provider.Ratings{},
		},
		{
			// A duplicate, unrated entry for a source must not clobber the
			// rating an earlier entry already supplied.
			name:    "a later unrated entry does not overwrite an earlier rating",
			ratings: `[{"source":"imdb","value":8.1,"score":81},{"source":"imdb","value":null,"score":null}]`,
			want:    provider.Ratings{IMDB: 8.1},
		},
		{
			name:    "an entry with no source is ignored",
			ratings: `[{"source":"","value":8.1,"score":81}]`,
			want:    provider.Ratings{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := lookupBody(t, "movie", ratingsBody(tt.ratings))
			if result.Ratings != tt.want {
				t.Fatalf("Ratings = %+v, want %+v", result.Ratings, tt.want)
			}
		})
	}
}

func TestCertificationAndAdvisoryAge(t *testing.T) {
	t.Parallel()

	fixture := lookupBody(t, "movie", jawsFixture(t))
	if got, want := fixture.ContentRating, "PG"; got != want {
		t.Fatalf("fixture ContentRating = %q, want %q", got, want)
	}
	if got, want := fixture.AdvisoryAge, 13; got != want {
		t.Fatalf("fixture AdvisoryAge = %d, want %d", got, want)
	}
	if got, want := fixture.AdvisorySource, provider.AdvisorySourceCommonSense; got != want {
		t.Fatalf("fixture AdvisorySource = %q, want %q", got, want)
	}

	tests := []struct {
		name              string
		body              string
		wantContentRating string
		wantAge           int
		wantSource        string
	}{
		{
			name:              "commonsense false attributes the age to mdblist",
			body:              `{"certification":"PG-13","commonsense":false,"age_rating":13}`,
			wantContentRating: "PG-13",
			wantAge:           13,
			wantSource:        provider.AdvisorySourceMDBList,
		},
		{
			name:              "certification is trimmed",
			body:              `{"certification":"  R  ","commonsense":true,"age_rating":17}`,
			wantContentRating: "R",
			wantAge:           17,
			wantSource:        provider.AdvisorySourceCommonSense,
		},
		{
			name:              "a null age rating leaves no advisory at all",
			body:              `{"certification":"TV-MA","commonsense":true,"age_rating":null}`,
			wantContentRating: "TV-MA",
			wantAge:           0,
			wantSource:        "",
		},
		{
			name:              "a zero age rating leaves no advisory at all",
			body:              `{"certification":"G","commonsense":true,"age_rating":0}`,
			wantContentRating: "G",
			wantAge:           0,
			wantSource:        "",
		},
		{
			name:              "a missing certification stays empty for another provider to fill",
			body:              `{"age_rating":13,"commonsense":true}`,
			wantContentRating: "",
			wantAge:           13,
			wantSource:        provider.AdvisorySourceCommonSense,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := lookupBody(t, "movie", tt.body)
			if got := result.ContentRating; got != tt.wantContentRating {
				t.Fatalf("ContentRating = %q, want %q", got, tt.wantContentRating)
			}
			if got := result.AdvisoryAge; got != tt.wantAge {
				t.Fatalf("AdvisoryAge = %d, want %d", got, tt.wantAge)
			}
			if got := result.AdvisorySource; got != tt.wantSource {
				t.Fatalf("AdvisorySource = %q, want %q", got, tt.wantSource)
			}
		})
	}
}

// TestResponseTypeMismatchYieldsNothing guards the one way a stale external ID
// can poison a catalog: the movie route answering with a show record (or the
// reverse). Nothing in that body — certification, ratings, advisory age —
// belongs to the item the host asked about.
func TestResponseTypeMismatchYieldsNothing(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		contentType string
		body        string
		wantNil     bool
	}{
		{
			name:        "a show body on the movie route",
			contentType: "movie",
			body:        `{"type":"show","certification":"TV-MA","ratings":[{"source":"tomatoes","value":96,"score":96}]}`,
			wantNil:     true,
		},
		{
			name:        "a movie body on the show route",
			contentType: "series",
			body:        `{"type":"movie","certification":"PG","ratings":[{"source":"imdb","value":8.1,"score":81}]}`,
			wantNil:     true,
		},
		{
			name:        "matching types are mapped",
			contentType: "series",
			body:        `{"type":"show","certification":"TV-MA"}`,
		},
		{
			name:        "type case and whitespace are normalised",
			contentType: "movie",
			body:        `{"type":"  Movie ","certification":"PG"}`,
		},
		{
			// MDBList omits "type" on some records; that is not evidence of a
			// mismatch, so the body is still mapped.
			name:        "an absent type is not a mismatch",
			contentType: "movie",
			body:        `{"certification":"PG"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := lookupBody(t, tt.contentType, tt.body)
			if tt.wantNil {
				if result != nil {
					t.Fatalf("GetMetadata() = %+v, want nil", result)
				}
				return
			}
			if result == nil {
				t.Fatal("GetMetadata() = nil, want a result")
			}
		})
	}
}

// TestGetMetadataWithoutUsableIDMakesNoRequest pins the enrichment-only
// contract at the provider level: with nothing another provider resolved,
// there is no lookup to make and no error to report.
func TestGetMetadataWithoutUsableIDMakesNoRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		contentType string
		externalIDs map[string]string
	}{
		{name: "no external ids at all", externalIDs: nil},
		{name: "empty external ids", externalIDs: map[string]string{}},
		{name: "movie with only tvdb and unsupported ids", contentType: "movie", externalIDs: map[string]string{"tvdb": "81189", "plex": "abc"}},
		{name: "movie with only a valid tvdb id", contentType: "movie", externalIDs: map[string]string{"tvdb": "81189"}},
		{name: "movie with malformed tmdb and imdb does not fall back to tvdb", contentType: "movie", externalIDs: map[string]string{"tmdb": "bad", "imdb": "bad", "tvdb": "81189"}},
		{name: "imdb id missing its tt prefix", externalIDs: map[string]string{"imdb": "0073195"}},
		{name: "imdb id that is only the prefix", externalIDs: map[string]string{"imdb": "tt"}},
		{name: "imdb id with non-digits after the prefix", externalIDs: map[string]string{"imdb": "ttabc"}},
		{name: "empty imdb id", externalIDs: map[string]string{"imdb": ""}},
		{name: "non-numeric tmdb id", externalIDs: map[string]string{"tmdb": "not-a-number"}},
		{name: "empty tmdb id", externalIDs: map[string]string{"tmdb": ""}},
		{name: "series with only unsupported ids", contentType: "series", externalIDs: map[string]string{"plex": "abc"}},
		{name: "series with non-numeric tvdb id", contentType: "series", externalIDs: map[string]string{"tvdb": "not-a-number"}},
		{name: "series with empty tvdb id", contentType: "series", externalIDs: map[string]string{"tvdb": ""}},
		{name: "series with whitespace tvdb id", contentType: "series", externalIDs: map[string]string{"tvdb": "   "}},
		{name: "series with zero tvdb id", contentType: "series", externalIDs: map[string]string{"tvdb": "0"}},
		{name: "series with negative tvdb id", contentType: "series", externalIDs: map[string]string{"tvdb": "-81189"}},
		{name: "series with plus-signed tvdb id", contentType: "series", externalIDs: map[string]string{"tvdb": "+81189"}},
		{name: "series with prefixed tvdb id", contentType: "series", externalIDs: map[string]string{"tvdb": "tvdb81189"}},
		{name: "series with overflowing tvdb id", contentType: "series", externalIDs: map[string]string{"tvdb": "18446744073709551616"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			contentType := tt.contentType
			if contentType == "" {
				contentType = "movie"
			}
			transport := newStaticTransport(http.StatusOK, jawsFixture(t))
			client := transport.client("test-key")

			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: tt.externalIDs,
				ContentType: contentType,
			})
			if err != nil {
				t.Fatalf("GetMetadata() returned error: %v", err)
			}
			if result != nil {
				t.Fatalf("GetMetadata() = %+v, want no result for %+v", result, tt.externalIDs)
			}
			if paths, _ := transport.pathsAndKeys(); len(paths) != 0 {
				t.Fatalf("made %d MDBList request(s) %v, want none", len(paths), paths)
			}
		})
	}
}

func TestGetMetadataUnsupportedItemType(t *testing.T) {
	t.Parallel()

	// The manifest's default_priority deliberately omits season and episode so
	// the host never asks, but an unexpected type still has to be answered
	// empty rather than with an error.
	for _, itemType := range []string{"season", "episode", "audiobook", "ebook", "podcast", ""} {
		t.Run("item type "+itemType, func(t *testing.T) {
			t.Parallel()

			transport := newStaticTransport(http.StatusOK, jawsFixture(t))
			client := transport.client("test-key")

			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195", "tvdb": "81189"},
				ContentType: itemType,
			})
			if err != nil {
				t.Fatalf("GetMetadata() returned error: %v", err)
			}
			if result != nil {
				t.Fatalf("GetMetadata() = %+v, want no result", result)
			}
			if paths, _ := transport.pathsAndKeys(); len(paths) != 0 {
				t.Fatalf("made %d MDBList request(s) %v, want none", len(paths), paths)
			}
		})
	}
}

func TestGetMetadataRouteSelection(t *testing.T) {
	t.Parallel()

	fixture := jawsFixture(t)
	tests := []struct {
		name        string
		externalIDs map[string]string
		itemType    string
		wantPath    string
	}{
		{
			name:        "movie by imdb id",
			externalIDs: map[string]string{"imdb": "tt0073195"},
			itemType:    "movie",
			wantPath:    "/imdb/movie/tt0073195",
		},
		{
			// TMDB IDs are integers, the form MDBList's batch endpoint
			// documents, so they win whenever both are present.
			name:        "tmdb is preferred when both ids are present",
			externalIDs: map[string]string{"imdb": "tt0073195", "tmdb": "578"},
			itemType:    "movie",
			wantPath:    "/tmdb/movie/578",
		},
		{
			name:        "tmdb ids are sent in canonical decimal form",
			externalIDs: map[string]string{"tmdb": " 0578 "},
			itemType:    "movie",
			wantPath:    "/tmdb/movie/578",
		},
		{
			name:        "a malformed tmdb id falls back to imdb",
			externalIDs: map[string]string{"imdb": "tt0073195", "tmdb": "not-a-number"},
			itemType:    "movie",
			wantPath:    "/imdb/movie/tt0073195",
		},
		{
			name:        "movie by tmdb id when imdb is missing",
			externalIDs: map[string]string{"tmdb": "578"},
			itemType:    "movie",
			wantPath:    "/tmdb/movie/578",
		},
		{
			name:        "silo series maps to the mdblist show path",
			externalIDs: map[string]string{"tmdb": "1396"},
			itemType:    "series",
			wantPath:    "/tmdb/show/1396",
		},
		{
			name:        "show is accepted as a series alias",
			externalIDs: map[string]string{"imdb": "tt0903747"},
			itemType:    "show",
			wantPath:    "/imdb/show/tt0903747",
		},
		{
			name:        "tv is accepted as a series alias",
			externalIDs: map[string]string{"imdb": "tt0903747"},
			itemType:    "tv",
			wantPath:    "/imdb/show/tt0903747",
		},
		{
			name:        "item type case and whitespace are normalised",
			externalIDs: map[string]string{"imdb": "tt0073195"},
			itemType:    "  Movie ",
			wantPath:    "/imdb/movie/tt0073195",
		},
		{
			name:        "imdb ids are lowercased and trimmed",
			externalIDs: map[string]string{"imdb": " TT0073195 "},
			itemType:    "movie",
			wantPath:    "/imdb/movie/tt0073195",
		},
		{
			name:        "external id keys are matched case and whitespace insensitively",
			externalIDs: map[string]string{" IMDB ": "tt0073195"},
			itemType:    "movie",
			wantPath:    "/imdb/movie/tt0073195",
		},
		{
			name:        "mixed-case tmdb key still beats imdb",
			externalIDs: map[string]string{"imdb": "tt0073195", " TMDB ": "578"},
			itemType:    "movie",
			wantPath:    "/tmdb/movie/578",
		},
		{
			name:        "exact lowercase key wins over mixed-case duplicate",
			externalIDs: map[string]string{"tmdb": "578", "TMDB": "999"},
			itemType:    "movie",
			wantPath:    "/tmdb/movie/578",
		},
		{
			name:        "series falls back to tvdb when tmdb and imdb are missing",
			externalIDs: map[string]string{"tvdb": "81189"},
			itemType:    "series",
			wantPath:    "/tvdb/show/81189",
		},
		{
			name:        "show alias falls back to tvdb",
			externalIDs: map[string]string{"tvdb": "81189"},
			itemType:    "show",
			wantPath:    "/tvdb/show/81189",
		},
		{
			name:        "tv alias falls back to tvdb",
			externalIDs: map[string]string{"tvdb": "81189"},
			itemType:    "tv",
			wantPath:    "/tvdb/show/81189",
		},
		{
			name:        "series prefers tmdb over imdb and tvdb",
			externalIDs: map[string]string{"imdb": "tt0903747", "tmdb": "1396", "tvdb": "81189"},
			itemType:    "series",
			wantPath:    "/tmdb/show/1396",
		},
		{
			name:        "series prefers imdb over tvdb when tmdb is missing",
			externalIDs: map[string]string{"imdb": "tt0903747", "tvdb": "81189"},
			itemType:    "series",
			wantPath:    "/imdb/show/tt0903747",
		},
		{
			name:        "series with malformed tmdb falls back to imdb over tvdb",
			externalIDs: map[string]string{"tmdb": "not-a-number", "imdb": "tt0903747", "tvdb": "81189"},
			itemType:    "series",
			wantPath:    "/imdb/show/tt0903747",
		},
		{
			name:        "series with malformed tmdb and imdb falls back to tvdb",
			externalIDs: map[string]string{"tmdb": "not-a-number", "imdb": "0903747", "tvdb": "81189"},
			itemType:    "series",
			wantPath:    "/tvdb/show/81189",
		},
		{
			name:        "tvdb ids are sent in canonical decimal form",
			externalIDs: map[string]string{"tvdb": " 081189 "},
			itemType:    "series",
			wantPath:    "/tvdb/show/81189",
		},
		{
			name:        "mixed-case tvdb key is matched for series",
			externalIDs: map[string]string{" TVDB ": "81189"},
			itemType:    "series",
			wantPath:    "/tvdb/show/81189",
		},
		{
			name:        "exact lowercase tvdb key wins over mixed-case duplicate",
			externalIDs: map[string]string{"tvdb": "81189", "TVDB": "99999"},
			itemType:    "series",
			wantPath:    "/tvdb/show/81189",
		},
		{
			name:        "valid mixed-case tvdb key rescues malformed exact key",
			externalIDs: map[string]string{"tvdb": "bad", "TVDB": "81189"},
			itemType:    "series",
			wantPath:    "/tvdb/show/81189",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				body := fixture
				if strings.Contains(tt.wantPath, "/show/") {
					body = `{"type":"show","certification":"TV-MA"}`
				}
				transport := newStaticTransport(http.StatusOK, body)
				client := transport.client("test-key")

				result, err := client.GetMetadata(context.Background(), provider.Request{
					ExternalIDs: tt.externalIDs,
					ContentType: tt.itemType,
				})
				synctest.Wait()
				if err != nil {
					t.Fatalf("GetMetadata() returned error: %v", err)
				}
				if result == nil {
					t.Fatal("GetMetadata() = nil, want metadata")
				}

				paths, keys := transport.pathsAndKeys()
				if want := []string{tt.wantPath}; !reflect.DeepEqual(paths, want) {
					t.Fatalf("request paths = %v, want %v", paths, want)
				}
				if want := []string{"test-key"}; !reflect.DeepEqual(keys, want) {
					t.Fatalf("apikey query values = %v, want %v", keys, want)
				}
			})
		})
	}
}

// TestGetMetadataWithoutAPIKeyMakesNoRequest pins that an unconfigured client
// parks instead of calling MDBList, and that the key is trimmed so an admin
// form value of only spaces counts as unconfigured.
func TestGetMetadataWithoutAPIKeyMakesNoRequest(t *testing.T) {
	t.Parallel()

	fixture := jawsFixture(t)
	for _, apiKey := range []string{"", "   ", "\t\n"} {
		t.Run("api key "+strconv.Quote(apiKey), func(t *testing.T) {
			t.Parallel()

			transport := newStaticTransport(http.StatusOK, fixture)
			client := transport.client(apiKey)

			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			if !errors.Is(err, provider.ErrNotConfigured) {
				t.Fatalf("GetMetadata() error = %v, want ErrNotConfigured", err)
			}
			if result != nil {
				t.Fatalf("GetMetadata() = %+v, want no result", result)
			}
			if paths, _ := transport.pathsAndKeys(); len(paths) != 0 {
				t.Fatalf("made %d request(s) %v, want none", len(paths), paths)
			}
		})
	}
}

// TestGetMetadataReportsWhyMDBListCannotAnswer: a title MDBList does not know
// is no result; anything else is an error saying why, so the host can tell the
// two apart.
func TestGetMetadataReportsWhyMDBListCannotAnswer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		apiKey       string
		status       int
		body         string
		transportErr error
		wantErr      error
		wantRequests int
	}{
		{name: "no api key configured", apiKey: "", status: http.StatusOK, body: `{"title":"Jaws"}`, wantErr: provider.ErrNotConfigured, wantRequests: 0},
		{name: "unauthorized", apiKey: "bad", status: http.StatusUnauthorized, body: `{"error":"Invalid API key"}`, wantErr: provider.ErrKeyRejected, wantRequests: 1},
		{name: "forbidden", apiKey: "bad", status: http.StatusForbidden, body: ``, wantErr: provider.ErrKeyRejected, wantRequests: 1},
		{name: "not found", apiKey: "k", status: http.StatusNotFound, body: `{"error":"not found"}`, wantRequests: 1},
		{name: "refused title 422", apiKey: "k", status: http.StatusUnprocessableEntity, body: `{"error":"bad id"}`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "rate limited", apiKey: "k", status: http.StatusTooManyRequests, body: `{"error":"limit"}`, wantErr: provider.ErrQuotaExhausted, wantRequests: 1},
		{name: "server error 500", apiKey: "k", status: http.StatusInternalServerError, body: ``, wantErr: provider.ErrUnavailable, wantRequests: 1},
		{name: "server error 503", apiKey: "k", status: http.StatusServiceUnavailable, body: ``, wantErr: provider.ErrUnavailable, wantRequests: 1},
		{name: "unreachable host", apiKey: "k", transportErr: errors.New("dial tcp: connection refused"), wantErr: provider.ErrUnavailable, wantRequests: 1},
		{name: "quota exhausted behind a 200", apiKey: "k", status: http.StatusOK, body: `{"error":"API request limit reached","response":false}`, wantErr: provider.ErrQuotaExhausted, wantRequests: 1},
		{name: "title error behind a 200", apiKey: "k", status: http.StatusOK, body: `{"error":"Something went wrong"}`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "explicit response false", apiKey: "k", status: http.StatusOK, body: `{"response":false}`, wantRequests: 1},
		{name: "truncated json", apiKey: "k", status: http.StatusOK, body: `{"ratings":[`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "an html error page instead of json", apiKey: "k", status: http.StatusOK, body: `<html><body>nope</body></html>`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "a non-object json body", apiKey: "k", status: http.StatusOK, body: `[]`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "mistyped error control field", apiKey: "k", status: http.StatusOK, body: `{"error":{"message":"limit"}}`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "mistyped response control field", apiKey: "k", status: http.StatusOK, body: `{"response":"False"}`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "mistyped type control field", apiKey: "k", status: http.StatusOK, body: `{"type":123,"ratings":[{"source":"imdb","value":8.1}]}`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "mistyped data field before mistyped error control field", apiKey: "k", status: http.StatusOK, body: `{"year":"1975","error":{"message":"limit"}}`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "mistyped data field before mistyped response control field", apiKey: "k", status: http.StatusOK, body: `{"year":"1975","response":"False"}`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
		{name: "mistyped data field before mistyped type control field", apiKey: "k", status: http.StatusOK, body: `{"year":"1975","type":123,"ratings":[{"source":"imdb","value":8.1}]}`, wantErr: provider.ErrUnusableAnswer, wantRequests: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				transport := newScriptedTransport(func(recordedRequest) mockResponse {
					return mockResponse{status: tt.status, body: tt.body, err: tt.transportErr}
				})
				client := transport.client(tt.apiKey)

				result, err := client.GetMetadata(context.Background(), provider.Request{
					ExternalIDs: map[string]string{"imdb": "tt0073195"},
					ContentType: "movie",
				})
				synctest.Wait()
				if tt.wantErr == nil && err != nil {
					t.Fatalf("GetMetadata() returned error: %v", err)
				}
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("GetMetadata() error = %v, want %v", err, tt.wantErr)
				}
				if result != nil {
					t.Fatalf("GetMetadata() = %+v, want no result", result)
				}
				if paths, _ := transport.pathsAndKeys(); len(paths) != tt.wantRequests {
					t.Fatalf("made %d MDBList request(s) %v, want %d", len(paths), paths, tt.wantRequests)
				}
			})
		})
	}
}

// TestGetMetadataKeepsATitleWithAMistypedField: one field of an unexpected
// type must not cost the title its ratings.
func TestGetMetadataKeepsATitleWithAMistypedField(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newStaticTransport(http.StatusOK, `{"type":"movie","year":"1975","ratings":[{"source":"imdb","value":8.1}]}`)
		client := transport.client("test-key")

		result, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0073195"},
			ContentType: "movie",
		})
		synctest.Wait()
		if err != nil {
			t.Fatalf("GetMetadata() returned error: %v", err)
		}
		if result == nil || result.Ratings.IMDB != 8.1 {
			t.Fatalf("result = %+v, want IMDb 8.1", result)
		}
		if result.Year != 0 {
			t.Fatalf("Year = %d, want 0 for the mistyped field", result.Year)
		}
	})
}

// TestGetMetadataPropagatesContextError: a canceled or expired context is the
// host's own signal and reaches it unchanged.
func TestGetMetadataPropagatesContextError(t *testing.T) {
	t.Parallel()

	transport := newStaticTransport(http.StatusOK, jawsFixture(t))
	client := transport.client("test-key")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := client.GetMetadata(ctx, provider.Request{
		ExternalIDs: map[string]string{"imdb": "tt0073195"},
		ContentType: "movie",
	})
	if err == nil {
		t.Fatalf("GetMetadata() with a cancelled context returned %+v and no error, want an error", result)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("GetMetadata() error = %v, want context.Canceled", err)
	}
	if paths, _ := transport.pathsAndKeys(); len(paths) != 0 {
		t.Fatalf("made %d request(s) %v, want none", len(paths), paths)
	}
}
