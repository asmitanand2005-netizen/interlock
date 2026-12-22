package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
)

// randomSetup fills the tables before it adds what slows an insert down.
const randomSetup = `CREATE TABLE customers (id int, name text NOT NULL, credit int);
INSERT INTO customers SELECT g, 'c', 5 FROM generate_series(1, 1000) g;
ALTER TABLE customers ADD PRIMARY KEY (id);
CREATE TABLE orders (id int, customer_id int, total int, note text);
INSERT INTO orders SELECT g, g, g FROM generate_series(1, 1000) g;
ALTER TABLE orders ADD PRIMARY KEY (id);
CREATE INDEX orders_customer ON orders (customer_id);
ALTER TABLE orders ADD CONSTRAINT orders_customer_fk FOREIGN KEY (customer_id) REFERENCES customers (id);
CREATE TABLE audit (id bigserial PRIMARY KEY, order_id int);
CREATE FUNCTION log_order() RETURNS trigger LANGUAGE plpgsql AS $f$ BEGIN INSERT INTO audit (order_id) VALUES (NEW.id); RETURN NEW; END $f$;
CREATE TRIGGER orders_log AFTER INSERT ON orders FOR EACH ROW EXECUTE FUNCTION log_order();
CREATE TABLE events (id int, day int NOT NULL) PARTITION BY RANGE (day);
CREATE TABLE events_1 PARTITION OF events FOR VALUES FROM (0) TO (100);
CREATE TABLE events_2 PARTITION OF events FOR VALUES FROM (100) TO (200);
INSERT INTO events SELECT g, g % 200 FROM generate_series(1, 1000) g;`

// In these, %[1]d numbers the new objects.
var briefDDL = []string{
	"ALTER TABLE orders ADD COLUMN x%[1]d text",
	"ALTER TABLE customers ADD COLUMN x%[1]d int DEFAULT 3",
	"ALTER TABLE audit ADD COLUMN x%[1]d int",
	"ALTER TABLE events ADD COLUMN x%[1]d int",
	"ALTER TABLE orders ADD CONSTRAINT c%[1]d CHECK (total >= 0) NOT VALID",
	"ALTER TABLE orders ADD CONSTRAINT f%[1]d FOREIGN KEY (customer_id) REFERENCES customers (id) NOT VALID",
	"ALTER TABLE customers ALTER COLUMN credit SET DEFAULT 1",
	"DROP INDEX IF EXISTS orders_customer",
	"CREATE TABLE new%[1]d (id int)",
}

var longDDL = []string{
	"CREATE INDEX i%[1]d ON orders (total)",
	"ALTER TABLE customers ALTER COLUMN credit TYPE bigint",
	"ALTER TABLE orders ADD CONSTRAINT c%[1]d CHECK (total >= 0)",
	"ALTER TABLE orders ALTER COLUMN total SET NOT NULL",
	"UPDATE customers SET credit = 6 WHERE id <= 300000",
}

const concurrently = "CREATE INDEX CONCURRENTLY i%[1]d ON orders (total)"

// In these, %[1]d is a row that is there and %[2]d a key that is not.
var quickApp = []string{
	"SELECT name FROM customers WHERE id = %[1]d",
	"SELECT id FROM orders WHERE id = %[1]d FOR UPDATE",
	"UPDATE orders SET total = total + 1 WHERE id = %[1]d",
	"UPDATE customers SET name = 'n' WHERE id = %[1]d",
	"INSERT INTO orders (id, customer_id, total) VALUES (%[2]d, %[1]d, 5)",
	"INSERT INTO events (id, day) VALUES (%[2]d, %[1]d)",
	"SELECT count(*) FROM audit WHERE id = %[1]d",
}

// These read every row, so on a big table they take a while.
var slowApp = []string{
	"SELECT count(*) FROM orders",
	"SELECT sum(credit) FROM customers",
	"SELECT count(*) FROM events",
	"UPDATE orders SET note = 'none' WHERE total = -1",
}

type randomWorkload struct {
	migration []string
	group     bool
	timeout   bool
	sessions  [][]string
}

func generate(r *rand.Rand) randomWorkload {
	pick := func(l []string, a ...any) string {
		s := l[r.IntN(len(l))]
		if !strings.Contains(s, "%[") {
			return s
		}
		s = fmt.Sprintf(s, a...)
		s, _, _ = strings.Cut(s, "%!(EXTRA")
		return s
	}
	w := randomWorkload{timeout: r.IntN(10) < 3}
	switch k := r.IntN(10); {
	case k < 4:
		w.migration = []string{pick(briefDDL, 1)}
	case k < 5:
		w.migration = []string{fmt.Sprintf(concurrently, 1)}
	case k < 7:
		w.migration = []string{pick(longDDL, 1)}
	default:
		all := append(append([]string{}, briefDDL...), longDDL...)
		w.migration = []string{pick(all, 1)}
		for len(w.migration) < 1+r.IntN(3) {
			if s := pick(all, len(w.migration)+1); s != w.migration[0] {
				w.migration = append(w.migration, s)
			}
		}
		w.group = r.IntN(4) > 0
	}
	key := 20_000_000 // above any table's last key
	for range 1 + r.IntN(2) {
		tx := r.IntN(2) == 0
		var s []string
		for range 1 + r.IntN(2) {
			from := quickApp
			if r.IntN(3) == 0 {
				from = slowApp
			}
			key++
			s = append(s, pick(from, 1+r.IntN(3), key))
		}
		if tx {
			s = append(append([]string{"BEGIN"}, s...), "COMMIT")
		}
		w.sessions = append(w.sessions, s)
	}
	return w
}

func (w randomWorkload) yaml(name string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "version: 1\nname: %s\nsetup: |\n", name)
	for _, l := range strings.Split(randomSetup, "\n") {
		fmt.Fprintf(&b, "  %s\n", l)
	}
	b.WriteString("migration:\n")
	if w.timeout {
		b.WriteString("  settings: {lock_timeout: 500ms}\n  retry: 1\n")
	}
	if w.group {
		n := make([]string, len(w.migration))
		for i := range n {
			n[i] = fmt.Sprint(i + 1)
		}
		fmt.Fprintf(&b, "  group: [%s]\n", strings.Join(n, ", "))
	}
	b.WriteString("  statements:\n")
	for _, s := range w.migration {
		fmt.Fprintf(&b, "    - sql: %s\n", s)
	}
	b.WriteString("sessions:\n")
	for i, s := range w.sessions {
		fmt.Fprintf(&b, "  app%d:\n    statements:\n", i+1)
		for _, st := range s {
			fmt.Fprintf(&b, "      - %s\n", st)
		}
	}
	return b.String()
}

func writeRandom(dir string, n int, seed uint64) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var out []string
	for i := range n {
		// Each workload has its own seed, so number 7 is the same one
		// however many are asked for.
		name := fmt.Sprintf("s%d_%03d", seed, i+1)
		w := generate(rand.New(rand.NewPCG(seed, uint64(i+1))))
		p := filepath.Join(dir, name+".yaml")
		if err := os.WriteFile(p, []byte(w.yaml(name)), 0o644); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}
