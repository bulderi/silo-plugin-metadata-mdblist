package provider_test

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Silo-Server/silo-plugin-metadata-mdblist/provider"
)

// lookupOne looks up Jaws by IMDb ID. A spent quota is an expected answer in
// these tests and comes back as a nil result; any other error fails the test.
func lookupOne(t *testing.T, client *provider.Client) *provider.Result {
	t.Helper()
	result, err := client.GetMetadata(context.Background(), provider.Request{
		ExternalIDs: map[string]string{"imdb": "tt0073195"},
		ContentType: "movie",
	})
	synctest.Wait()
	if err != nil && !errors.Is(err, provider.ErrQuotaExhausted) {
		t.Fatalf("GetMetadata() returned error: %v", err)
	}
	return result
}

// TestQuota429PausesUntilRetryAfter is the "downgraded key" case: once MDBList
// says the quota is spent, the rest of a scan costs no requests until the
// time it names.
func TestQuota429PausesUntilRetryAfter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var limited bool
		var mu sync.Mutex
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			mu.Lock()
			defer mu.Unlock()
			if !limited {
				limited = true
				return mockResponse{
					status:  http.StatusTooManyRequests,
					headers: http.Header{"Retry-After": []string{"600"}},
					body:    `{"error":"API rate limit exceeded!"}`,
				}
			}
			return mockResponse{body: movieBody("tt0073195", 578, 8.1)}
		})
		client := transport.client("test-key")

		for i := range 4 {
			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if result != nil || !errors.Is(err, provider.ErrQuotaExhausted) {
				t.Fatalf("lookup %d = (%+v, %v), want ErrQuotaExhausted", i, result, err)
			}
		}
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests while paused, want only the one that was refused", got)
		}

		time.Sleep(601 * time.Second)
		if result := lookupOne(t, client); resultIMDB(result) != 8.1 {
			t.Fatalf("after Retry-After got %+v, want the title", result)
		}
	})
}

func TestDaily429WithoutRetryAfterPausesUntilUTCMidnight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// Move bubble clock from 00:00 UTC to 18:30 UTC.
		time.Sleep(18*time.Hour + 30*time.Minute)

		transport := newStaticTransport(http.StatusTooManyRequests, `{"error":"Daily API limit exceeded!"}`)
		client := transport.client("test-key")

		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want 1", got)
		}

		// Just before UTC midnight (23:59): still paused.
		time.Sleep(5*time.Hour + 28*time.Minute)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests before UTC midnight, want 1", got)
		}

		// Past UTC midnight (00:01): pause expires and requests resume.
		time.Sleep(2 * time.Minute)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests after UTC midnight, want 2", got)
		}
	})
}

// TestLastRequestOfTheDayPausesPreemptively uses the quota headers on a
// successful answer, so the request after the last one is never sent.
func TestLastRequestOfTheDayPausesPreemptively(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		reset := time.Now().Add(time.Hour)
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			headers := make(http.Header)
			headers.Set("X-RateLimit-Limit", "1000")
			headers.Set("X-RateLimit-Remaining", "0")
			headers.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			return mockResponse{
				headers: headers,
				body:    movieBody("tt0073195", 578, 8.1),
			}
		})
		client := transport.client("test-key")

		if result := lookupOne(t, client); resultIMDB(result) != 8.1 {
			t.Fatalf("last request of the day got %+v, want its answer", result)
		}
		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want none after the quota ran out", got)
		}

		time.Sleep(time.Hour + time.Second)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests, want requests to resume after the reset", got)
		}
	})
}

// TestNewAPIKeyLiftsThePause: the quota belongs to the account, so pasting a
// different key must not inherit the old key's pause.
func TestNewAPIKeyLiftsThePause(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if req.apiKey == "test-key" {
				return mockResponse{
					status:  http.StatusTooManyRequests,
					headers: http.Header{"Retry-After": []string{"3600"}},
				}
			}
			return mockResponse{body: movieBody("tt0073195", 578, 8.1)}
		})
		client := transport.client("test-key")

		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want 1", got)
		}

		// Re-saving the same key keeps the pause active.
		client.SetAPIKey("test-key")
		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("re-saving the same key lifted the pause (%d requests)", got)
		}

		// A different key lifts the pause immediately.
		client.SetAPIKey("another-key")
		if result := lookupOne(t, client); resultIMDB(result) != 8.1 {
			t.Fatalf("new key got %+v, want immediate answer", result)
		}
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests, want 2 after key change", got)
		}
	})
}

