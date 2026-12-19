package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/asmitanand2005-netizen/interlock/internal/eval"
)

// evalPath runs the evaluation in the config file and writes eval.json and
// eval.md into outDir. It measures; whether the results are good is for
// the reader, so a written report is exit 0 whatever it says.
func evalPath(ctx context.Context, path, dsn, squawk, outDir string, out io.Writer) (int, error) {
	cfg, err := eval.LoadConfig(path)
	if err != nil {
		return ExitError, err
	}
	if d, err := os.Stat(outDir); err != nil || !d.IsDir() {
		return ExitError, fmt.Errorf("-o %s: not a folder", outDir)
	}
	rep, err := eval.Run(ctx, dsn, cfg, squawk, out)
	if err != nil {
		return ExitError, err
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return ExitError, err
	}
	jsonPath, mdPath := filepath.Join(outDir, "eval.json"), filepath.Join(outDir, "eval.md")
	if err := os.WriteFile(jsonPath, append(data, '\n'), 0o644); err != nil {
		return ExitError, err
	}
	if err := os.WriteFile(mdPath, []byte(eval.Markdown(rep)), 0o644); err != nil {
		return ExitError, err
	}
	sayf(out, "wrote %s and %s\n", jsonPath, mdPath)
	return ExitPass, nil
}
