package provider_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Silo-Server/silo-plugin-metadata-mdblist/provider"
)

// movieBody is a minimal media answer carrying its own IDs, the way both the
// single and the batch endpoint answer.
func movieBody(imdbID string, tmdbID int, imdbRating float64) string {
	return fmt.Sprintf(`{"type":"movie","ids":{"imdb":%q,"tmdb":%d},"ratings":[{"source":"imdb","value":%v}]}`,
		imdbID, tmdbID, imdbRating)
}

// showBody is a minimal show answer carrying IMDb, TMDB, and TVDB IDs.
func showBody(imdbID string, tmdbID, tvdbID int, imdbRating float64) string {
	return fmt.Sprintf(`{"type":"show","ids":{"imdb":%q,"tmdb":%d,"tvdb":%d},"ratings":[{"source":"imdb","value":%v}]}`,
		imdbID, tmdbID, tvdbID, imdbRating)
}

// batchMovieBodies builds a JSON array of movieBody answers for a batch of
// tt-prefixed IMDb IDs.
func batchMovieBodies(ids []any) string {
	elements := make([]string, 0, len(ids))
	for _, id := range ids {
		text := id.(string)
		number, _ := strconv.Atoi(strings.TrimPrefix(text, "tt"))
		elements = append(elements, movieBody(text, number, float64(number)))
	}
	return "[" + strings.Join(elements, ",") + "]"
}

type metadataOutcome struct {
	result *provider.Result
	err    error
}

// lookupAll runs GetMetadata lookups concurrently for movies, as the host's
// match workers do.
func lookupAll(t *testing.T, client *provider.Client, idProvider string, ids ...string) map[string]*provider.Result {
	t.Helper()
	return lookupAllForType(t, client, "movie", idProvider, ids...)
}

// lookupAllForType runs GetMetadata lookups concurrently for the given content type.
func lookupAllForType(t *testing.T, client *provider.Client, contentType, idProvider string, ids ...string) map[string]*provider.Result {
	t.Helper()

	outcomes := lookupAllOutcomesForType(client, contentType, idProvider, ids...)
	answers := make(map[string]*provider.Result, len(ids))
	for id, outcome := range outcomes {
		if outcome.err != nil {
			t.Errorf("GetMetadata(%s) returned error: %v", id, outcome.err)
			continue
		}
		answers[id] = outcome.result
	}
	return answers
}

// lookupAllOutcomes runs movie lookups concurrently and returns each one's
// answer or error, for batches where some lookups are expected to fail.
func lookupAllOutcomes(client *provider.Client, idProvider string, ids ...string) map[string]metadataOutcome {
	return lookupAllOutcomesForType(client, "movie", idProvider, ids...)
}

// lookupAllOutcomesForType runs lookups concurrently for contentType and
// returns each one's answer or error.
func lookupAllOutcomesForType(client *provider.Client, contentType, idProvider string, ids ...string) map[string]metadataOutcome {
	var mu sync.Mutex
	outcomes := make(map[string]metadataOutcome, len(ids))
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{idProvider: id},
				ContentType: contentType,
			})
			mu.Lock()
			outcomes[id] = metadataOutcome{result: result, err: err}
			mu.Unlock()
		})
	}
	wg.Wait()
	synctest.Wait()
	return outcomes
}

// lookupAllErrors runs lookups that are all expected to fail and returns each
// one's error.
func lookupAllErrors(t *testing.T, client *provider.Client, idProvider string, ids ...string) map[string]error {
	t.Helper()

	errs := make(map[string]error, len(ids))
	for id, outcome := range lookupAllOutcomes(client, idProvider, ids...) {
		if outcome.result != nil {
			t.Errorf("GetMetadata(%s) = %+v, want no data", id, outcome.result)
		}
		errs[id] = outcome.err
	}
	return errs
}

func resultIMDB(result *provider.Result) float64 {
	if result == nil {
		return -1
	}
	return result.Ratings.IMDB
}

// TestConcurrentLookupsShareOneBatchRequest is the quota win: lookups that
// arrive together cost one request, and each gets its own title back.
func TestConcurrentLookupsShareOneBatchRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method != http.MethodPost {
				return mockResponse{status: http.StatusTeapot}
			}
			// Answer out of order, to prove correlation is by ID rather than by
			// position.
			return mockResponse{body: "[" +
				movieBody("tt0000003", 3, 3.3) + "," +
				movieBody("tt0000001", 1, 1.1) + "]"}
		})
		client := transport.client("test-key")

		answers := lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003")

		requests := transport.seen()
		if len(requests) != 1 {
			t.Fatalf("made %d requests %+v, want one batch", len(requests), requests)
		}
		batch := requests[0]
		if batch.path != "/imdb/movie/" {
			t.Fatalf("batch path = %q, want /imdb/movie/", batch.path)
		}
		if !strings.Contains(batch.query, "apikey=test-key") {
			t.Fatalf("batch query = %q, want the api key", batch.query)
		}
		if len(batch.ids) != 3 {
			t.Fatalf("batch ids = %v, want the three requested", batch.ids)
		}
		// Keywords are not used, so none are requested.
		if len(batch.appended) != 0 {
			t.Fatalf("append_to_response = %v, want none", batch.appended)
		}

		if got := resultIMDB(answers["tt0000001"]); got != 1.1 {
			t.Fatalf("tt0000001 got rating %v, want its own 1.1", got)
		}
		if got := resultIMDB(answers["tt0000003"]); got != 3.3 {
			t.Fatalf("tt0000003 got rating %v, want its own 3.3", got)
		}
		if answers["tt0000002"] != nil {
			t.Fatalf("tt0000002 = %+v, want no data: MDBList did not answer it", answers["tt0000002"])
		}
	})
}

// TestUnmatchedBatchAnswerFallsBackToSingleLookups: an answer whose ID matches
// no requested one, such as a merged IMDb ID, may be the answer to any
// unanswered ID, so those are looked up singly instead of being recorded as
// unknown titles.
func TestUnmatchedBatchAnswerFallsBackToSingleLookups(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method == http.MethodGet {
				if strings.HasSuffix(req.path, "/tt0000002") {
					return mockResponse{body: movieBody("tt0000002", 2, 2.2)}
				}
				return mockResponse{status: http.StatusNotFound}
			}
			return mockResponse{body: "[" +
				movieBody("tt0000001", 1, 1.1) + "," +
				movieBody("tt9999999", 2, 2.2) + "]"}
		})
		client := transport.client("test-key")

		answers := lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003")

		if got := resultIMDB(answers["tt0000001"]); got != 1.1 {
			t.Fatalf("tt0000001 got rating %v, want 1.1 from the batch", got)
		}
		if got := resultIMDB(answers["tt0000002"]); got != 2.2 {
			t.Fatalf("tt0000002 got rating %v, want 2.2 from its single lookup", got)
		}
		if answers["tt0000003"] != nil {
			t.Fatalf("tt0000003 = %+v, want no data: its single lookup found nothing", answers["tt0000003"])
		}
		// One batch, then one GET per unanswered ID; the matched one is not asked again.
		if requests := transport.seen(); len(requests) != 3 {
			t.Fatalf("made %d requests %+v, want the batch and two single lookups", len(requests), requests)
		}
	})
}

