package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Batching.
//
// The host calls GetMetadata once per item, but runs several match workers at
// once (eight by default), and a host running a bulk enrichment pass can run
// many more. MDBList's POST /{media_provider}/{media_type}/ answers a list of
// IDs in one request, so lookups for the same route that arrive within
// batchWindow of each other are sent together. A lookup that finds no partner
// goes out as the ordinary single-title GET, so an idle library pays only the
// window's latency.
//
// Nothing in MDBList's published schema states the batch endpoint's ID limit.
// Its ratings batch allows 10 IDs per request for regular accounts and 100 for
// supporters, so the client starts at maxBatchSize. When MDBList refuses a
// batch, the client retries it in halves; if both halves go through, the
// refusal was about size and the route keeps the smaller limit for
// batchLimitTTL.

const (
	// defaultBatchWindow is how long the first lookup waits for company.
	defaultBatchWindow = 250 * time.Millisecond
	// maxBatchSize is the most IDs sent in one batch request.
	maxBatchSize = 100
	// batchLimitTTL is how long a lowered limit holds. A transient refusal
	// can lower it to one, which would otherwise turn batching off, and
	// multiply the requests a library costs, until the plugin restarts.
	batchLimitTTL = 24 * time.Hour
)

// learnedLimit is a lowered batch limit and when it lapses.
type learnedLimit struct {
	size  int
	until time.Time
}

// batchKey is one MDBList route: IDs are only batchable with IDs of the same
// provider and media type.
type batchKey struct {
	idProvider string
	mediaType  string
}

// lookupResult is one lookup's answer: a title, no title (both nil), or the
// reason MDBList could not answer.
type lookupResult struct {
	response *mediaResponse
	err      error
}

// batchQueue collects the lookups for one route until it is flushed.
type batchQueue struct {
	ids     []string
	waiters map[string][]chan lookupResult
	timer   *time.Timer
}

// batchOutcome classifies a batch request.
type batchOutcome int

const (
	// batchAnswered means the returned map is MDBList's answer; an ID absent
	// from it is a title MDBList does not know.
	batchAnswered batchOutcome = iota
	// batchRejected means MDBList refused the request itself (too many IDs,
	// an ID form the endpoint does not take), so smaller requests may work.
	batchRejected
	// batchFailed means nothing more can be learned now: outage, quota,
	// rejected key. The accompanying error says which.
	batchFailed
)

// enqueue adds a lookup to its route's queue and returns the channel its
// answer arrives on. Every channel receives exactly one value.
func (c *Client) enqueue(key batchKey, externalID string) <-chan lookupResult {
	answer := make(chan lookupResult, 1)

	c.batchMu.Lock()
	defer c.batchMu.Unlock()

	queue := c.queues[key]
	if queue == nil {
		queue = &batchQueue{waiters: make(map[string][]chan lookupResult)}
		c.queues[key] = queue
		queue.timer = time.AfterFunc(defaultBatchWindow, func() { c.flush(key, queue) })
	}
	if _, queued := queue.waiters[externalID]; !queued {
		queue.ids = append(queue.ids, externalID)
	}
	queue.waiters[externalID] = append(queue.waiters[externalID], answer)

	if len(queue.ids) >= c.batchLimitLocked(key) {
		// Full: send now rather than waiting out the window.
		queue.timer.Stop()
		delete(c.queues, key)
		go c.run(key, queue.ids, queue.waiters)
	}
	return answer
}

// flush sends a queue whose window has ended, unless it was already sent
// because it filled up.
func (c *Client) flush(key batchKey, queue *batchQueue) {
	c.batchMu.Lock()
	if c.queues[key] != queue {
		c.batchMu.Unlock()
		return
	}
	delete(c.queues, key)
	c.batchMu.Unlock()

	c.run(key, queue.ids, queue.waiters)
}

// run resolves one flushed queue and answers every waiter. It runs on its own
// context: the lookups in a batch belong to different host calls, and one of
// them giving up must not cancel the others.
func (c *Client) run(key batchKey, ids []string, waiters map[string][]chan lookupResult) {
	ctx, cancel := context.WithTimeout(context.Background(), requestBudget)
	defer cancel()

	results, _ := c.resolve(ctx, key, ids)
	for id, channels := range waiters {
		for _, channel := range channels {
			channel <- results[id]
		}
	}
}

