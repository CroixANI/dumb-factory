# Design

## Context

The change `fleet-hub` adds a process that builds one neutral `fleet.Snapshot` and passes it to its outputs. The local output proxies live dashboards or serves `dashboard.html`. Neither is suitable for publishing: both contain local paths, and the hub has no data from which it could render another version.

## Goals / Non-Goals

**Goals:** let the local and the remote contract evolve at different speeds. Keep the site small and replaceable. Make remote control impossible by construction. Fit a personal fleet into a free hosting plan.

**Non-Goals:** a shared service with registration, tenants or billing. Remote control of any kind. End-to-end encryption. A history of published data. The implementation of the site, which has its own repository.

## Decisions

### Each operator deploys their own site

A shared site would make its maintainer responsible for other people's repository names, tasks and costs, and for registration abuse, tenant isolation, account deletion and availability. A personal site has one owner, no registration and no passwords of its own. Sign-in belongs to a proven access service in front of it.

An operator with a private network needs no site: the hub alone is enough.

### The hub publishes, not the factory

One hub covers all repositories of a machine with one credential. Factories have no remote address, secret or network failure to handle. The flags select the outputs:

| Command | Result |
| --- | --- |
| `dumb-factory hub --ui <host:port>` | Local page |
| `dumb-factory hub --cloud-url <https-url> --cloud-credentials <file>` | Publishing without an open port |
| Both | Both outputs from the same data |

`internal/cloudpublish` implements the output interface of the hub and owns the protocol types. It maps the fleet model to them explicitly. Boundary tests forbid imports between `internal/hub` and `internal/cloudpublish`. A change to the local JSON therefore cannot change the protocol by accident.

### The factory stores its snapshot

The factory writes `snapshot.json` next to `dashboard.html` at the same moments, with its own schema version. The hub renders the remote page from it. The alternatives were:

- **A second HTML file written by the factory.** The factory would have to know about publishing and its redaction rules.
- **Rebuilding the snapshot from run records in the hub.** The hub would repeat the recovery logic and could disagree with the factory.

A hub that does not support the schema version keeps publishing the state of that repository and marks its page as unavailable until the hub is updated.

### The hub sends finished pages

The hub sends the overview and one page per repository as gzip-compressed HTML plus a small status document. The site stores and serves them. The site then needs no copy of the interface, and updating the hub updates the pages. A real `dashboard.html` of 863 KB compresses to 57 KB.

Sending structured data would let the site build its own interface and one overview across servers, but the interface would exist twice. The protocol version allows adding it later. Until then a site with several servers shows a list of servers, each with its own overview.

### Remote mode shows an allowlist

Remote rendering starts from an empty model and copies only allowed fields: repository, issue and PR numbers, titles, links, branches, stages, states, times, providers, models, usage, finding counts and reason codes. It leaves out the folder, log paths, progress notes, run summaries, raw provider reasons and storage errors, which can contain local paths or agent output. A new field is not published until someone allows it.

### Protocol

All requests go to paths below the configured URL. The normative description and fixtures live in `docs/cloud-protocol.md` and the package `testdata`, so the site can test against them.

| Request | Body | Sent |
| --- | --- | --- |
| `PUT ingest/v1/status` | JSON: protocol version, hub instance, sequence, send time, and for each repository its state, last heartbeat and page version | On a change at most every 10 seconds, otherwise every 60 seconds |
| `PUT ingest/v1/overview` | gzip HTML | On a change at most every 30 seconds |
| `PUT ingest/v1/repositories/<owner>/<repo>` | gzip HTML | On a change at most every 30 seconds for each repository |

- Pages are sent before the status that names their versions.
- The status lists all current repositories. The site drops pages that are no longer listed.
- The site shows `no signal` for a server whose status is older than 3 minutes, using its own receive time.
- Published pages poll `api/status` and `./` like the live page, every 15 seconds. The site answers the poll from the status document.
- A compressed page is limited to 1 MiB. A larger one is not sent and its repository is marked as unavailable.

An idle server sends 1,440 requests a day. A server that changes constantly sends at most 8,640 status requests and 2,880 for each page. The free plan of Cloudflare Workers allows [100,000 requests a day](https://developers.cloudflare.com/workers/platform/limits/), viewers included.

### Credentials are HTTP headers in a private file

The credentials file is JSON with the headers to add to each request. This covers both Cloudflare Access [service tokens](https://developers.cloudflare.com/cloudflare-one/access-controls/service-credentials/service-tokens/) and an `Authorization` header of another host, without provider code in the hub. The site issues the credential, so the operator can revoke and replace it. A key derived from the server could not be rotated.

A flag value would be visible in the process list, so the flag takes only a path. On Unix the hub refuses a file that others can read. It accepts only `https` URLs, except loopback for tests, and follows no redirects, which could leak the headers.

### Failures

Only the latest state matters, so there is no queue on disk. A failed request is retried with growing delays from 10 seconds to 5 minutes with jitter and always sends current data. `401` and `403` are reported once and retried at the longest delay. The publisher runs separately from the local output, so a slow site does not delay the local page. A lock in the state directory allows one publishing hub per user, because two would overwrite each other.

### Contract for the site

The repository `dumb-factory-cloud` implements the protocol. Its first version targets a Cloudflare Worker with a Durable Object for storage; Workers KV allows only [1,000 writes a day](https://developers.cloudflare.com/kv/platform/limits/) on the free plan. Requirements that this design relies on:

- All paths are behind the access service. The Worker also verifies the signed access token on every request and refuses to serve anything while verification is not configured.
- Viewers sign in with an allowed account and can only read. Service credentials can only write to `ingest/`.
- The identity of a server comes from its verified credential, never from the body, so one server cannot overwrite another.
- Bodies have size limits, pages have a strict Content Security Policy, and responses are not cached publicly.
- Data of a server that stays silent for 30 days is deleted.

## Risks / Trade-offs

- The hosting provider can read the published data → the operations guide says so, and publishing is opt-in. Encryption in the hub can be added as a later protocol version.
- A stolen publishing credential allows replacing pages, including their scripts, which run when the owner opens the site → the site has no controls, its policy limits requests to itself, and the credential can be revoked.
- A flood of requests can use up the daily quota of the free plan → the site is unavailable until the reset, while factories and the local hub continue.
- Issue titles and branch names of private repositories leave the machine → the setup guide lists every published field.
- The factory writes a second large file on each change → it has the same bounded size and failure handling as `dashboard.html`, and write errors never stop work.
- An older hub cannot render the pages of a newer factory → the repository keeps its state and says that the hub needs an update.

## Migration Plan

Implement after `fleet-hub`. Publishing stays off without the new flags. To stop, remove the flags, revoke the credential and delete the site.