// TestUnmatchedBatchFallbackAbortsOnKeyRejected verifies that a client-wide
// failure during single-lookup fallback stops immediately rather than firing
// doomed requests for every remaining unanswered ID.
func TestUnmatchedBatchFallbackAbortsOnKeyRejected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method == http.MethodGet {
				return mockResponse{status: http.StatusUnauthorized, body: `{"error":"Invalid API key"}`}
			}
			return mockResponse{body: "[" +
				movieBody("tt0000001", 1, 1.1) + "," +
				movieBody("tt9999999", 2, 2.2) + "]"}
		})
		client := transport.client("test-key")

		outcomes := lookupAllOutcomes(client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")

		if outcomes["tt0000001"].err != nil || resultIMDB(outcomes["tt0000001"].result) != 1.1 {
			t.Fatalf("tt0000001 = (%+v, %v), want 1.1 from the batch", outcomes["tt0000001"].result, outcomes["tt0000001"].err)
		}
		for _, id := range []string{"tt0000002", "tt0000003", "tt0000004"} {
			if outcomes[id].result != nil || !errors.Is(outcomes[id].err, provider.ErrKeyRejected) {
				t.Fatalf("%s = (%+v, %v), want ErrKeyRejected", id, outcomes[id].result, outcomes[id].err)
			}
		}
		// One batch plus only the first failed single lookup; the other two unanswered IDs abort immediately.
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests, want 2 (1 batch + 1 single before abort)", got)
		}
	})
}

func TestBatchSendsNumericIDsAsNumbers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		contentType string
		idProvider  string
		wantPath    string
		requestIDs  []string
		body        string
		wantRatings map[string]float64 // -1 means expected nil result
	}{
		{
			name:        "tmdb movie ids",
			contentType: "movie",
			idProvider:  "tmdb",
			wantPath:    "/tmdb/movie/",
			requestIDs:  []string{"578", "1396"},
			body:        "[" + movieBody("tt0000001", 578, 8.1) + "," + movieBody("tt0000002", 1396, 9.5) + "]",
			wantRatings: map[string]float64{"578": 8.1, "1396": 9.5},
		},
		{
			// Answer out of order and omit one ID to prove correlation is by
			// ids.tvdb rather than position.
			name:        "tvdb show ids",
			contentType: "series",
			idProvider:  "tvdb",
			wantPath:    "/tvdb/show/",
			requestIDs:  []string{"81189", "99999", "121361"},
			body:        "[" + showBody("tt0944947", 1399, 121361, 9.2) + "," + showBody("tt0903747", 1396, 81189, 9.5) + "]",
			wantRatings: map[string]float64{"81189": 9.5, "99999": -1, "121361": 9.2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				transport := newScriptedTransport(func(req recordedRequest) mockResponse {
					if req.method != http.MethodPost {
						return mockResponse{status: http.StatusTeapot}
					}
					return mockResponse{body: tt.body}
				})
				client := transport.client("test-key")

				answers := lookupAllForType(t, client, tt.contentType, tt.idProvider, tt.requestIDs...)

				requests := transport.seen()
				if len(requests) != 1 {
					t.Fatalf("made %d requests, want one batch", len(requests))
				}
				if got := requests[0].path; got != tt.wantPath {
					t.Fatalf("batch path = %q, want %q", got, tt.wantPath)
				}
				if got, want := len(requests[0].ids), len(tt.requestIDs); got != want {
					t.Fatalf("batch ids = %v, want %d requested IDs", requests[0].ids, want)
				}
				for _, id := range requests[0].ids {
					if _, ok := id.(float64); !ok {
						t.Fatalf("batch id %v is %T, want a JSON number", id, id)
					}
				}
				for id, want := range tt.wantRatings {
					if got := resultIMDB(answers[id]); got != want {
						t.Fatalf("%s got rating %v, want %v", id, got, want)
					}
				}
			})
		})
	}
}

// TestLoneLookupUsesTheSingleRoute keeps the common case — one refresh at a
// time — on the endpoint the fixture was captured from.
func TestLoneLookupUsesTheSingleRoute(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			return mockResponse{body: movieBody("tt0073195", 578, 8.1)}
		})
		client := transport.client("test-key", provider.WithUserAgent("silo-plugin-metadata-mdblist/1.2.3"))

		answers := lookupAll(t, client, "imdb", "tt0073195")

		requests := transport.seen()
		if len(requests) != 1 || requests[0].method != http.MethodGet {
			t.Fatalf("requests = %+v, want one GET", requests)
		}
		if got, want := requests[0].path, "/imdb/movie/tt0073195"; got != want {
			t.Fatalf("path = %q, want %q", got, want)
		}
		if strings.Contains(requests[0].query, "append_to_response") {
			t.Fatalf("query = %q, want no append_to_response", requests[0].query)
		}
		if got, want := requests[0].accept, "application/json"; got != want {
			t.Fatalf("Accept = %q, want %q", got, want)
		}
		if got, want := requests[0].userAgent, "silo-plugin-metadata-mdblist/1.2.3"; got != want {
			t.Fatalf("User-Agent = %q, want %q", got, want)
		}
		if got := resultIMDB(answers["tt0073195"]); got != 8.1 {
			t.Fatalf("rating = %v, want 8.1", got)
		}
	})
}

func TestDuplicateLookupsShareOneSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			return mockResponse{body: movieBody("tt0073195", 578, 8.1)}
		})
		client := transport.client("test-key")

		var wg sync.WaitGroup
		results := make([]*provider.Result, 3)
		for i := range results {
			wg.Go(func() {
				results[i], _ = client.GetMetadata(context.Background(), provider.Request{
					ExternalIDs: map[string]string{"imdb": "tt0073195"},
					ContentType: "movie",
				})
			})
		}
		wg.Wait()
		synctest.Wait()

		if requests := transport.seen(); len(requests) != 1 || requests[0].method != http.MethodGet {
			t.Fatalf("requests = %+v, want one GET for one distinct ID", requests)
		}
		for i, result := range results {
			if resultIMDB(result) != 8.1 {
				t.Fatalf("caller %d got %+v, want the shared answer", i, result)
			}
		}
	})
}

