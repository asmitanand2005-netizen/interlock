# Freeze record

- Reviewed commit: `6f57d2e64d9b162e97c37561ef6f9595f9c39c91`. `origin/main` pointed at it when the review began (2026-12-22).
- `suite/` is the designer's output, unedited. `suite/SHA256SUMS` is the designer's own manifest; `MANIFEST.sha256` covers every file in this freeze.
- Interlock had not been run on any case when this was committed. The only invocations were `--help` and `-h` on each subcommand, to capture `designer-inputs/help.txt`.
- Expectations do not change after this commit. Corrections go in a separate file that refers back to the original.

## What the designer received

- `docs/WORKLOAD.md` at the reviewed commit (sha256 `a6b2b13281f3e2e5e1f247f6bf4975cb5e04bc2dff294b316bad39a07369638a`).
- `designer-inputs/README.trimmed.md`. The README has no section named "Limits and evaluation"; it has "The corpus" (line 248), "Evaluation" (268) and "Limits" (407). Lines 248 to 516 were removed. Two more passages in lines 1 to 247 that stated corpus or blind-test results were removed; `README.redaction.diff` shows them.
- `designer-inputs/help.txt`.
- PostgreSQL documentation sources from github.com/postgres/postgres, tag REL_16_16, commit `c0534eb02de050ac1035ad7b3ad7c3f02980f153`, folder `doc/src/sgml`: `mvcc`, `config`, `ddl`, `func`, `monitoring`, `system-views` and `ref/`.
- A disposable PostgreSQL 16.16 container on 127.0.0.1:55401.

## Isolation: what was enforced and what was not

- The designer was a fresh agent working in `/srv/designer`, outside the repository. The repository, the built binary and earlier notes were covered by empty read-only mounts while it worked.
- It ran as root on the same machine as the orchestrator, so isolation also relied on instructions. The harness does not store the designer's transcript, so its commands could not be audited one by one. Indirect checks found no breach: the mounts were intact at the end, the orchestrator's saved excerpts of source code were never opened (access time unchanged since writing), and no file it wrote refers to the repository or to other paths.
- The harness gave it automatic context it was told not to use: a user profile and lists of note and document names. It reports that none concerned Interlock.
- The orchestrator had read the source of an older commit (`a7c558e`) under an earlier version of the brief, before this designer started. The designer's task text is section 2 of the commissioning brief, word for word, plus layout and housekeeping rules. Nothing learned from the code was passed on. A first designer, started under the earlier brief, was stopped and its files were not used.

## Environment deviation

Docker Hub is blocked from this session, so the repository's pinned image `postgres:16@sha256:a58e0deb74f7f4e9241cabc21dc18b9ba9d1e6d311fe099edbfd52fc8692c811` could not be pulled. All servers run a locally built image, `interlock-review-pg@sha256:809e829fe45a6c294b0f3d338d9debe8df29f9938e8a203eb623f326a10d6a7f`, made from Ubuntu package `postgresql-16 16.16-0ubuntu0.24.04.1` (`postgres-image/`). `SELECT version()`: PostgreSQL 16.16 (Ubuntu 16.16-0ubuntu0.24.04.1) on x86_64-pc-linux-gnu, compiled by gcc 13.3.0, 64-bit. Designer and runner have separate containers and fresh volumes.
