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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/time/rate"
)

// defaultBaseURL is the MDBList API root.
const (
	defaultBaseHost = "api.mdblist.com"
	defaultBaseURL  = "https://" + defaultBaseHost
)

// baseUserAgent identifies the plugin to MDBList, which sits behind Cloudflare;
// WithVersion appends the build version.
const baseUserAgent = "silo-plugin-metadata-mdblist"

const (
	defaultTimeout  = 15 * time.Second
	maxResponseBody = 1 << 20 // 1 MB for one title
	maxBatchBody    = 8 << 20 // 8 MB for up to maxBatchSize titles
	maxDiscardBody  = 4 << 10 // 4 KB drain cap for status-only responses
	maxErrorText    = 500     // bytes of upstream text in one error or log line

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
		c.httpClient.Transport = transport
	}
}

// WithVersion names the build in the User-Agent sent with every request. An
// empty version leaves it unnamed.
func WithVersion(version string) Option {
	return func(c *Client) {
		if version != "" {
			c.userAgent = baseUserAgent + "/" + version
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

	mu  sync.RWMutex
	key clientKey

	batcher *batchScheduler
}

// Each request keeps the key and its quota together, even across key changes.
type clientKey struct {
	value string
	quota *quotaState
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
		limiter:   rate.NewLimiter(3, 3),
		userAgent: baseUserAgent,
	}
	c.batcher = newBatchScheduler(c.fetchSingle, c.fetchBatch)
	for _, opt := range opts {
		opt(c)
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
	defer c.mu.Unlock()
	if apiKey != c.key.value {
		if c.key.quota != nil {
			c.key.quota.retire()
		}
		c.key = clientKey{value: apiKey, quota: &quotaState{}}
		c.batcher.resetLimits()
	}
}

func (c *Client) currentAPIKey() clientKey {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.key
}

// fetchMedia looks up one title on r. A nil response with a nil error means
// "no data", which is a normal outcome; an error says why MDBList could not
// answer (see errors.go).
func (c *Client) fetchMedia(ctx context.Context, r route, externalID string) (*mediaResponse, error) {
	key := c.currentAPIKey()
	if key.value == "" {
		// Not configured yet. The host logs this quietly; nothing here does.
		return nil, ErrNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if key.quota.active() {
		// The quota is spent; the pause was logged when it began.
		return nil, ErrQuotaExhausted
	}

	answer := c.batcher.enqueue(r, externalID)
	select {
	case result := <-answer:
		return result.response, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fetchSingle sends one single-title GET. A nil error means MDBList took the
// request (returned a title or reported it unknown); any failure wraps one of
// the sentinels in errors.go.
func (c *Client) fetchSingle(ctx context.Context, r route, externalID string) (*mediaResponse, error) {
	path := fmt.Sprintf("/%s/%s/%s",
		url.PathEscape(r.idProvider),
		url.PathEscape(r.mediaType),
		url.PathEscape(externalID),
	)
	label := r.label() + "/" + externalID

	status, body, key, err := c.send(ctx, http.MethodGet, path, nil, maxResponseBody, label)
	if err != nil {
		return nil, err
	}

	switch {
	case status == http.StatusNotFound:
		return nil, nil
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return nil, key.rejected(status)
	case status >= 500:
		log.Printf("mdblist: HTTP %d for %s", status, label)
		return nil, fmt.Errorf("%w: HTTP %d", ErrUnavailable, status)
	case status >= 400:
		log.Printf("mdblist: HTTP %d for %s", status, label)
		return nil, fmt.Errorf("%w: HTTP %d", ErrUnusableAnswer, status)
	}

	decoded, err := decodeMedia(body, label)
	if err != nil {
		// A shape we do not recognise is a plugin problem to fix, not a
		// refresh to fail.
		log.Printf("mdblist: decode %s: %v", label, err)
		return nil, fmt.Errorf("%w: %w", ErrUnusableAnswer, err)
	}
	if decoded.Error != "" {
		var limit responseLimit
		err := key.noteInBandError(decoded.Error, ErrUnusableAnswer, &limit)
		key.quota.pauseForLimit(limit)
		return nil, err
	}
	if decoded.Response != nil && !*decoded.Response {
		return nil, nil
	}
	return decoded, nil
}

// fetchBatch sends one batch POST request and correlates each answered element
// to its requested canonical External ID. It never issues follow-up requests;
// multi-request fallback, chunking, and halving live in batch.go.
func (c *Client) fetchBatch(ctx context.Context, r route, ids []string) (batchReply, error) {
	path := fmt.Sprintf("/%s/%s/",
		url.PathEscape(r.idProvider),
		url.PathEscape(r.mediaType),
	)
	label := fmt.Sprintf("batch of %d %s", len(ids), r.label())

	payload, err := json.Marshal(struct {
		IDs []any `json:"ids"`
	}{IDs: encodeBatchIDs(r, ids)})
	if err != nil {
		log.Printf("mdblist: encode %s: %v", label, err)
		return batchReply{}, fmt.Errorf("%w: encode batch: %w", ErrUnavailable, err)
	}

	status, body, key, err := c.send(ctx, http.MethodPost, path, payload, maxBatchBody, label)
	if err != nil {
		return batchReply{}, err
	}

	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge, http.StatusRequestURITooLong, http.StatusUnprocessableEntity:
		// The request itself was refused: too many IDs, an ID form the
		// endpoint does not take, or no batch route for this account.
		log.Printf("mdblist: HTTP %d for %s; retrying in smaller requests", status, label)
		return batchReply{rejected: true}, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return batchReply{}, key.rejected(status)
	}
	if status >= 400 {
		log.Printf("mdblist: HTTP %d for %s", status, label)
		return batchReply{}, fmt.Errorf("%w: HTTP %d", ErrUnavailable, status)
	}

	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		wanted[id] = struct{}{}
	}

	decodedBatch, err := decodeBatchResponseBody(r, body, wanted, label)
	if err != nil {
		log.Printf("mdblist: unexpected answer to %s: %v", label, err)
		return batchReply{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	// Matched and unmatched errors belong to one response. Apply its longest
	// pause once, even if several titles report the same limit.
	var limit responseLimit
	if decodedBatch.topLevelError != "" {
		err := key.noteInBandError(decodedBatch.topLevelError, ErrUnavailable, &limit)
		key.quota.pauseForLimit(limit)
		return batchReply{}, err
	}

	answers := make(map[string]lookupResult, len(decodedBatch.entries))
	for _, id := range ids {
		entry, ok := decodedBatch.entries[id]
		if !ok {
			continue
		}
		if entry.errMsg != "" {
			answers[id] = lookupResult{err: key.noteInBandError(entry.errMsg, ErrUnusableAnswer, &limit)}
			continue
		}
		answers[id] = lookupResult{response: entry.response}
	}

	var unattributableErr error
	for _, msg := range decodedBatch.unattributableErrors {
		err := key.noteInBandError(msg, ErrUnusableAnswer, &limit)
		if unattributableErr == nil || errors.Is(err, ErrQuotaExhausted) {
			unattributableErr = err
		}
	}
	key.quota.pauseForLimit(limit)
	if unattributableErr != nil {
		for _, id := range ids {
			if _, ok := answers[id]; !ok {
				answers[id] = lookupResult{err: unattributableErr}
			}
		}
		return batchReply{answers: answers}, nil
	}
	return batchReply{
		answers:   answers,
		unmatched: decodedBatch.unmatched,
		label:     label,
	}, nil
}

// batchEntry is one correlated element from a decoded batch response body:
// a decoded title, an explicit not-found (both fields zero), or an in-band
// error message attributed to that requested External ID.
type batchEntry struct {
	response *mediaResponse
	errMsg   string
}

// batchPayload is the decoded result of one batch response body before
// Client-level error classification, redaction, or Quota Pause side effects.
type batchPayload struct {
	topLevelError        string
	entries              map[string]batchEntry
	unattributableErrors []string
	unmatched            int
}

// maxBatchAnswers is the most elements read from one batch answer. MDBList sends
// one per requested ID; the margin allows for repeated titles.
const maxBatchAnswers = 2 * maxBatchSize

var errTooManyAnswers = fmt.Errorf("answer has more than %d elements", maxBatchAnswers)

func decodeBatchResponseBody(r route, body []byte, wanted map[string]struct{}, label string) (batchPayload, error) {
	payload := batchPayload{
		entries: make(map[string]batchEntry, len(wanted)),
	}
	// Decoding into arrays skips surplus elements without storing them, so a body
	// of millions of tiny elements cannot take up many times its own size.
	var titles [maxBatchAnswers + 1]*mediaResponse
	if json.Unmarshal(body, &titles) != nil {
		// Something in the body is not as documented. Decode it element by
		// element, so one mistyped title costs only itself.
		var elements [maxBatchAnswers + 1]json.RawMessage
		if err := json.Unmarshal(body, &elements); err != nil {
			// Not the documented array. MDBList reports some failures, the daily
			// quota among them, as a 200 error object; decoding only the control
			// fields ensures a mistyped sibling field cannot hide the error. Any
			// other non-array 200 body (such as an HTML error page) is an outage,
			// not a batch-size refusal, so splitting it would spend requests for
			// nothing.
			if control, ctrlErr := decodeControl(body); ctrlErr == nil && control.Error != "" {
				return batchPayload{topLevelError: control.Error}, nil
			}
			return batchPayload{}, err
		}
		if elements[maxBatchAnswers] != nil {
			return batchPayload{}, errTooManyAnswers
		}
		clear(titles[:])
		for i, element := range &elements {
			if element == nil || string(element) == "null" {
				continue
			}
			decoded, err := decodeMedia(element, label)
			if err != nil {
				log.Printf("mdblist: decode element in %s: %v", label, err)
				payload.unmatched++
				continue
			}
			titles[i] = decoded
		}
	}

	if titles[maxBatchAnswers] != nil {
		return batchPayload{}, errTooManyAnswers
	}

	for _, decoded := range &titles {
		if decoded == nil {
			// A null placeholder carries no ID to misplace; its title is
			// unknown. An undecodable element is already counted.
			continue
		}
		id := answeredID(r, decoded)
		_, isWanted := wanted[id]
		if decoded.Error != "" {
			if isWanted {
				payload.entries[id] = batchEntry{errMsg: decoded.Error}
			} else {
				payload.unattributableErrors = append(payload.unattributableErrors, decoded.Error)
			}
			continue
		}
		if decoded.Response != nil && !*decoded.Response {
			if isWanted {
				payload.entries[id] = batchEntry{}
			}
			continue
		}
		if !isWanted {
			// An answer that cannot be tied to a requested ID is dropped:
			// attaching it by position would risk another title's ratings.
			payload.unmatched++
			continue
		}
		payload.entries[id] = batchEntry{response: decoded}
	}
	return payload, nil
}

// noteInBandError handles an error MDBList sent in a 200 body and returns the
// failure it amounts to. It redacts using the exact in-flight key sent with
// the request so concurrent key rotation or clearing cannot leak it. When the
// message is a rate or quota limit, it records the longest pause for the
// response. Any other message wraps other, which the caller picks by what the
// request covered: one title or a whole batch.
func (key clientKey) noteInBandError(message string, other error, limit *responseLimit) error {
	message = upstreamText(message, key.value)
	if strings.Contains(strings.ToLower(message), "limit") {
		limit.observe(nil, message)
		return ErrQuotaExhausted
	}
	message = clip(message)
	log.Printf("mdblist: %s", message)
	return fmt.Errorf("%w: %s", other, message)
}

// A rejection identifies the key by its quota state without retaining the secret.
type keyRejection struct {
	status int
	quota  *quotaState
}

func (e *keyRejection) Error() string { return fmt.Sprintf("%v: HTTP %d", ErrKeyRejected, e.status) }
func (e *keyRejection) Unwrap() error { return ErrKeyRejected }

// rejected logs a 401 or 403 and returns the failure. A 403 can also be
// Cloudflare refusing the request rather than MDBList refusing the key, so
// the message names both.
func (key clientKey) rejected(status int) error {
	if status == http.StatusUnauthorized {
		log.Printf("mdblist: API key rejected (HTTP 401)")
	} else {
		log.Printf("mdblist: request refused (HTTP 403): the API key was rejected or the request was blocked upstream")
	}
	return &keyRejection{status: status, quota: key.quota}
}

// send runs one request against defaultBaseURL through the API key check, the
// quota pause, and the rate limiter, records what the response says about the
// remaining quota, and returns the exact in-flight key used for the request
// so callers can redact echoed keys even after concurrent rotation. err is set
// when there is no response worth reading: no key, paused, limiter refused,
// transport failure, or 429.
func (c *Client) send(ctx context.Context, method, path string, payload []byte, limit int64, label string) (status int, body []byte, key clientKey, err error) {
	key = c.currentAPIKey()
	if key.value == "" {
		return 0, nil, clientKey{}, ErrNotConfigured
	}
	if key.quota.active() {
		return 0, nil, clientKey{}, ErrQuotaExhausted
	}
	if err := c.limiter.Wait(ctx); err != nil {
		log.Printf("mdblist: rate limiter declined %s: %v", label, err)
		return 0, nil, clientKey{}, fmt.Errorf("%w: rate limiter: %w", ErrUnavailable, err)
	}
	key = c.currentAPIKey()
	if key.value == "" {
		// The key may have been cleared while this request waited its turn.
		return 0, nil, clientKey{}, ErrNotConfigured
	}
	if key.quota.active() {
		// The pause may have begun while this request waited its turn.
		return 0, nil, clientKey{}, ErrQuotaExhausted
	}

	endpoint := defaultBaseURL + path + "?apikey=" + url.QueryEscape(key.value)

	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		msg := clip(upstreamText(err.Error(), key.value))
		log.Printf("mdblist: build request for %s: %s", label, msg)
		return 0, nil, clientKey{}, fmt.Errorf("%w: build request: %s", ErrUnavailable, msg)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Network trouble or a timeout: MDBList is unreachable.
		msg := clip(upstreamText(err.Error(), key.value))
		log.Printf("mdblist: %s unreachable: %s", label, msg)
		return 0, nil, clientKey{}, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	defer func() { _ = resp.Body.Close() }()

	key.quota.observe(resp.Header)
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusTooManyRequests {
		// Callers decide every non-429 4xx/5xx status without parsing the body,
		// so an oversized error page must not hide the HTTP status or waste
		// memory buffering it. Drain a small bounded prefix so normal short
		// responses keep HTTP connections reusable.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, min(limit+1, maxDiscardBody)))
		return resp.StatusCode, nil, key, nil
	}

	body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		msg := clip(upstreamText(err.Error(), key.value))
		log.Printf("mdblist: read %s: %s", label, msg)
		return 0, nil, clientKey{}, fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		var envelope struct {
			Error string `json:"error"`
		}
		if int64(len(body)) <= limit {
			_ = json.Unmarshal(body, &envelope)
		}
		var quotaLimit responseLimit
		quotaLimit.observe(resp.Header, upstreamText(envelope.Error, key.value))
		key.quota.pauseForLimit(quotaLimit)
		return resp.StatusCode, nil, clientKey{}, ErrQuotaExhausted
	}
	if int64(len(body)) > limit {
		log.Printf("mdblist: read %s: response body exceeded %d bytes", label, limit)
		return 0, nil, clientKey{}, fmt.Errorf("%w: response body exceeded %d bytes", ErrUnavailable, limit)
	}
	return resp.StatusCode, body, key, nil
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
	if req.URL.User != nil {
		return errors.New("refusing redirect with userinfo")
	}
	return nil
}

// upstreamText prepares text that MDBList or the transport supplied for an
// error or a log line: without the API key and on a single line. Silo reads the
// plugin's log line by line, so a line break in an answer could forge an entry.
func upstreamText(message, apiKey string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, redactWithKey(message, apiKey))
}

// clip shortens text that is about to be logged or returned, since one error can
// answer a whole batch of lookups. Clip only after redacting, so a cut cannot
// leave part of the key behind, and after reading what the text says.
func clip(text string) string {
	if len(text) <= maxErrorText {
		return text
	}
	return strings.ToValidUTF8(text[:maxErrorText], "") + "…"
}

// redactWithKey scrubs raw, query-escaped, and path-escaped forms of apiKey
// longest-first in a single pass before stripping any remaining apikey= query
// parameters. Running key replacement first ensures a key containing query
// delimiters (such as "foo&bar") echoed after "apikey=" is redacted completely
// without leaving the trailing "&bar" segment behind.
func redactWithKey(message, apiKey string) string {
	if apiKey == "" {
		return redact(message)
	}

	variants := make([]string, 0, 3)
	for _, candidate := range []string{apiKey, url.QueryEscape(apiKey), url.PathEscape(apiKey)} {
		if candidate != "" && !slices.Contains(variants, candidate) {
			variants = append(variants, candidate)
		}
	}
	slices.SortFunc(variants, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})

	// Preserve existing redaction markers and the canonical "apikey=" prefix
	// whenever a shorter variant could otherwise match inside them.
	preserved := []string{"apikey=REDACTED", "REDACTED", "apikey="}
	pairs := make([]string, 0, (len(variants)+len(preserved))*2)
	p := 0
	hasReplacement := false
	for _, v := range variants {
		for p < len(preserved) && len(preserved[p]) >= len(v) {
			pairs = append(pairs, preserved[p], preserved[p])
			p++
		}
		if slices.Contains(preserved, v) {
			continue
		}
		pairs = append(pairs, v, "REDACTED")
		hasReplacement = true
	}
	if hasReplacement {
		message = strings.NewReplacer(pairs...).Replace(message)
	}
	return redact(message)
}

// redact strips every apikey query parameter (including mixed-case and
// percent-encoded "=" forms) from an error or log message that may embed a
// request or redirect URL.
func redact(message string) string {
	var b strings.Builder
	for {
		index, matchLen := findAPIKeyParam(message)
		if index < 0 {
			if b.Len() == 0 {
				return message
			}
			b.WriteString(message)
			return b.String()
		}
		b.WriteString(message[:index])
		b.WriteString("apikey=REDACTED")
		rest := message[index+matchLen:]
		end := strings.IndexAny(rest, "&\"' \t\r\n)]}>")
		if end < 0 {
			return b.String()
		}
		message = rest[end:]
	}
}

// findAPIKeyParam locates the earliest ASCII case-insensitive occurrence of
// "apikey=" or "apikey%3d" in s and returns its byte offset and matched length.
func findAPIKeyParam(s string) (index, matchLen int) {
	const keyName = "apikey"
	for i := 0; i+len(keyName)+1 <= len(s); i++ {
		// The first-letter test skips nearly every offset cheaply.
		if s[i]|0x20 != 'a' || !strings.EqualFold(s[i:i+len(keyName)], keyName) {
			continue
		}
		after := s[i+len(keyName):]
		if after[0] == '=' {
			return i, len(keyName) + 1
		}
		if len(after) >= 3 && strings.EqualFold(after[:3], "%3d") {
			return i, len(keyName) + 3
		}
	}
	return -1, 0
}

// quotaState tracks the Quota Pause window after MDBList reports a spent daily
// quota or burst limit, so the rest of a library scan costs no requests until
// reset or key rotation.
type quotaState struct {
	mu            sync.Mutex
	cooldownUntil time.Time
	retired       bool
}

func (q *quotaState) active() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return time.Now().Before(q.cooldownUntil)
}

func (q *quotaState) isRetired() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.retired
}