// TestRejectedBatchFallsBackAndRemembers covers an account or ID form the
// batch endpoint refuses: every lookup is still answered, and the lower limit
// sticks so the next scan does not pay for the refusal again.
func TestRejectedBatchFallsBackAndRemembers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method == http.MethodPost {
				return mockResponse{status: http.StatusBadRequest, body: `{"error":"too many ids"}`}
			}
			id := req.path[strings.LastIndex(req.path, "/")+1:]
			number, _ := strconv.Atoi(strings.TrimPrefix(id, "tt"))
			return mockResponse{body: movieBody(id, number, float64(number))}
		})
		client := transport.client("test-key")

		answers := lookupAll(t, client, "imdb", "tt0000001", "tt0000002")
		for _, id := range []string{"tt0000001", "tt0000002"} {
			if answers[id] == nil {
				t.Fatalf("%s got no answer after the batch was refused", id)
			}
		}

		// First burst: 1 refused POST, then 2 single GETs.
		first := transport.seen()
		var posts, gets int
		for _, req := range first {
			if req.method == http.MethodPost {
				posts++
			} else {
				gets++
			}
		}
		if posts != 1 || gets != 2 {
			t.Fatalf("made %d POST and %d GET, want one refused batch then two singles", posts, gets)
		}

		// Second burst: limit is remembered as 1, so no POST is attempted.
		lookupAll(t, client, "imdb", "tt0000003", "tt0000004")
		second := transport.seen()[len(first):]
		if len(second) != 2 || second[0].method != http.MethodGet || second[1].method != http.MethodGet {
			t.Fatalf("second burst requests = %+v, want two GETs with no refused POST", second)
		}
	})
}

func TestFailedBatchReportsTheOutageWithoutRetrying(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newStaticTransport(http.StatusBadGateway, "")
		client := transport.client("test-key")

		errs := lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003")

		if requests := transport.seen(); len(requests) != 1 {
			t.Fatalf("made %d requests, want the one failed batch and no retries during an outage", len(requests))
		}
		for id, err := range errs {
			if !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("%s error = %v, want ErrUnavailable", id, err)
			}
		}
	})
}

// TestFullQueueSendsBeforeTheWindowEnds keeps a large burst from waiting out
// the window once a batch is as big as it can be.
func TestFullQueueSendsBeforeTheWindowEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method == http.MethodPost && len(req.ids) > 2 {
				return mockResponse{status: http.StatusBadRequest, body: `{"error":"too many ids"}`}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client := transport.client("test-key")

		// Lower the route's learned batch limit to 2 organically.
		lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")

		// Refill the rate limiter burst before timing the full-queue flush.
		time.Sleep(time.Second)

		start := time.Now()
		lookupAll(t, client, "imdb", "tt0000005", "tt0000006")
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("full batch waited %v, want immediate flush before the %v window", elapsed, documentedBatchWindow)
		}
	})
}

// TestCallerCancellationDoesNotStrandOthers checks that one host call giving
// up returns promptly and leaves its batch partners with their answers.
func TestCallerCancellationDoesNotStrandOthers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			return mockResponse{body: "[" + movieBody("tt0000001", 1, 1.1) + "," + movieBody("tt0000002", 2, 2.2) + "]"}
		})
		client := transport.client("test-key")

		ctx, cancel := context.WithCancel(context.Background())
		cancelled := make(chan error, 1)
		go func() {
			_, err := client.GetMetadata(ctx, provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0000001"},
				ContentType: "movie",
			})
			cancelled <- err
		}()
		synctest.Wait()
		cancel()

		if err := <-cancelled; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller got %v, want context.Canceled", err)
		}

		result, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0000002"},
			ContentType: "movie",
		})
		synctest.Wait()
		if err != nil || resultIMDB(result) != 2.2 {
			t.Fatalf("partner got (%+v, %v), want its answer", result, err)
		}
	})
}

// TestBatchSizeRefusalLowersTheLimit: an account that allows at most two IDs
// per batch refuses a batch of four, and both halves then go through. That is
// the evidence the refusal was about size, so the route remembers two.
func TestBatchSizeRefusalLowersTheLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method == http.MethodPost && len(req.ids) > 2 {
				return mockResponse{status: http.StatusBadRequest, body: `{"error":"too many ids"}`}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client := transport.client("test-key")

		answers := lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")
		for id, result := range answers {
			if result == nil {
				t.Fatalf("%s got no answer", id)
			}
		}
		first := transport.seen()
		if len(first) != 3 {
			t.Fatalf("made %d requests, want the refused batch of four and two batches of two", len(first))
		}

		// Subsequent burst of four goes out directly as two batches of two.
		lookupAll(t, client, "imdb", "tt0000005", "tt0000006", "tt0000007", "tt0000008")
		second := transport.seen()[len(first):]
		if len(second) != 2 || len(second[0].ids) != 2 || len(second[1].ids) != 2 {
			t.Fatalf("second burst requests = %+v, want two batches of two", second)
		}
	})
}

// TestLoweredBatchLimitLapses: a lowered limit, possibly from a transient
// refusal, must not keep batching small until the plugin restarts.
func TestLoweredBatchLimitLapses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rejectLarge := true
		var mu sync.Mutex
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			mu.Lock()
			reject := rejectLarge
			mu.Unlock()
			if reject && req.method == http.MethodPost && len(req.ids) > 2 {
				return mockResponse{status: http.StatusBadRequest, body: `{"error":"too many ids"}`}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client := transport.client("test-key")

		// Lower limit to 2.
		lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")

		mu.Lock()
		rejectLarge = false
		mu.Unlock()

		// Just before the 24-hour lapse, a burst of 4 still splits into 2+2.
		time.Sleep(documentedBatchLimitTTL - time.Minute)
		beforeLapse := len(transport.seen())
		lookupAll(t, client, "imdb", "tt0000005", "tt0000006", "tt0000007", "tt0000008")
		if got := transport.seen()[beforeLapse:]; len(got) != 2 {
			t.Fatalf("just before lapse sent %d requests, want 2 batches of 2", len(got))
		}

		// After batchLimitTTL lapses, a burst of 4 goes out as one batch again.
		time.Sleep(2 * time.Minute)
		afterLapse := len(transport.seen())
		lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")
		if got := transport.seen()[afterLapse:]; len(got) != 1 || len(got[0].ids) != 4 {
			t.Fatalf("after lapse sent %+v, want one batch of 4", got)
		}
	})
}

