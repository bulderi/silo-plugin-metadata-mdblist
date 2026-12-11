package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Silo-Server/silo-plugin-metadata-mdblist/provider"
)

// fixturePath is the same real captured MDBList response the provider tests
// pin the rating scales to.
const fixturePath = "provider/testdata/movie_jaws.json"

func fixtureBody(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", fixturePath, err)
	}
	return string(data)
}

func mustStruct(t *testing.T, value map[string]any) *structpb.Struct {
	t.Helper()

	result, err := structpb.NewStruct(value)
	if err != nil {
		t.Fatalf("structpb.NewStruct() returned error: %v", err)
	}
	return result
}

// newServers wires the metadata server main() serves, backed by an in-memory
// mock transport. Settings reach it through configure, the callback main()
// hands the SDK's Runtime server, so the tests call it the way
// Runtime.Configure does.
func newServers(status int, body string) (*metadataServer, *fakeAPI) {
	api := &fakeAPI{status: status, body: body}
	client := provider.NewClient(provider.WithTransport(api))
	return &metadataServer{client: client}, api
}

type fakeAPI struct {
	mu     sync.Mutex
	paths  []string
	keys   []string
	status int
	body   string
}

func (a *fakeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	a.mu.Lock()
	a.paths = append(a.paths, r.URL.Path)
	a.keys = append(a.keys, r.URL.Query().Get("apikey"))
	status, body := a.status, a.body
	a.mu.Unlock()

	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}

func (a *fakeAPI) requests() (paths, keys []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.paths...), append([]string(nil), a.keys...)
}

