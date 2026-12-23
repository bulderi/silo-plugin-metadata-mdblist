package provider_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Silo-Server/silo-plugin-metadata-mdblist/provider"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// countingPadReader streams prefix followed by repeating padByte up to total
// bytes while tracking how many bytes the caller actually read.
type countingPadReader struct {
	prefix  []byte
	padByte byte
	total   int64
	read    atomic.Int64
}

func (r *countingPadReader) Read(p []byte) (int, error) {
	pos := r.read.Load()
	if pos >= r.total {
		return 0, io.EOF
	}
	remaining := r.total - pos
	n := len(p)
	if int64(n) > remaining {
		n = int(remaining)
	}
	written := 0
	if pos < int64(len(r.prefix)) {
		avail := int64(len(r.prefix)) - pos
		copyLen := n
		if int64(copyLen) > avail {
			copyLen = int(avail)
		}
		copy(p[:copyLen], r.prefix[pos:pos+int64(copyLen)])
		written += copyLen
	}
	for i := written; i < n; i++ {
		p[i] = r.padByte
	}
	r.read.Add(int64(n))
	return n, nil
}

func newPaddedBodyClient(status int, prefix string, total int64) (*provider.Client, *countingPadReader) {
	reader := &countingPadReader{
		prefix:  []byte(prefix),
		padByte: ' ',
		total:   total,
	}
	client := provider.NewClient(provider.WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(reader),
			Request:    r,
		}, nil
	})))
	client.SetAPIKey("test-key")
	return client, reader
}

func TestSecurityRedactionEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("mixed-case and percent-encoded apikey parameters are redacted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "top-secret-token"
			transport := newScriptedTransport(func(recordedRequest) mockResponse {
				return mockResponse{
					err: errors.New(`failed calling "https://api.mdblist.com/?APIKEY=` + secret + `&next=https%3A%2F%2Fapi.mdblist.com%2F%3Fapikey%3D` + secret + `"`),
				}
			})
			client := transport.client(secret)

			_, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnavailable", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret: %v", err)
			}
			if got := strings.Count(err.Error(), "apikey=REDACTED"); got < 3 {
				t.Fatalf("error redacted %d key(s), want at least 3: %v", got, err)
			}
		})
	})

	t.Run("api key containing query delimiters is fully redacted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "abc&def=1 \"quoted\""
			transport := newScriptedTransport(func(recordedRequest) mockResponse {
				return mockResponse{err: errors.New("connection reset")}
			})
			client := transport.client(secret)

			_, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnavailable", err)
			}
			escaped := url.QueryEscape(secret)
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), escaped) {
				t.Fatalf("error leaked special-char API key: %v", err)
			}
			if !strings.Contains(err.Error(), "apikey=REDACTED") {
				t.Fatalf("error = %v, want apikey=REDACTED", err)
			}
		})
	})

	t.Run("in-band single error echoing apikey is redacted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "inband-secret-1"
			transport := newStaticTransport(http.StatusOK, `{"error":"upstream failed for https://api.mdblist.com/imdb/movie/tt0073195?apikey=`+secret+`"}`)
			client := transport.client(secret)

			_, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if !errors.Is(err, provider.ErrUnusableAnswer) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnusableAnswer", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("in-band error leaked secret: %v", err)
			}
			if !strings.Contains(err.Error(), "apikey=REDACTED") {
				t.Fatalf("in-band error = %v, want apikey=REDACTED", err)
			}
		})
	})

	t.Run("in-band batch error echoing apikey is redacted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "inband-secret-2"
			transport := newStaticTransport(http.StatusOK, `{"error":"bad request https://api.mdblist.com/imdb/movie/?APIKEY=`+secret+`"}`)
			client := transport.client(secret)

			errs := lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002")
			for id, err := range errs {
				if !errors.Is(err, provider.ErrUnavailable) {
					t.Fatalf("%s error = %v, want ErrUnavailable", id, err)
				}
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("%s batch in-band error leaked secret: %v", id, err)
				}
				if !strings.Contains(err.Error(), "apikey=REDACTED") {
					t.Fatalf("%s batch in-band error = %v, want apikey=REDACTED", id, err)
				}
			}
		})
	})

	t.Run("raw API key echoed in single JSON error without apikey= prefix is redacted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "raw/secret token&42"
			queryEscaped := url.QueryEscape(secret)
			pathEscaped := url.PathEscape(secret)
			body := `{"error":"invalid credentials: ` + secret + ` (` + queryEscaped + `, ` + pathEscaped + `)"}`
			transport := newStaticTransport(http.StatusOK, body)
			client := transport.client(secret)

			_, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if !errors.Is(err, provider.ErrUnusableAnswer) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnusableAnswer", err)
			}
			for _, leaked := range []string{secret, queryEscaped, pathEscaped} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("single JSON error leaked %q: %v", leaked, err)
				}
			}
			if got := strings.Count(err.Error(), "REDACTED"); got != 3 {
				t.Fatalf("single JSON error redacted %d occurrences, want 3: %v", got, err)
			}
		})
	})

	t.Run("raw API key echoed in batch JSON error without apikey= prefix is redacted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "raw-batch-secret-99"
			transport := newStaticTransport(http.StatusOK, `{"error":"rejected token `+secret+`"}`)
			client := transport.client(secret)

			errs := lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002")
			for id, err := range errs {
				if !errors.Is(err, provider.ErrUnavailable) {
					t.Fatalf("%s error = %v, want ErrUnavailable", id, err)
				}
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("%s batch JSON error leaked raw secret: %v", id, err)
				}
				if !strings.Contains(err.Error(), "REDACTED") {
					t.Fatalf("%s batch JSON error = %v, want REDACTED", id, err)
				}
			}
		})
	})

	t.Run("raw API key in transport error without apikey= prefix is redacted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "raw-transport-secret-77"
			transport := newScriptedTransport(func(recordedRequest) mockResponse {
				return mockResponse{err: errors.New("proxy rejected key " + secret)}
			})
			client := transport.client(secret)

			_, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnavailable", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("transport error leaked raw secret: %v", err)
			}
			if !strings.Contains(err.Error(), "REDACTED") {
				t.Fatalf("transport error = %v, want REDACTED", err)
			}
		})
	})

	t.Run("api key containing ampersand echoed after apikey= is fully redacted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "foo&bar"
			transport := newStaticTransport(http.StatusOK, `{"error":"upstream failed for https://api.mdblist.com/imdb/movie/tt0073195?apikey=`+secret+`&other=1"}`)
			client := transport.client(secret)

			_, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if !errors.Is(err, provider.ErrUnusableAnswer) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnusableAnswer", err)
			}
			for _, leaked := range []string{secret, "foo", "bar"} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("error leaked %q from ampersand API key: %v", leaked, err)
				}
			}
			if !strings.Contains(err.Error(), "apikey=REDACTED&other=1") {
				t.Fatalf("error = %v, want apikey=REDACTED&other=1", err)
			}
		})
	})

	t.Run("api key substring of REDACTED does not corrupt markers", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const secret = "RED"
			transport := newStaticTransport(http.StatusOK, `{"error":"rejected https://api.mdblist.com/?apikey=`+secret+` (already apikey=REDACTED and REDACTED)"}`)
			client := transport.client(secret)

			_, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if !errors.Is(err, provider.ErrUnusableAnswer) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnusableAnswer", err)
			}
			if strings.Contains(err.Error(), "REDACTEDACTED") {
				t.Fatalf("error corrupted REDACTED marker: %v", err)
			}
			if !strings.Contains(err.Error(), "https://api.mdblist.com/?apikey=REDACTED (already apikey=REDACTED and REDACTED)") {
				t.Fatalf("error = %v, want intact REDACTED markers", err)
			}
		})
	})
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestSecurityMidFlightKeyRotationStillRedacts(t *testing.T) {
	var logBuf lockedBuffer
	origLog := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() {
		log.SetOutput(origLog)
	})

	t.Run("single 200 error redacts cleared in-flight key in logs and error", func(t *testing.T) {
		logBuf.Reset()
		synctest.Test(t, func(t *testing.T) {
			const secret = "inflight-cleared-secret-1"
			var client *provider.Client
			client = provider.NewClient(provider.WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				client.SetAPIKey("")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"invalid credentials for ` + secret + `"}`)),
					Request:    r,
				}, nil
			})))
			client.SetAPIKey(secret)

			_, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if !errors.Is(err, provider.ErrUnusableAnswer) {
				t.Fatalf("GetMetadata() error = %v, want ErrUnusableAnswer", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked cleared in-flight key: %v", err)
			}
			if !strings.Contains(err.Error(), "REDACTED") {
				t.Fatalf("error = %v, want REDACTED", err)
			}
			logs := logBuf.String()
			if strings.Contains(logs, secret) {
				t.Fatalf("logs leaked cleared in-flight key: %q", logs)
			}
			if !strings.Contains(logs, "REDACTED") {
				t.Fatalf("logs = %q, want REDACTED", logs)
			}
		})
	})

	t.Run("batch 200 error redacts cleared in-flight key in logs and errors", func(t *testing.T) {
		logBuf.Reset()
		synctest.Test(t, func(t *testing.T) {
			const secret = "inflight-cleared-secret-2"
			var client *provider.Client
			client = provider.NewClient(provider.WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				client.SetAPIKey("")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"rejected token ` + secret + `"}`)),
					Request:    r,
				}, nil
			})))
			client.SetAPIKey(secret)

			errs := lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002")
			for id, err := range errs {
				if !errors.Is(err, provider.ErrUnavailable) {
					t.Fatalf("%s error = %v, want ErrUnavailable", id, err)
				}
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("%s error leaked cleared in-flight key: %v", id, err)
				}
				if !strings.Contains(err.Error(), "REDACTED") {
					t.Fatalf("%s error = %v, want REDACTED", id, err)
				}
			}
			logs := logBuf.String()
			if strings.Contains(logs, secret) {
				t.Fatalf("logs leaked cleared in-flight key: %q", logs)
			}
			if !strings.Contains(logs, "REDACTED") {
				t.Fatalf("logs = %q, want REDACTED", logs)
			}
		})
	})
}

