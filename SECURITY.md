# Security policy

Report vulnerabilities through
[GitHub private vulnerability reporting](https://github.com/CroixANI/dumb-factory/security/advisories/new).
If the form is unavailable, contact the owner through the contact information
on [their profile](https://github.com/CroixANI) to arrange a private channel.
Do not post exploit details, raw logs or secrets in issues or PRs.

Include the affected release or commit, operating system, agent and permissions,
a sanitized reproduction using fake credentials, and the expected impact.
The maintainer triages the latest release and main. Older versions do not have
a guaranteed backport schedule. Coordinate disclosure after a fix is available.

## Running agents safely

* Use a dedicated account, least-privilege repository credentials, an isolated
  runtime and a spending limit at the provider. Keep unrelated credentials and
  private files outside the agent's reach. A worktree shares Git state and is
  not a security sandbox.
* Treat issue text, comments, PR descriptions, patches, filenames, repository
  instructions and test commands as untrusted. Review skills on the trusted
  base branch. Never run fork code with write credentials or secrets.
* Use a build with [public issue approval](docs/first-run.md#public-issue-approval).
  Older releases may process any open task. Stop older workers before making a
  repository public. Approval controls dispatch, not what a subprocess can do.
* Keep the dashboard on loopback. Logs, review records, screenshots and
  telemetry can contain sensitive data. Redact them before sharing.
* If credentials may have leaked, stop further launches, revoke the credentials,
  inspect provider usage and GitHub activity, and contact the maintainer privately.