func TestPauseIsCappedAgainstBogusHeaders(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			return mockResponse{
				status:  http.StatusTooManyRequests,
				headers: http.Header{"Retry-After": []string{"99999999"}},
			}
		})
		client := transport.client("test-key")

		lookupOne(t, client)

		// Still paused just before the 25-hour cap.
		time.Sleep(documentedMaxCooldown - time.Minute)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests before cap expired, want 1", got)
		}

		// Resumes once the 25-hour cap passes, ignoring the 3-year Retry-After.
		time.Sleep(2 * time.Minute)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests after max cooldown, want 2", got)
		}
	})
}

func TestTransportErrorRedactsAPIKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			return mockResponse{err: errors.New(`timeout contacting endpoint`)}
		})
		client := transport.client("super-secret-key")

		_, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0073195"},
			ContentType: "movie",
		})
		synctest.Wait()
		if !errors.Is(err, provider.ErrUnavailable) {
			t.Fatalf("GetMetadata() error = %v, want ErrUnavailable", err)
		}
		if strings.Contains(err.Error(), "super-secret-key") {
			t.Fatalf("error leaked API key: %v", err)
		}
		if !strings.Contains(err.Error(), "apikey=REDACTED") {
			t.Fatalf("error = %v, want apikey=REDACTED", err)
		}
	})
}

// TestTransportErrorRedactsEveryEmbeddedAPIKey ensures multiple apikey query
// parameters in a single transport error (such as a redirect chain) are all
// redacted through Client.GetMetadata.
func TestTransportErrorRedactsEveryEmbeddedAPIKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			return mockResponse{
				err: errors.New(`redirect from 'https://api.mdblist.com/a?apikey=secret1&foo=bar' to 'https://other.example/b?apikey=secret2'`),
			}
		})
		client := transport.client("secret0")

		_, err := client.GetMetadata(context.Background(), provider.Request{
			ExternalIDs: map[string]string{"imdb": "tt0073195"},
			ContentType: "movie",
		})
		synctest.Wait()
		if !errors.Is(err, provider.ErrUnavailable) {
			t.Fatalf("GetMetadata() error = %v, want ErrUnavailable", err)
		}
		msg := err.Error()
		for _, secret := range []string{"secret0", "secret1", "secret2"} {
			if strings.Contains(msg, secret) {
				t.Fatalf("error leaked %q: %s", secret, msg)
			}
		}
		if got := strings.Count(msg, "apikey=REDACTED"); got < 3 {
			t.Fatalf("error redacted %d key(s), want at least 3: %s", got, msg)
		}
	})
}

func TestRedirectPolicyKeepsRequestsOnMDBList(t *testing.T) {
	t.Parallel()

	t.Run("cross-host redirect is refused without leaking the key", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newScriptedTransport(func(recordedRequest) mockResponse {
				return mockResponse{
					status:  http.StatusFound,
					headers: http.Header{"Location": []string{"https://evil.example/steal?apikey=super-secret-key"}},
				}
			})
			client := transport.client("super-secret-key")

			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if result != nil || !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("GetMetadata() = (%+v, %v), want (nil, ErrUnavailable)", result, err)
			}
			if strings.Contains(err.Error(), "super-secret-key") {
				t.Fatalf("redirect error leaked API key: %v", err)
			}
			if got := len(transport.seen()); got != 1 {
				t.Fatalf("made %d requests, want 1 (must not follow off-host redirect)", got)
			}
		})
	})

	t.Run("https downgrade on the same host is refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newScriptedTransport(func(recordedRequest) mockResponse {
				return mockResponse{
					status:  http.StatusFound,
					headers: http.Header{"Location": []string{"http://api.mdblist.com/imdb/movie/tt0073195?apikey=super-secret-key"}},
				}
			})
			client := transport.client("super-secret-key")

			if _, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			}); !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnavailable", err)
			}
			synctest.Wait()
			if got := len(transport.seen()); got != 1 {
				t.Fatalf("made %d requests, want 1 (must not follow http downgrade)", got)
			}
		})
	})

	t.Run("same-host https redirect is allowed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newScriptedTransport(func(req recordedRequest) mockResponse {
				if req.path == "/imdb/movie/tt0073195" {
					return mockResponse{
						status:  http.StatusMovedPermanently,
						headers: http.Header{"Location": []string{"https://api.mdblist.com/imdb/movie/tt0073195/?apikey=test-key"}},
					}
				}
				return mockResponse{body: movieBody("tt0073195", 578, 8.1)}
			})
			client := transport.client("test-key")

			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if err != nil || resultIMDB(result) != 8.1 {
				t.Fatalf("GetMetadata() = (%+v, %v), want IMDb 8.1", result, err)
			}
			if got := len(transport.seen()); got != 2 {
				t.Fatalf("made %d requests, want 2", got)
			}
		})
	})
}

