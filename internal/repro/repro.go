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
	"reflect"
	"strings"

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

// New describes a finding of plan's workload under schedule. The steps after
// the finding are left out: after a deadlock, which ones can run depends on
// whom PostgreSQL aborted. So is what the workload file says for evaluation
// or a check.
func New(plan *workload.Plan, schedule []string, ev oracle.Event) File {
	w := *plan.Workload
	trimSQL(&w)
	w.Expect, w.ExpectFinding, w.Mechanism, w.Check = "", "", "", nil
	// The file holds what was deployed; the copy is what ran.
	w.Migration.File = ""
	return File{
		Version:  Version,
		Finding:  Finding{Kind: string(ev.Kind), Mechanism: ev.Mechanism(), Signature: ev.Key()},
		Schedule: schedule[:ev.Step+1],
		Workload: w,
	}
}

// Write writes f to path, which must not exist yet.
func (f File) Write(path string) (err error) {
	data, err := f.encode()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	_, err = out.Write(data)
	return err
}

// encode returns f as YAML, checked to read back as the same file.
func (f File) encode() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("# Written by interlock explore -o. Run it with: interlock replay <this file>\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	var got File
	if err := yaml.Unmarshal(b.Bytes(), &got); err != nil || !reflect.DeepEqual(got, f) {
		return nil, errors.New("the workload's text cannot be written as YAML that reads back the same")
	}
	return b.Bytes(), nil
}

// trimSQL replaces w's SQL with copies without leading white space, which
// means nothing in SQL and which the YAML encoder can get wrong in a text of
// several lines. An empty optional map or list becomes a missing one, as in
// the file.
func trimSQL(w *workload.Workload) {
	trim := func(s string) string { return strings.TrimLeft(s, " \t\r\n") }
	all := func(from []string) []string {
		out := []string{}
		for _, s := range from {
			out = append(out, trim(s))
		}
		return out
	}
	w.Setup, w.Assert = trim(w.Setup), all(w.Assert)
	stmts := append([]workload.MigrationStmt{}, w.Migration.Statements...)
	for i := range stmts {
		stmts[i].SQL = trim(stmts[i].SQL)
	}
	w.Migration.Statements = stmts
	if len(w.Assert) == 0 {
		w.Assert = nil
	}
	if len(w.Migration.Settings) == 0 {
		w.Migration.Settings = nil
	}
	if len(w.Migration.Group) == 0 {
		w.Migration.Group = nil
	}
	sessions := map[string]workload.Session{}
	for name, s := range w.Sessions {
		sessions[name] = workload.Session{Statements: all(s.Statements)}
	}
	w.Sessions = sessions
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