// TestNewAPIKeyResetsBatchLimits: batch size caps belong to the account tier,
// so switching to a different key forgets previously lowered limits.
func TestNewAPIKeyResetsBatchLimits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.apiKey == "free-key" && req.method == http.MethodPost && len(req.ids) > 2 {
				return mockResponse{status: http.StatusBadRequest, body: `{"error":"too many ids"}`}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client := transport.client("free-key")

		lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")
		beforeUpgrade := len(transport.seen())

		// Re-saving the same key keeps the learned limit of two.
		client.SetAPIKey("free-key")
		lookupAll(t, client, "imdb", "tt0000005", "tt0000006", "tt0000007", "tt0000008")
		sameKey := transport.seen()[beforeUpgrade:]
		if len(sameKey) != 2 {
			t.Fatalf("re-saving same key sent %d requests, want 2 batches of 2", len(sameKey))
		}

		// Switching to a supporter key resets the limit so all four go in one POST.
		beforeSwitch := len(transport.seen())
		client.SetAPIKey("supporter-key")
		answers := lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")
		for id, result := range answers {
			if result == nil {
				t.Fatalf("%s got no answer after key upgrade", id)
			}
		}
		afterSwitch := transport.seen()[beforeSwitch:]
		if len(afterSwitch) != 1 || len(afterSwitch[0].ids) != 4 {
			t.Fatalf("after key upgrade sent %+v, want one batch of four", afterSwitch)
		}
	})
}

// TestClearingAPIKeyDuringBatchWindowSendsNoRequest guards against revoking
// the key while single or batched lookups are waiting in the batch window.
func TestClearingAPIKeyDuringBatchWindowSendsNoRequest(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		ids  []string
	}{
		{name: "single lookup", ids: []string{"tt0073195"}},
		{name: "batched lookups", ids: []string{"tt0000001", "tt0000002"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				transport := newStaticTransport(http.StatusOK, movieBody("tt0073195", 578, 8.1))
				client := transport.client("test-key")

				outcomes := make(chan metadataOutcome, len(tt.ids))
				for _, id := range tt.ids {
					go func() {
						result, err := client.GetMetadata(context.Background(), provider.Request{
							ExternalIDs: map[string]string{"imdb": id},
							ContentType: "movie",
						})
						outcomes <- metadataOutcome{result: result, err: err}
					}()
				}

				synctest.Wait()
				client.SetAPIKey("")

				for range tt.ids {
					outcome := <-outcomes
					if outcome.result != nil || !errors.Is(outcome.err, provider.ErrNotConfigured) {
						t.Fatalf("GetMetadata() = (%+v, %v), want (nil, ErrNotConfigured)", outcome.result, outcome.err)
					}
				}
				synctest.Wait()
				if got := len(transport.seen()); got != 0 {
					t.Fatalf("made %d request(s) after clearing key mid-window, want none", got)
				}
			})
		})
	}
}

// TestOneBadIDDoesNotTurnBatchingOff: MDBList refuses any batch containing
// one malformed ID. Every good ID must still be answered, and the route must
// keep batching, because the refusals were never about size.
func TestOneBadIDDoesNotTurnBatchingOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bad = "tt0000004"
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method == http.MethodGet {
				if strings.HasSuffix(req.path, bad) {
					return mockResponse{status: http.StatusBadRequest}
				}
				id := req.path[strings.LastIndex(req.path, "/")+1:]
				return mockResponse{body: movieBody(id, 1, 1)}
			}
			var elements []string
			for _, id := range req.ids {
				if id == bad {
					return mockResponse{status: http.StatusBadRequest}
				}
				elements = append(elements, movieBody(id.(string), 1, 1))
			}
			return mockResponse{body: "[" + strings.Join(elements, ",") + "]"}
		})
		client := transport.client("test-key")

		outcomes := lookupAllOutcomes(client, "imdb", "tt0000001", "tt0000002", "tt0000003", bad)

		for _, id := range []string{"tt0000001", "tt0000002", "tt0000003"} {
			if outcomes[id].result == nil || outcomes[id].err != nil {
				t.Fatalf("%s = (%+v, %v), want its answer", id, outcomes[id].result, outcomes[id].err)
			}
		}
		// The refusal is this title's alone, and says so.
		if outcomes[bad].result != nil || !errors.Is(outcomes[bad].err, provider.ErrUnusableAnswer) {
			t.Fatalf("%s = (%+v, %v), want ErrUnusableAnswer", bad, outcomes[bad].result, outcomes[bad].err)
		}

		// Subsequent burst of four good IDs still goes out as one batch.
		beforeNext := len(transport.seen())
		lookupAll(t, client, "imdb", "tt0000005", "tt0000006", "tt0000007", "tt0000008")
		next := transport.seen()[beforeNext:]
		if len(next) != 1 || len(next[0].ids) != 4 {
			t.Fatalf("next burst requests = %+v, want one batch of four: one bad ID must not shrink the route", next)
		}
	})
}

// TestInBandQuotaErrorOnABatchPausesWithoutSplitting: MDBList can report the
// daily quota as a 200 error object. Splitting that batch would spend a
// request per half for nothing.
func TestInBandQuotaErrorOnABatchPausesWithoutSplitting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		failQuota := true
		var mu sync.Mutex
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			mu.Lock()
			fail := failQuota
			mu.Unlock()
			if fail {
				return mockResponse{body: `{"error":"Daily API limit exceeded!"}`}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client := transport.client("test-key")

		for id, err := range lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003") {
			if !errors.Is(err, provider.ErrQuotaExhausted) {
				t.Fatalf("%s error = %v, want ErrQuotaExhausted", id, err)
			}
		}
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want only the one batch", got)
		}

		// While paused, another lookup spends no request.
		if _, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0000004"},
			ContentType: "movie",
		}); !errors.Is(err, provider.ErrQuotaExhausted) {
			t.Fatalf("paused lookup error = %v, want ErrQuotaExhausted", err)
		}
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests while paused, want 1", got)
		}

		// After the daily reset, batching is still intact (limit was not lowered).
		mu.Lock()
		failQuota = false
		mu.Unlock()
		time.Sleep(24*time.Hour + time.Minute)
		lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003")
		if after := transport.seen()[1:]; len(after) != 1 || len(after[0].ids) != 3 {
			t.Fatalf("after reset sent %+v, want one batch of three", after)
		}
	})
}

// TestInBandErrorOnABatchIsAnOutage: an error object answering a whole batch
// is not about any one title, so every lookup in it reports the outage and
// nothing is split or paused.
func TestInBandErrorOnABatchIsAnOutage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newStaticTransport(http.StatusOK, `{"error":"Something went wrong"}`)
		client := transport.client("test-key")

		for id, err := range lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003") {
			if !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("%s error = %v, want ErrUnavailable", id, err)
			}
		}
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want only the one batch", got)
		}

		// Not paused: a subsequent lookup still reaches MDBList.
		if _, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0000004"},
			ContentType: "movie",
		}); !errors.Is(err, provider.ErrUnusableAnswer) {
			t.Fatalf("follow-up lookup error = %v, want ErrUnusableAnswer", err)
		}
		synctest.Wait()
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests, want 2 (client must not pause on non-limit errors)", got)
		}
	})
}

