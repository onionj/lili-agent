package embedding

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFusionLabelsBothAndRanksConsensusFirst(t *testing.T) {
	type row struct{ id, via string }
	results := Fuse([]row{{id: "lex"}, {id: "both"}}, []row{{id: "sem"}, {id: "both"}}, 3, func(r row) string { return r.id }, func(r *row, s string) { r.via = s })
	require.Equal(t, []row{{"both", "lexical+semantic"}, {"lex", "lexical"}, {"sem", "semantic"}}, results)
}

func TestStrongSingleSourceHitsSurviveWeakConsensus(t *testing.T) {
	lex := []string{"exact", "a", "b", "c", "d", "e", "f"}
	sem := []string{"paraphrase", "f", "e", "d", "c", "b", "a"}
	got := Fuse(lex, sem, 5, func(v string) string { return v }, func(*string, string) {})
	require.Contains(t, got, "exact")
	require.Contains(t, got, "paraphrase")
}
