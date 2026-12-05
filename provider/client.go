package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// defaultBaseURL is the MDBList API root.
const (
	defaultBaseHost = "api.mdblist.com"
	defaultBaseURL  = "https://" + defaultBaseHost
)

// defaultUserAgent identifies the plugin to MDBList, which sits behind
// Cloudflare; main.go appends the build version.
const defaultUserAgent = "silo-plugin-metadata-mdblist"

const (
	defaultTimeout  = 15 * time.Second
	maxResponseBody = 1 << 20 // 1 MB for one title
	maxBatchBody    = 8 << 20 // 8 MB for up to maxBatchSize titles

	// requestBudget bounds one queued lookup from flush to answer, including
	// the limiter wait. It matches the host's 30s GetMetadata deadline.
	requestBudget = 30 * time.Second

	// defaultRetryAfter is the pause after a 429 that names no Retry-After.
	defaultRetryAfter = time.Minute
	// maxCooldown caps a pause taken from response headers, so a bogus reset
	// time cannot park the plugin for longer than a day.
	maxCooldown = 25 * time.Hour
)

// Option configures a Client at construction.
type Option func(*Client)

// WithTransport sets the HTTP transport used to reach MDBList. Production uses
// http.DefaultTransport; tests inject an in-memory RoundTripper.
func WithTransport(transport http.RoundTripper) Option {
	return func(c *Client) {
		if transport != nil {
			c.httpClient.Transport = transport
		}
	}
}

// WithUserAgent sets the User-Agent sent with every request.
func WithUserAgent(userAgent string) Option {
	return func(c *Client) {
		if userAgent = strings.TrimSpace(userAgent); userAgent != "" {
			c.userAgent = userAgent
		}
	}
}

// Client fetches titles from MDBList.
//
// A title MDBList does not know resolves to (nil, nil). Every other failure —
// no key, a rejected key, an exhausted quota, an outage — is an error wrapping
// one of the sentinels in errors.go, so Silo can tell "nothing to find" from
// "ask again later". Silo continues a refresh past a provider error, so this
// never fails one. The plugin logs each failed request, and a quota pause
// once, when it begins.
//
// Lookups that arrive close together are answered with one batch request (see
// batch.go), which is what makes a large library fit a small daily quota.
type Client struct {
	httpClient *http.Client
	limiter    *rate.Limiter
	userAgent  string

	mu     sync.RWMutex
	apiKey string

	// cooldownUntil parks the client after MDBList says the quota is spent,
	// so the rest of a library scan costs no requests until it resets.
	quotaMu       sync.Mutex
	cooldownUntil time.Time

	batchMu     sync.Mutex
	queues      map[batchKey]*batchQueue
	batchLimits map[batchKey]learnedLimit
}

