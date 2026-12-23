package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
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
