package workload

import (
	"io/fs"
	"path/filepath"
	"testing"
)

// Every corpus file loads, and states its ground truth and each hold.
func TestCorpusLoads(t *testing.T) {
	n := 0
	err := filepath.WalkDir("../../corpus", func(path string, d fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(path) != ".yaml" {
			return err
		}
		n++
		w, err := Load(path)
		if err != nil {
			t.Error(err)
			return nil
		}
		if w.Expect == "" || w.Pattern == "" || (w.Expect == "stall") != (w.ExpectFinding != "" && w.Mechanism != "") {
			t.Errorf("%s: expect, pattern, and for a stall expect_finding and mechanism, are required", path)
		}
		for i, s := range w.Migration.Statements {
			if s.Hold == "" {
				t.Errorf("%s: migration statement %d states no hold", path, i+1)
			}
		}
		return nil
	})
	if err != nil || n == 0 {
		t.Fatalf("%d corpus files, err %v", n, err)
	}
}