func TestSecurityRedirectConfinement(t *testing.T) {
	t.Parallel()

	refusedTargets := []struct {
		name     string
		location string
	}{
		{name: "scheme-relative off-host redirect", location: "//evil.example/steal?apikey=redirect-secret"},
		{name: "non-default port on same host", location: "https://api.mdblist.com:8443/imdb/movie/tt0073195?apikey=redirect-secret"},
		{name: "lookalike subdomain", location: "https://api.mdblist.com.evil.example/imdb/movie/tt0073195?apikey=redirect-secret"},
		{name: "userinfo on same host", location: "https://user:pass@api.mdblist.com/imdb/movie/tt0073195?apikey=redirect-secret"},
		{name: "off-host redirect with uppercase APIKEY query", location: "https://evil.example/steal?APIKEY=redirect-secret"},
	}

	for _, tt := range refusedTargets {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				transport := newScriptedTransport(func(recordedRequest) mockResponse {
					return mockResponse{
						status:  http.StatusFound,
						headers: http.Header{"Location": []string{tt.location}},
					}
				})
				client := transport.client("redirect-secret")

				result, err := client.GetMetadata(context.Background(), provider.Request{
					ExternalIDs: map[string]string{"imdb": "tt0073195"},
					ContentType: "movie",
				})
				synctest.Wait()
				if result != nil || !errors.Is(err, provider.ErrUnavailable) {
					t.Fatalf("GetMetadata() = (%+v, %v), want (nil, ErrUnavailable)", result, err)
				}
				if strings.Contains(err.Error(), "redirect-secret") {
					t.Fatalf("redirect error leaked API key: %v", err)
				}
				if got := len(transport.seen()); got != 1 {
					t.Fatalf("made %d requests, want 1 (must refuse %s)", got, tt.location)
				}
			})
		})
	}

	t.Run("same-host redirect loop stops at 10 redirects without leaking key", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newScriptedTransport(func(req recordedRequest) mockResponse {
				return mockResponse{
					status:  http.StatusFound,
					headers: http.Header{"Location": []string{"https://api.mdblist.com" + req.path + "?apikey=loop-secret"}},
				}
			})
			client := transport.client("loop-secret")

			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if result != nil || !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("GetMetadata() = (%+v, %v), want (nil, ErrUnavailable)", result, err)
			}
			if strings.Contains(err.Error(), "loop-secret") {
				t.Fatalf("redirect loop error leaked API key: %v", err)
			}
			if got := len(transport.seen()); got != 10 {
				t.Fatalf("made %d requests, want 10 before redirect cap", got)
			}
		})
	})

	t.Run("batch POST off-host redirect is refused without leaking key", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			transport := newScriptedTransport(func(recordedRequest) mockResponse {
				return mockResponse{
					status:  http.StatusTemporaryRedirect,
					headers: http.Header{"Location": []string{"https://evil.example/batch?apikey=batch-secret"}},
				}
			})
			client := transport.client("batch-secret")

			errs := lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002")
			for id, err := range errs {
				if !errors.Is(err, provider.ErrUnavailable) {
					t.Fatalf("%s error = %v, want ErrUnavailable", id, err)
				}
				if strings.Contains(err.Error(), "batch-secret") {
					t.Fatalf("%s batch redirect error leaked API key: %v", id, err)
				}
			}
			if got := len(transport.seen()); got != 1 {
				t.Fatalf("made %d requests, want 1 (must not follow off-host POST redirect)", got)
			}
		})
	})
}