// NewClient builds a client with no API key; Configure supplies one later.
func NewClient(opts ...Option) *Client {
	c := &Client{
		httpClient: &http.Client{
			Timeout:       defaultTimeout,
			CheckRedirect: checkRedirect,
		},
		// MDBList allows 1000 reads per fixed five-minute window on every
		// tier, on top of the daily quota: 3.33 a second. Three a second with
		// a burst of three stays under it however the window boundaries fall.
		limiter:     rate.NewLimiter(3, 3),
		userAgent:   defaultUserAgent,
		queues:      make(map[batchKey]*batchQueue),
		batchLimits: make(map[batchKey]learnedLimit),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// SetAPIKey replaces the key in place. Safe to call while requests are in
// flight; an empty key parks the client until one is configured. A new key
// resets both any quota pause and any lowered batch limits, since both belong
// to the account.
func (c *Client) SetAPIKey(apiKey string) {
	apiKey = strings.TrimSpace(apiKey)

	c.mu.Lock()
	changed := apiKey != c.apiKey
	c.apiKey = apiKey
	c.mu.Unlock()

	if changed {
		c.quotaMu.Lock()
		c.cooldownUntil = time.Time{}
		c.quotaMu.Unlock()

		c.batchMu.Lock()
		clear(c.batchLimits)
		c.batchMu.Unlock()
	}
}

func (c *Client) currentAPIKey() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.apiKey
}

// fetchMedia looks up one title.
//
// idProvider is "imdb" or "tmdb" and mediaType is "movie" or "show", matching
// MDBList's /{media_provider}/{media_type}/{media_id} route. A nil response
// with a nil error means "no data", which is a normal outcome; an error says
// why MDBList could not answer (see errors.go).
func (c *Client) fetchMedia(ctx context.Context, idProvider, mediaType, externalID string) (*mediaResponse, error) {
	if idProvider == "" || mediaType == "" || externalID == "" {
		return nil, nil
	}

	if c.currentAPIKey() == "" {
		// Not configured yet. The host logs this quietly; nothing here does.
		return nil, ErrNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.coolingDown() {
		// The quota is spent; the pause was logged when it began.
		return nil, ErrQuotaExhausted
	}

	answer := c.enqueue(batchKey{idProvider: idProvider, mediaType: mediaType}, externalID)
	select {
	case result := <-answer:
		return result.response, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fetchSingle is the one-title request, used when a lookup has no batch
// partners or batching is not available for its route. accepted reports
// whether MDBList took the request: it answered, or said it does not know the
// title, rather than refusing the request or failing. err says why a lookup
// that was not accepted got no answer.
func (c *Client) fetchSingle(ctx context.Context, key batchKey, externalID string) (*mediaResponse, bool, error) {
	path := fmt.Sprintf("/%s/%s/%s",
		url.PathEscape(key.idProvider),
		url.PathEscape(key.mediaType),
		url.PathEscape(externalID),
	)
	label := key.idProvider + "/" + key.mediaType + "/" + externalID

	status, body, err := c.send(ctx, http.MethodGet, path, nil, maxResponseBody, label)
	if err != nil {
		return nil, false, err
	}

	switch {
	case status == http.StatusNotFound:
		return nil, true, nil
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return nil, false, rejected(status)
	case status >= 500:
		log.Printf("mdblist: HTTP %d for %s", status, label)
		return nil, false, fmt.Errorf("%w: HTTP %d", ErrUnavailable, status)
	case status >= 400:
		log.Printf("mdblist: HTTP %d for %s", status, label)
		return nil, false, fmt.Errorf("%w: HTTP %d", ErrUnusableAnswer, status)
	}

	decoded, err := decodeMedia(body, label)
	if err != nil {
		// A shape we do not recognise is a plugin problem to fix, not a
		// refresh to fail.
		log.Printf("mdblist: decode %s: %v", label, err)
		return nil, false, fmt.Errorf("%w: %v", ErrUnusableAnswer, err)
	}
	if decoded.Error != "" {
		// MDBList reports a rejected key and its limits with status codes,
		// so an error answering one title is about that title.
		return nil, false, c.noteInBandError(decoded.Error, ErrUnusableAnswer)
	}
	if decoded.Response != nil && !*decoded.Response {
		return nil, true, nil
	}
	return decoded, true, nil
}

// noteInBandError handles an error MDBList sent in a 200 body and returns the
// failure it amounts to. When it is a rate or quota limit, the client pauses
// exactly as it would for a 429. Any other message wraps other, which the
// caller picks by what the request covered: one title or a whole batch.
func (c *Client) noteInBandError(message string, other error) error {
	if strings.Contains(strings.ToLower(message), "limit") {
		c.pauseForLimit(nil, message)
		return ErrQuotaExhausted
	}
	log.Printf("mdblist: %s", message)
	return fmt.Errorf("%w: %s", other, message)
}

// rejected logs a 401 or 403 and returns the failure. A 403 can also be
// Cloudflare refusing the request rather than MDBList refusing the key, so
// the message names both.
func rejected(status int) error {
	if status == http.StatusUnauthorized {
		log.Printf("mdblist: API key rejected (HTTP 401); provider is contributing nothing")
	} else {
		log.Printf("mdblist: request refused (HTTP 403): the API key was rejected or the request was blocked upstream; provider is contributing nothing")
	}
	return fmt.Errorf("%w: HTTP %d", ErrKeyRejected, status)
}

// send runs one request against defaultBaseURL through the API key check, the
// quota pause, and the rate limiter, and records what the response says about
// the remaining quota. err is set when there is no response worth reading: no
// key, paused, limiter refused, transport failure, or 429.
func (c *Client) send(ctx context.Context, method, path string, payload []byte, limit int64, label string) (status int, body []byte, err error) {
	if c.currentAPIKey() == "" {
		return 0, nil, ErrNotConfigured
	}
	if c.coolingDown() {
		return 0, nil, ErrQuotaExhausted
	}
	if err := c.limiter.Wait(ctx); err != nil {
		log.Printf("mdblist: rate limiter declined %s: %v", label, err)
		return 0, nil, fmt.Errorf("%w: rate limiter: %v", ErrUnavailable, err)
	}
	apiKey := c.currentAPIKey()
	if apiKey == "" {
		// The key may have been cleared while this request waited its turn.
		return 0, nil, ErrNotConfigured
	}
	if c.coolingDown() {
		// The pause may have begun while this request waited its turn.
		return 0, nil, ErrQuotaExhausted
	}

	endpoint := defaultBaseURL + path + "?apikey=" + url.QueryEscape(apiKey)

	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		msg := redact(err.Error())
		log.Printf("mdblist: build request for %s: %s", label, msg)
		return 0, nil, fmt.Errorf("%w: build request: %s", ErrUnavailable, msg)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Network trouble or a timeout: MDBList is unreachable.
		log.Printf("mdblist: %s unreachable: %s", label, redact(err.Error()))
		return 0, nil, fmt.Errorf("%w: %s", ErrUnavailable, redact(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	body, err = io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		log.Printf("mdblist: read %s: %s", label, redact(err.Error()))
		return 0, nil, fmt.Errorf("%w: %s", ErrUnavailable, redact(err.Error()))
	}

	c.observeQuota(resp.Header)
	if resp.StatusCode == http.StatusTooManyRequests {
		var envelope struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &envelope)
		c.pauseForLimit(resp.Header, envelope.Error)
		return resp.StatusCode, nil, ErrQuotaExhausted
	}
	return resp.StatusCode, body, nil
}

// checkRedirect keeps every outbound request on https://api.mdblist.com so a
// redirect can never downgrade the connection or send the API key elsewhere.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, defaultBaseHost) {
		return fmt.Errorf("refusing redirect to %s://%s", req.URL.Scheme, req.URL.Host)
	}
	return nil
}

// redact strips every apikey query parameter from a transport error, which
// embeds the request URL.
func redact(message string) string {
	const prefix = "apikey="
	var b strings.Builder
	for {
		index := strings.Index(message, prefix)
		if index < 0 {
			if b.Len() == 0 {
				return message
			}
			b.WriteString(message)
			return b.String()
		}
		b.WriteString(message[:index])
		b.WriteString("apikey=REDACTED")
		rest := message[index+len(prefix):]
		end := strings.IndexAny(rest, "&\"' \t\r\n)]}>")
		if end < 0 {
			return b.String()
		}
		message = rest[end:]
	}
}

func (c *Client) coolingDown() bool {
	c.quotaMu.Lock()
	defer c.quotaMu.Unlock()
	return time.Now().Before(c.cooldownUntil)
}

// pauseUntil parks the client until the given time, logging only when the
// pause begins or grows.
func (c *Client) pauseUntil(until time.Time, reason string) {
	now := time.Now()
	if until.After(now.Add(maxCooldown)) {
		until = now.Add(maxCooldown)
	}

	c.quotaMu.Lock()
	extended := until.After(c.cooldownUntil)
	if extended {
		c.cooldownUntil = until
	}
	c.quotaMu.Unlock()

	if extended {
		log.Printf("mdblist: %s; pausing requests until %s", reason, until.UTC().Format(time.RFC3339))
	}
}

// observeQuota reads the daily-quota headers MDBList sends on every successful
// response and pauses once the last request has been spent, so the next one
// is not a guaranteed 429.
func (c *Client) observeQuota(header http.Header) {
	remaining, err := strconv.ParseInt(strings.TrimSpace(header.Get("X-RateLimit-Remaining")), 10, 64)
	if err != nil || remaining > 0 {
		return
	}
	reset, err := strconv.ParseInt(strings.TrimSpace(header.Get("X-RateLimit-Reset")), 10, 64)
	if err != nil || reset <= 0 {
		return
	}
	c.pauseUntil(time.Unix(reset, 0), "daily request quota used up")
}

// pauseForLimit pauses after MDBList reports a limit, by 429 or in a 200
// body. It honours Retry-After when there is one; MDBList sends it for both
// the daily quota and the five-minute burst limit and names which in the
// error message. header may be nil.
func (c *Client) pauseForLimit(header http.Header, message string) {
	reason := "rate limited"
	if message != "" {
		reason = "rate limited (" + message + ")"
	}

	now := time.Now()
	if until, ok := retryAfter(header, now); ok {
		c.pauseUntil(until, reason)
		return
	}
	if strings.Contains(strings.ToLower(message), "daily") {
		// The daily quota resets at 00:00 UTC.
		midnight := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		c.pauseUntil(midnight, reason)
		return
	}
	c.pauseUntil(now.Add(defaultRetryAfter), reason)
}

// retryAfter reads Retry-After in either of its forms: delay seconds, which
// MDBList documents, or an HTTP date.
func retryAfter(header http.Header, now time.Time) (time.Time, bool) {
	if header == nil {
		return time.Time{}, false
	}
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return time.Time{}, false
		}
		return now.Add(time.Duration(seconds) * time.Second), true
	}
	if when, err := http.ParseTime(value); err == nil && when.After(now) {
		return when, true
	}
	return time.Time{}, false
}
