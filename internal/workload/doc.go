// Package workload loads a workload YAML file (setup, migration, app
// sessions), checks the loader's rules and compiles it into steps. It also
// holds what Interlock reads from SQL text: transaction control, statements
// that cannot run in a transaction, and the fallback guess of a hold.
package workload