// TestInBandQuotaErrorOnASingleLookupPauses covers the 200 error body on the
// single-title route.
func TestInBandQuotaErrorOnASingleLookupPauses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newStaticTransport(http.StatusOK, `{"error":"API request limit reached"}`)
		client := transport.client("test-key")

		lookupOne(t, client)
		lookupOne(t, client)

		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want none after the in-band quota error", got)
		}
	})
}

func TestRetryAfterAcceptsAnHTTPDate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		resume := time.Now().UTC().Add(2 * time.Hour)
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			headers := make(http.Header)
			headers.Set("Retry-After", resume.Format(http.TimeFormat))
			return mockResponse{
				status:  http.StatusTooManyRequests,
				headers: headers,
				body:    `{"error":"API rate limit exceeded!"}`,
			}
		})
		client := transport.client("test-key")

		lookupOne(t, client)

		// Still paused before the HTTP date.
		time.Sleep(time.Hour + 58*time.Minute)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests before HTTP-date Retry-After, want 1", got)
		}

		// Resumes once the HTTP date passes.
		time.Sleep(3 * time.Minute)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests after HTTP-date Retry-After, want 2", got)
		}
	})
}

// TestRateLimiterPacesConcurrentRoutes verifies that requests beyond the
// client-side burst of three wait for the three-per-second rate limiter.
func TestRateLimiterPacesConcurrentRoutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			if strings.Contains(req.path, "/show/") {
				return mockResponse{body: `{"type":"show","certification":"TV-MA"}`}
			}
			return mockResponse{body: movieBody("tt0073195", 578, 8.1)}
		})
		client := transport.client("test-key")

		// Four distinct routes flush simultaneously after one batch window.
		start := time.Now()
		reqs := []provider.Request{
			{ExternalIDs: map[string]string{"imdb": "tt0073195"}, ContentType: "movie"},
			{ExternalIDs: map[string]string{"tmdb": "578"}, ContentType: "movie"},
			{ExternalIDs: map[string]string{"imdb": "tt0903747"}, ContentType: "series"},
			{ExternalIDs: map[string]string{"tmdb": "1396"}, ContentType: "series"},
		}
		var wg sync.WaitGroup
		for _, req := range reqs {
			wg.Go(func() {
				if _, err := client.GetMetadata(context.Background(), req); err != nil {
					t.Errorf("GetMetadata(%+v) returned error: %v", req, err)
				}
			})
		}
		wg.Wait()
		synctest.Wait()

		seen := transport.seen()
		if len(seen) != 4 {
			t.Fatalf("made %d requests, want 4", len(seen))
		}
		// First three fire on the initial burst at +documentedBatchWindow; the
		// fourth waits ~333ms for the next token at 3 req/s.
		fourthDelay := seen[3].at.Sub(start) - documentedBatchWindow
		if fourthDelay < 300*time.Millisecond {
			t.Fatalf("fourth request waited %v past batch flush, want >= 300ms rate-limiter pacing", fourthDelay)
		}
	})
}