// TestNonJSONBatch200IsOutageWithoutSplitting guards against an upstream HTML
// error page on HTTP 200 triggering recursive splitting into N requests.
func TestNonJSONBatch200IsOutageWithoutSplitting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newStaticTransport(http.StatusOK, `<html><body>upstream error</body></html>`)
		client := transport.client("test-key")

		for id, err := range lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003") {
			if !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("%s error = %v, want ErrUnavailable", id, err)
			}
		}
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want 1 (non-JSON 200 must not split)", got)
		}
	})
}

// TestBatchElementErrorsAreNotDroppedAsNotFound verifies that malformed
// elements or per-element error objects inside a batch array surface errors
// instead of being silently cached as "title unknown".
func TestBatchElementErrorsAreNotDroppedAsNotFound(t *testing.T) {
	t.Parallel()

	t.Run("per-element error object reports unusable answer for that title only", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newStaticTransport(http.StatusOK, "["+
				movieBody("tt0000001", 1, 8.1)+","+
				`{"ids":{"imdb":"tt0000002"},"error":"title error"}`+"]")
			client := transport.client("test-key")

			outcomes := lookupAllOutcomes(client, "imdb", "tt0000001", "tt0000002")
			if outcomes["tt0000001"].err != nil || resultIMDB(outcomes["tt0000001"].result) != 8.1 {
				t.Fatalf("tt0000001 = (%+v, %v), want valid sibling result", outcomes["tt0000001"].result, outcomes["tt0000001"].err)
			}
			if outcomes["tt0000002"].result != nil || !errors.Is(outcomes["tt0000002"].err, provider.ErrUnusableAnswer) {
				t.Fatalf("tt0000002 = (%+v, %v), want ErrUnusableAnswer", outcomes["tt0000002"].result, outcomes["tt0000002"].err)
			}
		})
	})

	t.Run("per-element error object attributed by tvdb id fails only that show", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newStaticTransport(http.StatusOK, "["+
				showBody("tt0903747", 1396, 81189, 9.5)+","+
				`{"ids":{"tvdb":121361},"error":"title error"}`+"]")
			client := transport.client("test-key")

			outcomes := lookupAllOutcomesForType(client, "series", "tvdb", "81189", "121361")
			if outcomes["81189"].err != nil || resultIMDB(outcomes["81189"].result) != 9.5 {
				t.Fatalf("81189 = (%+v, %v), want valid sibling result", outcomes["81189"].result, outcomes["81189"].err)
			}
			if outcomes["121361"].result != nil || !errors.Is(outcomes["121361"].err, provider.ErrUnusableAnswer) {
				t.Fatalf("121361 = (%+v, %v), want ErrUnusableAnswer", outcomes["121361"].result, outcomes["121361"].err)
			}
		})
	})

	t.Run("unattributable non-object element falls back to single lookup without re-asking answered or explicit not-found siblings", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newScriptedTransport(func(req recordedRequest) mockResponse {
				if req.method == http.MethodGet {
					return mockResponse{body: `[]`}
				}
				return mockResponse{body: "[" +
					movieBody("tt0000001", 1, 8.1) + "," +
					`{"ids":{"imdb":"tt0000003"},"response":false}` + "," +
					`123` + "]"}
			})
			client := transport.client("test-key")

			outcomes := lookupAllOutcomes(client, "imdb", "tt0000001", "tt0000002", "tt0000003")
			if outcomes["tt0000001"].err != nil || resultIMDB(outcomes["tt0000001"].result) != 8.1 {
				t.Fatalf("tt0000001 = (%+v, %v), want valid sibling result", outcomes["tt0000001"].result, outcomes["tt0000001"].err)
			}
			if outcomes["tt0000002"].result != nil || !errors.Is(outcomes["tt0000002"].err, provider.ErrUnusableAnswer) {
				t.Fatalf("tt0000002 = (%+v, %v), want ErrUnusableAnswer", outcomes["tt0000002"].result, outcomes["tt0000002"].err)
			}
			if outcomes["tt0000003"].result != nil || outcomes["tt0000003"].err != nil {
				t.Fatalf("tt0000003 = (%+v, %v), want (nil, nil) for explicit response:false", outcomes["tt0000003"].result, outcomes["tt0000003"].err)
			}
			// Only tt0000002 is looked up singly; tt0000001 and explicit not-found tt0000003 are not re-asked.
			if got := len(transport.seen()); got != 2 {
				t.Fatalf("made %d requests, want 1 batch + 1 single fallback", got)
			}
		})
	})

	t.Run("per-element quota error pauses client and surfaces ErrQuotaExhausted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newStaticTransport(http.StatusOK, "["+
				movieBody("tt0000001", 1, 8.1)+","+
				`{"error":"API request limit reached"}`+"]")
			client := transport.client("test-key")

			outcomes := lookupAllOutcomes(client, "imdb", "tt0000001", "tt0000002")
			if outcomes["tt0000001"].err != nil || resultIMDB(outcomes["tt0000001"].result) != 8.1 {
				t.Fatalf("tt0000001 = (%+v, %v), want valid sibling result", outcomes["tt0000001"].result, outcomes["tt0000001"].err)
			}
			if !errors.Is(outcomes["tt0000002"].err, provider.ErrQuotaExhausted) {
				t.Fatalf("tt0000002 error = %v, want ErrQuotaExhausted", outcomes["tt0000002"].err)
			}
			if _, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0000003"},
				ContentType: "movie",
			}); !errors.Is(err, provider.ErrQuotaExhausted) {
				t.Fatalf("follow-up error = %v, want ErrQuotaExhausted while paused", err)
			}
			if got := len(transport.seen()); got != 1 {
				t.Fatalf("made %d requests, want 1", got)
			}
		})
	})
}

func TestBatch429PausesTheClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			return mockResponse{
				status:  http.StatusTooManyRequests,
				headers: http.Header{"Retry-After": []string{"120"}},
				body:    `{"error":"API rate limit exceeded!"}`,
			}
		})
		client := transport.client("test-key")

		for id, err := range lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002") {
			if !errors.Is(err, provider.ErrQuotaExhausted) {
				t.Fatalf("%s error = %v, want ErrQuotaExhausted", id, err)
			}
		}
		if _, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0000003"},
			ContentType: "movie",
		}); !errors.Is(err, provider.ErrQuotaExhausted) {
			t.Fatalf("paused lookup error = %v, want ErrQuotaExhausted", err)
		}

		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want the one refused batch and nothing while paused", got)
		}
	})
}

