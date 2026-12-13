package provider

import (
	"encoding/json"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func silenceLogsForFuzz(f *testing.F) {
	f.Helper()
	orig := log.Writer()
	log.SetOutput(io.Discard)
	f.Cleanup(func() {
		log.SetOutput(orig)
	})
}

func assertValidResult(t *testing.T, result *Result, mediaType string, knownKeys []string) {
	t.Helper()
	if result == nil {
		return
	}
	if result.Year < 0 {
		t.Fatalf("negative Year: %d", result.Year)
	}
	if result.Runtime < 0 {
		t.Fatalf("negative Runtime: %d", result.Runtime)
	}
	if result.AdvisoryAge < 0 {
		t.Fatalf("negative AdvisoryAge: %d", result.AdvisoryAge)
	}
	if result.AdvisoryAge == 0 && result.AdvisorySource != "" {
		t.Fatalf("AdvisorySource = %q with AdvisoryAge 0", result.AdvisorySource)
	}
	if result.AdvisoryAge > 0 && result.AdvisorySource != AdvisorySourceCommonSense && result.AdvisorySource != AdvisorySourceMDBList {
		t.Fatalf("unexpected AdvisorySource = %q", result.AdvisorySource)
	}
	if mediaType == "movie" && (result.FirstAirDate != "" || result.ShowStatus != "") {
		t.Fatalf("movie result leaked show fields: FirstAirDate=%q ShowStatus=%q", result.FirstAirDate, result.ShowStatus)
	}
	if mediaType == "show" && (result.ReleaseDate != "" || result.Runtime != 0) {
		t.Fatalf("show result leaked movie fields: ReleaseDate=%q Runtime=%d", result.ReleaseDate, result.Runtime)
	}
	for name, bound := range map[string]struct {
		got float64
		max float64
	}{
		"IMDB":       {result.Ratings.IMDB, 10},
		"TMDB":       {result.Ratings.TMDB, 10},
		"RTCritic":   {result.Ratings.RTCritic, 100},
		"RTAudience": {result.Ratings.RTAudience, 100},
	} {
		if math.IsNaN(bound.got) || math.IsInf(bound.got, 0) || bound.got < 0 || bound.got > bound.max {
			t.Fatalf("Ratings.%s = %v out of [0, %v]", name, bound.got, bound.max)
		}
	}
	for key, source := range result.RatingSources {
		if !slices.Contains(knownKeys, key) {
			t.Fatalf("unexpected RatingSources key %q", key)
		}
		if math.IsNaN(source.Score) || math.IsInf(source.Score, 0) || source.Score < 0 || source.Score > 100 {
			t.Fatalf("RatingSources[%q].Score = %v out of [0, 100]", key, source.Score)
		}
		if source.Votes < 0 {
			t.Fatalf("RatingSources[%q].Votes = %d is negative", key, source.Votes)
		}
	}
}

func FuzzFlexibleIDUnmarshal(f *testing.F) {
	seeds := [][]byte{
		[]byte(`null`),
		[]byte(`""`),
		[]byte(`"578"`),
		[]byte(`" 00578 "`),
		[]byte(`578`),
		[]byte(`0`),
		[]byte(`-1`),
		[]byte(`18446744073709551615`),
		[]byte(`18446744073709551616`),
		[]byte(`1e10`),
		[]byte(`578.5`),
		[]byte(`true`),
		[]byte(`{}`),
		[]byte(`[]`),
		[]byte(`"not-a-number"`),
		[]byte(`"\u0000"`),
		[]byte(`{invalid`),
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		id := flexibleID("stale")
		if err := id.UnmarshalJSON(data); err != nil {
			t.Fatalf("flexibleID.UnmarshalJSON(%q) returned error %v, want nil", data, err)
		}
		if id != "" && normalizeNumericID(string(id)) != string(id) {
			t.Fatalf("flexibleID(%q) is not canonical", string(id))
		}
	})
}

