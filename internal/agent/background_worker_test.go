package agent

import (
	"bytes"
	"testing"

	"github.com/onionj/lili-agent/pkg/logger"

	"github.com/stretchr/testify/require"
)

func TestBackgroundReviewCadenceCountsTurnsAndToolRoundsIndependently(t *testing.T) {
	r := backgroundReviewer{memoryEvery: 3, skillEvery: 4}
	s := &reviewSession{}

	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 2}))
	require.Equal(t, skillReview, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 2}))
	s.completeReview(skillReview)
	require.Equal(t, memoryReview, r.recordDeliveredTurn(s, &reviewCandidate{}))
	s.completeReview(memoryReview)
	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{}))
}

func TestBackgroundReviewCadenceCombinesDueReviewsAndRetainsPendingWork(t *testing.T) {
	r := backgroundReviewer{memoryEvery: 2, skillEvery: 3}
	s := &reviewSession{}

	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 2}))
	require.Equal(t, memoryReview|skillReview, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 100}))
	require.Equal(t, memoryReview|skillReview, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 100}))
	require.Equal(t, 2, s.memoryTurns)
	require.Equal(t, 3, s.skillIterations)
	s.completeReview(memoryReview | skillReview)
	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{}))
}

func TestBackgroundReviewCadenceCanDisableEachReview(t *testing.T) {
	s := &reviewSession{}
	r := backgroundReviewer{memoryEvery: 0, skillEvery: 1}
	require.Equal(t, skillReview, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 1}))

	s = &reviewSession{}
	r = backgroundReviewer{memoryEvery: 1, skillEvery: 0}
	require.Equal(t, memoryReview, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 10}))
}

func TestBackgroundReviewCadenceResetsOnlyDomainWrittenByForeground(t *testing.T) {
	r := backgroundReviewer{memoryEvery: 2, skillEvery: 3}
	s := &reviewSession{}

	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 1}))
	require.Equal(t, skillReview, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 2, memoryWritten: true}))
	s.completeReview(skillReview)
	require.Zero(t, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 2}))
	require.Equal(t, memoryReview, r.recordDeliveredTurn(s, &reviewCandidate{toolIterations: 1, skillWritten: true}))
}

func TestBackgroundReviewKeepsDueCountersWhenAllWorkersAreBusy(t *testing.T) {
	var logs bytes.Buffer
	log, err := logger.New(logger.Config{Level: "debug", Format: "json", Output: &logs})
	require.NoError(t, err)
	a := &Agent{logger: log}
	a.EnableBackgroundReviewCadence(1, 2, nil)
	r := a.backgroundReview
	r.running = maxReviewWorkers
	const sessionID = "busy-review"

	turn := r.beginTurn(sessionID)
	a.CompleteBackgroundReview(t.Context(), &AgentResponse{
		SessionID: sessionID,
		review:    &reviewCandidate{turn: turn, toolIterations: 3},
	})

	require.Contains(t, logs.String(), "background review deferred")
	require.Contains(t, logs.String(), sessionID)
	session := r.sessions[sessionID]
	require.Equal(t, 1, session.memoryTurns)
	require.Equal(t, 2, session.skillIterations)
	require.Nil(t, session.cancel)
	require.Equal(t, memoryReview|skillReview, r.recordDeliveredTurn(session, &reviewCandidate{}))
}
