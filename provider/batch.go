package provider

import (
	"context"
	"errors"
	"log"
	"maps"
	"sync"
	"time"
)

// Batching.
//
// The host calls GetMetadata once per item, but runs several match workers at
// once (eight by default), and a host running a bulk enrichment pass can run
// many more. MDBList's POST /{media_provider}/{media_type}/ answers a list of
// IDs in one request, so lookups for the same route that arrive within
// defaultBatchWindow of each other are sent together. A lookup that finds no
// partner goes out as the ordinary single-title GET. An idle route uses the much
// shorter idleBatchWindow, so a title refreshed on its own barely waits.
//
// MDBList's published schema allows 200 IDs per batch request, so the scheduler
// starts at maxBatchSize. When MDBList refuses a batch, the scheduler retries it
// in halves; if both halves go through without error, the refusal was about size
// and the route keeps the smaller limit for batchLimitTTL.

const (
	// defaultBatchWindow is how long the first lookup waits for company.
	defaultBatchWindow = 250 * time.Millisecond
	// idleBatchWindow replaces it on a route that has had no lookup for
	// batchIdleAfter. A lookup there is most likely one title refreshed on its
	// own; concurrent ones still arrive within milliseconds of each other.
	idleBatchWindow = 25 * time.Millisecond
	batchIdleAfter  = 5 * time.Second
	// maxBatchSize is the most IDs sent in one batch request.
	maxBatchSize = 200
	// maxSingleFallback is the most unanswered IDs per unmatched answer that are
	// looked up one by one. With more, halving finds the odd answers cheaper.
	maxSingleFallback = 8
	// batchLimitTTL is how long a lowered limit holds. A transient refusal
	// can lower it to one, which would otherwise turn batching off, and
	// multiply the requests a library costs, until the plugin restarts.
	batchLimitTTL = 24 * time.Hour
)

// learnedLimit is a lowered Batch Limit and when it lapses.
type learnedLimit struct {
	size  int
	until time.Time
}

// lookupResult is one lookup's answer: a title, no title (both nil), or the
// reason MDBList could not answer.
type lookupResult struct {
	response *mediaResponse
	err      error
}

// batchReply is the wire result of one batch POST, before any single-lookup
// fallback for unmatched answers. An error in its place means nothing more can
// be learned now: outage, quota, rejected key.
type batchReply struct {
	// rejected means MDBList refused the request itself (too many IDs, an ID
	// form the endpoint does not take), so smaller requests may work.
	rejected bool
	// answers is what MDBList said. An ID absent from it is unknown, unless
	// unmatched > 0 calls for asking again.
	answers   map[string]lookupResult
	unmatched int
	label     string
}

type (
	singleFetchFunc func(ctx context.Context, r route, externalID string) (*mediaResponse, error)
	batchFetchFunc  func(ctx context.Context, r route, ids []string) (batchReply, error)
)

// batchQueue collects the lookups for one route until it is flushed.
type batchQueue struct {
	ids     []string
	waiters map[string][]chan lookupResult
	timer   *time.Timer
}

// batchScheduler owns in-process Batch Window queuing, learned Batch Limits,
// and abort-safe chunk/half/fallback resolution over the wire seam.
type batchScheduler struct {
	fetchSingle singleFetchFunc
	fetchBatch  batchFetchFunc

	mu            sync.Mutex
	queues        map[route]*batchQueue
	lastLookup    map[route]time.Time
	limits        map[route]learnedLimit
	keyGeneration uint64
}

func newBatchScheduler(fetchSingle singleFetchFunc, fetchBatch batchFetchFunc) *batchScheduler {
	return &batchScheduler{
		fetchSingle: fetchSingle,
		fetchBatch:  fetchBatch,
		queues:      make(map[route]*batchQueue),
		lastLookup:  make(map[route]time.Time),
		limits:      make(map[route]learnedLimit),
	}
}

// resetLimits forgets any lowered Batch Limits, called when the API key
// changes so a new account starts back at maxBatchSize.
func (s *batchScheduler) resetLimits() {
	s.mu.Lock()
	s.keyGeneration++
	clear(s.limits)
	s.mu.Unlock()
}

// enqueue adds a lookup to its route's queue and returns the channel its
// answer arrives on. Every channel receives exactly one value.
func (s *batchScheduler) enqueue(r route, externalID string) <-chan lookupResult {
	answer := make(chan lookupResult, 1)

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	idle := now.Sub(s.lastLookup[r]) >= batchIdleAfter
	s.lastLookup[r] = now

	queue := s.queues[r]
	if queue == nil {
		window := defaultBatchWindow
		if idle {
			window = idleBatchWindow
		}
		queue = &batchQueue{waiters: make(map[string][]chan lookupResult)}
		s.queues[r] = queue
		queue.timer = time.AfterFunc(window, func() { s.flush(r, queue) })
	}
	if _, queued := queue.waiters[externalID]; !queued {
		queue.ids = append(queue.ids, externalID)
	}
	queue.waiters[externalID] = append(queue.waiters[externalID], answer)

	if len(queue.ids) >= s.limitLocked(r) {
		// Full: send now rather than waiting out the window.
		queue.timer.Stop()
		delete(s.queues, r)
		go s.run(r, queue.ids, queue.waiters)
	}
	return answer
}

// flush sends a queue whose window has ended, unless it was already sent
// because it filled up.
func (s *batchScheduler) flush(r route, queue *batchQueue) {
	s.mu.Lock()
	if s.queues[r] != queue {
		s.mu.Unlock()
		return
	}
	delete(s.queues, r)
	s.mu.Unlock()

	s.run(r, queue.ids, queue.waiters)
}

