// Package repro writes and reads reproduction files: one finding, the exact
// schedule that shows it, and the whole workload, so the file can be replayed
// on its own.
package repro

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"

	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Version is the version of the file format.
const Version = 1

// File is one reproduction file.
type File struct {
	Version  int      `yaml:"version"`
	Finding  Finding  `yaml:"finding"`
	Schedule []string `yaml:"schedule"`
	// Workload is the one explored, with the measured holds written in: the
	// step names in Schedule depend on them.
	Workload workload.Workload `yaml:"workload"`
}

// Finding names the finding the schedule shows.
type Finding struct {
	Kind      string `yaml:"kind"`
	Mechanism string `yaml:"mechanism"`
	Signature string `yaml:"signature"` // oracle.Event.Key
}

// New describes a finding of plan's workload under schedule. What a file
// expects for evaluation or a check is left out.
func New(plan *workload.Plan, schedule []string, ev oracle.Event) File {
	w := *plan.Workload
	w.Expect, w.ExpectFinding, w.Mechanism, w.Check = "", "", "", nil
	return File{
		Version:  Version,
		Finding:  Finding{Kind: string(ev.Kind), Mechanism: ev.Mechanism(), Signature: ev.Key()},
		Schedule: schedule,
		Workload: w,
	}
}

// Write writes f to path.
func (f File) Write(path string) error {
	var b bytes.Buffer
	b.WriteString("# Written by interlock explore -o. Run it with: interlock replay <this file>\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

// Load reads a file written by Write. Unknown keys, another version and
// anything after the document are errors.
func Load(path string) (File, error) {
	var f File
	data, err := os.ReadFile(path)
	if err != nil {
		return f, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return f, fmt.Errorf("%s: more than one document", path)
	}
	switch {
	case f.Version != Version:
		return f, fmt.Errorf("%s: reproduction file version %d, this interlock reads version %d", path, f.Version, Version)
	case f.Finding.Signature == "":
		return f, fmt.Errorf("%s: finding.signature is required", path)
	case len(f.Schedule) == 0:
		return f, fmt.Errorf("%s: schedule is required", path)
	}
	if err := f.Workload.Validate(); err != nil {
		return f, fmt.Errorf("%s: workload: %w", path, err)
	}
	return f, nil
}
