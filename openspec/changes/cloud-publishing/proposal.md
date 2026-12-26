# Proposal

## Why

Many operators want to check their factories from a phone but have no private network such as Tailscale. They need a site that shows the same read-only data without opening a port on the machine that runs the factories.

## What Changes

- The hub can publish the overview and the repository dashboards to a site that the operator deploys for themselves. It serves the local page, publishes, or does both, depending on its flags. Factories have no cloud settings.
- Data flows only from the hub to the site over HTTPS. The hub never acts on the content of a response, so the site cannot control a factory.
- Published pages leave out local paths, logs and free text written by agents.
- Define a versioned publishing protocol that is independent of the local dashboard format and of a hosting provider.
- Persist the factory's dashboard snapshot, so that the hub can render a published page.

The site is a separate project, `dumb-factory-cloud`. Its first target is Cloudflare Workers behind Cloudflare Access. There is no shared service with public registration.

## Capabilities

### New Capabilities

- `cloud-publishing`: publishing protocol, credentials, redaction and failure handling of the hub's remote output.

### Modified Capabilities

- `run-telemetry-store`: the factory also stores its dashboard snapshot as versioned JSON.

## Impact

A new package publishes from the hub. The dashboard renderer gains a remote mode. The factory writes one more file. The module keeps using only the standard library, and publishing is off unless configured. The operator who enables it needs an account with a hosting provider.

This change depends on `fleet-hub`.
