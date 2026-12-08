# worksome-cli

A multiplatform CLI for the [Worksome GraphQL API](https://docs.worksome.com/). Full API coverage via code generation from a vendored schema — <!-- resources -->111<!-- /resources --> resource groups, <!-- operations -->237<!-- /operations --> operations. Designed for both human users and AI agents.

## What is Worksome?

[Worksome](https://www.worksome.com) is a Freelance Management System (FMS). Companies use it to source, contract, onboard, and pay external workers — freelancers, independent contractors, and agency workers — while staying compliant with local employment and tax law. The classification side matters as much as the payment side: getting a contractor's status wrong (IR35 in the UK, worker classification in the US) is a legal and financial risk, so the platform tracks it as first-class data.

This CLI wraps the same GraphQL API that powers the product, so anything the platform does to a job, a hire, a timesheet, or an invoice can be scripted.

## Domain model

The API is organised around a hiring lifecycle. Quoted descriptions below are taken from the GraphQL schema itself:

```
company ──creates──▶ job ──receives──▶ bid
                      │                 │
              (optionally inside     accept-bid
                  a project)            │
                                        ▼
                                      hire ──┬──▶ contracts       (the legal documents)
                                        │     ├──▶ compliance      (requirements to clear)
                                        │     └──▶ classifications (IR35, SDS/WCR)
                                        ▼
                                    timesheet
                                        ▼
                               payment-request ──approved──▶ invoice
                                        │                  (company pays Worksome)
                                        └──grouped into──▶ batch  (bulk operations)
```

> [!WARNING]
> Worksome's API is powerful and allows potentially dangerous operations (for example terminating hires or approving payment requests). **Be cautious and oversee any operations performed by AI agents using `worksome-cli` or the API**; you are responsible for all API calls made on your account with your token.

| Resource | What it is |
|---|---|
| `organisation`, `company` | The hiring side. An organisation can contain several companies. |
| `worker` | The person being hired. |
| `jobs` | "A job that a company has created on Worksome." |
| `projects` | "A project with a budget containing one or more jobs." |
| `bids` | "Represents a bid sent on a job." Accepting one hires the worker. |
| `hires` | "A representation of a hiring on a job between parties" — links a worker, a company and a job. Explicitly *not* a legal document. |
| `contracts` | The actual legal document, reached from a hire. |
| `compliance`, `gate` | "A compliance requirement that must be met for business processes to proceed." |
| `classifications` | "A worker classification (SDS/WCR) for a hire" — IR35, US Worker Classification, and similar. |
| `timesheets` | Work logged against a hire. |
| `payment-requests` | A worker's request to be paid; carries a hire and a timesheet. |
| `invoices` | "An invoice gets created when one or more worker payment requests gets approved by a company user. The invoice defines the amount due and is to be paid to Worksome by the company." |
| `batches` | Groups items for bulk actions. Mainly for internal operational workflows — "For most external integrations, batches are not usually needed – you'll likely want to work directly with the individual items instead." |
| `approvals`, `workflows` | Approval rules, states and variables that gate actions. |
| `viewer` | The currently authenticated user — the cheapest way to check who a token belongs to. |

## Notes for AI agents

### The skill

[`skills/worksome-cli/`](skills/worksome-cli/) is a ready-made skill: a `SKILL.md`
that teaches an agent to install the CLI, authenticate it, and drive the API
without wasting requests, plus two references — the hiring-lifecycle domain
model and worked recipes for the questions that come up most (active hires,
unapproved timesheets, invoice totals, classification status, approval
bottlenecks). It is what an agent needs to go from "there is a binary" to
answering "how many contractors do we have right now" correctly.

**Claude Code.** This repository is a plugin. From a checkout:

```bash
claude plugin install --plugin-dir /path/to/worksome-cli
```

The skill loads on demand when a conversation touches hires, timesheets,
payment requests, invoices, classifications and so on; it installs the binary
the first time it is actually needed, not at session start.

**Any other agent** (Cursor, Codex, a shell agent). Copy `skills/worksome-cli/`
into wherever your agent reads skills or rules from, or point it at
`SKILL.md` directly. Everything the skill relies on is a shell command.

> [!IMPORTANT]
You need to be an account administrator to be able to create tokens. Tokens work as passwords, and should be maintained with the same level of security and confidentiality as them.

The one thing no skill can supply is a credential. Create a Personal Access
Token at <https://use.worksome.com/integrations/api-tokens> and either export
it as `WORKSOME_API_TOKEN` or run `worksome auth login --token <token>` once;
tokens last six months and one token works on any number of machines.

### Driving the CLI

The CLI is designed to be driven programmatically:

- **Discovery is built in.** `worksome --help` lists all <!-- resources -->111<!-- /resources --> resource groups; `worksome <resource> --help` lists that resource's actions. All help text is generated from the GraphQL schema, so it cannot drift from the API.
- **Permissions are documented per action.** Many operations are restricted to one party — company, worker, or recruiter — and the help text says so (e.g. "Only companies can cancel their hires"). A permission error is usually a correct answer about the token's role, not a bug to work around.
- **JSON without asking.** Output is JSON whenever stdout is not a TTY, so pipelines need no `--output json`. Pass it explicitly if you can't be sure of the environment.
- **Keep responses small.** `--fields id,worker.name` narrows the GraphQL selection set itself — the server is only asked for those fields — and `--filter status=ACTIVE` narrows results. Useful when a full page of objects would be more than you need. `--fields` can name any field of the type, not only those in the default output, including nested objects (`hire.job.name`) and paginated relations (`registrations.date`) up to four levels deep. A field name that does not exist is an error listing the valid ones, not an empty result — except on the few operations whose shape can't be narrowed, where it is still dropped silently.
- **Preview mutations.** `--dry-run` prints the operation name and variables without calling the API. Use it to confirm a mutation's shape before executing it.
- **Pagination is explicit.** List commands return a single page. `--all` auto-paginates, which on large resources means many sequential requests — prefer `--first`/`--page` unless you genuinely need everything.
- **Exit codes over stderr parsing.** `0` on success, non-zero for any failure (auth, validation, GraphQL, network). Branch on the exit code rather than matching on message text, which is not a stable interface.
- **Partial responses still succeed.** GraphQL can fail individual fields while resolving the rest. When that happens the data is written to stdout and the exit code stays `0`; the failed fields are reported on stderr with their response path (`hires.data[0].triggersApproval: ...`). Only a wholly unresolved request is an error. A field that failed still appears in the data as `null`, so stderr is the only way to tell it apart from a legitimately null value — read it if that distinction matters.
- **No update notices in non-interactive use.** The daily release check only runs when both stdout and stderr are terminals, so nothing is ever injected into piped or redirected output. An agent driving the CLI from an interactive session could still see it; `WORKSOME_NO_UPDATE_CHECK=1` disables it outright.
- **`viewer get` is a cheap preflight** to confirm a token works and identify the user it belongs to (id, name, email, and verification flags). It does **not** report the account or the permissions the token carries — the API exposes no role or permission fields — so it cannot tell you whether a given call will be allowed. Treat it as a liveness and identity check only, and discover permissions the way the point above describes: attempt the action and read the permission error as an answer.

### Running in a container

The binaries are statically linked (`CGO_ENABLED=0`), so they run unmodified on glibc, musl (Alpine), and distroless images.

```dockerfile
FROM debian:stable-slim
# Required: the CLI talks HTTPS and slim images ship no CA bundle.
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY worksome /usr/local/bin/worksome
ENV WORKSOME_API_TOKEN=...
```

Two things that catch people out:

- **CA certificates.** Without them every request fails with `tls: failed to verify certificate: x509: certificate signed by unknown authority`. `debian:slim` and `distroless/static` need `ca-certificates` installed or copied in; Alpine already ships a bundle. Alternatively point `SSL_CERT_FILE` at a bundle.
- **No `HOME` required.** With `WORKSOME_API_TOKEN` set, the CLI never reads or writes the config file, so it works with `HOME` unset, with a read-only root filesystem, and as a non-root user. Only `worksome auth login` writes to disk.

## Install

### One line (macOS, Linux)

```bash
curl -fsSL https://raw.githubusercontent.com/worksome/worksome-cli/main/scripts/install.sh | bash
```

The script downloads the release for your OS and architecture, verifies it
against the release's `checksums.txt`, and puts the binary in the first
writable directory of `/usr/local/bin`, `~/.local/bin`, `~/bin`. It is
idempotent, and it falls back to `go install` if no prebuilt binary fits. Pin a
version with `WORKSOME_VERSION=v0.6.2`, choose the directory with
`WORKSOME_INSTALL_DIR`, or reinstall over an existing binary with
`WORKSOME_FORCE=1`. It is 130 lines of plain bash; [read it first](scripts/install.sh).

### Homebrew (macOS, Linux)

```bash
brew tap worksome/tap
brew trust --cask worksome/tap/worksome
brew install worksome/tap/worksome
```

The `brew trust` step is required. Homebrew refuses to load casks from third-party taps until you explicitly trust them, so without it the install fails with `Refusing to load cask worksome/tap/worksome from untrusted tap`. See [Tap Trust](https://docs.brew.sh/Tap-Trust).

### Binaries

Prebuilt binaries for macOS, Linux, and Windows (amd64 and arm64) are attached to every [GitHub release](https://github.com/worksome/worksome-cli/releases), with `checksums.txt` to verify them.

### From source

```bash
# Includes version and commit metadata
make install

# Or build a local binary
make build

# Plain go install (no version metadata)
go install github.com/worksome/worksome-cli/cmd/worksome@latest
```

Verify any of the above with:

```bash
worksome version
```

### Upgrading

```bash
worksome version --check   # Is there a newer release?
worksome update            # Upgrade with the tool that installed this binary
```

`worksome update` runs that upgrade command for you. A downloaded binary can't
be upgraded in place, so it points you at the latest release instead.

Reports whether a newer release exists and prints the upgrade command for how
this binary was actually installed — `brew upgrade --cask worksome`, `go install
...@latest`, or a download link.

On an interactive terminal the CLI also checks once a day in the background and
prints a one-line notice on stderr when a new release is out. It is deliberately
invisible to non-interactive use: the check is skipped entirely unless **both**
stdout and stderr are terminals, so piped output, scripts and non-interactive
containers never see it and never pay for it. It is also skipped when `CI` is set, on `dev` builds,
and when `WORKSOME_NO_UPDATE_CHECK` is set to anything.

## Service Status

```bash
worksome status           # Overall status, per-service monitors, recent updates
worksome status -o json   # Same summary as JSON, for scripts and agents
```

Reads the public feed behind [status.worksome.com](https://status.worksome.com);
no authentication needed.

## Quick Start

```bash
# Sign in with a personal access token (or --browser)
worksome auth login

# List hires (first page)
worksome hires list

# Get a specific hire
worksome hires get <id>

# List all hires (auto-paginate)
worksome hires list --all

# Create a job using flags
worksome jobs create --company <id> --name "Backend Engineer"

# Create a job from a JSON file
worksome jobs create --input job.json

# Pipe to jq (auto-detects non-TTY, outputs JSON)
worksome hires list --status ACTIVE | jq '.[].id'
```

## Authentication

`worksome auth login` asks for a **Personal Access Token**. Create one at
<https://use.worksome.com/integrations/api-tokens> (six-month lifetime, shown
once) and hand it over any of these ways:

```bash
worksome auth login                      # prompted, input hidden
worksome auth login --token <token>      # saved to a profile
echo "<token>" | worksome auth login     # from stdin
export WORKSOME_API_TOKEN=<token>        # environment: nothing touches disk
```

Whatever the source, the token acts as the user it belongs to and sees exactly
what that user sees in Worksome. A job should run on a service user's token, not
a person's.

### Browser sign-in

`worksome auth login --browser` opens your browser instead. You sign in to
Worksome as usual, SSO and MFA included, and approve the CLI. The session renews
itself while you keep using it and lapses after 90 days without use. Nothing is
copied or pasted. `auth logout` forgets the session on this machine only (see
[Managing credentials](#managing-credentials)).

```bash
worksome auth login --browser      # Sign in through the browser
worksome auth login --no-browser   # Same, but print the sign-in URL instead of opening a browser
```

After you approve, Worksome sends the browser to `http://127.0.0.1:51789` on the
machine that runs the browser, and the CLI must be listening there. The browser
and the CLI must therefore run on the same machine. If another program holds
port 51789, the CLI listens on a free port and prints it. Over SSH, forward the
port first, then open the printed URL in your local browser:

```bash
ssh -L 51789:127.0.0.1:51789 <host>
worksome auth login --no-browser
```

If the CLI prints another port, forward that port instead.

Browser sign-in uses a first-party public OAuth client that the platform
registers. It signs in on the app host of the profile's endpoint:

| Endpoint host                                         | Signs in at                    |
|-------------------------------------------------------|--------------------------------|
| `api.worksome.com` or `use.worksome.com` (production) | `use.worksome.com`             |
| a host in `~/.worksome/hosts.yaml` (see below)        | the app host of that entry     |

The CLI derives these URLs only for these hosts, so a mistyped endpoint never receives
your session. For any other endpoint, for example a local platform, set both
`WORKSOME_OAUTH_AUTHORIZE_URL` and `WORKSOME_OAUTH_TOKEN_URL`.
`WORKSOME_OAUTH_CLIENT_ID` overrides the client.

#### Other Worksome hosts

The optional file `~/.worksome/hosts.yaml` adds hosts to the table above. Each
entry pairs an API host with the app host that serves its sign-in:

```yaml
hosts:
  - api: <api-host>
    app: <app-host>
  - api: "*-api.<domain>"
    app: "*.<domain>"
```

Write host names only, without a scheme, port or path. The CLI compares them
without regard to case. An endpoint on either host signs in at the app host.

A wildcard entry covers many hosts. The `*` must be at the start of the first
label, in both `api` and `app`. It matches one part of a name that is not empty
and has no dots. The CLI puts the matched text in place of the `*` in `app`. For
example, `name-api.<domain>` signs in at `name.<domain>`. An exact entry has
priority over a wildcard entry.

If the file is not there, the CLI uses only production. If the file is not
valid, sign-in on a host that is not in the table above stops with an error.
Worksome employees get this file through internal channels.

#### Sandboxes and other non-production platforms

Most sandboxes protect the app host, `/oauth/*` included, with HTTP Basic
authentication. The browser asks for these credentials on the consent page, but
the CLI cannot answer that prompt for the token exchange. Put the credentials
in the token URL; the CLI sends them as Basic authentication:

```bash
export WORKSOME_OAUTH_TOKEN_URL='https://<user>:<password>@<sandbox-app-host>/oauth/token'
worksome auth login --browser --profile sandbox \
  --endpoint https://<sandbox-api-host>/graphql
```

The profile stores this token URL, credentials included, to renew the session.

### Managing credentials

```bash
worksome auth status          # Show current auth state; exits non-zero if the token is refused
worksome auth list            # List configured profiles
worksome auth switch <name>   # Switch profile
worksome auth logout [name]   # Forget a profile and its credentials on this machine
```

`auth logout` does not end a browser session in Worksome: its tokens stay valid
until they lapse. To end the session everywhere, use **Log out other sessions**
in Worksome, or change your password. A command on a session that has ended
says so and names the command that signs in again
(`worksome auth login --browser --profile <name>`). If Worksome cannot be
reached to renew a session, the CLI warns and keeps using the current token
until it expires.

Credential resolution order:

1. `--token` flag
2. `WORKSOME_API_TOKEN` environment variable
3. The active profile in `~/.worksome/config.yaml` (saved token or browser session)

Only a profile's own browser session is ever renewed; a token from the flag or
the environment is used as given.

### Profiles

Multiple profiles are supported for different accounts or environments:

```bash
worksome auth login                    # Default profile
worksome --profile sandbox auth login  # Named profile
worksome --profile sandbox hires list  # Use a specific profile
```

## Usage

Commands follow a resource-action pattern:

```
worksome <resource> <action> [flags]
```

### Queries

```bash
worksome hires get <id>           # Get by ID
worksome hires list               # List (paginated)
worksome hires list --first 50    # Custom page size
worksome hires list --page 3      # Specific page
worksome hires list --all         # Fetch all pages
worksome hires list --status ACTIVE --search "john"
worksome hires list --watch          # Poll and refresh periodically
```

### Mutations

Mutations accept input via CLI flags (for scalar fields) or a JSON file:

```bash
# Using flags
worksome jobs create --company <id> --name "My Job"

# Using a JSON file (use `-` for stdin)
worksome hires terminate --input terminate.json

# Mix both (flags override file values)
worksome hires terminate --input base.json --reason "PROJECT_COMPLETED_EARLY"

# Dry run (prints the operation name and variables, makes no API call)
worksome jobs create --company <id> --name "Test" --dry-run
```

### Output

Output format is auto-detected:
- **TTY** (terminal): formatted for humans
- **Piped/redirected**: JSON

Override with `--output`:

```bash
worksome hires list --output json     # Force JSON
worksome hires list --output table    # Force table
worksome hires list --columns id,status,currency  # Select table columns
worksome hires list --fields id,worker.name       # Request only these fields
worksome hires list --filter "status=ACTIVE"      # Shorthand for filter flags
```

### Selecting fields

`--fields` takes dot-separated paths and asks the API for exactly those fields.
A path can name any field of the type, including ones the default output leaves
out:

```bash
worksome timesheets list --fields id,startDate,registrations.date,registrations.duration,hire.job.name,hire.company.name
```

- Naming an object without subfields (`worker`, `hire.job`) selects its
  identifying fields.
- Nested objects leave out personal contact details (`email`, `phone`) unless
  you name them: `--fields id,worker.name,worker.email`. The listed item keeps
  its own (`viewer get` still shows the viewer's email).
- A paginated relation is read through its items, so `registrations.date` and
  `registrations.data.date` are the same path. The relation keeps its
  `paginatorInfo { total }`.
- Nested lists are returned complete. The CLI asks for 100 items per nested
  list and sends follow-up requests for any list that has more, up to 5,000
  items per list. A follow-up asks only for the rows whose lists are not
  complete, by id, when the API can get that type by id (most types do);
  otherwise it sends the whole query again. One command sends at most 200
  follow-up requests, also across the pages of `--all`; each `--watch`
  refresh starts a new count. If a list still cannot be completed (more items
  than that, a list inside another nested list, a follow-up that failed or
  did not show where the list ends, or rows that changed between requests),
  the CLI keeps the items it has and
  prints a `warning:` on stderr that names the list and how many of its items
  were fetched. A cancelled command (Ctrl-C) fails with an error
  instead.
- Paths reach at most four objects below the listed item, and cannot pass
  through one paginated relation into another.
- An unknown field is an error that lists the fields valid at that level.

## Global Flags

| Flag | Description |
|------|-------------|
| `--token` | API token (overrides config) |
| `--endpoint` | Custom API endpoint |
| `--profile` | Config profile name |
| `--output` | Output format: `json`, `table` |
| `--verbose` | Show request/response details |
| `--columns` | Comma-separated list of columns for table output |
| `--fields` | Comma-separated field paths to request from the API and display; any field of the type (see [Selecting fields](#selecting-fields)) |
| `--filter` | Key=value filter pairs (e.g., `status=ACTIVE,currency=DKK`) |
| `--no-color` | Disable colored output |
| `--dry-run` | Print the operation name and variables without calling the API |
| `--timeout` | Request timeout in seconds (default 30) |

## Shell Completion

```bash
# Bash
source <(worksome completion bash)

# Zsh
source <(worksome completion zsh)

# Fish
worksome completion fish | source

# PowerShell
worksome completion powershell | Out-String | Invoke-Expression
```

## Schema Sync & Code Generation

The CLI is generated from a vendored GraphQL schema. When the API changes:

```bash
make sync-schema    # Introspect the API (no credentials needed)
make generate       # Regenerate Go code
make sync           # Both in one step
```

### Verify generated code is up to date

```bash
make verify-generated
```

## Development

```bash
make build          # Build binary with version metadata
make install        # Install to $GOPATH/bin with version metadata
make test           # Run unit tests
make lint           # Run linter
make generate       # Regenerate from schema
make sync-schema    # Sync schema via introspection
make sync           # Sync schema + regenerate in one step
make clean          # Remove build artifacts
```

### Project Structure

```
cmd/worksome/       CLI entrypoint, auth, completion commands
cmd/generate/       Standalone codegen tool
cmd/introspect/     Schema introspection sync tool
internal/
  client/           GraphQL HTTP client with retry and pagination
  codegen/          Schema parser + code generator
  config/           Profile and token management
  generated/        Generated code (committed, reviewed)
    commands/       Cobra commands (<!-- resources -->111<!-- /resources --> resource groups)
    queries/        GraphQL query/mutation functions
    types/          Go types, enums, input objects
  output/           JSON/table formatter with TTY detection
schema/
  schema.graphql    Vendored GraphQL schema (source of truth)
  overrides.yaml    Manual resource grouping overrides
```

## Architecture

See [docs/architecture.md](docs/architecture.md) for detailed diagrams and design decisions.

## Contributing

Most of this codebase is generated from the GraphQL schema — see
[CONTRIBUTING.md](CONTRIBUTING.md) before editing anything under
`internal/generated/`.

## Security

Found a vulnerability? Please report it privately rather than opening an issue:
[SECURITY.md](SECURITY.md).

## License

MIT — see [LICENSE.md](LICENSE.md).