// run resolves one flushed queue and answers every waiter. It runs on its own
// context: the lookups in a batch belong to different host calls, and one of
// them giving up must not cancel the others.
func (s *batchScheduler) run(r route, ids []string, waiters map[string][]chan lookupResult) {
	ctx, cancel := context.WithTimeout(context.Background(), requestBudget)
	defer cancel()

	results, _ := s.resolve(ctx, r, ids)
	for id, channels := range waiters {
		for _, channel := range channels {
			channel <- results[id]
		}
	}
}

// resolve answers a set of IDs for one route, as one batch where it can. An ID
// absent from results is a title MDBList does not know. accepted reports
// whether every ID in the call went through without an error, as opposed to
// being refused or failing.
func (s *batchScheduler) resolve(ctx context.Context, r route, ids []string) (results map[string]lookupResult, accepted bool) {
	if len(ids) == 1 {
		response, err := s.fetchSingle(ctx, r, ids[0])
		return map[string]lookupResult{ids[0]: {response: response, err: err}}, err == nil
	}

	// The limit may have dropped after this queue filled.
	s.mu.Lock()
	limit := s.limitLocked(r)
	generation := s.keyGeneration
	s.mu.Unlock()
	if len(ids) > limit {
		return s.resolveChunks(ctx, r, ids, limit)
	}

	reply, err := s.fetchBatch(ctx, r, ids)
	if err != nil {
		results = make(map[string]lookupResult, len(ids))
		fillError(results, ids, err)
		return results, false
	}
	if !reply.rejected {
		if reply.unmatched > 0 {
			s.fallbackUnmatched(ctx, r, ids, reply.answers, reply.unmatched, reply.label)
		}
		return reply.answers, allSucceeded(reply.answers)
	}

	// MDBList refused the batch itself: try the two halves, which at one ID
	// each is the single GET. Only when both halves then go through without
	// error is the refusal about size, so only then is the smaller limit
	// remembered. A refusal caused by one bad ID keeps failing in whichever
	// half holds it, and must not turn batching off for every later lookup on
	// the route.
	half := (len(ids) + 1) / 2
	results, accepted = s.resolveChunks(ctx, r, ids, half)
	if accepted {
		s.lowerLimit(r, half, generation)
	}
	return results, false
}

// resolveChunks resolves ids in groups of at most limit, stopping early on a
// client-wide failure or expired batch budget.
func (s *batchScheduler) resolveChunks(ctx context.Context, r route, ids []string, limit int) (map[string]lookupResult, bool) {
	results := make(map[string]lookupResult, len(ids))
	accepted := true
	for len(ids) > 0 {
		chunkIDs := ids[:min(limit, len(ids))]
		ids = ids[len(chunkIDs):]
		chunk, ok := s.resolve(ctx, r, chunkIDs)
		maps.Copy(results, chunk)
		accepted = accepted && ok
		if abortErr := batchAbortError(ctx, chunkIDs, chunk); abortErr != nil && len(ids) > 0 {
			fillError(results, ids, abortErr)
			return results, false
		}
	}
	return results, accepted
}

// fallbackUnmatched asks again for the IDs a batch left unanswered when it also
// held answers that match no requested ID, since one of those may belong to any
// of them. Halving a long list first finds a few odd answers in few requests.
func (s *batchScheduler) fallbackUnmatched(ctx context.Context, r route, ids []string, answers map[string]lookupResult, unmatched int, label string) {
	var unanswered []string
	for _, id := range ids {
		if _, answered := answers[id]; !answered {
			unanswered = append(unanswered, id)
		}
	}
	log.Printf("mdblist: %d answers to %s matched no requested ID; asking again for the %d unanswered IDs", unmatched, label, len(unanswered))
	size := 1
	if len(unanswered) > maxSingleFallback*unmatched {
		size = (len(unanswered) + 1) / 2
	}
	results, _ := s.resolveChunks(ctx, r, unanswered, size)
	maps.Copy(answers, results)
}

func allSucceeded(answers map[string]lookupResult) bool {
	for _, result := range answers {
		if result.err != nil {
			return false
		}
	}
	return true
}

func fillError(results map[string]lookupResult, ids []string, err error) {
	for _, id := range ids {
		results[id] = lookupResult{err: err}
	}
}

// Quota errors belong to the key that sent the request. Let send check the
// current key before each remaining request, including after a key change.
func isClientAbortError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx.Err() != nil || errors.Is(err, ErrNotConfigured) {
		return true
	}
	rejection, ok := errors.AsType[*keyRejection](err)
	return ok && !rejection.quota.isRetired()
}

func batchAbortError(ctx context.Context, ids []string, results map[string]lookupResult) error {
	for _, id := range ids {
		if err := results[id].err; isClientAbortError(ctx, err) {
			return err
		}
	}
	return ctx.Err()
}

func (s *batchScheduler) limitLocked(r route) int {
	if limit, ok := s.limits[r]; ok && time.Now().Before(limit.until) {
		return limit.size
	}
	return maxBatchSize
}

func (s *batchScheduler) lowerLimit(r route, limit int, generation uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A key change during the refused request or either retry invalidates the limit.
	if generation == s.keyGeneration && limit < s.limitLocked(r) {
		s.limits[r] = learnedLimit{size: limit, until: time.Now().Add(batchLimitTTL)}
		log.Printf("mdblist: batch limit for %s lowered to %d", r.label(), limit)
	}
}