func TestInFlightResponseCannotPauseNewKey(t *testing.T) {
	t.Parallel()
	for _, rotation := range []struct {
		name string
		keys []string
	}{
		{"replace", []string{"new-key"}},
		{"replace and restore", []string{"new-key", "old-key"}},
		{"clear and restore", []string{"", "old-key"}},
	} {
		t.Run(rotation.name, func(t *testing.T) {
			testInFlightQuotaResponses(t, rotation.keys)
		})
	}
}

func testInFlightQuotaResponses(t *testing.T, keys []string) {
	t.Helper()
	const limit = `{"error":"API request limit reached"}`
	headers := http.Header{
		"X-Ratelimit-Remaining": {"0"},
		"X-Ratelimit-Reset":     {"4102444800"},
	}
	for _, tc := range []struct {
		name     string
		response mockResponse
		batch    bool
		wantErr  error
	}{
		{name: "headers", response: mockResponse{body: movieBody("tt0000001", 1, 8.1), headers: headers}},
		{name: "batch headers", batch: true, response: mockResponse{body: "[" + movieBody("tt0000001", 1, 8.1) + "]", headers: headers}},
		{name: "401 headers", response: mockResponse{status: http.StatusUnauthorized, headers: headers}, wantErr: provider.ErrKeyRejected},
		{name: "batch 401 headers", batch: true, response: mockResponse{status: http.StatusUnauthorized, headers: headers}, wantErr: provider.ErrKeyRejected},
		{name: "500 headers", response: mockResponse{status: http.StatusInternalServerError, headers: headers}, wantErr: provider.ErrUnavailable},
		{name: "batch 500 headers", batch: true, response: mockResponse{status: http.StatusInternalServerError, headers: headers}, wantErr: provider.ErrUnavailable},
		{name: "429", response: mockResponse{status: http.StatusTooManyRequests}, wantErr: provider.ErrQuotaExhausted},
		{name: "batch 429", batch: true, response: mockResponse{status: http.StatusTooManyRequests}, wantErr: provider.ErrQuotaExhausted},
		{name: "single error", response: mockResponse{body: limit}, wantErr: provider.ErrQuotaExhausted},
		{name: "batch error", batch: true, response: mockResponse{body: limit}, wantErr: provider.ErrQuotaExhausted},
		{name: "matched error", batch: true, response: mockResponse{body: `[{"ids":{"imdb":"tt0000001"},"error":"API request limit reached"}]`}, wantErr: provider.ErrQuotaExhausted},
		{name: "unmatched error", batch: true, response: mockResponse{body: "[" + limit + "]"}, wantErr: provider.ErrQuotaExhausted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var client *provider.Client
				var transport *mockTransport
				transport = newScriptedTransport(func(recordedRequest) mockResponse {
					if len(transport.seen()) == 1 {
						for _, key := range keys {
							client.SetAPIKey(key)
						}
						return tc.response
					}
					return mockResponse{body: movieBody("tt0000003", 3, 8.2)}
				})
				client = transport.client("old-key")
				ids := []string{"tt0000001"}
				if tc.batch {
					ids = append(ids, "tt0000002")
				}
				first := lookupAllOutcomes(client, "imdb", ids...)[ids[0]]
				if !errors.Is(first.err, tc.wantErr) {
					t.Fatalf("old key error = %v, want %v", first.err, tc.wantErr)
				}
				if tc.wantErr == nil && resultIMDB(first.result) != 8.1 {
					t.Fatalf("last successful lookup = %+v", first)
				}
				next := lookupAllOutcomes(client, "imdb", "tt0000003")["tt0000003"]
				if next.err != nil || resultIMDB(next.result) != 8.2 {
					t.Fatalf("new key lookup = (%+v, %v), want immediate answer", next.result, next.err)
				}
				requests := transport.seen()
				if len(requests) != 2 || requests[1].apiKey != keys[len(keys)-1] {
					t.Fatal("expected one follow-up request with the current key")
				}
			})
		})
	}
}

