# Device Utilization Review

> Standing idle-equipment adjudication for the hospital Medical Equipment Department: vendor usage data and the asset ledger in, per-device verdicts with traceable evidence out, confirmed by a human before any work order is sent.

## 1. What & Who

Device Utilization Review is the Medical Equipment Department's standing adjudication pipeline for idle-equipment review. It takes vendor usage files, device-collection interface responses and asset-ledger exports — mixed UTF-8/GB18030, missing columns, multi-row headers, dirty rows — normalizes them into one fact-row structure, and continuously judges each device's recent utilization intensity against its own same-period baseline. Every verdict is a *pending suggestion* carrying the raw source line it was computed from (`file:line`) plus the matched clause source; only after an administrator confirms it does the system dispatch an idempotent work order and write the suggested status back to the ledger. It serves the equipment administrator who must file the monthly idle-equipment list, the department supervisor who owns the criteria, the clinical-department liaison who has to answer a challenge, and the IT team keeping the collection and ticketing interfaces alive. The delivery form is a resident Go service with a live browser UI (single binary, no database server required), not a one-off script.

## 2. Core Capabilities

- **One criteria pipeline for every intake form** — vendor usage logs, the asset ledger and HIS exam-volume exports are normalized into the same fact row; a vendor device number matching no ledger row is counted on its own and never folded into another device.
- **Every conclusion points back to the original row** — each verdict carries `file:line`; the evidence appendix lays out, line by line and verbatim, the raw rows that actually entered the calculation.
- **The monthly list your reviewer asks for, in one command** — device name, department, verdict, basis clause, evidence references, confirmed-by / ticket number / disposition status; UTF-8 with BOM so Excel opens it without mojibake, and two exports of the same input are byte-identical.
- **Every conclusion cites its clause** — clause id, the literal expression, its basis (document + document number + clause) and the official excerpt, together with the rule-set version used that cycle.
- **"Installed but idle" vs "data never arrived"** — the vendor platform posts one row per online device per day (quantity 0 when it was not powered on); only a wholly missing stretch counts as a collection gap, which yields "incomplete data" and never an idle verdict.
- **"Used little" vs "should not be in use now"** — devices under transfer, under repair, seasonally suspended or still inside the observation window are excluded with a written reason; mixed encodings, missing columns, repeated headers and invalid timestamps are counted by class.
- **Criteria changes are gated, conclusions are reconciled with human labels** — a new rule set must pass the offline rule case set before it may replace the running one; 80 human-labeled cases are re-run to produce a confusion matrix (precision / recall / rejection rate), and the count of "incomplete data" judged as "idle" must be zero.
- **Confirm, dispatch, write back, replay** — manual confirmation is the only entry point; dispatch is idempotent, the audit chain is append-only, ledger write-back conflicts go to a queue instead of overwriting, and ticket timeouts are retried with exponential backoff under the same idempotency key.

## 3. Quick Start

Requires Go ≥ 1.22 and a modern browser. No database server, no Docker, no external network.

```bash
cd device-utilization-review && make build          # or: go build -o bin/device-utilization-review ./cmd/device-utilization-review
cp config/config.example.yaml config/config.yaml    # upstream base URLs, directories, thresholds
cp .env.example .env                               # credential keys only; real values stay in env vars
export DUR_SERVER_ADDR=127.0.0.1:8420

./bin/device-utilization-review serve \
  --samples tests/samples --dept-names tests/samples/dept_names.csv \
  --rule-set config/rules/idle-utilization.yaml --addr 127.0.0.1:8420
```

Open `http://127.0.0.1:8420/` in a browser — the first screen is the device catalog (three-level browse tree, binding-rate panel, sticky-header device table). Open the "hits" view, click a verdict, and the right-hand drawer shows its raw usage rows, the matched expression and the clause source; confirm there and the work order is dispatched with the ticket number echoed at once (idempotent).

Verify the pipeline without the UI:

```bash
make test     # go test ./...
make report   # runs the vertical slice and writes reports/verdicts.csv
```

## 4. Repository Layout

```
device-utilization-review/
├── cmd/           # entry point: all subcommands and their assembly
├── internal/      # ingest / normalize / entity / store / verdict / report / baseline / rules / dispatch / audit
├── web/           # browser UI assets, embedded into the binary
├── design-system/ # design tokens (single source of truth)
├── config/        # sample config and the declarative rule-set directory
├── tests/         # de-identified samples, gold fixtures, stress set, protocol stubs (verification only)
├── tools/         # screenshot, seven-state and terminal-session capture scripts
├── docs/          # CLI, examples, interfaces, architecture, design, concepts, screenshots
└── reports/       # generated verdicts, monthly lists, gold matrix, benchmark output
```

Full documentation: see README.md (Chinese).

---

## Follow Us

Scan the QR code to follow our official account for updates and community access:

![Follow Us](qrcode.jpg)