// TestBatchMatchesCanonicalStringNumericIDs ensures string TMDB and TVDB IDs in
// batch answers (including leading zeros and whitespace) canonicalize through
// the same External ID rule as requests rather than triggering single
// fallbacks.
func TestBatchMatchesCanonicalStringNumericIDs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		contentType string
		idProvider  string
		body        string
		firstID     string
		firstIMDB   float64
		secondID    string
		secondIMDB  float64
	}{
		{
			name:        "tmdb movie ids",
			contentType: "movie",
			idProvider:  "tmdb",
			body: `[` +
				`{"type":"movie","ids":{"imdb":"tt0073195","tmdb":" 0578 "},"ratings":[{"source":"imdb","value":8.1}]},` +
				`{"type":"movie","ids":{"imdb":"tt0903747","tmdb":"001396"},"ratings":[{"source":"imdb","value":9.5}]` +
				`}]`,
			firstID:    "0578",
			firstIMDB:  8.1,
			secondID:   "1396",
			secondIMDB: 9.5,
		},
		{
			name:        "tvdb show ids",
			contentType: "series",
			idProvider:  "tvdb",
			body: `[` +
				`{"type":"show","ids":{"imdb":"tt0903747","tvdb":" 081189 "},"ratings":[{"source":"imdb","value":9.5}]},` +
				`{"type":"show","ids":{"imdb":"tt0944947","tvdb":"00121361"},"ratings":[{"source":"imdb","value":9.2}]` +
				`}]`,
			firstID:    "081189",
			firstIMDB:  9.5,
			secondID:   "121361",
			secondIMDB: 9.2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				transport := newStaticTransport(http.StatusOK, tt.body)
				client := transport.client("test-key")

				answers := lookupAllForType(t, client, tt.contentType, tt.idProvider, tt.firstID, tt.secondID)
				if got := len(transport.seen()); got != 1 {
					t.Fatalf("made %d requests, want 1 batch with no fallback GETs", got)
				}
				if got := resultIMDB(answers[tt.firstID]); got != tt.firstIMDB {
					t.Fatalf("%s rating = %v, want %v", tt.firstID, got, tt.firstIMDB)
				}
				if got := resultIMDB(answers[tt.secondID]); got != tt.secondIMDB {
					t.Fatalf("%s rating = %v, want %v", tt.secondID, got, tt.secondIMDB)
				}
			})
		})
	}
}

// TestInBandQuotaErrorOnBatchWithMistypedSiblingField verifies that a mistyped
// non-control field inside a non-array 200 error response does not hide an
// in-band quota error.
func TestInBandQuotaErrorOnBatchWithMistypedSiblingField(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newStaticTransport(http.StatusOK, `{"year":"1975","error":"Daily API limit exceeded!"}`)
		client := transport.client("test-key")

		for id, err := range lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002") {
			if !errors.Is(err, provider.ErrQuotaExhausted) {
				t.Fatalf("%s error = %v, want ErrQuotaExhausted", id, err)
			}
		}
		if _, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0000003"},
			ContentType: "movie",
		}); !errors.Is(err, provider.ErrQuotaExhausted) {
			t.Fatalf("follow-up error = %v, want ErrQuotaExhausted while paused", err)
		}
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want 1", got)
		}
	})
}

// TestBatchHalvingAbortsRightHalfOnKeyRejected ensures halving stops
// immediately when the left half hits a client-wide failure such as HTTP 401.
func TestBatchHalvingAbortsRightHalfOnKeyRejected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if len(req.ids) > 2 {
				return mockResponse{status: http.StatusBadRequest, body: `{"error":"too many ids"}`}
			}
			return mockResponse{status: http.StatusUnauthorized, body: `{"error":"Invalid API key"}`}
		})
		client := transport.client("test-key")

		for id, err := range lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004") {
			if !errors.Is(err, provider.ErrKeyRejected) {
				t.Fatalf("%s error = %v, want ErrKeyRejected", id, err)
			}
		}
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests, want 2 (1 rejected batch + 1 unauthorized left half)", got)
		}
	})
}

// TestBatchChunkingAbortsRemainingChunksOnKeyRejected verifies that when a
// queued batch is chunked after a learned limit drop, a client-wide failure in
// an earlier chunk aborts later chunks without sending doomed requests.
func TestBatchChunkingAbortsRemainingChunksOnKeyRejected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		unblockFirst := make(chan struct{})
		firstBatchStarted := make(chan struct{})
		var mu sync.Mutex
		rejectKey := false

		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			mu.Lock()
			unauthorized := rejectKey
			mu.Unlock()
			if unauthorized {
				return mockResponse{status: http.StatusUnauthorized, body: `{"error":"Invalid API key"}`}
			}
			if len(req.ids) > 2 {
				select {
				case <-firstBatchStarted:
				default:
					close(firstBatchStarted)
				}
				<-unblockFirst
				return mockResponse{status: http.StatusBadRequest, body: `{"error":"too many ids"}`}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client := transport.client("test-key")

		// Queue burst 1 of 4; it flushes after the batch window and blocks on
		// the server while still having the full batch limit.
		burst1Done := make(chan map[string]*provider.Result, 1)
		go func() {
			burst1Done <- lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")
		}()
		<-firstBatchStarted

		// Queue burst 2 of 4 while limit is still 100 so all 4 share one queue.
		burst2Done := make(chan map[string]error, 1)
		go func() {
			burst2Done <- lookupAllErrors(t, client, "imdb", "tt0000005", "tt0000006", "tt0000007", "tt0000008")
		}()
		synctest.Wait()

		// Release burst 1 so its halves succeed and lower the route's limit to 2
		// before burst 2's window ends.
		close(unblockFirst)
		<-burst1Done

		mu.Lock()
		rejectKey = true
		mu.Unlock()
		beforeBurst2 := len(transport.seen())

		errs := <-burst2Done
		for id, err := range errs {
			if !errors.Is(err, provider.ErrKeyRejected) {
				t.Fatalf("%s error = %v, want ErrKeyRejected", id, err)
			}
		}
		// Burst 2 is chunked into 2+2, and chunk 1 fails with 401; chunk 2 must
		// abort without sending a second doomed request.
		if got := len(transport.seen()) - beforeBurst2; got != 1 {
			t.Fatalf("burst 2 made %d requests, want 1 (second chunk must abort on ErrKeyRejected)", got)
		}
	})
}