// This test captures the process-wide logger and must run serially.
func TestLateQuotaFailureIsLoggedWithoutPausing(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var logs strings.Builder
			defer log.SetOutput(log.Writer())
			log.SetOutput(&logs)
			synctest.Test(t, func(t *testing.T) {
				var client *provider.Client
				transport := newScriptedTransport(func(recordedRequest) mockResponse {
					client.SetAPIKey("new-key")
					return mockResponse{status: status, body: `{"error":"Daily limit reached for old-key"}`}
				})
				client = transport.client("old-key")
				outcome := lookupAllOutcomes(client, "imdb", "tt0000001")["tt0000001"]
				if !errors.Is(outcome.err, provider.ErrQuotaExhausted) {
					t.Fatalf("got %v, want ErrQuotaExhausted", outcome.err)
				}
			})
			got := logs.String()
			if !strings.Contains(got, "rate limited") || strings.Contains(got, "pausing") ||
				strings.Contains(got, "old-key") || strings.Contains(got, "new-key") {
				t.Fatalf("expected a safe rate limit log without a pause announcement, got %q", got)
			}
		})
	}
}

// Capture the global logger serially. Two batches share the same retired key,
// but each failed HTTP request should produce one log entry.
func TestLateQuotaFailuresLogOncePerBatch(t *testing.T) {
	var logs strings.Builder
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		resume := make(chan struct{})
		transport := newScriptedTransport(func(req recordedRequest) mockResponse {
			started <- struct{}{}
			<-resume
			return mockResponse{body: `[{"ids":{"imdb":"` + req.ids[0].(string) + `"},"error":"Daily limit reached"},{"error":"Daily limit reached"}]`}
		})
		client := transport.client("old-key")
		results := make(chan map[string]metadataOutcome, 2)
		for _, ids := range [][]string{{"tt0000001", "tt0000002"}, {"tt0000003", "tt0000004"}} {
			go func() { results <- lookupAllOutcomes(client, "imdb", ids...) }()
			<-started
		}
		client.SetAPIKey("new-key")

		for range 2 {
			resume <- struct{}{}
			for id, outcome := range <-results {
				if !errors.Is(outcome.err, provider.ErrQuotaExhausted) {
					t.Fatalf("%s error = %v, want ErrQuotaExhausted", id, outcome.err)
				}
			}
		}
	})
	if got := strings.Count(logs.String(), "rate limited"); got != 2 {
		t.Fatalf("got %d rate limit logs, want one per batch (2)", got)
	}
}

// Advance the synthetic clock between log writes, as processing a batch takes
// time in production even when all its entries report the same limit.
type slowQuotaLog struct {
	strings.Builder
}

func (l *slowQuotaLog) Write(p []byte) (int, error) {
	time.Sleep(time.Millisecond)
	return l.Builder.Write(p)
}

func TestCurrentKeyLogsOnePausePerBatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		last  string
		pause time.Duration
	}{
		{"repeated burst limit", "API request limit reached", time.Minute},
		{"longer daily limit", "Daily limit reached", 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs slowQuotaLog
				defer log.SetOutput(log.Writer())
				log.SetOutput(&logs)
				body := `[{"ids":{"imdb":"tt0000001"},"error":"API request limit reached"},` +
					`{"error":"API request limit reached"},{"error":"` + tc.last + `"}]`
				transport := newScriptedTransport(func(req recordedRequest) mockResponse {
					if req.method == http.MethodGet {
						return mockResponse{body: movieBody("tt0073195", 1, 8.1)}
					}
					return mockResponse{body: body}
				})
				client := transport.client("test-key")
				for id, err := range lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002", "tt0000003") {
					if !errors.Is(err, provider.ErrQuotaExhausted) {
						t.Fatalf("%s error = %v, want ErrQuotaExhausted", id, err)
					}
				}
				if got := strings.Count(logs.String(), "pausing requests until"); got != 1 {
					t.Fatalf("got %d pause logs, want one", got)
				}
				time.Sleep(tc.pause - time.Second)
				lookupOne(t, client)
				if got := len(transport.seen()); got != 1 {
					t.Fatalf("made %d requests before the longest pause expired, want 1", got)
				}
				time.Sleep(time.Second)
				if resultIMDB(lookupOne(t, client)) != 8.1 {
					t.Fatal("lookups did not resume after the pause expired")
				}
			})
		})
	}
}
