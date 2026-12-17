package pg

import (
	"context"
	"sort"
	"testing"
	"time"
)

// The reset benchmark compares the two CREATE DATABASE strategies on a
// template the size of a catalog case (10,000 orders rows). Run it with
// `make bench-reset`.
const benchSetup = `
CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int NOT NULL, total numeric);
INSERT INTO orders (user_id, total) SELECT g % 100, g FROM generate_series(1, 10000) g;
CREATE TABLE users (id int PRIMARY KEY);
INSERT INTO users SELECT g FROM generate_series(0, 99) g;
`

func BenchmarkReset(b *testing.B) {
	ctx, _, tpl := openTemplate(b, benchSetup)
	for _, strategy := range []Strategy{WALLog, FileCopy} {
		b.Run(string(strategy), func(b *testing.B) {
			var times []time.Duration
			for i := 0; i < b.N; i++ {
				d, err := tpl.TimeReset(ctx, strategy)
				if err != nil {
					b.Fatal(err)
				}
				times = append(times, d)
			}
			sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
			b.ReportMetric(float64(times[len(times)/2].Microseconds())/1000, "median-ms")
		})
	}
}

// TestResetIsFast is a guard, not a measurement: if a reset ever takes
// more than a second, exploring hundreds of schedules becomes impractical
// and something is wrong with the database settings.
func TestResetIsFast(t *testing.T) {
	ctx, _, tpl := openTemplate(t, benchSetup)
	for _, strategy := range []Strategy{WALLog, FileCopy} {
		d, err := tpl.TimeReset(context.WithoutCancel(ctx), strategy)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s reset: %v", strategy, d)
		if d > time.Second {
			t.Errorf("%s reset took %v", strategy, d)
		}
	}
}