// TestGetMetadataEndToEnd drives the metadata server the way the host does —
// Configure with the admin form's saved account, then GetMetadata with the IDs
// the primary provider resolved — and pins the resulting MetadataItem.
func TestGetMetadataEndToEnd(t *testing.T) {
	t.Parallel()
	fixture := fixtureBody(t)
	synctest.Test(t, func(t *testing.T) {
		ms, api := newServers(http.StatusOK, fixture)

		if err := ms.configure(context.Background(), []*pluginv1.ConfigEntry{{
			Key:   "account",
			Value: mustStruct(t, map[string]any{"api_key": "secret-key"}),
		}}); err != nil {
			t.Fatalf("configure() returned error: %v", err)
		}

		response, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
			ItemType:    "movie",
			ProviderIds: mustStruct(t, map[string]any{"imdb": "tt0073195", "tmdb": "578"}),
		})
		synctest.Wait()
		if err != nil {
			t.Fatalf("GetMetadata() returned error: %v", err)
		}

		item := response.GetItem()
		if item == nil {
			t.Fatal("GetMetadata() returned no item, want the enriched fixture")
		}

		paths, keys := api.requests()
		if want := []string{"/tmdb/movie/578"}; !reflect.DeepEqual(paths, want) {
			t.Fatalf("request paths = %v, want %v", paths, want)
		}
		if want := []string{"secret-key"}; !reflect.DeepEqual(keys, want) {
			t.Fatalf("apikey query values = %v, want %v (Configure must reach the client)", keys, want)
		}

		if got, want := item.GetItemType(), "movie"; got != want {
			t.Fatalf("ItemType = %q, want %q", got, want)
		}
		if got, want := item.GetContentRating(), "PG"; got != want {
			t.Fatalf("ContentRating = %q, want %q", got, want)
		}

		// The host stores these four keys in typed columns (imdb and tmdb out of
		// 10, rt_critic and rt_audience out of 100). The fixture has no Rotten
		// Tomatoes audience score, so that key must be absent rather than zero.
		// "sources" carries the same ratings on a 0-100 scale, plus MDBList's own
		// score and every other rating the fixture has except Trakt's, for hosts
		// that store them. Trakt's must not appear.
		wantRatings := map[string]any{
			"imdb":      8.1,
			"tmdb":      7.6,
			"rt_critic": float64(97),
			"sources": map[string]any{
				"imdb":       map[string]any{"score": float64(81), "votes": float64(673852)},
				"tmdb":       map[string]any{"score": float64(76), "votes": float64(10114)},
				"rt_critic":  map[string]any{"score": float64(97), "votes": float64(102)},
				"letterboxd": map[string]any{"score": float64(80), "votes": float64(876082)},
				"metacritic": map[string]any{"score": float64(87), "votes": float64(21)},
				"rogerebert": map[string]any{"score": float64(100)},
				"mdblist":    map[string]any{"score": float64(86)},
			},
		}
		if got := item.GetRatings().AsMap(); !reflect.DeepEqual(got, wantRatings) {
			t.Fatalf("Ratings = %v, want %v", got, wantRatings)
		}

		// Fill-empty fields: the host keeps TMDB's value wherever it has one, so
		// these only land in blanks.
		if got, want := item.GetYear(), int32(1975); got != want {
			t.Fatalf("Year = %d, want %d", got, want)
		}
		if got, want := item.GetReleaseDate(), "1975-06-20"; got != want {
			t.Fatalf("ReleaseDate = %q, want %q", got, want)
		}
		if got := item.GetFirstAirDate(); got != "" {
			t.Fatalf("FirstAirDate = %q, want empty for a movie", got)
		}
		if got, want := item.GetRuntime(), int32(124); got != want {
			t.Fatalf("Runtime = %d, want %d", got, want)
		}
		if got, want := item.GetOriginalLanguage(), "en"; got != want {
			t.Fatalf("OriginalLanguage = %q, want %q", got, want)
		}
		// The fixture carries "country": "us", but the host unions countries
		// across providers, so MDBList's would be added to TMDB's.
		if got := item.GetCountries(); len(got) != 0 {
			t.Fatalf("Countries = %v, want none", got)
		}
		// Keywords would pile up on TMDB's the same way.
		if _, ok := item.GetMetadata().AsMap()["keywords"]; ok {
			t.Fatalf("metadata carries keywords: %v", item.GetMetadata().AsMap())
		}
		// "released" is a movie's status; the host's status field is a show's.
		if got := item.GetStatus(); got != "" {
			t.Fatalf("Status = %q, want empty for a movie", got)
		}

		// Forward-compatible seam: the advisory age rides in the free-form
		// metadata Struct until the typed proto fields land.
		wantMetadata := map[string]any{
			"advisory_age":    float64(13),
			"advisory_source": "commonsense",
		}
		if got := item.GetMetadata().AsMap(); !reflect.DeepEqual(got, wantMetadata) {
			t.Fatalf("Metadata = %v, want %v", got, wantMetadata)
		}

		// Enrichment only: the plugin contributes no identity or descriptive
		// fields even though the response carries them, so it can never win a
		// title or overview from the primary provider. Identity matters most: the
		// host merges a returned ID into the item's durable identity set and hands
		// it to every later provider, so MDBList's ids object stays unread.
		if got := item.GetProviderIds(); got != nil {
			t.Fatalf("ProviderIds = %v, want none from an enrichment-only provider", got.AsMap())
		}
		if got := item.GetProviderId(); got != "" {
			t.Fatalf("ProviderId = %q, want empty from an enrichment-only provider", got)
		}
		if got := item.GetTitle(); got != "" {
			t.Fatalf("Title = %q, want empty for an enrichment-only provider", got)
		}
		if got := item.GetOverview(); got != "" {
			t.Fatalf("Overview = %q, want empty for an enrichment-only provider", got)
		}
		if got := item.GetTagline(); got != "" {
			t.Fatalf("Tagline = %q, want empty for an enrichment-only provider", got)
		}
		if got := item.GetPosterPath(); got != "" {
			t.Fatalf("PosterPath = %q, want empty for an enrichment-only provider", got)
		}
		if got := item.GetVideos(); len(got) != 0 {
			t.Fatalf("Videos = %v, want none: the host accumulates videos, so MDBList's trailer would duplicate TMDB's", got)
		}
	})
}

