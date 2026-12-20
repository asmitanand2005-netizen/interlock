package eval

import (
	"bytes"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Config fixes everything an evaluation run depends on: the search bound
// and budget, the random baseline's size and seed, the session orders
// bounded search is run under, and which squawk rules count as warnings
// about locks. It is committed before the first run, so the numbers cannot
// have chosen it.
type Config struct {
	Version int    `yaml:"version"`
	Corpus  string `yaml:"corpus"` // folder of labelled workloads
	// Traffic is a folder of workloads whose verdict depends on the app
	// traffic, run by Interlock and squawk and reported apart from the
	// corpus numbers. Optional.
	Traffic string `yaml:"traffic"`
	K       int    `yaml:"k"`      // largest preemption bound
	Budget  int    `yaml:"budget"` // most schedules per search, for every scheduler
	// Baseline lists the corpus groups (folder names) on which bounded
	// search is compared with random scheduling.
	Baseline []string `yaml:"baseline"`
	Random   struct {
		Schedules int    `yaml:"schedules"` // R: random schedules per workload, never stopping early
		Seed      uint64 `yaml:"seed"`
	} `yaml:"random"`
	Orders struct {
		Count int    `yaml:"count"` // session orders bounded search is run under
		Seed  uint64 `yaml:"seed"`
	} `yaml:"orders"`
	Resets int `yaml:"resets"` // timed resets per CREATE DATABASE strategy
	Reduce struct {
		// Groups are the corpus groups whose findings are reduced.
		Groups []string `yaml:"groups"`
		// Minimum is the folder, under Corpus, of the case each reduced
		// workload was made from, under the same file name: its known
		// minimal form.
		Minimum string `yaml:"minimum"`
	} `yaml:"reduce"`
	Squawk struct {
		// LockRules are the squawk rules whose warning is about a lock
		// blocking traffic; the others (rerunnable statements, a
		// statement_timeout, column types) are counted apart.
		LockRules []string `yaml:"lock_rules"`
	} `yaml:"squawk"`
}

// LoadConfig reads and checks a config file.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	switch {
	case c.Version != 1:
		return nil, fmt.Errorf("%s: version %d, want 1", path, c.Version)
	case c.Corpus == "":
		return nil, fmt.Errorf("%s: corpus is required", path)
	case c.K < 0 || c.Budget < 1:
		return nil, fmt.Errorf("%s: need k >= 0 and budget >= 1", path)
	case c.Random.Schedules < 1 || c.Orders.Count < 1 || c.Resets < 1:
		return nil, fmt.Errorf("%s: random.schedules, orders.count and resets must be 1 or more", path)
	case c.Random.Schedules > c.Budget:
		return nil, fmt.Errorf("%s: random.schedules (%d) is more than the budget (%d); both schedulers get the same cap", path, c.Random.Schedules, c.Budget)
	}
	return &c, nil
}