func TestSecurityOversizedResponseBodyRejectedAndBounded(t *testing.T) {
	t.Parallel()

	const (
		maxSingleBodyBytes  = 1 << 20
		maxBatchBodyBytes   = 16 << 20
		maxDiscardBodyBytes = 4 << 10
	)

	t.Run("single response exceeding 1 MiB is rejected without draining stream", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// Prefix is valid JSON padded with spaces past the 1 MiB cap,
			// ensuring silent truncation cannot accidentally parse as success.
			client, reader := newPaddedBodyClient(http.StatusOK, `{"type":"movie","certification":"PG"}`, maxSingleBodyBytes+64*1024)

			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if result != nil || !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("GetMetadata() = (%+v, %v), want (nil, ErrUnavailable)", result, err)
			}
			if got := reader.read.Load(); got > maxSingleBodyBytes+1 {
				t.Fatalf("read %d bytes from oversized single body, want at most %d", got, maxSingleBodyBytes+1)
			}
		})
	})

	t.Run("single response at exact 1 MiB limit succeeds", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			client, _ := newPaddedBodyClient(http.StatusOK, `{"type":"movie","certification":"PG"}`, maxSingleBodyBytes)

			result, err := client.GetMetadata(context.Background(), provider.Request{
				ExternalIDs: map[string]string{"imdb": "tt0073195"},
				ContentType: "movie",
			})
			synctest.Wait()
			if err != nil || result == nil || result.ContentRating != "PG" {
				t.Fatalf("GetMetadata() = (%+v, %v), want PG result at exact cap", result, err)
			}
		})
	})

	t.Run("batch response exceeding 16 MiB is rejected without draining stream", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			prefix := "[" + movieBody("tt0000001", 1, 8.1) + "," + movieBody("tt0000002", 2, 8.2) + "]"
			client, reader := newPaddedBodyClient(http.StatusOK, prefix, maxBatchBodyBytes+64*1024)

			errs := lookupAllErrors(t, client, "imdb", "tt0000001", "tt0000002")
			for id, err := range errs {
				if !errors.Is(err, provider.ErrUnavailable) {
					t.Fatalf("%s error = %v, want ErrUnavailable", id, err)
				}
			}
			if got := reader.read.Load(); got > maxBatchBodyBytes+1 {
				t.Fatalf("read %d bytes from oversized batch body, want at most %d", got, maxBatchBodyBytes+1)
			}
		})
	})

	oversizedStatusCases := []struct {
		name    string
		status  int
		prefix  string
		wantErr error
	}{
		{
			name:    "oversized 401 returns ErrKeyRejected without draining stream",
			status:  http.StatusUnauthorized,
			prefix:  `<html>unauthorized`,
			wantErr: provider.ErrKeyRejected,
		},
		{
			name:    "oversized 403 returns ErrKeyRejected without draining stream",
			status:  http.StatusForbidden,
			prefix:  `<html>blocked`,
			wantErr: provider.ErrKeyRejected,
		},
		{
			name:    "oversized 404 returns not found without draining stream",
			status:  http.StatusNotFound,
			prefix:  `<html>not found`,
			wantErr: nil,
		},
		{
			name:    "oversized 500 returns ErrUnavailable without draining stream",
			status:  http.StatusInternalServerError,
			prefix:  `<html>internal server error`,
			wantErr: provider.ErrUnavailable,
		},
	}

	for _, tt := range oversizedStatusCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				client, reader := newPaddedBodyClient(tt.status, tt.prefix, maxSingleBodyBytes+64*1024)

				result, err := client.GetMetadata(context.Background(), provider.Request{
					ExternalIDs: map[string]string{"imdb": "tt0073195"},
					ContentType: "movie",
				})
				synctest.Wait()
				if result != nil {
					t.Fatalf("GetMetadata() result = %+v, want nil", result)
				}
				if tt.wantErr == nil {
					if err != nil {
						t.Fatalf("GetMetadata() error = %v, want nil", err)
					}
				} else if !errors.Is(err, tt.wantErr) {
					t.Fatalf("GetMetadata() error = %v, want %v", err, tt.wantErr)
				}
				if got := reader.read.Load(); got > maxDiscardBodyBytes {
					t.Fatalf("read %d bytes from oversized %d body, want at most %d", got, tt.status, maxDiscardBodyBytes)
				}
			})
		})
	}
}