func TestGetMetadataForSeriesEndToEnd(t *testing.T) {
	t.Parallel()

	body := `{"title":"Breaking Bad","type":"show","certification":"TV-MA","commonsense":false,` +
		`"age_rating":16,"ids":{"imdb":"tt0903747","tmdb":1396,"tvdb":81189},` +
		`"year":2008,"released":"2008-01-20","runtime":2700,"status":"Ended","language":"en","country":"us",` +
		`"ratings":[{"source":"imdb","value":9.5,"score":95},{"source":"tmdb","value":89,"score":89},` +
		`{"source":"tomatoes","value":96,"score":96},{"source":"popcorn","value":97,"score":97}]}`

	tests := []struct {
		name        string
		providerIDs map[string]any
		wantPath    string
	}{
		{
			name:        "by tmdb id",
			providerIDs: map[string]any{"tmdb": "1396"},
			wantPath:    "/tmdb/show/1396",
		},
		{
			name:        "by tvdb fallback id",
			providerIDs: map[string]any{"tvdb": "81189"},
			wantPath:    "/tvdb/show/81189",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ms, api := newServers(http.StatusOK, body)
				ms.client.SetAPIKey("k")

				response, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
					ItemType:    "series",
					ProviderIds: mustStruct(t, tt.providerIDs),
				})
				synctest.Wait()
				if err != nil {
					t.Fatalf("GetMetadata() returned error: %v", err)
				}

				item := response.GetItem()
				if item == nil {
					t.Fatal("GetMetadata() returned no item")
				}

				paths, _ := api.requests()
				if want := []string{tt.wantPath}; !reflect.DeepEqual(paths, want) {
					t.Fatalf("request paths = %v, want %v", paths, want)
				}
				if got, want := item.GetItemType(), "series"; got != want {
					t.Fatalf("ItemType = %q, want %q", got, want)
				}
				if got, want := item.GetContentRating(), "TV-MA"; got != want {
					t.Fatalf("ContentRating = %q, want %q", got, want)
				}

				wantRatings := map[string]any{
					"imdb":        9.5,
					"tmdb":        8.9,
					"rt_critic":   float64(96),
					"rt_audience": float64(97),
					"sources": map[string]any{
						"imdb":        map[string]any{"score": float64(95)},
						"tmdb":        map[string]any{"score": float64(89)},
						"rt_critic":   map[string]any{"score": float64(96)},
						"rt_audience": map[string]any{"score": float64(97)},
					},
				}
				if got := item.GetRatings().AsMap(); !reflect.DeepEqual(got, wantRatings) {
					t.Fatalf("Ratings = %v, want %v", got, wantRatings)
				}

				// A show's first air date goes to first_air_date and its status
				// through; its runtime is a whole-series figure, not per
				// episode, so it stays out.
				if got, want := item.GetFirstAirDate(), "2008-01-20"; got != want {
					t.Fatalf("FirstAirDate = %q, want %q", got, want)
				}
				if got := item.GetReleaseDate(); got != "" {
					t.Fatalf("ReleaseDate = %q, want empty for a show", got)
				}
				if got := item.GetRuntime(); got != 0 {
					t.Fatalf("Runtime = %d, want 0 for a show", got)
				}
				if got, want := item.GetStatus(), "Ended"; got != want {
					t.Fatalf("Status = %q, want %q", got, want)
				}

				wantMetadata := map[string]any{"advisory_age": float64(16), "advisory_source": "mdblist"}
				if got := item.GetMetadata().AsMap(); !reflect.DeepEqual(got, wantMetadata) {
					t.Fatalf("Metadata = %v, want %v", got, wantMetadata)
				}

				// The response carries imdb, tmdb, and tvdb IDs the request did
				// not carry. Inventing them would give the host an unverified
				// identity to persist and hand to lower-priority providers.
				if got := item.GetProviderIds(); got != nil {
					t.Fatalf("ProviderIds = %v, want none from an enrichment-only provider", got.AsMap())
				}
				if got := item.GetProviderId(); got != "" {
					t.Fatalf("ProviderId = %q, want empty from an enrichment-only provider", got)
				}
			})
		})
	}
}

