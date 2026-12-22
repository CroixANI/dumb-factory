## Context

The server publishes HTML and JSON together, but a browser reads them in separate requests. Versions start over with every server.

## Decisions

- Generate one opaque ID per server. This keeps the existing version counter and avoids persisting a sequence across restarts. An idle repository can have the same timestamp and version across launches.
- Compare instance, repository and version before fetching HTML. Use the returned page for both the displayed data and its identity because a publish or restart can occur between requests.
- Share one abort signal across both requests until the last body is consumed. A ten-second deadline allows two default refresh intervals for a slow response. Schedule the next poll after completion so a slow request cannot overlap its retry.

## Risks

A slow connection can exceed the deadline. The page retains the previous view, reports the failure and retries. Tabs loaded before this change need a manual reload once to acquire the new script.