func FuzzLabelListUnmarshal(f *testing.F) {
	seeds := [][]byte{
		[]byte(`null`),
		[]byte(`[]`),
		[]byte(`["Action","Drama","action"," "]`),
		[]byte(`[{"id":1,"title":"Thriller"},{"id":2,"name":"Horror"},{"title":"","name":"Sci-Fi"}]`),
		[]byte(`[123,true,null,{},[],{"title":123}]`),
		[]byte(`{"1":"Thriller"}`),
		[]byte(`"Action"`),
		[]byte(`123`),
		[]byte(`{invalid`),
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		labels := labelList{"stale"}
		if err := labels.UnmarshalJSON(data); err != nil {
			t.Fatalf("labelList.UnmarshalJSON(%q) returned error %v, want nil", data, err)
		}
		cleaned := cleanLabels(labels)
		seen := make(map[string]struct{}, len(cleaned))
		for _, label := range cleaned {
			if label == "" || strings.TrimSpace(label) != label {
				t.Fatalf("cleanLabels emitted uncleaned label %q", label)
			}
			key := strings.ToLower(label)
			if _, dup := seen[key]; dup {
				t.Fatalf("cleanLabels emitted case-insensitive duplicate %q", label)
			}
			seen[key] = struct{}{}
		}
	})
}

func FuzzDecodeMediaAndRatings(f *testing.F) {
	silenceLogsForFuzz(f)

	if fixture, err := os.ReadFile("testdata/movie_jaws.json"); err == nil {
		f.Add(fixture, uint8(0))
		f.Add(fixture, uint8(1))
	}
	seeds := []string{
		`{}`,
		`null`,
		`[]`,
		`{"type":"movie","certification":"PG","score":86,"age_rating":13,"commonsense":true,"year":1975,"released":"1975-06-20","runtime":124,"language":"EN","genres":[{"id":1,"title":"Thriller"}]}`,
		`{"type":"show","status":"Ended","released":"2008-01-20","ratings":[{"source":"imdb","value":9.5,"score":95,"votes":1e30},{"source":"popcorn","score":97,"votes":-5}]}`,
		`{"type":"movie","year":"1975","ratings":[{"source":"imdb","value":8.1},{"source":"rogerebert","value":4},{"source":"trakt","score":78},{"source":"mal","score":105}]}`,
		`{"error":"API request limit reached","response":false}`,
		`{"type":123,"ratings":[{"source":"imdb","value":8.1}]}`,
		`{"ratings":[{"source":"imdb","value":1e308,"score":null,"votes":1e308}]}`,
		`{"ratings":"bad"}`,
		`<html><body>error</body></html>`,
	}
	for _, seed := range seeds {
		f.Add([]byte(seed), uint8(0))
		f.Add([]byte(seed), uint8(1))
	}

	knownKeys := RatingSourceKeys()
	f.Fuzz(func(t *testing.T, data []byte, kind uint8) {
		mediaType := "movie"
		if kind%2 == 1 {
			mediaType = "show"
		}
		decoded, err := decodeMedia(data, "fuzz")
		if err != nil {
			return
		}
		if decoded == nil {
			t.Fatal("decodeMedia returned (nil, nil)")
		}
		result := resultFromResponse(decoded, mediaType)
		assertValidResult(t, result, mediaType, knownKeys)
	})
}