// TestGetMetadataWithoutExternalIDReturnsEmpty is the enrichment-only contract
// at the RPC boundary: the plugin never identifies anything, so without an ID
// the primary provider resolved it answers empty and successfully.
func TestGetMetadataWithoutExternalIDReturnsEmpty(t *testing.T) {
	t.Parallel()

	fixture := fixtureBody(t)
	tests := []struct {
		name        string
		itemType    string
		providerIDs *structpb.Struct
	}{
		{name: "nil provider ids struct", itemType: "movie", providerIDs: nil},
		{name: "empty provider ids struct", itemType: "movie", providerIDs: &structpb.Struct{}},
		{
			name:        "movie with only tvdb and unsupported ids",
			itemType:    "movie",
			providerIDs: mustStruct(t, map[string]any{"tvdb": "81189", "plex": "abc"}),
		},
		{
			name:        "movie with only a tvdb id",
			itemType:    "movie",
			providerIDs: mustStruct(t, map[string]any{"tvdb": "81189"}),
		},
		{
			name:        "an imdb id missing its tt prefix",
			itemType:    "movie",
			providerIDs: mustStruct(t, map[string]any{"imdb": "0073195"}),
		},
		{
			name:        "a non-numeric tmdb id",
			itemType:    "movie",
			providerIDs: mustStruct(t, map[string]any{"tmdb": "not-a-number"}),
		},
		{
			name:        "series with only unsupported ids",
			itemType:    "series",
			providerIDs: mustStruct(t, map[string]any{"plex": "abc"}),
		},
		{
			name:        "series with a non-numeric tvdb id",
			itemType:    "series",
			providerIDs: mustStruct(t, map[string]any{"tvdb": "not-a-number"}),
		},
		{
			name:        "series with a zero tvdb id",
			itemType:    "series",
			providerIDs: mustStruct(t, map[string]any{"tvdb": "0"}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ms, api := newServers(http.StatusOK, fixture)
			ms.client.SetAPIKey("k")

			response, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
				ItemType:    tt.itemType,
				ProviderIds: tt.providerIDs,
			})
			if err != nil {
				t.Fatalf("GetMetadata() returned error: %v", err)
			}
			if response.GetItem() != nil {
				t.Fatalf("GetMetadata() item = %v, want none", response.GetItem())
			}
			if paths, _ := api.requests(); len(paths) != 0 {
				t.Fatalf("made %d MDBList request(s) %v, want none", len(paths), paths)
			}
		})
	}
}

// TestGetMetadataMapsFailuresToStatuses covers the failure contract at the RPC
// boundary: an unknown title is an empty item, and every reason MDBList cannot
// answer is the gRPC status Silo's bulk enrichment pass reads it by.
func TestGetMetadataMapsFailuresToStatuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		apiKey   string
		status   int
		body     string
		wantCode codes.Code
	}{
		{name: "http 404 unknown title", apiKey: "k", status: http.StatusNotFound, body: `{"error":"not found"}`, wantCode: codes.OK},
		{name: "no api key configured", apiKey: "", status: http.StatusOK, body: `{"title":"Jaws"}`, wantCode: codes.FailedPrecondition},
		{name: "http 401 rejected key", apiKey: "bad", status: http.StatusUnauthorized, body: `{"error":"Invalid API key"}`, wantCode: codes.Unauthenticated},
		{name: "http 429 quota exhausted", apiKey: "k", status: http.StatusTooManyRequests, body: `{"error":"limit"}`, wantCode: codes.ResourceExhausted},
		{name: "http 500 outage", apiKey: "k", status: http.StatusInternalServerError, body: ``, wantCode: codes.Unavailable},
		{name: "quota exhausted behind a 200", apiKey: "k", status: http.StatusOK, body: `{"error":"API request limit reached","response":false}`, wantCode: codes.ResourceExhausted},
		{name: "unusable answer", apiKey: "k", status: http.StatusOK, body: `<html>nope</html>`, wantCode: codes.Internal},
		{name: "title error behind a 200", apiKey: "k", status: http.StatusOK, body: `{"error":"Something went wrong","response":false}`, wantCode: codes.Internal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ms, _ := newServers(tt.status, tt.body)
				ms.client.SetAPIKey(tt.apiKey)

				response, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
					ItemType:    "movie",
					ProviderIds: mustStruct(t, map[string]any{"imdb": "tt0073195"}),
				})
				synctest.Wait()
				if got := status.Code(err); got != tt.wantCode {
					t.Fatalf("GetMetadata() status = %v (%v), want %v", got, err, tt.wantCode)
				}
				if response.GetItem() != nil {
					t.Fatalf("GetMetadata() item = %v, want none", response.GetItem())
				}
			})
		})
	}
}

// TestSearchReturnsNoResults pins the rule that keeps this plugin out of
// identity: MDBList has a /search endpoint, and the plugin must not use it.
func TestSearchReturnsNoResults(t *testing.T) {
	t.Parallel()

	ms, api := newServers(http.StatusOK, fixtureBody(t))

	for _, req := range []*pluginv1.SearchMetadataRequest{
		{Query: "Jaws", ItemType: "movie", Year: 1975},
		{Query: "Breaking Bad", ItemType: "series"},
		{Query: "Jaws", ItemType: "movie", ProviderIds: mustStruct(t, map[string]any{"imdb": "tt0073195"})},
	} {
		response, err := ms.Search(context.Background(), req)
		if err != nil {
			t.Fatalf("Search(%q) returned error: %v", req.GetQuery(), err)
		}
		if got := len(response.GetResults()); got != 0 {
			t.Fatalf("Search(%q) returned %d results, want 0", req.GetQuery(), got)
		}
	}

	if paths, _ := api.requests(); len(paths) != 0 {
		t.Fatalf("Search made %d MDBList request(s) %v, want none", len(paths), paths)
	}
}

