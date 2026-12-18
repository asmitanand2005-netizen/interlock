package corpus

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

const stall = "../../corpus/stall"

func loadBase(t *testing.T, file string) *workload.Workload {
	t.Helper()
	w, err := workload.Load(filepath.Join(stall, "catalog", file))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// The committed variants are exactly what the generator writes, so nobody
// has edited one, and the seeds reproduce them.
func TestNoisyFilesAreGenerated(t *testing.T) {
	files, err := os.ReadDir(filepath.Join(stall, "noisy"))
	if err != nil || len(files) != len(Variants) {
		t.Fatalf("%d noisy files for %d variants, err %v", len(files), len(Variants), err)
	}
	for _, v := range Variants {
		want, err := NoisyFile(loadBase(t, v.Base), v)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(stall, "noisy", v.Base))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s differs from the generator's output; run go run ./scripts/gennoise", v.Base)
		}
	}
}

// Whatever the seed: 10 to 15 statements, at most one extra session, a
// valid workload, the base case intact inside it (so it is still the
// minimal core), and the migrated table used by noise only outside
// transactions and only in the base case's own sessions.
func TestNoisyKeepsTheBaseCase(t *testing.T) {
	sizes := map[int]bool{}
	for _, v := range Variants {
		base := loadBase(t, v.Base)
		for seed := range uint64(200) {
			w, err := Noisy(base, seed)
			if err != nil {
				t.Fatalf("%s seed %d: %v", v.Base, seed, err)
			}
			n := len(w.Migration.Statements)
			for name, s := range w.Sessions {
				n += len(s.Statements)
				if rest := missing(base.Sessions[name].Statements, s.Statements); len(rest) > 0 {
					t.Errorf("%s seed %d: session %s lost %q", v.Base, seed, name, rest)
				}
				_, inBase := base.Sessions[name]
				for i, sql := range s.Statements {
					if slices.Contains(noiseOutside, sql) && (!inBase || inTransaction(s.Statements[:i])) {
						t.Errorf("%s seed %d: %s.%d could stall in a way the base case cannot: %s", v.Base, seed, name, i+1, sql)
					}
				}
			}
			if n < minStatements || n > maxStatements || len(w.Sessions) > len(base.Sessions)+1 {
				t.Errorf("%s seed %d: %d statements, %d sessions", v.Base, seed, n, len(w.Sessions))
			}
			sizes[n] = true
		}
	}
	if len(sizes) != maxStatements-minStatements+1 {
		t.Errorf("sizes drawn: %v, want every one from %d to %d", sizes, minStatements, maxStatements)
	}
}

// missing returns the part of want that is not a subsequence of got.
func missing(want, got []string) []string {
	for _, s := range got {
		if len(want) > 0 && want[0] == s {
			want = want[1:]
		}
	}
	return want
}
