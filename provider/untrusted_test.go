package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"unicode/utf8"
)

// answerWith returns a client whose every request gets the same answer.
func answerWith(status int, body string) *Client {
	client := NewClient(WithTransport(staticAnswer{status: status, body: body}))
	client.SetAPIKey("test-key")
	return client
}

type staticAnswer struct {
	status int
	body   string
}

func (a staticAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: a.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}, nil
}

func errorBody(t *testing.T, message string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"error": message})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(original) })
	return &logs
}

// lookupMovie looks up one movie and returns once the client is idle.
func lookupMovie(client *Client) (*Result, error) {
	defer synctest.Wait()
	return client.GetMetadata(context.Background(), Request{
		ExternalIDs: map[string]string{"tmdb": "578"},
		ContentType: "movie",
	})
}

// TestUpstreamErrorCannotForgeLogLines covers every path an MDBList message
// takes to the log. Silo reads the plugin's log line by line and parses a line
// that is a JSON object as a log entry with its own level.
func TestUpstreamErrorCannotForgeLogLines(t *testing.T) {
	const forged = `{"@level":"error","@message":"forged"}`
	for _, tt := range []struct {
		name    string
		status  int
		message string
		want    error
	}{
		{"error body", http.StatusOK, "bad id\r\n" + forged + "\n\x1b[2J\u2028x", ErrUnusableAnswer},
		{"limit in a 200 body", http.StatusOK, "daily limit\n" + forged, ErrQuotaExhausted},
		{"429 body", http.StatusTooManyRequests, "daily limit\n" + forged, ErrQuotaExhausted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLog(t)
			synctest.Test(t, func(t *testing.T) {
				_, err := lookupMovie(answerWith(tt.status, errorBody(t, tt.message)))
				if !errors.Is(err, tt.want) {
					t.Fatalf("GetMetadata() error = %v, want %v", err, tt.want)
				}
				if strings.ContainsAny(err.Error(), "\r\n\x1b\u2028") {
					t.Errorf("error carries control characters: %q", err)
				}
			})
			if got := strings.TrimSuffix(logs.String(), "\n"); got == "" || strings.ContainsAny(got, "\r\n\x1b\u2028") {
				t.Errorf("log = %q, want one line without control characters", got)
			}
		})
	}
}

// TestUpstreamErrorTextIsBounded guards against one huge message being copied
// to the log and to every lookup that shared a batch. What the message says must
// still count when the part that says it is cut off.
func TestUpstreamErrorTextIsBounded(t *testing.T) {
	const maxText = 1 << 10
	padding := strings.Repeat("é", 200_000)
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"error body", http.StatusOK, errorBody(t, padding), ErrUnusableAnswer},
		{"limit in a 200 body", http.StatusOK, errorBody(t, padding+" daily limit"), ErrQuotaExhausted},
		{"429 body", http.StatusTooManyRequests, errorBody(t, padding), ErrQuotaExhausted},
		{"redirect", http.StatusFound, "", ErrUnavailable},
		{"mistyped number", http.StatusOK, `{"year":` + strings.Repeat("9", 200_000) + `}`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLog(t)
			synctest.Test(t, func(t *testing.T) {
				client := NewClient(WithTransport(redirectAnswer{
					staticAnswer: staticAnswer{status: tt.status, body: tt.body},
					location:     "https://other.example/" + strings.Repeat("x", 200_000),
				}))
				client.SetAPIKey("test-key")
				_, err := lookupMovie(client)
				if !errors.Is(err, tt.want) {
					t.Fatalf("GetMetadata() error = %.200v, want %v", err, tt.want)
				}
				if err != nil && len(err.Error()) > maxText {
					t.Errorf("error is %d bytes, want at most %d", len(err.Error()), maxText)
				}
			})
			if logs.Len() == 0 || logs.Len() > maxText || !utf8.Valid(logs.Bytes()) {
				t.Errorf("log is %d bytes, want valid UTF-8 of at most %d", logs.Len(), maxText)
			}
		})
	}
}

// redirectAnswer adds a Location header, which only a redirect status uses.
type redirectAnswer struct {
	staticAnswer
	location string
}

func (a redirectAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := a.staticAnswer.RoundTrip(r)
	resp.Header.Set("Location", a.location)
	return resp, err
}

// TestOverlongBatchAnswerIsRefusedCheaply sends arrays with far more elements
// than any batch asks for. A few bytes per element must not turn into a decoded
// title or a log line each.
func TestOverlongBatchAnswerIsRefusedCheaply(t *testing.T) {
	const elements = 100_000
	wanted := map[string]struct{}{"1": {}, "2": {}}
	for _, element := range []string{`{}`, `1`, `{"error":"x"}`} {
		t.Run(element, func(t *testing.T) {
			logs := captureLog(t)
			body := []byte("[" + strings.Repeat(element+",", elements-1) + element + "]")
			var err error
			allocs := testing.AllocsPerRun(1, func() {
				_, err = decodeBatchResponseBody(route{idProvider: "tmdb", mediaType: "movie"}, body, wanted, "test")
			})
			if err == nil {
				t.Error("decodeBatchResponseBody() accepted the answer")
			}
			if allocs > elements/10 {
				t.Errorf("decoding made %.0f allocations for %d elements", allocs, elements)
			}
			if lines := bytes.Count(logs.Bytes(), []byte("\n")); lines > 1 {
				t.Errorf("decoding logged %d lines", lines)
			}
		})
	}
}

// TestUnstorableTextIsDropped covers values Silo's database refuses. One of them
// fails the whole write, which also loses what other providers found.
func TestUnstorableTextIsDropped(t *testing.T) {
	long := strings.Repeat("x", 10_000)
	genres := []string{"Horror", "Sci\u00a0Fi", "a\x00b", long}
	for i := range 1000 {
		genres = append(genres, strconv.Itoa(i))
	}
	for _, bad := range []string{"P\x00G", "P\nG", long} {
		response := mediaResponse{Certification: bad, Language: bad, Status: bad, Genres: genres, Released: "0000-01-01"}
		got := resultFromResponse(&response, "show")
		if got.ContentRating != "" || got.OriginalLanguage != "" || got.ShowStatus != "" || got.FirstAirDate != "" {
			t.Errorf("%.10q was kept: %.200v", bad, got)
		}
		if len(got.Genres) != maxLabels || got.Genres[0] != "Horror" || got.Genres[1] != "Sci\u00a0Fi" || got.Genres[2] != "0" {
			t.Errorf("got %d genres starting %.40q", len(got.Genres), got.Genres[:min(3, len(got.Genres))])
		}
	}
}
