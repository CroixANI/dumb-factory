## Decisions

Keep each rule beside its package and use the shared production scan. Test fixtures can import collaborators freely. Following transitive imports would reject legitimate paths such as dashboard → store → runner. Store needs the runner submission contract and shares atomic writes with config.

Scheduling makes decisions from supplied values. A list of today's internal packages would miss new ones, so support an explicit Go-style `/...` suffix for a package and its descendants. Preserve exact matches for plain paths. Target common I/O entry points while leaving pure helpers such as `net/url` available.

Factory receives worker and release callbacks from the root. It still needs GitHub discovery. Keep execution and GitHub access outside the dashboard, and keep orchestration and integration adapters outside configuration.

## Limits

Import checks cannot prove the absence of side effects. Keep the scope visible in the architecture guide and test both sides of the path boundary.
