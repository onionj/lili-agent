package embedding

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"time"
)

type Sources struct{ Skills, History bool }

func (o Sources) includes(k Collection) bool {
	return k == Facts || k == Skills && o.Skills || k == History && o.History
}

type change struct {
	kind Collection
	id   string
}

// Service builds and repairs the optional search index outside the chat path.
type Service struct {
	retryDelay  time.Duration
	retryAt     time.Time
	rateBackoff time.Duration
	sources     Sources
	// SkillDocuments is installed by the workspace adapter before Configure.
	SkillDocuments VisitDocuments
	mu             sync.RWMutex
	observe        UsageObserver
	dataDir        string
	backendID      string
	source         *sql.DB
	client         Client
	cancel         context.CancelFunc
	done           chan struct{}
	wake           chan struct{}
	dirty          map[change]bool
	needProbe      bool
	failure        string
	active         *index
	state          string
	generation     uint64
	closed         bool
	coverage       coverageCache
	coverageWG     sync.WaitGroup
}

func NewService(source *sql.DB, dataDir string, observe UsageObserver) *Service {
	return &Service{retryDelay: 30 * time.Second, observe: observe, dataDir: dataDir, source: source, backendID: DefaultBackend, state: "off"}
}

func (s *Service) Configure(enabled bool, backendID string, c Client, sources Sources) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if enabled == (s.cancel != nil) && c == s.client && backendID == s.backendID && sources == s.sources {
		return
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.resetCoverage()
	s.generation++
	s.retryAt = time.Time{}
	s.rateBackoff = 0
	s.active = nil
	s.needProbe = false
	s.failure = ""
	s.state = "off"
	s.client = c
	s.backendID = backendID
	s.sources = sources
	if !enabled && c.Validate() != nil {
		return
	}
	prev := s.done
	done := make(chan struct{})
	s.done = done
	if !enabled {
		go s.prepareDisabledIndex(s.generation, backendID, c, prev, done)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	wake := make(chan struct{}, 1)
	s.cancel = cancel
	s.wake = wake
	s.dirty = make(map[change]bool)
	s.state = "indexing"
	go s.run(ctx, s.generation, backendID, c, sources, prev, done, wake)
}

// A saved model change also invalidates an existing index while indexing is off.
func (s *Service) prepareDisabledIndex(generation uint64, backendID string, c Client, prev, done chan struct{}) {
	defer close(done)
	if prev != nil {
		<-prev
	}
	s.mu.RLock()
	current := generation == s.generation
	s.mu.RUnlock()
	if !current {
		return
	}
	backend, ok := LookupBackend(backendID)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	status, err := backend.Inspect(ctx, s.dataDir)
	if err == nil && status.Exists {
		var idx *index
		idx, err = openIndex(ctx, backend.Open(s.dataDir), c, nil)
		if err == nil {
			err = idx.store.Close()
		}
	}
	if err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.generation == generation {
			s.failure = safeFailure(err)
		}
	}
}

func (s *Service) run(ctx context.Context, generation uint64, backendID string, c Client, sources Sources, prev, done chan struct{}, wake <-chan struct{}) {
	defer close(done)
	if prev != nil {
		<-prev
	}
	backend, ok := LookupBackend(backendID)
	if !ok {
		s.mu.Lock()
		if s.generation == generation {
			s.state = "unavailable"
			s.failure = "unknown vector backend"
		}
		s.mu.Unlock()
		return
	}
	open := backend.Open(s.dataDir)
	var idx *index
	defer func() {
		if idx != nil {
			idx.store.Close()
		}
	}()
	repair := time.NewTicker(5 * time.Minute)
	defer repair.Stop()
	full := true
	probe := true
	for ctx.Err() == nil {
		s.mu.Lock()
		if generation != s.generation {
			s.mu.Unlock()
			return
		}
		if delay := time.Until(s.retryAt); delay > 0 {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
				continue
			}
		}
		s.retryAt = time.Time{}
		probe = probe || s.needProbe
		s.needProbe = false
		s.state = "indexing"
		dirty := s.dirty
		s.dirty = make(map[change]bool)
		s.mu.Unlock()
		var err error
		if idx == nil {
			idx, err = openIndex(ctx, open, c, s.observe)
		}
		if err == nil && probe {
			_, err = c.Probe(ctx, s.observe)
			probe = err != nil
		}
		if err == nil {
			for _, kind := range []Collection{Facts, Skills, History} {
				if !sources.includes(kind) {
					continue
				}
				if full || dirty[change{}] || dirty[change{kind: kind}] {
					scan := scanDocuments(s.source, kind, "")
					if kind == Skills {
						scan = s.SkillDocuments
					}
					if scan != nil {
						err = idx.reconcile(ctx, kind, "", scan)
					}
				} else {
					for item := range dirty {
						if item.kind == kind {
							err = idx.reconcile(ctx, kind, item.id, scanDocuments(s.source, kind, item.id))
							if err != nil {
								break
							}
						}
					}
				}
				if err != nil {
					break
				}
			}
		}
		full = err != nil
		s.mu.Lock()
		if generation != s.generation {
			s.mu.Unlock()
			return
		}
		if s.pauseOnRateLimit(err) || time.Now().Before(s.retryAt) {
			s.mu.Unlock()
			continue
		}
		s.rateBackoff = 0
		if err == nil {
			s.active = idx
			s.state = "ready"
			s.coverage.revision++
			s.coverage.checked = time.Time{}
			s.failure = ""
		} else {
			s.active = nil
			s.state = "unavailable"
			s.failure = safeFailure(err)
			probe = true
		}
		s.mu.Unlock()
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.retryDelay):
			}
		} else {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-repair.C:
				full = true
			}
		}
	}
}

