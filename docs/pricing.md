# Model price estimates

Codex reports token counts without a dollar cost. Aimebu estimates its turn
cost from [`internal/pricing/models.json`](../internal/pricing/models.json).
The file carries a top-level `pricing_as_of` (the date checked) and, for each
model, US dollars per million **input**, **output**, **cache_read**, and
**cache_write** tokens plus `source` (a direct first-party pricing page). A
model may also carry a `long_prompt` tier (`threshold_input_tokens`, `input`,
`output`): a turn whose fresh input exceeds the threshold is priced with those
input and output rates, while the cache rates stay the standard ones. The
shipped entries use published OpenAI API Standard rates. They are a planning
estimate for a Codex session, not a subscription charge or a provider invoice.
Service tiers, regional processing, and future rate changes can differ. An
unlisted model or a turn without both input and output counts has no cost
estimate. Daily cost caps use this estimate when no harness cost is available.
The loader rejects an unknown field, a missing or negative rate, and a priced
model without a source URL, so a malformed list fails at startup rather than
serving wrong costs.

Whether one request crossed a model's long-prompt threshold is often unknown,
so both of Codex's report shapes are priced at the base rates: a cold thread's
report carries the session's running totals, and a warm turn's delta is priced
the same way, so one session never mixes long-tier deltas with base-rate
totals. The estimate stays `estimated`, and the store charges each turn the
difference from the session's previous total, so a session's spend adds up
instead of repricing its history at the long rates.

When a model gets a price after its turns were already stored, the server fills
those historical costs once, in the background, after it starts listening: small
batches, each in its own short transaction with a pause between them, so the
backfill never holds the write lock or delays a request. It only fills a row
whose cost is empty and whose fresh input, cache read and cache write counts
were measured, never overwrites an existing cost, and marks what it fills
`estimated` (`source='estimated'` in `usage_record`). The usage totals and the
lifetime cost add that cost like any other.

The backfill reads each row's session total the same way the live turn path
does, so a batch stays consistent while it runs: a chain whose cumulative
total has already been priced (any member remembered a `cost_total`, or a
fresh base-rate total meets a stored pre-rc.4 one) is skipped whole, and a
batch that stops early stops at a chain's edge, so pricing the same session
twice can never double-charge it. The skip and the edge use indexes on the
turn and native-session lookups, so a skipped chain does not scan the table.

A role pool whose Codex or Vibe model has no price raises a `pricing_missing`
system event, so the gap is visible in the system-events feed before it
distorts the totals.

## Updating the price list

An AI updating prices should:

1. Run `go run ./scripts/pricing-sync`. It downloads the official Standard
   price list table, validates the models the app uses, prints a proposed diff
   and exits nonzero if a model the shipped role pools or the Codex catalog use
   is missing from the official list or from the planned result. It writes
   nothing without `-write`, or an interactive `y`, so a person confirms every
   change. It runs only by hand before a release; it is never part of the tests
   or the gate.
2. Review the diff, then run it again with `-write` (or answer `y`). The script
   also reads the Codex model catalog when `codex` is installed, and requires
   every listed gpt-6 model it finds. Add any other model the app starts using
   to that script's `requiredModels` list. Do not infer a missing rate from a
   different model.
3. Run `go test ./internal/pricing ./internal/adapter/codex ./internal/store`
   and `node scripts/test-message-usage.cjs`, then the required full gate.
   Check that an estimated Codex turn is labelled `estimated` in both its
   message usage and aggregate coverage, while a harness-reported cost remains
   `known`.

OpenAI publishes the current rates in its
[model catalog](https://developers.openai.com/api/docs/models) and
[pricing table](https://developers.openai.com/api/docs/pricing).