// resolve answers a set of IDs for one route, as one batch where it can. An ID
// absent from results is a title MDBList does not know. accepted reports
// whether MDBList took the request as sent (answered it, or for a single
// title, said it does not know it), as opposed to refusing it or failing.
func (c *Client) resolve(ctx context.Context, key batchKey, ids []string) (results map[string]lookupResult, accepted bool) {
	if len(ids) == 1 {
		response, accepted, err := c.fetchSingle(ctx, key, ids[0])
		return map[string]lookupResult{ids[0]: {response: response, err: err}}, accepted
	}

	// The limit may have dropped after this queue filled.
	c.batchMu.Lock()
	limit := c.batchLimitLocked(key)
	c.batchMu.Unlock()
	if len(ids) > limit {
		results = make(map[string]lookupResult, len(ids))
		accepted = true
		for start := 0; start < len(ids); start += limit {
			end := min(start+limit, len(ids))
			chunk, ok := c.resolve(ctx, key, ids[start:end])
			for id, result := range chunk {
				results[id] = result
			}
			accepted = accepted && ok
		}
		return results, accepted
	}

	answers, outcome, err := c.fetchBatch(ctx, key, ids)
	switch outcome {
	case batchAnswered:
		return answers, true
	case batchFailed:
		results = make(map[string]lookupResult, len(ids))
		for _, id := range ids {
			results[id] = lookupResult{err: err}
		}
		return results, false
	}

	// MDBList refused the batch itself: try the two halves, which at one ID
	// each is the single GET. Only when both halves then go through is the
	// refusal about size, so only then is the smaller limit remembered. A
	// refusal caused by one bad ID keeps failing in whichever half holds it,
	// and must not turn batching off for every later lookup on the route.
	half := len(ids) / 2
	left, leftAccepted := c.resolve(ctx, key, ids[:half])
	right, rightAccepted := c.resolve(ctx, key, ids[half:])
	for id, result := range right {
		left[id] = result
	}
	if leftAccepted && rightAccepted {
		c.lowerBatchLimit(key, len(ids)-half)
	}
	return left, false
}

