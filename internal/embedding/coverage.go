package embedding

import (
	"context"
	"fmt"
	"time"
)

// Coverage counts the chunks eligible under the current model and source settings.
type Coverage struct{ Pending, Total int }

func (c Coverage) PendingPercent() float64 {
	if c.Total == 0 {
		return 0
	}
	return 100 * float64(c.Pending) / float64(c.Total)
}

func (s *Service) measureCoverage(ctx context.Context, backendID string, client Client, sources Sources) (Coverage, error) {
	var result Coverage
	backend, ok := LookupBackend(backendID)
	if !ok {
		return result, fmt.Errorf("unknown vector backend %q", backendID)
	}
	for _, kind := range []Collection{Facts, Skills, History} {
		if !sources.includes(kind) {
			continue
		}
		scan := scanDocuments(s.source, kind, "")
		if kind == Skills {
			scan = s.SkillDocuments
		}
		if scan == nil {
			continue
		}
		known, err := backend.ReadDigests(ctx, s.dataDir, kind)
		if err != nil {
			return Coverage{}, err
		}
		err = scan(ctx, func(d Document) error {
			return d.visitParts(kind, func(part int, text string) error {
				result.Total++
				if known[Key{ID: d.ID, Part: part}] != string(client.Digest(text)) {
					result.Pending++
				}
				return nil
			})
		})
		if err != nil {
			return Coverage{}, err
		}
	}
	return result, nil
}

type coverageCache struct {
	result   *Coverage
	checked  time.Time
	cancel   context.CancelFunc
	revision uint64
}

// Caller holds mu. Share a scan between panel viewers without delaying their requests.
func (s *Service) coverageStatus() (*Coverage, bool) {
	if s.closed || s.cancel == nil || s.source == nil {
		return nil, false
	}
	cache := &s.coverage
	if cache.cancel == nil && time.Since(cache.checked) >= 10*time.Second {
		ctx, cancel := context.WithCancel(context.Background())
		cache.cancel = cancel
		backend, client, sources, generation, revision := s.backendID, s.client, s.sources, s.generation, cache.revision
		s.coverageWG.Add(1)
		go func() {
			defer s.coverageWG.Done()
			defer cancel()
			result, err := s.measureCoverage(ctx, backend, client, sources)
			s.mu.Lock()
			defer s.mu.Unlock()
			if generation != s.generation {
				return
			}
			cache.cancel = nil
			cache.checked = time.Now()
			if revision != cache.revision {
				cache.checked = time.Time{}
			}
			cache.result = nil
			if err == nil {
				cache.result = &result
			}
		}()
	}
	return cache.result, cache.cancel != nil
}

func (s *Service) resetCoverage() {
	if s.coverage.cancel != nil {
		s.coverage.cancel()
	}
	s.coverage = coverageCache{}
}
