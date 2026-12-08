package embedding

import (
	"fmt"
	"math"
	"testing"
)

func BenchmarkSQLiteNearest768(b *testing.B) {
	for _, count := range []int{1608, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			store, err := openSQLite(b.Context(), b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			defer store.Close()
			v := make([]float32, 768)
			for j := range v {
				v[j] = float32(1 / math.Sqrt(768))
			}
			for start := 0; start < count; start += 100 {
				records := make([]Record, min(100, count-start))
				for j := range records {
					records[j] = Record{Key: Key{ID: fmt.Sprint(start + j)}, Digest: []byte("fixture"), Vector: v}
				}
				if err := store.Upsert(b.Context(), Facts, records); err != nil {
					b.Fatal(err)
				}
			}
			b.ResetTimer()
			for range b.N {
				hits, err := store.Nearest(b.Context(), Filter{Collection: Facts}, v, 10)
				if err != nil || len(hits) != 10 {
					b.Fatal(hits, err)
				}
			}
		})
	}
}