func TestSecurityRetryAfterOverflowClampsToMaxCooldown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newScriptedTransport(func(recordedRequest) mockResponse {
			return mockResponse{
				status:  http.StatusTooManyRequests,
				headers: http.Header{"Retry-After": []string{strconv.FormatInt(1<<62, 10)}},
			}
		})
		client := transport.client("test-key")

		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests, want 1", got)
		}

		// Overflowing Retry-After must clamp to 25h, never wrap negative.
		time.Sleep(documentedMaxCooldown - time.Minute)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 1 {
			t.Fatalf("made %d requests before max cooldown elapsed, want 1", got)
		}

		time.Sleep(2 * time.Minute)
		lookupOne(t, client)
		if got := len(transport.seen()); got != 2 {
			t.Fatalf("made %d requests after max cooldown elapsed, want 2", got)
		}
	})
}

func TestSecurityHugeVoteCountDoesNotOverflowNegative(t *testing.T) {
	t.Parallel()

	result := lookupBody(t, "movie", ratingsBody(`[{"source":"imdb","value":8.1,"score":81,"votes":1e30}]`))
	if result == nil {
		t.Fatal("GetMetadata() = nil, want a result")
	}
	got := result.RatingSources[provider.RatingSourceIMDB]
	if got.Score != 81 || got.Votes != 0 {
		t.Fatalf("IMDb RatingSource = %+v, want {Score:81 Votes:0}", got)
	}
}