// retire suppresses pause notifications from responses to a previous key.
func (q *quotaState) retire() {
	q.mu.Lock()
	q.retired = true
	q.mu.Unlock()
}

// pauseUntil parks outbound requests until the given time, logging only when
// the pause begins or grows. It returns false if the key was replaced.
func (q *quotaState) pauseUntil(until time.Time, reason string) bool {
	now := time.Now()
	if until.After(now.Add(maxCooldown)) {
		until = now.Add(maxCooldown)
	}

	q.mu.Lock()
	if q.retired {
		q.mu.Unlock()
		return false
	}
	extended := until.After(q.cooldownUntil)
	if extended {
		q.cooldownUntil = until
	}
	q.mu.Unlock()

	if extended {
		log.Printf("mdblist: %s; pausing requests until %s", reason, until.UTC().Format(time.RFC3339))
	}
	return true
}

// observe reads the daily-quota headers MDBList sends on every successful
// response and pauses once the last request has been spent, so the next one
// is not a guaranteed 429.
func (q *quotaState) observe(header http.Header) {
	remaining, err := strconv.ParseInt(strings.TrimSpace(header.Get("X-RateLimit-Remaining")), 10, 64)
	if err != nil || remaining > 0 {
		return
	}
	reset, err := strconv.ParseInt(strings.TrimSpace(header.Get("X-RateLimit-Reset")), 10, 64)
	if err != nil || reset <= 0 {
		return
	}
	q.pauseUntil(time.Unix(reset, 0), "daily request quota used up")
}