func FuzzBatchPayloadDecode(f *testing.F) {
	silenceLogsForFuzz(f)

	seeds := []string{
		`[]`,
		`[null]`,
		`[{"type":"movie","ids":{"imdb":"tt0073195","tmdb":578},"ratings":[{"source":"imdb","value":8.1,"votes":673852}]}]`,
		`[{"type":"show","ids":{"imdb":"tt0903747","tmdb":"01396","tvdb":"081189"},"ratings":[{"source":"popcorn","score":97}]}]`,
		`[{"ids":{"imdb":"  TT0073195 ","tmdb":" 00578 ","tvdb":0}},{"ids":{"imdb":"tt","tmdb":-5,"tvdb":"18446744073709551616"}}]`,
		`[{"ids":{"imdb":"tt0000001"},"error":"title error"},{"ids":{"tmdb":true},"response":false},123,null]`,
		`{"error":"Daily API limit exceeded!"}`,
		`{"year":"1975","error":"Daily API limit exceeded!"}`,
		`<html><body>upstream error</body></html>`,
	}
	for _, seed := range seeds {
		f.Add([]byte(seed), uint8(0))
		f.Add([]byte(seed), uint8(1))
		f.Add([]byte(seed), uint8(2))
	}

	routes := []struct {
		route  route
		wanted map[string]struct{}
	}{
		{
			route:  route{idProvider: "imdb", mediaType: "movie"},
			wanted: map[string]struct{}{"tt0073195": {}, "tt0903747": {}, "tt0000001": {}},
		},
		{
			route:  route{idProvider: "tmdb", mediaType: "movie"},
			wanted: map[string]struct{}{"578": {}, "1396": {}},
		},
		{
			route:  route{idProvider: "tvdb", mediaType: "show"},
			wanted: map[string]struct{}{"81189": {}},
		},
	}
	knownKeys := RatingSourceKeys()

	assertCanonicalID := func(t *testing.T, idProvider, id string) {
		t.Helper()
		switch idProvider {
		case "imdb":
			if normalizeIMDbID(id) != id {
				t.Fatalf("answeredID(%s) = %q is not canonical IMDb ID", idProvider, id)
			}
		case "tmdb", "tvdb":
			if normalizeNumericID(id) != id {
				t.Fatalf("answeredID(%s) = %q is not canonical numeric ID", idProvider, id)
			}
		}
	}

	checkAnsweredIDs := func(t *testing.T, decoded *mediaResponse) {
		t.Helper()
		if decoded == nil {
			return
		}
		for _, target := range routes {
			if id := answeredID(target.route, decoded); id != "" {
				assertCanonicalID(t, target.route.idProvider, id)
			}
		}
	}

	f.Fuzz(func(t *testing.T, data []byte, routeIdx uint8) {
		target := routes[int(routeIdx)%len(routes)]
		r := target.route

		// Exercise answeredID directly on every decodable element (not just
		// canonical target.wanted keys) so normalization invariants are fuzzed.
		var elements []json.RawMessage
		if err := json.Unmarshal(data, &elements); err == nil {
			for _, elem := range elements {
				if decoded, decErr := decodeMedia(elem, "fuzz-batch"); decErr == nil {
					checkAnsweredIDs(t, decoded)
				}
			}
		} else if decoded, decErr := decodeMedia(data, "fuzz-batch"); decErr == nil {
			checkAnsweredIDs(t, decoded)
		}

		payload, err := decodeBatchResponseBody(r, data, target.wanted, "fuzz-batch")
		if err != nil {
			return
		}
		if payload.topLevelError != "" {
			if len(payload.entries) != 0 || len(payload.unattributableErrors) != 0 || payload.unmatched != 0 {
				t.Fatalf("topLevelError payload carried partial data: %+v", payload)
			}
			return
		}
		if payload.unmatched < 0 {
			t.Fatalf("negative unmatched count: %d", payload.unmatched)
		}
		for id, entry := range payload.entries {
			if _, ok := target.wanted[id]; !ok {
				t.Fatalf("correlated unrequested ID %q", id)
			}
			assertCanonicalID(t, r.idProvider, id)
			if entry.errMsg != "" && entry.response != nil {
				t.Fatalf("entry %q has both errMsg and response", id)
			}
			if entry.response == nil {
				continue
			}
			result := resultFromResponse(entry.response, r.mediaType)
			assertValidResult(t, result, r.mediaType, knownKeys)
		}
	})
}