// TestFailedFallbackInHalfDoesNotLowerBatchLimit ensures a batch half whose
// unmatched-answer single fallback fails is not treated as accepted and does
// not falsely lower the route's Batch Limit.
func TestFailedFallbackInHalfDoesNotLowerBatchLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bad = "tt0000002"
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method == http.MethodGet {
				if strings.HasSuffix(req.path, "/"+bad) {
					return mockResponse{status: http.StatusBadRequest}
				}
				id := req.path[strings.LastIndex(req.path, "/")+1:]
				return mockResponse{body: movieBody(id, 1, 1.1)}
			}
			// Simulate batch of 4 failing while a half of 2 containing bad
			// returns an unmatched answer so bad falls back to a failing GET.
			hasBad := false
			for _, id := range req.ids {
				if id == bad {
					hasBad = true
				}
			}
			if hasBad && len(req.ids) > 2 {
				return mockResponse{status: http.StatusBadRequest}
			}
			if hasBad {
				var elements []string
				for _, id := range req.ids {
					if id == bad {
						elements = append(elements, movieBody("tt9999999", 9999, 9.9))
						continue
					}
					elements = append(elements, movieBody(id.(string), 1, 1.1))
				}
				return mockResponse{body: "[" + strings.Join(elements, ",") + "]"}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client := transport.client("test-key")

		outcomes := lookupAllOutcomes(client, "imdb", "tt0000001", bad, "tt0000003", "tt0000004")
		if outcomes[bad].result != nil || !errors.Is(outcomes[bad].err, provider.ErrUnusableAnswer) {
			t.Fatalf("%s = (%+v, %v), want ErrUnusableAnswer", bad, outcomes[bad].result, outcomes[bad].err)
		}
		for _, id := range []string{"tt0000001", "tt0000003", "tt0000004"} {
			if outcomes[id].err != nil || outcomes[id].result == nil {
				t.Fatalf("%s = (%+v, %v), want valid answer", id, outcomes[id].result, outcomes[id].err)
			}
		}

		// Subsequent burst of 4 good IDs must still go out as one batch of 4.
		beforeNext := len(transport.seen())
		lookupAll(t, client, "imdb", "tt0000005", "tt0000006", "tt0000007", "tt0000008")
		next := transport.seen()[beforeNext:]
		if len(next) != 1 || len(next[0].ids) != 4 {
			t.Fatalf("next burst requests = %+v, want one batch of 4", next)
		}
	})
}

// TestUnmatchedTVDBBatchAnswerFallsBackToSingleLookups verifies that an
// unmatchable ids.tvdb (including mistyped or unknown values) in a TVDB batch
// falls back to single GET /tvdb/show/{id} lookups only for unanswered IDs.
func TestUnmatchedTVDBBatchAnswerFallsBackToSingleLookups(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.method == http.MethodGet {
				if req.path == "/tvdb/show/121361" {
					return mockResponse{body: showBody("tt0944947", 1399, 121361, 9.2)}
				}
				return mockResponse{status: http.StatusNotFound}
			}
			return mockResponse{body: "[" +
				showBody("tt0903747", 1396, 81189, 9.5) + "," +
				`{"type":"show","ids":{"tvdb":true},"ratings":[{"source":"imdb","value":9.2}]},` +
				`{"ids":{"tvdb":99999},"response":false}` + "]"}
		})
		client := transport.client("test-key")

		answers := lookupAllForType(t, client, "series", "tvdb", "81189", "121361", "99999")

		if got := resultIMDB(answers["81189"]); got != 9.5 {
			t.Fatalf("81189 rating = %v, want 9.5 from batch", got)
		}
		if got := resultIMDB(answers["121361"]); got != 9.2 {
			t.Fatalf("121361 rating = %v, want 9.2 from single fallback", got)
		}
		if answers["99999"] != nil {
			t.Fatalf("99999 = %+v, want nil for explicit response:false", answers["99999"])
		}
		requests := transport.seen()
		if len(requests) != 2 {
			t.Fatalf("made %d requests %+v, want 1 batch POST and 1 fallback GET", len(requests), requests)
		}
		if requests[1].method != http.MethodGet || requests[1].path != "/tvdb/show/121361" {
			t.Fatalf("fallback request = %s %s, want GET /tvdb/show/121361", requests[1].method, requests[1].path)
		}
	})
}

// TestTVDBAndTMDBShowLookupsUseSeparateBatchRoutes ensures concurrent series
// lookups using TMDB and TVDB IDs batch separately on their own routes.
func TestTVDBAndTMDBShowLookupsUseSeparateBatchRoutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			switch req.path {
			case "/tmdb/show/":
				return mockResponse{body: "[" +
					showBody("tt0903747", 1396, 81189, 9.5) + "," +
					showBody("tt0944947", 1399, 121361, 9.2) + "]"}
			case "/tvdb/show/":
				return mockResponse{body: "[" +
					showBody("tt0411008", 4607, 73739, 8.3) + "," +
					showBody("tt0306414", 1438, 79126, 9.3) + "]"}
			default:
				return mockResponse{status: http.StatusNotFound}
			}
		})
		client := transport.client("test-key")

		type lookupCase struct {
			idProvider string
			id         string
			wantIMDB   float64
		}
		cases := []lookupCase{
			{idProvider: "tmdb", id: "1396", wantIMDB: 9.5},
			{idProvider: "tmdb", id: "1399", wantIMDB: 9.2},
			{idProvider: "tvdb", id: "73739", wantIMDB: 8.3},
			{idProvider: "tvdb", id: "79126", wantIMDB: 9.3},
		}

		results := make([]*provider.Result, len(cases))
		errs := make([]error, len(cases))
		var wg sync.WaitGroup
		for i, tc := range cases {
			wg.Go(func() {
				results[i], errs[i] = client.GetMetadata(context.Background(), provider.Request{
					ExternalIDs: map[string]string{tc.idProvider: tc.id},
					ContentType: "series",
				})
			})
		}
		wg.Wait()
		synctest.Wait()

		for i, tc := range cases {
			if errs[i] != nil {
				t.Fatalf("%s %s returned error: %v", tc.idProvider, tc.id, errs[i])
			}
			if got := resultIMDB(results[i]); got != tc.wantIMDB {
				t.Fatalf("%s %s rating = %v, want %v", tc.idProvider, tc.id, got, tc.wantIMDB)
			}
		}

		requests := transport.seen()
		if len(requests) != 2 {
			t.Fatalf("made %d requests %+v, want 2 separate route batches", len(requests), requests)
		}
		paths := map[string]bool{}
		for _, req := range requests {
			if req.method != http.MethodPost {
				t.Fatalf("request %+v was not POST", req)
			}
			paths[req.path] = true
		}
		if !paths["/tmdb/show/"] || !paths["/tvdb/show/"] {
			t.Fatalf("batch paths = %v, want /tmdb/show/ and /tvdb/show/", paths)
		}
	})
}

func TestKeyChangeDuringHalvingDiscardsOldBatchLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var client *provider.Client
		halves := 0
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.apiKey == "old-key" {
				if len(req.ids) > 2 {
					return mockResponse{status: http.StatusRequestEntityTooLarge}
				}
				halves++
				if halves == 2 {
					client.SetAPIKey("new-key")
				}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client = transport.client("old-key")
		lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")
		before := len(transport.seen())
		if before != 3 {
			t.Fatalf("made %d requests, want a refusal and two halves", before)
		}
		lookupAll(t, client, "imdb", "tt0000005", "tt0000006", "tt0000007", "tt0000008")
		got := transport.seen()[before:]
		if len(got) != 1 || got[0].apiKey != "new-key" || len(got[0].ids) != 4 {
			t.Fatalf("made %d requests, want one batch of four with the new key", len(got))
		}
	})
}

func TestKeyErrorDuringBatchRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status  int
		wantErr error
	}{
		{http.StatusTooManyRequests, provider.ErrQuotaExhausted},
		{http.StatusUnauthorized, provider.ErrKeyRejected},
		{http.StatusForbidden, provider.ErrKeyRejected},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			testKeyErrorDuringBatchRetries(t, tc.status, tc.wantErr)
			t.Run("remaining chunks", func(t *testing.T) { testRemainingChunks(t, tc.status, tc.wantErr) })
		})
	}
}

func testKeyErrorDuringBatchRetries(t *testing.T, status int, wantErr error) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		batch  mockResponse
		rotate bool
	}{
		{name: "same key stops retries", batch: mockResponse{status: http.StatusRequestEntityTooLarge}},
		{name: "remaining half", batch: mockResponse{status: http.StatusRequestEntityTooLarge}, rotate: true},
		{name: "remaining fallback", batch: mockResponse{body: "[" + movieBody("tt9999999", 9, 9) + "]"}, rotate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var client *provider.Client
				transport := newScriptedTransport(func(req recordedRequest) mockResponse {
					if req.method == http.MethodPost {
						return tc.batch
					}
					if req.apiKey == "old-key" {
						if tc.rotate {
							client.SetAPIKey("new-key")
						}
						return mockResponse{status: status}
					}
					return mockResponse{body: movieBody(path.Base(req.path), 1, 8.1)}
				})
				client = transport.client("old-key")
				outcomes := lookupAllOutcomes(client, "imdb", "tt0000001", "tt0000002")
				requests := transport.seen()
				want := 2
				if tc.rotate {
					want = 3
				}
				if len(requests) != want {
					t.Fatalf("made %d requests, want %d", len(requests), want)
				}
				failed := path.Base(requests[1].path)
				for id, outcome := range outcomes {
					if !tc.rotate || id == failed {
						if !errors.Is(outcome.err, wantErr) {
							t.Fatalf("%s error = %v, want %v", id, outcome.err, wantErr)
						}
					} else if requests[2].apiKey != "new-key" || outcome.err != nil || resultIMDB(outcome.result) != 8.1 {
						t.Fatalf("%s did not get an answer with the new key", id)
					}
				}
			})
		})
	}
}

func testRemainingChunks(t *testing.T, status int, wantErr error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		var client *provider.Client
		started, resume := make(chan struct{}), make(chan struct{})
		var transport *mockTransport
		transport = newScriptedTransport(func(req recordedRequest) mockResponse {
			switch len(transport.seen()) {
			case 1:
				close(started)
				<-resume
				return mockResponse{status: http.StatusRequestEntityTooLarge}
			case 4: // First chunk after the two successful halves.
				client.SetAPIKey("new-key")
				return mockResponse{status: status}
			}
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		client = transport.client("old-key")

		// Lower the limit to two while the next four IDs are already queued.
		done := make(chan struct{})
		go func() {
			defer close(done)
			lookupAll(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003", "tt0000004")
		}()
		<-started
		results := make(chan map[string]metadataOutcome, 1)
		go func() {
			results <- lookupAllOutcomes(client, "imdb", "tt0000005", "tt0000006", "tt0000007", "tt0000008")
		}()
		synctest.Wait()
		close(resume)
		<-done
		outcomes := <-results
		requests := transport.seen()
		if len(requests) != 5 || len(requests[3].ids) != 2 || len(requests[4].ids) != 2 || requests[4].apiKey != "new-key" {
			t.Fatalf("made %d requests, want the initial three followed by two chunks on different keys", len(requests))
		}
		for _, id := range requests[3].ids {
			if !errors.Is(outcomes[id.(string)].err, wantErr) {
				t.Fatalf("%s did not get the old key's error %v", id, wantErr)
			}
		}
		for _, id := range requests[4].ids {
			if got := outcomes[id.(string)]; got.err != nil || got.result == nil {
				t.Fatalf("%s did not get an answer with the new key", id)
			}
		}
	})
}

// TestBatchCarriesTheDocumentedMaximum checks that a bulk enrichment page of
// 200 titles, the most MDBList's schema allows, costs one request.
func TestBatchCarriesTheDocumentedMaximum(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			return mockResponse{body: batchMovieBodies(req.ids)}
		})
		ids := make([]string, 200)
		for i := range ids {
			ids[i] = fmt.Sprintf("tt%07d", i+1)
		}

		start := time.Now()
		lookupAll(t, transport.client("test-key"), "imdb", ids...)
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("full batch waited %v, want an immediate flush", elapsed)
		}
		seen := transport.seen()
		if len(seen) != 1 || len(seen[0].ids) != len(ids) {
			t.Fatalf("made %d requests, want one with %d IDs", len(seen), len(ids))
		}
	})
}

// TestHungRequestsTimeOut checks how long a silent MDBList can hold a lookup:
// a batch gets longer than one title, but both end before Silo's 30s deadline.
func TestHungRequestsTimeOut(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		ids  []string
		want time.Duration
	}{
		{name: "one title", ids: []string{"tt0000001"}, want: 15 * time.Second},
		{name: "batch", ids: []string{"tt0000001", "tt0000002"}, want: 25 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				client := provider.NewClient(provider.WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					<-r.Context().Done()
					return nil, r.Context().Err()
				})))
				client.SetAPIKey("test-key")

				start := time.Now()
				for id, err := range lookupAllErrors(t, client, "imdb", tt.ids...) {
					if !errors.Is(err, provider.ErrUnavailable) {
						t.Errorf("%s error = %v, want ErrUnavailable", id, err)
					}
				}
				if elapsed := time.Since(start) - documentedIdleWindow; elapsed != tt.want {
					t.Fatalf("lookup gave up after %v, want %v", elapsed, tt.want)
				}
			})
		})
	}
}

// TestIdleRouteWaitsBriefly checks the two batch windows: a title refreshed on
// its own barely waits, while lookups that keep arriving get the full window,
// so a library scan still shares its requests.
func TestIdleRouteWaitsBriefly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			return mockResponse{body: movieBody("tt0000001", 1, 8.1)}
		})
		client := transport.client("test-key")

		for _, step := range []struct {
			name  string
			pause time.Duration
			want  time.Duration
		}{
			{name: "first lookup", want: documentedIdleWindow},
			{name: "lookup soon after", pause: 4 * time.Second, want: documentedBatchWindow},
			{name: "lookup after an idle spell", pause: 5 * time.Second, want: documentedIdleWindow},
		} {
			time.Sleep(step.pause)
			start := time.Now()
			lookupAll(t, client, "imdb", "tt0000001")
			if elapsed := time.Since(start); elapsed != step.want {
				t.Errorf("%s waited %v, want %v", step.name, elapsed, step.want)
			}
		}
	})
}