// responseLimit uses one reference time so repeated burst errors in a
// response cannot move the deadline as individual titles are processed.
type responseLimit struct {
	now     time.Time
	until   time.Time
	message string
}

func (l *responseLimit) observe(header http.Header, message string) {
	if l.now.IsZero() {
		l.now = time.Now()
	}
	now := l.now
	until, ok := retryAfter(header, now)
	if !ok {
		until = now.Add(defaultRetryAfter)
		if strings.Contains(strings.ToLower(message), "daily") {
			// The daily quota resets at 00:00 UTC.
			until = now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		}
	}
	if until.After(l.until) {
		l.until = until
		l.message = clip(message)
	}
}

func (q *quotaState) pauseForLimit(limit responseLimit) {
	if limit.until.IsZero() {
		return
	}
	reason := "rate limited"
	if limit.message != "" {
		reason = "rate limited (" + limit.message + ")"
	}
	if !q.pauseUntil(limit.until, reason) {
		log.Print("mdblist: request with a previous API key was rate limited")
	}
}

// retryAfter reads Retry-After in either of its forms: delay seconds, which
// MDBList documents, or an HTTP date.
func retryAfter(header http.Header, now time.Time) (time.Time, bool) {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return time.Time{}, false
		}
		if seconds >= int64(maxCooldown/time.Second) {
			return now.Add(maxCooldown), true
		}
		return now.Add(time.Duration(seconds) * time.Second), true
	}
	if when, err := http.ParseTime(value); err == nil && when.After(now) {
		return when, true
	}
	return time.Time{}, false
}
