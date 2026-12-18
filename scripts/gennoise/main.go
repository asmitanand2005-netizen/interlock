// Command gennoise writes the noisy corpus variants (corpus/stall/noisy)
// from the catalog cases and the seeds in internal/corpus. The output is the
// same every time; a test fails when a committed file differs from it.
//
// Run it from the module root: go run ./scripts/gennoise
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/asmitanand2005-netizen/interlock/internal/corpus"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

func main() {
	for _, v := range corpus.Variants {
		if err := write(v); err != nil {
			fmt.Fprintln(os.Stderr, "gennoise:", err)
			os.Exit(1)
		}
	}
}

func write(v corpus.Variant) error {
	base, err := workload.Load(filepath.Join("corpus", "stall", "catalog", v.Base))
	if err != nil {
		return err
	}
	data, err := corpus.NoisyFile(base, v)
	if err != nil {
		return err
	}
	dir := filepath.Join("corpus", "stall", "noisy")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, v.Base), data, 0o644)
}