// fetchBatch sends one batch request. err is set exactly when the outcome is
// batchFailed.
func (c *Client) fetchBatch(ctx context.Context, key batchKey, ids []string) (map[string]lookupResult, batchOutcome, error) {
	path := fmt.Sprintf("/%s/%s/",
		url.PathEscape(key.idProvider),
		url.PathEscape(key.mediaType),
	)
	label := fmt.Sprintf("batch of %d %s/%s", len(ids), key.idProvider, key.mediaType)

	payload, err := json.Marshal(struct {
		IDs []any `json:"ids"`
	}{IDs: batchIDs(key, ids)})
	if err != nil {
		log.Printf("mdblist: encode %s: %v", label, err)
		return nil, batchFailed, fmt.Errorf("%w: encode batch: %v", ErrUnavailable, err)
	}

	status, body, err := c.send(ctx, http.MethodPost, path, payload, maxBatchBody, label)
	if err != nil {
		return nil, batchFailed, err
	}

	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge, http.StatusRequestURITooLong, http.StatusUnprocessableEntity:
		// The request itself was refused: too many IDs, an ID form the
		// endpoint does not take, or no batch route for this account.
		log.Printf("mdblist: HTTP %d for %s; retrying in smaller requests", status, label)
		return nil, batchRejected, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, batchFailed, rejected(status)
	}
	if status >= 400 {
		log.Printf("mdblist: HTTP %d for %s", status, label)
		return nil, batchFailed, fmt.Errorf("%w: HTTP %d", ErrUnavailable, status)
	}

	var elements []json.RawMessage
	if err := json.Unmarshal(body, &elements); err != nil {
		// Not the documented array. MDBList reports some failures, the
		// daily quota among them, as a 200 error object; any other non-array
		// 200 body (such as an upstream HTML error page) is an outage, not a
		// batch-size refusal, so splitting it would spend requests for nothing.
		var envelope mediaResponse
		if json.Unmarshal(body, &envelope) == nil && envelope.Error != "" {
			return nil, batchFailed, c.noteInBandError(envelope.Error, ErrUnavailable)
		}
		log.Printf("mdblist: unexpected answer to %s: %v", label, err)
		return nil, batchFailed, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}

	requested := make(map[string]bool, len(ids))
	for _, id := range ids {
		requested[id] = true
	}

	var unattributableErr error
	answers := make(map[string]lookupResult, len(ids))
	unmatched := 0
	for _, element := range elements {
		if string(element) == "null" {
			// A placeholder carries no ID to misplace; its title is unknown.
			continue
		}
		decoded, err := decodeMedia(element, label)
		if err != nil {
			log.Printf("mdblist: decode element in %s: %v", label, err)
			unmatched++
			continue
		}
		id := answeredID(key, decoded)
		if decoded.Error != "" {
			err := c.noteInBandError(decoded.Error, ErrUnusableAnswer)
			if requested[id] {
				answers[id] = lookupResult{err: err}
			} else if unattributableErr == nil || errors.Is(err, ErrQuotaExhausted) {
				unattributableErr = err
			}
			continue
		}
		if decoded.Response != nil && !*decoded.Response {
			if requested[id] {
				answers[id] = lookupResult{}
			}
			continue
		}
		if !requested[id] {
			// An answer that cannot be tied to a requested ID is dropped:
			// attaching it by position would risk another title's ratings.
			unmatched++
			continue
		}
		answers[id] = lookupResult{response: decoded}
	}
	if unattributableErr != nil {
		for _, id := range ids {
			if _, ok := answers[id]; !ok {
				answers[id] = lookupResult{err: unattributableErr}
			}
		}
		return answers, batchAnswered, nil
	}
	if unmatched > 0 {
		// A dropped answer may belong to any unanswered ID, so those are
		// asked singly instead of being recorded as unknown titles. Stop
		// early if a client-wide failure or the batch budget cuts the loop
		// short, so remaining IDs do not issue doomed requests.
		log.Printf("mdblist: %d answers to %s matched no requested ID; looking up the unanswered IDs singly", unmatched, label)
		var stopErr error
		for _, id := range ids {
			if _, answered := answers[id]; answered {
				continue
			}
			if stopErr != nil {
				answers[id] = lookupResult{err: stopErr}
				continue
			}
			response, _, err := c.fetchSingle(ctx, key, id)
			answers[id] = lookupResult{response: response, err: err}
			if isAbortFallbackError(ctx, err) {
				stopErr = err
			}
		}
	}
	return answers, batchAnswered, nil
}

func isAbortFallbackError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	return ctx.Err() != nil ||
		errors.Is(err, ErrQuotaExhausted) ||
		errors.Is(err, ErrKeyRejected) ||
		errors.Is(err, ErrNotConfigured)
}

// batchIDs encodes IDs the way the endpoint's schema types them: TMDB IDs as
// numbers, everything else as strings.
func batchIDs(key batchKey, ids []string) []any {
	encoded := make([]any, 0, len(ids))
	for _, id := range ids {
		if key.idProvider == "tmdb" {
			if number, err := strconv.ParseInt(id, 10, 64); err == nil {
				encoded = append(encoded, number)
				continue
			}
		}
		encoded = append(encoded, id)
	}
	return encoded
}

// answeredID is the requested-ID form of a batch element's own ID for the
// batch's provider. lookupID lowercases IMDb IDs, so this does too.
func answeredID(key batchKey, response *mediaResponse) string {
	switch key.idProvider {
	case "imdb":
		return strings.ToLower(strings.TrimSpace(response.IDs.IMDB))
	case "tmdb":
		return string(response.IDs.TMDB)
	default:
		return ""
	}
}

func (c *Client) batchLimitLocked(key batchKey) int {
	if limit, ok := c.batchLimits[key]; ok && time.Now().Before(limit.until) {
		return limit.size
	}
	return maxBatchSize
}

func (c *Client) lowerBatchLimit(key batchKey, limit int) {
	if limit < 1 {
		limit = 1
	}
	c.batchMu.Lock()
	defer c.batchMu.Unlock()
	if limit < c.batchLimitLocked(key) {
		c.batchLimits[key] = learnedLimit{size: limit, until: time.Now().Add(batchLimitTTL)}
		log.Printf("mdblist: batch limit for %s/%s lowered to %d", key.idProvider, key.mediaType, limit)
	}
}