// TestUnsupportedRPCsAnswerEmptySuccessfully covers the rest of the interface
// the SDK's PluginProvider satisfies unconditionally. The host will call each
// of these on us; an error here would add failure noise to every match.
func TestUnsupportedRPCsAnswerEmptySuccessfully(t *testing.T) {
	t.Parallel()

	ms, api := newServers(http.StatusOK, fixtureBody(t))
	ctx := context.Background()
	providerIDs := mustStruct(t, map[string]any{"imdb": "tt0903747", "tmdb": "1396"})

	images, err := ms.GetImages(ctx, &pluginv1.GetImagesRequest{ItemType: "movie", ProviderIds: providerIDs})
	if err != nil {
		t.Fatalf("GetImages() returned error: %v", err)
	}
	if got := len(images.GetImages()); got != 0 {
		t.Fatalf("GetImages() returned %d images, want 0", got)
	}

	seasons, err := ms.GetSeasons(ctx, &pluginv1.GetSeasonsRequest{ProviderIds: providerIDs})
	if err != nil {
		t.Fatalf("GetSeasons() returned error: %v", err)
	}
	if got := len(seasons.GetSeasons()); got != 0 {
		t.Fatalf("GetSeasons() returned %d seasons, want 0", got)
	}

	episodes, err := ms.GetEpisodes(ctx, &pluginv1.GetEpisodesRequest{ProviderIds: providerIDs, SeasonNumber: 1})
	if err != nil {
		t.Fatalf("GetEpisodes() returned error: %v", err)
	}
	if got := len(episodes.GetEpisodes()); got != 0 {
		t.Fatalf("GetEpisodes() returned %d episodes, want 0", got)
	}

	person, err := ms.GetPersonDetail(ctx, &pluginv1.GetPersonDetailRequest{ProviderIds: providerIDs})
	if err != nil {
		t.Fatalf("GetPersonDetail() returned error: %v", err)
	}
	if person.GetPerson() != nil {
		t.Fatalf("GetPersonDetail() returned %v, want no person", person.GetPerson())
	}

	single, err := ms.ResolveImageURL(ctx, &pluginv1.ResolveImageURLRequest{Path: "mdblist://poster/x.jpg"})
	if err != nil {
		t.Fatalf("ResolveImageURL() returned error: %v", err)
	}
	if got := single.GetUrl(); got != "" {
		t.Fatalf("ResolveImageURL() = %q, want empty", got)
	}

	// Empty, not a map of paths to empty strings: the host caches what a
	// resolver answers, and a fabricated "" reads as a resolved URL.
	batch, err := ms.ResolveImageURLs(ctx, &pluginv1.ResolveImageURLsRequest{Paths: []string{"a", "b"}})
	if err != nil {
		t.Fatalf("ResolveImageURLs() returned error: %v", err)
	}
	if got := len(batch.GetUrls()); got != 0 {
		t.Fatalf("ResolveImageURLs() = %v, want no urls", batch.GetUrls())
	}

	if paths, _ := api.requests(); len(paths) != 0 {
		t.Fatalf("the unsupported RPCs made %d MDBList request(s) %v, want none", len(paths), paths)
	}
}

// TestGetMetadataOmitsEmptyStructs verifies that a title with no ratings and
// no advisory age leaves Ratings and Metadata nil instead of emitting empty
// structs or zero values across the wire seam.
func TestGetMetadataOmitsEmptyStructs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ms, _ := newServers(http.StatusOK, `{"type":"movie","certification":"PG","commonsense":true,"age_rating":0}`)
		ms.client.SetAPIKey("k")

		response, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
			ItemType:    "movie",
			ProviderIds: mustStruct(t, map[string]any{"imdb": "tt0073195"}),
		})
		synctest.Wait()
		if err != nil {
			t.Fatalf("GetMetadata() returned error: %v", err)
		}
		item := response.GetItem()
		if item == nil {
			t.Fatal("GetMetadata() returned no item")
		}
		if got := item.GetContentRating(); got != "PG" {
			t.Fatalf("ContentRating = %q, want PG", got)
		}
		if got := item.GetRatings(); got != nil {
			t.Fatalf("Ratings = %v, want nil when title has no ratings", got.AsMap())
		}
		if got := item.GetMetadata(); got != nil {
			t.Fatalf("Metadata = %v, want nil when title has no advisory age", got.AsMap())
		}
	})
}