// Caller holds mu. The provider's requested pause is a lower bound, even for long quotas.
func (s *Service) pauseOnRateLimit(err error) bool {
	var status HTTPStatusError
	if !errors.As(err, &status) || status.Status != http.StatusTooManyRequests {
		return false
	}
	s.rateBackoff = min(max(s.retryDelay, 2*s.rateBackoff), 15*time.Minute)
	next := time.Now().Add(max(s.rateBackoff, status.RetryAfter))
	if next.After(s.retryAt) {
		s.retryAt = next
	}
	s.active = nil
	s.failure = status.Error()
	s.state = "rate_limited"
	return true
}

func (s *Service) Changed(kind Collection, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil && s.sources.includes(kind) {
		if len(s.dirty) >= 512 {
			s.dirty[change{}] = true
		} else {
			s.dirty[change{kind, id}] = true
		}
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}
func (s *Service) Status() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state
}

// IndexStatus combines the worker state with a read-only inspection of the selected backend.
type IndexStatus struct {
	State, Model, Backend, Failure string
	RetryAt                        time.Time
	Storage                        *StoreStats
	Coverage                       *Coverage
	Calculating                    bool
}

func (s *Service) IndexStatus(ctx context.Context) IndexStatus {
	s.mu.Lock()
	report := IndexStatus{State: s.state, Model: s.client.Model, Backend: s.backendID, Failure: s.failure, RetryAt: s.retryAt}
	fingerprint := s.client.Digest("")
	report.Coverage, report.Calculating = s.coverageStatus()
	s.mu.Unlock()
	if backend, ok := LookupBackend(report.Backend); ok {
		report.Backend = backend.Name()
		if stats, err := backend.Stats(ctx, s.dataDir, fingerprint); err == nil {
			report.Storage = &stats
		}
	}
	return report
}

func (s *Service) Details() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return map[string]string{"state": s.state, "last_error": s.failure}
}
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.resetCoverage()
	s.generation++
	s.retryAt = time.Time{}
	s.rateBackoff = 0
	s.active = nil
	s.state = "off"
	done := s.done
	s.mu.Unlock()
	if done != nil {
		<-done
	}
	s.coverageWG.Wait()
}

const SearchTimeout = 15 * time.Second

func (s *Service) Search(ctx context.Context, filter Filter, query string, limit int) ([]Hit, Client, error) {
	hits, client, _, err := s.SearchWithQueryVector(ctx, filter, query, limit)
	return hits, client, err
}

// SearchWithQueryVector reuses the query embedding for ranking excerpts.
func (s *Service) SearchWithQueryVector(ctx context.Context, filter Filter, query string, limit int) ([]Hit, Client, []float32, error) {
	s.mu.RLock()
	idx := s.active
	enabled := s.sources.includes(filter.Collection)
	s.mu.RUnlock()
	if idx == nil || !enabled {
		return nil, Client{}, nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, SearchTimeout)
	defer cancel()
	hits, vector, err := idx.search(ctx, filter, query, limit)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != idx {
		return nil, Client{}, nil, errors.New("embedding configuration changed")
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		if !s.pauseOnRateLimit(err) {
			s.active = nil
			s.state = "unavailable"
			s.failure = safeFailure(err)
		}
		s.needProbe = true
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	return hits, idx.client, vector, err
}

// ScorePassages ranks already-indexed history text using the same model as the search.
// Failure leaves the original retrieval results usable.
func (s *Service) ScorePassages(ctx context.Context, client Client, query []float32, passages []Passage) ([]float64, error) {
	s.mu.RLock()
	idx := s.active
	current := !s.closed && s.sources.History && idx != nil && idx.client == client
	s.mu.RUnlock()
	if !current {
		return nil, errors.New("embedding configuration changed")
	}
	vectors, err := idx.passageVectors(ctx, passages, len(query))
	if err != nil {
		return nil, err
	}
	scores := make([]float64, len(vectors))
	for i, vector := range vectors {
		if len(vector) != len(query) {
			return nil, errors.New("embedding dimension changed")
		}
		for j, value := range vector {
			scores[i] += float64(query[j]) * float64(value)
		}
	}
	return scores, nil
}
