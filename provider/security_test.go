package provider_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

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

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestUpstreamErrorsNeverLeakTheKey covers each way MDBList or the transport can
// hand the key back. The key is cleared while the request is in flight, so
// redaction has to use the key that was sent. It swaps the global log writer
// and so runs alone.
func TestUpstreamErrorsNeverLeakTheKey(t *testing.T) {
	const paramKey = "param-secret"
	for _, tt := range []struct {
		name    string
		key     string
		ids     []string
		answer  mockResponse
		wantErr error
		want    string
		leaks   []string
	}{
		{
			name: "every apikey parameter of a transport error, also another server's",
			key:  paramKey,
			ids:  []string{"tt0000001"},
			answer: mockResponse{err: errors.New(`failed "https://api.mdblist.com/?APIKEY=` + paramKey +
				`&next=https%3A%2F%2Fapi.mdblist.com%2F%3Fapikey%3D` + paramKey + `" to 'https://other.example/b?apikey=other-secret'`)},
			wantErr: provider.ErrUnavailable,
			want:    "to 'https://other.example/b?apikey=REDACTED'",
			leaks:   []string{"other-secret"},
		},
		{
			name:    "a key with delimiters in the request URL",
			key:     `abc&def=1 "quoted"`,
			ids:     []string{"tt0000001"},
			answer:  mockResponse{err: errors.New("connection reset")},
			wantErr: provider.ErrUnavailable,
			want:    `?apikey=REDACTED": connection reset`,
			leaks:   []string{"def", "quoted"},
		},
		{
			name: "the raw, query-escaped and path-escaped key in a title error",
			key:  "raw/secret token&42",
			ids:  []string{"tt0000001"},
			answer: mockResponse{body: `{"error":"invalid: raw/secret token&42 (` +
				url.QueryEscape("raw/secret token&42") + `, ` + url.PathEscape("raw/secret token&42") + `)"}`},
			wantErr: provider.ErrUnusableAnswer,
			want:    "invalid: REDACTED (REDACTED, REDACTED)",
		},
		{
			name:    "a key the server encoded its own way",
			key:     "Abc/123",
			ids:     []string{"tt0000001"},
			answer:  mockResponse{body: `{"error":"invalid: %41bc%2f123 ABC/123"}`},
			wantErr: provider.ErrUnusableAnswer,
			want:    "invalid: REDACTED REDACTED",
		},
		{
			name:    "an unescaped key with an ampersand after apikey=",
			key:     "foo&bar",
			ids:     []string{"tt0000001"},
			answer:  mockResponse{body: `{"error":"failed for https://api.mdblist.com/?apikey=foo&bar&other=1"}`},
			wantErr: provider.ErrUnusableAnswer,
			want:    "?apikey=REDACTED&other=1",
			leaks:   []string{"bar"},
		},
		{
			name:    "a batch error",
			key:     paramKey,
			ids:     []string{"tt0000001", "tt0000002"},
			answer:  mockResponse{body: `{"error":"rejected ` + paramKey + ` in https://api.mdblist.com/?APIKEY=` + paramKey + `"}`},
			wantErr: provider.ErrUnavailable,
			want:    "rejected REDACTED in https://api.mdblist.com/?apikey=REDACTED",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs lockedBuffer
			orig := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(orig) })
			synctest.Test(t, func(t *testing.T) {
				var client *provider.Client
				client = newScriptedTransport(func(recordedRequest) mockResponse {
					client.SetAPIKey("")
					return tt.answer
				}).client(tt.key)

				texts := map[string]string{}
				for id, err := range lookupAllErrors(t, client, "imdb", tt.ids...) {
					if !errors.Is(err, tt.wantErr) {
						t.Fatalf("%s error = %v, want %v", id, err, tt.wantErr)
					}
					texts[id] = err.Error()
				}
				texts["log"] = logs.String()
				for where, text := range texts {
					if !strings.Contains(text, tt.want) {
						t.Errorf("%s = %q, want it to contain %q", where, text, tt.want)
					}
					for _, leak := range append(tt.leaks, tt.key, url.QueryEscape(tt.key), url.PathEscape(tt.key)) {
						if strings.Contains(text, leak) {
							t.Errorf("%s leaked %q: %q", where, leak, text)
						}
					}
				}
			})
		})
	}
}

func TestSecurityRedirectConfinement(t *testing.T) {
	t.Parallel()

	refusedTargets := []struct {
		name     string
		location string
	}{
		{name: "https downgrade on the same host", location: "http://api.mdblist.com/imdb/movie/tt0073195?apikey=redirect-secret"},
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
}

func TestSecurityOversizedResponseBodyRejectedAndBounded(t *testing.T) {
	t.Parallel()

	const (
		maxSingleBodyBytes  = 1 << 20
		maxBatchBodyBytes   = 8 << 20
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

	t.Run("batch response exceeding 8 MiB is rejected without draining stream", func(t *testing.T) {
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