// TestGetMetadataNormalizesWireProviderIDs exercises wire Struct decoding
// through metadataServer.GetMetadata: non-string and empty values are ignored
// while mixed-case string keys flow through to MDBList lookup selection.
func TestGetMetadataNormalizesWireProviderIDs(t *testing.T) {
	t.Parallel()
	fixture := fixtureBody(t)
	synctest.Test(t, func(t *testing.T) {
		ms, api := newServers(http.StatusOK, fixture)
		ms.client.SetAPIKey("k")

		response, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
			ItemType: "movie",
			ProviderIds: mustStruct(t, map[string]any{
				" IMDB ": "tt0073195",
				"tmdb":   float64(578),
				"tvdb":   nil,
				"plex":   "",
			}),
		})
		synctest.Wait()
		if err != nil {
			t.Fatalf("GetMetadata() returned error: %v", err)
		}
		if response.GetItem() == nil {
			t.Fatal("GetMetadata() returned no item")
		}
		paths, _ := api.requests()
		if want := []string{"/imdb/movie/tt0073195"}; !reflect.DeepEqual(paths, want) {
			t.Fatalf("request paths = %v, want %v", paths, want)
		}
	})
}

// TestConfigureExtractsAPIKey verifies every ConfigEntry shape through
// metadataServer.configure and observable GetMetadata behavior rather than
// calling the unexported config helper directly.
func TestConfigureExtractsAPIKey(t *testing.T) {
	t.Parallel()
	fixture := fixtureBody(t)

	tests := []struct {
		name    string
		entries []*pluginv1.ConfigEntry
		wantKey string
	}{
		{name: "no entries", entries: nil},
		{
			name:    "the account entry declared in the manifest",
			entries: []*pluginv1.ConfigEntry{{Key: "account", Value: mustStruct(t, map[string]any{"api_key": "secret"})}},
			wantKey: "secret",
		},
		{
			name:    "surrounding whitespace is trimmed",
			entries: []*pluginv1.ConfigEntry{{Key: "account", Value: mustStruct(t, map[string]any{"api_key": "  secret  "})}},
			wantKey: "secret",
		},
		{
			name:    "a different config entry is ignored",
			entries: []*pluginv1.ConfigEntry{{Key: "settings", Value: mustStruct(t, map[string]any{"api_key": "secret"})}},
		},
		{
			name:    "an account entry with no value",
			entries: []*pluginv1.ConfigEntry{{Key: "account"}},
		},
		{
			name:    "an account entry with no api_key field",
			entries: []*pluginv1.ConfigEntry{{Key: "account", Value: mustStruct(t, map[string]any{"other": "x"})}},
		},
		{
			name:    "a non-string api_key",
			entries: []*pluginv1.ConfigEntry{{Key: "account", Value: mustStruct(t, map[string]any{"api_key": float64(42)})}},
		},
		{
			name:    "a nil entry is skipped",
			entries: []*pluginv1.ConfigEntry{nil, {Key: "account", Value: mustStruct(t, map[string]any{"api_key": "secret"})}},
			wantKey: "secret",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ms, api := newServers(http.StatusOK, fixture)
				if err := ms.configure(context.Background(), tt.entries); err != nil {
					t.Fatalf("configure() returned error: %v", err)
				}

				_, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
					ItemType:    "movie",
					ProviderIds: mustStruct(t, map[string]any{"imdb": "tt0073195"}),
				})
				synctest.Wait()
				_, keys := api.requests()
				if tt.wantKey == "" {
					if got := status.Code(err); got != codes.FailedPrecondition {
						t.Fatalf("GetMetadata() status = %v (%v), want FailedPrecondition", got, err)
					}
					if len(keys) != 0 {
						t.Fatalf("made %d request(s) %v, want none", len(keys), keys)
					}
					return
				}
				if err != nil {
					t.Fatalf("GetMetadata() returned error: %v", err)
				}
				if want := []string{tt.wantKey}; !reflect.DeepEqual(keys, want) {
					t.Fatalf("apikey query values = %v, want %v", keys, want)
				}
			})
		})
	}
}

