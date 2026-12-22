# Corrections to expectations

Refers to suite commit 0e16ad85f4154bc4815dc289092dfc7f6d49ee0a. The suite is unchanged.

No expectation was shown to be wrong.

- **b17** (`expectations.json`, `valid/b17.yaml`): the verdict `stall` stands; plain psql confirms it (`psql/b17.a.out`, `psql/b17.b.out`). Scope note: README.md:412-414 at the reviewed commit says row-lock waits never fail a schedule. That text was in the part removed from the designer's copy, so the designer could not know it. It makes the miss a documented limit, not a correct answer. The mechanism label stays ambiguous and unscored.
- **b12**: the file's `hold: long` for statement 1 is right; Interlock's "measured brief" is not (`adjudication.md`, N1). The verdict is not affected.
