package embedding

import "sort"

// Fuse merges two ranked lists by reciprocal rank, preserving lexical order on ties.
func Fuse[T any](lexical, semantic []T, limit int, id func(T) string, mark func(*T, string)) []T {
	type candidate struct {
		value T
		score float64
		via   string
	}
	var ranked []candidate
	positions := make(map[string]int)
	for n, list := range [][]T{lexical, semantic} {
		source := []string{"lexical", "semantic"}[n]
		seen := make(map[string]bool, len(list))
		for rank, item := range list {
			key := id(item)
			if seen[key] {
				continue
			}
			seen[key] = true
			pos, ok := positions[key]
			if !ok {
				pos = len(ranked)
				positions[key] = pos
				ranked = append(ranked, candidate{value: item, via: source})
			} else {
				ranked[pos].via = "lexical+semantic"
			}
			// A first-place exact or semantic hit can outrank weak agreement deep in both lists.
			ranked[pos].score += 1 / float64(2+rank)
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	out := make([]T, 0, min(limit, len(ranked)))
	for _, r := range ranked[:min(limit, len(ranked))] {
		mark(&r.value, r.via)
		out = append(out, r.value)
	}
	return out
}