// TestConfigureClearsTheKey pins that the host can revoke the account: an
// empty Configure parks the provider instead of leaving the old key in place.
// It asserts through the observable behaviour — whether a lookup reaches
// MDBList — rather than through a getter that exists only for the test.
func TestConfigureClearsTheKey(t *testing.T) {
	t.Parallel()
	fixture := fixtureBody(t)
	synctest.Test(t, func(t *testing.T) {
		ms, api := newServers(http.StatusOK, fixture)
		lookup := func(want codes.Code) {
			t.Helper()

			_, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{
				ItemType:    "movie",
				ProviderIds: mustStruct(t, map[string]any{"imdb": "tt0073195"}),
			})
			synctest.Wait()
			if got := status.Code(err); got != want {
				t.Fatalf("GetMetadata() status = %v (%v), want %v", got, err, want)
			}
		}

		if err := ms.configure(context.Background(), []*pluginv1.ConfigEntry{
			{Key: "account", Value: mustStruct(t, map[string]any{"api_key": "secret"})},
		}); err != nil {
			t.Fatalf("configure() returned error: %v", err)
		}
		lookup(codes.OK)
		if _, keys := api.requests(); !reflect.DeepEqual(keys, []string{"secret"}) {
			t.Fatalf("apikey query values = %v, want [secret] after Configure with a key", keys)
		}

		if err := ms.configure(context.Background(), nil); err != nil {
			t.Fatalf("configure() returned error: %v", err)
		}
		lookup(codes.FailedPrecondition)
		if _, keys := api.requests(); len(keys) != 1 {
			t.Fatalf("made %d request(s) in total %v, want 1: an empty Configure must park the provider", len(keys), keys)
		}
	})
}

