package agent

import (
	"bytes"
	"testing"
	"time"

	"github.com/onionj/lili-agent/pkg/logger"

	"github.com/stretchr/testify/require"
)

func TestSkillReviewIgnoresRoutineBrowserWork(t *testing.T) {
	r := backgroundReviewer{memoryEvery: 2, skillEvery: 2}
	s := &reviewSession{}
	var records []ToolExecutionRecord
	for range 40 {
		for _, action := range []string{"open", "read", "click", "scroll", "wait_for"} {
			records = append(records, ToolExecutionRecord{Name: "browser", Arguments: `{"action":"` + action + `"}`, Result: `"page"`})
		}
	}
	records = append(records, ToolExecutionRecord{Name: "browser", Arguments: `{"action":"upload"}`, Result: `{"error":"unavailable"}`})
	require.False(t, skillReviewEligible(records))
	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: skillReviewEligible(records)}))
	require.Equal(t, memoryReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: skillReviewEligible(records)}))
	s.completeReview(memoryReview)

	for range 40 {
		records = append(records, ToolExecutionRecord{Name: "browser", Arguments: `{"action":"fill_fields"}`, Result: `"form updated"`})
	}
	require.True(t, skillReviewEligible(records))
	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: skillReviewEligible(records)}))
	require.Equal(t, memoryReview|skillReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: skillReviewEligible(records)}))
}

func TestBackgroundReviewCadenceCountsTurnsAndSkillWorkIndependently(t *testing.T) {
	r := backgroundReviewer{memoryEvery: 3, skillEvery: 2}
	s := &reviewSession{}

	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))
	require.Equal(t, skillReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))
	s.completeReview(skillReview)
	require.Equal(t, memoryReview, r.recordDeliveredTurn(s, &reviewCandidate{}))
	s.completeReview(memoryReview)
	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{}))
}

func TestBackgroundReviewCadenceCombinesDueReviewsAndRetainsPendingWork(t *testing.T) {
	r := backgroundReviewer{memoryEvery: 2, skillEvery: 2}
	s := &reviewSession{}

	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))
	require.Equal(t, memoryReview|skillReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))
	require.Equal(t, memoryReview|skillReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))
	require.Equal(t, 2, s.memoryTurns)
	require.Equal(t, 2, s.skillTurns)
	s.completeReview(memoryReview | skillReview)
	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{}))
}

func TestBackgroundReviewCadenceCanDisableEachReview(t *testing.T) {
	s := &reviewSession{}
	r := backgroundReviewer{memoryEvery: 0, skillEvery: 1}
	require.Equal(t, skillReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))

	s = &reviewSession{}
	r = backgroundReviewer{memoryEvery: 1, skillEvery: 0}
	require.Equal(t, memoryReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))
}

func TestBackgroundReviewCadenceResetsOnlyDomainWrittenByForeground(t *testing.T) {
	r := backgroundReviewer{memoryEvery: 2, skillEvery: 2}
	s := &reviewSession{}

	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))
	require.Equal(t, skillReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true, memoryWritten: true}))
	s.completeReview(skillReview)
	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true}))
	require.Equal(t, memoryReview, r.recordDeliveredTurn(s, &reviewCandidate{skillWork: true, skillWritten: true}))
}

func TestBackgroundReviewKeepsDueCountersWhenAllWorkersAreBusy(t *testing.T) {
	var logs bytes.Buffer
	log, err := logger.New(logger.Config{Level: "debug", Format: "json", Output: &logs})
	require.NoError(t, err)
	a := &Agent{logger: log}
	a.EnableBackgroundReviewCadence(1, 1, time.Hour, nil)
	defer a.StopBackgroundReview()
	r := a.backgroundReview
	r.running = maxReviewWorkers
	const sessionID = "busy-review"

	turn := r.beginTurn(sessionID)
	a.CompleteBackgroundReview(t.Context(), &AgentResponse{
		SessionID: sessionID,
		review:    &reviewCandidate{turn: turn, skillWork: true},
	})

	require.NotNil(t, r.sessions[sessionID].timer)
	session := r.sessions[sessionID]
	require.Equal(t, 1, session.memoryTurns)
	require.Equal(t, 1, session.skillTurns)
	require.Nil(t, session.cancel)
	require.Equal(t, memoryReview|skillReview, r.recordDeliveredTurn(session, &reviewCandidate{}))
}