func FuzzRedact(f *testing.F) {
	f.Add(`Get "https://api.mdblist.com/imdb/movie/tt0073195?apikey=super-secret-key": timeout`, "super-secret-key")
	f.Add(`redirect to 'https://evil.example/?APIKEY=secret1&foo=bar'`, "secret1")
	f.Add(`next=https%3A%2F%2Fapi.mdblist.com%2F%3Fapikey%3Dsecret2%26x%3D1`, "secret2")
	f.Add(`İAPIKEY=unicode-prefix-secret`, "unicode-prefix-secret")
	f.Add(`apikey=a&apikey=b&apikey%3dc`, "abc&def=1")
	f.Add(`https://api.mdblist.com/?apikey=foo&bar&other=1`, "foo&bar")
	f.Add(`apikey=REDACTED and REDACTED`, "RED")
	f.Add(`no key present`, "")

	f.Fuzz(func(t *testing.T, raw, secret string) {
		once := redact(raw)
		if twice := redact(once); twice != once {
			t.Fatalf("redact is not idempotent: once=%q twice=%q", once, twice)
		}

		if secret == "" {
			return
		}
		escaped := url.QueryEscape(secret)
		cases := []struct {
			in   string
			want string
		}{
			{
				in:   `Get "https://api.mdblist.com/imdb/movie/tt0073195?apikey=` + escaped + `": EOF`,
				want: `Get "https://api.mdblist.com/imdb/movie/tt0073195?apikey=REDACTED": EOF`,
			},
			{
				in:   `Get "https://evil.example/steal?APIKEY=` + escaped + `&foo=bar": refused`,
				want: `Get "https://evil.example/steal?apikey=REDACTED&foo=bar": refused`,
			},
			{
				in:   `Get "https://evil.example/login?next=https%3A%2F%2Fapi.mdblist.com%2F%3Fapikey%3D` + escaped + `": refused`,
				want: `Get "https://evil.example/login?next=https%3A%2F%2Fapi.mdblist.com%2F%3Fapikey=REDACTED": refused`,
			},
		}
		for _, tc := range cases {
			if got := redact(tc.in); got != tc.want {
				t.Fatalf("redact(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}

		// Exercise redactWithKey on arbitrary raw/secret pairs and verify raw,
		// query-escaped, and path-escaped forms are scrubbed both outside and
		// immediately after an apikey= parameter (including delimiter keys).
		_ = redactWithKey(raw, secret)
		marker := "?apikey=REDACTED"
		if len(secret) >= 3 && !strings.ContainsAny(secret, " \t\r\n") {
			for _, variant := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
				if strings.Contains(marker, variant) {
					continue
				}
				got := redactWithKey("upstream error: "+variant+" failed", secret)
				if strings.Contains(got, variant) {
					t.Fatalf("redactWithKey leaked %q in %q", variant, got)
				}
				if !strings.Contains(got, "REDACTED") {
					t.Fatalf("redactWithKey(%q) missing REDACTED marker", got)
				}

				gotParam := redactWithKey("url ?apikey="+variant+" end", secret)
				if strings.Contains(gotParam, variant) {
					t.Fatalf("redactWithKey leaked %q after apikey= in %q", variant, gotParam)
				}
				if !strings.Contains(gotParam, "apikey=REDACTED") {
					t.Fatalf("redactWithKey(%q) missing apikey=REDACTED marker", gotParam)
				}
			}
		}
	})
}

func FuzzRetryAfter(f *testing.F) {
	seeds := []string{
		"",
		"0",
		"-5",
		"60",
		"90000",
		"99999999",
		"9223372037",
		"9223372036854775807",
		"18446744073709551615",
		"Wed, 21 Oct 2026 07:28:00 GMT",
		"not-a-date",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, value string) {
		header := http.Header{"Retry-After": []string{value}}
		when, ok := retryAfter(header, now)
		if !ok {
			return
		}
		if !when.After(now) {
			t.Fatalf("retryAfter(%q) returned non-future time %v (now=%v)", value, when, now)
		}
	})
}