// TestManifestContract guards the declarations the enrichment-only design
// depends on: the capability the host looks for, a priority low enough to sit
// under a primary provider, no season or episode priority at all, the rating
// sources the host keeps, and the account config entry the API key arrives in.
func TestManifestContract(t *testing.T) {
	t.Parallel()

	// LoadWithChecksum is the bootstrap ServeManifestWithOptions runs: it
	// validates the manifest, stamps the version and the binary's checksum.
	manifest, err := publicmanifest.LoadWithChecksum(manifestJSON, version)
	if err != nil {
		t.Fatalf("LoadWithChecksum() returned error: %v", err)
	}

	if got, want := manifest.GetPluginId(), "bulderi.mdblist-plus"; got != want {
		t.Fatalf("plugin_id = %q, want %q", got, want)
	}
	if got := manifest.GetChecksum(); got == "" || got == "__CHECKSUM__" {
		t.Fatalf("checksum = %q, want the running binary's sha256", got)
	}

	capabilities := manifest.GetCapabilities()
	if len(capabilities) != 1 {
		t.Fatalf("got %d capabilities, want 1", len(capabilities))
	}
	capability := capabilities[0]
	if got, want := capability.GetType(), "metadata_provider.v1"; got != want {
		t.Fatalf("capability type = %q, want %q", got, want)
	}
	if got, want := capability.GetId(), "mdblist"; got != want {
		t.Fatalf("capability id = %q, want %q", got, want)
	}

	capabilityMetadata := capability.GetMetadata().AsMap()
	priority, ok := capabilityMetadata["default_priority"].(map[string]any)
	if !ok {
		t.Fatalf("capability metadata has no default_priority object: %v", capabilityMetadata)
	}
	wantPriority := map[string]any{"movie": float64(8), "series": float64(8)}
	if !reflect.DeepEqual(priority, wantPriority) {
		t.Fatalf("default_priority = %v, want %v (season and episode must stay absent)", priority, wantPriority)
	}

	// Silo calls an enrichment-only provider only on the provider-ID keys it
	// declares here. Without them the plugin never runs.
	lookupIDs, ok := capabilityMetadata["lookup_provider_ids"].([]any)
	if !ok {
		t.Fatalf("capability metadata has no lookup_provider_ids list: %v", capabilityMetadata)
	}
	if want := []any{"imdb", "tmdb", "tvdb"}; !reflect.DeepEqual(lookupIDs, want) {
		t.Fatalf("lookup_provider_ids = %v, want %v", lookupIDs, want)
	}
	// Silo's bulk enrichment pass keeps this many lookups in flight, so the
	// client can fill its largest batch (provider.maxBatchSize).
	if got, want := capabilityMetadata["bulk_lookup_limit"], float64(100); got != want {
		t.Fatalf("bulk_lookup_limit = %v, want %v", got, want)
	}
	// required_external_ids means "all of these" to the markers capability;
	// declaring it here would suggest a constraint Silo does not apply.
	if _, declared := capabilityMetadata["required_external_ids"]; declared {
		t.Fatal("capability metadata still declares required_external_ids")
	}

	// Silo names only imdb and tmdb itself and drops any other key under
	// ratings.sources that the capability does not declare here. Every other
	// key the plugin sends must therefore be declared, in a shape the host
	// accepts: it skips an entry with no name, a name over 24 characters, a
	// label over 60, or a scale outside (0, 100].
	ratingSources, ok := capabilityMetadata["rating_sources"].([]any)
	if !ok {
		t.Fatalf("capability metadata has no rating_sources list: %v", capabilityMetadata)
	}
	// Silo keeps at most eight declarations per capability and silently drops
	// the rest, which would drop that source's scores too.
	if len(ratingSources) > 8 {
		t.Fatalf("rating_sources has %d entries, want at most 8", len(ratingSources))
	}
	// Letterboxd comes first, so among this plugin's sources it gets the title
	// page's one slot beyond IMDb and TMDB. (Silo's built-in NFO provider
	// declares Rotten Tomatoes ahead of every plugin.)
	if first, _ := ratingSources[0].(map[string]any); first["id"] != provider.RatingSourceLetterboxd {
		t.Fatalf("first rating_sources entry = %v, want letterboxd", first["id"])
	}
	var declaredIDs []string
	for _, raw := range ratingSources {
		entry, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("rating_sources entry = %v, want an object", raw)
		}
		id, _ := entry["id"].(string)
		declaredIDs = append(declaredIDs, id)
		if name, _ := entry["name"].(string); name == "" || utf8.RuneCountInString(name) > 24 {
			t.Fatalf("rating_sources[%q] name = %q, want 1-24 characters", id, name)
		}
		if label, _ := entry["label"].(string); utf8.RuneCountInString(label) > 60 {
			t.Fatalf("rating_sources[%q] label = %q, want at most 60 characters", id, label)
		}
		if scale, _ := entry["scale"].(float64); scale <= 0 || scale > 100 {
			t.Fatalf("rating_sources[%q] scale = %v, want within (0, 100]", id, entry["scale"])
		}
	}
	// Compared against the keys the provider can emit, not a copy of them,
	// so a key added to the code without a declaration fails here.
	wantIDs := slices.DeleteFunc(provider.RatingSourceKeys(), func(key string) bool {
		return key == provider.RatingSourceIMDB || key == provider.RatingSourceTMDB
	})
	slices.Sort(declaredIDs)
	if !reflect.DeepEqual(declaredIDs, wantIDs) {
		t.Fatalf("rating_sources ids = %v, want %v", declaredIDs, wantIDs)
	}

	schemas := manifest.GetGlobalConfigSchema()
	if len(schemas) != 1 {
		t.Fatalf("got %d global config schemas, want 1", len(schemas))
	}
	if got, want := schemas[0].GetKey(), "account"; got != want {
		t.Fatalf("global config schema key = %q, want %q (apiKeyFromConfig reads this key)", got, want)
	}
	if !schemas[0].GetRequired() {
		t.Fatal("the account config schema is not required, want required")
	}
}

// TestManifestPresentation checks the complete presentation block Silo's
// catalog tooling requires, with the source link pointing at this fork and the
// publisher and license matching the repository.
func TestManifestPresentation(t *testing.T) {
	t.Parallel()

	manifest, err := publicmanifest.Load(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if err := publicmanifest.ValidateCatalogPresentation(manifest, "https://github.com/bulderi/silo-plugin-metadata-mdblist"); err != nil {
		t.Fatalf("presentation: %v", err)
	}
	presentation := manifest.GetPresentation()
	if got, want := presentation.GetPublisherName(), "bulderi"; got != want {
		t.Errorf("publisher_name = %q, want %q: this build is not published by Silo", got, want)
	}
	if got, want := presentation.GetChangelogUrl(), "https://github.com/bulderi/silo-plugin-metadata-mdblist/releases"; got != want {
		t.Errorf("changelog_url = %q, want %q", got, want)
	}
	if got := presentation.GetLicenseSpdx(); got != "AGPL-3.0-only" {
		t.Errorf("license_spdx = %q, want the license in LICENSE", got)
	}
}
