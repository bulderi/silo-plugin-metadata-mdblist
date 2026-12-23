package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// benchBody returns the captured fixture with the given TMDB ID and the
// {"id", "title"} genres the live API adds to it.
func benchBody(b *testing.B, tmdbID int) []byte {
	b.Helper()
	data, err := os.ReadFile("testdata/movie_jaws.json")
	if err != nil {
		b.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		b.Fatal(err)
	}
	body["ids"].(map[string]any)["tmdb"] = tmdbID
	body["genres"] = []map[string]any{{"id": 12, "title": "Adventure"}, {"id": 27, "title": "Horror"}, {"id": 53, "title": "Thriller"}}
	data, err = json.Marshal(body)
	if err != nil {
		b.Fatal(err)
	}
	return data
}

func benchBatch(b *testing.B, size int) (body []byte, wanted map[string]struct{}) {
	b.Helper()
	elements := make([][]byte, size)
	wanted = make(map[string]struct{}, size)
	for i := range elements {
		elements[i] = benchBody(b, i+1)
		wanted[strconv.Itoa(i+1)] = struct{}{}
	}
	return joinArray(elements), wanted
}

func joinArray(elements [][]byte) []byte {
	return append(append([]byte{'['}, bytes.Join(elements, []byte{','})...), ']')
}

func BenchmarkDecodeTitle(b *testing.B) {
	body := benchBody(b, 578)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := decodeMedia(body, "bench"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeBatch100(b *testing.B) {
	body, wanted := benchBatch(b, 100)
	r := route{idProvider: "tmdb", mediaType: "movie"}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		payload, err := decodeBatchResponseBody(r, body, wanted, "bench")
		if err != nil || len(payload.entries) != 100 {
			b.Fatalf("got %d entries, error %v", len(payload.entries), err)
		}
	}
}

func BenchmarkMapResult(b *testing.B) {
	response, err := decodeMedia(benchBody(b, 578), "bench")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if resultFromResponse(response, "movie") == nil {
			b.Fatal("no result")
		}
	}
}

// benchTransport answers every title it is asked about and counts requests.
type benchTransport struct {
	mu       sync.Mutex
	requests int
	single   []byte
	batch    []byte
}

func (t *benchTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.mu.Unlock()
	body := t.single
	if r.Method == http.MethodPost {
		body = t.batch
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

func benchLookups(b *testing.B, count int) {
	b.Helper()
	transport := &benchTransport{single: benchBody(b, 1)}
	transport.batch, _ = benchBatch(b, count)
	b.ReportAllocs()
	for b.Loop() {
		// A new client per round has its full rate-limit burst and no recent
		// lookups, like a plugin process Silo has just started.
		client := NewClient(WithTransport(transport))
		client.SetAPIKey("bench-key")
		var wg sync.WaitGroup
		for id := range count {
			wg.Go(func() {
				result, err := client.GetMetadata(context.Background(), Request{
					ExternalIDs: map[string]string{"tmdb": strconv.Itoa(id + 1)},
					ContentType: "movie",
				})
				if err != nil || result == nil {
					b.Errorf("lookup %d: result %v, error %v", id+1, result, err)
				}
			})
		}
		wg.Wait()
	}
	b.ReportMetric(float64(transport.requests)/float64(b.N), "requests/op")
}

// BenchmarkLoneLookup is one title refreshed on its own; its time is the wait
// this plugin adds on top of MDBList's own answer time.
func BenchmarkLoneLookup(b *testing.B) { benchLookups(b, 1) }

// BenchmarkPartialPage is a bulk enrichment page that does not fill a batch.
func BenchmarkPartialPage(b *testing.B) { benchLookups(b, 60) }

// BenchmarkFullPage is a bulk enrichment page of the declared size.
func BenchmarkFullPage(b *testing.B) { benchLookups(b, maxBatchSize) }

func BenchmarkRedactTransportError(b *testing.B) {
	const key = "bench-secret-key"
	message := `Get "https://api.mdblist.com/tmdb/movie/578?apikey=` + key + `": ` + strings.Repeat("timeout ", 5)
	b.ReportAllocs()
	for b.Loop() {
		if strings.Contains(redactWithKey(message, key), key) {
			b.Fatal("key leaked")
		}
	}
}
