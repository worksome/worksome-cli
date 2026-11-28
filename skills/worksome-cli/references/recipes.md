# Recipes

Every command below was run against the live API and returned data. Field names
vary per resource — do not copy a field list from one resource to another.

## Discovering valid fields

The fastest way to learn a resource's fields is to ask for a wrong one. The
error lists the real ones:

```bash
worksome jobs list --fields id,bogus
# Error: jobs: --fields: unknown field "bogus"
#   (available: address, approved, association, attachments, available, bids,
#    canBePublished, company, companyFee, completed, contactEmail, contactName,
#    ... and 71 more)
```

Same for actions and flags: `worksome <resource> --help`.

## Verified commands

```bash
# Companies under the account
worksome companies list --fields id,name
# -> Worksome, Worksome UK, Worksome USA Inc., ...

# Hires with the worker and hiring company named
worksome hires list --first 20 --fields id,status,worker.name,company.name

# Active hires only
worksome hires list --first 50 --fields id,worker.name --filter status=ACTIVE

# Jobs — note the field is `name`, not `title`
worksome jobs list --first 20 --fields id,name,status

# Timesheets — no `status` field; use dates and the hire
worksome timesheets list --first 20 --fields id,worker,hire,startDate,endDate

# Payment requests, with status (UNAPPROVED / ...)
worksome payment-requests list --first 20 --fields id,status

# Invoices
worksome invoices list --first 20 --fields id

# Who am I
worksome viewer get
```

## Field-name gotchas found so far

| Resource | Watch out |
|---|---|
| `jobs` | The name field is `name`, not `title`. 62+ fields available. |
| `timesheets` | No `status` field. Available: `id`, `worker`, `hire`, `startDate`, `endDate`, `createdAt`. |
| `accounts` | Not paginated — `--first` is rejected. |
| `payment-requests` | `--order-by` clauses use `field`, **not** `column`: `[{"field":"ISSUED_AT","order":"DESC"}]`. |

## Timesheet approval lives on payment requests

A timesheet carries no approval state — `timesheets` exposes only `id`, `worker`,
`hire`, `startDate`, `endDate`, `createdAt`, and its only filters are
`--accounts` and paging. Approval is a **payment request** concept. So "the
latest approved timesheet" means "the latest approved payment request that has a
timesheet attached":

```bash
worksome payment-requests list --first 60 --statuses APPROVED --has-timesheet \
  --order-by '[{"field":"ISSUED_AT","order":"DESC"}]' \
  --fields id,number,issuedAt,manuallyApprovedAt,autoApprovedAt,worker.name,company.name,currency,billedAmount,timesheet.id,timesheet.startDate,timesheet.endDate,approvedBy.name
```

Statuses: `APPROVED`, `UNAPPROVED`, `REJECTED`, `CANCELLED`.

**Sorting by approval date requires client-side work.** `PaymentRequestOrderByColumn`
offers only `ISSUED_AT`, `PRIORITY`, `WORKER`, `TOTAL_AMOUNT` — there is no
approval-date ordering. The real approval timestamps are `manuallyApprovedAt`
and `autoApprovedAt` (one or the other, not both). Fetch a window ordered by
`ISSUED_AT DESC`, then sort locally:

```bash
... --output json | jq -r '[.[] | . + {appr: ([.manuallyApprovedAt, .autoApprovedAt] | map(select(.)) | sort | last)}]
  | map(select(.appr)) | sort_by(.appr) | reverse | .[0:5]
  | .[] | "\(.appr)  #\(.number)  \(.worker.name)  \(.currency) \(.billedAmount)"'
```

A request issued weeks ago can be approved today, so issue-date order is **not**
approval order — widen `--first` if the answer must be exhaustive, and say which
window was searched.

## Useful payment-request filters

`--statuses`, `--has-timesheet`, `--has-expenses`, `--has-batch`,
`--has-purchase-order-number`, `--hires`, `--jobs`, `--clients`, `--accounts`,
`--currencies`, `--rate-types`, `--request-types` (TIME/AMOUNT/EXPENSES),
`--requested-date-range`, `--billing-start-date-range`,
`--billing-end-date-range`, `--timesheet-period`, `--is-payrolled`, `--search`,
`--viewer-role` (PAYER/PAYEE/ANY). Date-range flags take JSON for
`DateRangeInput`.

## Composing with jq

Output is JSON whenever stdout is not a terminal, so no flag is needed from a
tool call:

```bash
worksome hires list --all --fields id,status | jq -r 'group_by(.status)[] | "\(.[0].status): \(length)"'
```

`--all` paginates sequentially — one request per page. Prefer `--first`/`--page`
unless the whole set is genuinely needed.

## Nested fields

Dotted paths select nested objects and narrow the GraphQL selection set:

```bash
worksome hires list --first 5 --fields id,worker.name,company.name,job.name
```

Any field of the type can be named, not only those in the default output.
Paginated relations are read through their items, without the `data` segment:

```bash
worksome timesheets list --fields id,startDate,registrations.date,registrations.duration,hire.job.name,hire.company.name
```

## Decoding an ID before acting on it

```bash
echo -n 'SGlyZToxMjM=' | base64 -d     # -> Hire:123
echo -n 'Sm9iOjI1'     | base64 -d     # -> Job:25
```

Do this before passing an ID to a mutation — a mistyped base64 string can still
be valid base64 for a different record.

## Two ledgers: what we paid workers vs what we owe Worksome

```bash
# Worker payouts settled this year (cash out), per currency — sum client-side
worksome payment-requests list --all --requested-date-range '{"from":"2025-09-01","to":"2026-12-31"}' \
  --fields id,paidAt,currency,billedAmountWithExpenses,status \
  | jq '[.[] | select(.paidAt != null and (.paidAt|startswith("2026")) and .status != "CANCELLED")]
        | group_by(.currency) | map({currency: .[0].currency, paid: (map(.billedAmountWithExpenses)|add)})'

# What approved work cost the company this year, before VAT (fees and expenses included), per currency
worksome payment-requests list --all --statuses APPROVED --requested-date-range '{"from":"2026-01-01"}' \
  --fields id,currency,companyNetAmount \
  | jq 'group_by(.currency) | map({currency: .[0].currency, spend: (map(.companyNetAmount)|add)})'

# What is genuinely outstanding to Worksome (ignore isOverDue)
worksome invoices list --all --fields id,number,currency,grossOpenAmount,dueDate,markedPaidAt \
  | jq '[.[] | select(.grossOpenAmount > 0)]'
```

## Classification result for a hire

```bash
# Which hires use classification at all (server-side filter)
worksome hires list --uses-classification USING --fields id,worker.name,usesClassification

# The result lives one level down and only per hire
worksome classifications list --hire <hire-id> --fields id,type,status,acceptedStatus,result
```
