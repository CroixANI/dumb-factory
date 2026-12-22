# Public launch checklist

Open the repository after 0.0.7 without a promotional announcement. Announce
the project after 0.0.10. The owner controls visibility and publication.

## Release 0.0.7

- [ ] Finish the milestone tasks and merge the intended changes into main.
  Confirm the release milestone has no open issues.
- [ ] At the normal release handoff, closing `release/0.0.7` triggers the
  [release workflow](../.github/workflows/release.yml). Verify it succeeds
  and publishes the tag, binaries, checksums and automatically generated notes.
  Do not manually create a duplicate tag or release.
- [ ] Confirm the published build includes [public issue approval](../openspec/specs/public-issue-approval/spec.md).
  A merge or release does not update an already running process.

## Required before switching to Public after 0.0.7

- [ ] Use a disposable public repository with synthetic data and fake agents.
  Test the released binary against an
  unlabelled issue, a forged grant, a changed issue, a fork PR and a revoked
  approval. No paid process should start. Check the positive
  path with one approved test issue.
- [ ] Confirm author and committer use noreply for new commits, including
  squash merges in GitHub. Retain the existing history as agreed.
- [ ] Repeat the redacted scan across all branches, tags, PR refs, commit
  metadata, issues, comments, reviews, Actions attempts, artifacts and release
  assets. Record omissions privately. Resolve new findings before switching.
- [ ] Verify the license shipped with the release, OpenSpec notices and provenance of bundled assets.
  Check the security contact and a private reporting route.
- [ ] Require lint and test on main. Retain CODEOWNERS review, stale approval
  dismissal, squash merges and force-push protection. Review admin exceptions.
  Protect release tags while allowing the release workflow to create new tags.
- [ ] Review Actions permissions, pinned revisions and fork approval policy.
  Keep write credentials away from external PR jobs.
- [ ] Review the production site. Human merges must be clear. Custom workflows
  are planned, risk scoring is research and autonomous merge is a concept.
- [ ] Finish active work, stop older workers during the agreed maintenance
  window, verify billing limits and obtain explicit owner approval for Public.

## Recommended before switching to Public

- [ ] Test [first run](first-run.md) in a clean environment. Check binary
  downloads, checksums, README links and screenshots against the release.
- [ ] Check templates, contributor instructions and incident reporting.
- [ ] Set the homepage to https://dumbfactory.dev/ and upload the
  [1280 × 640 preview](assets/social-preview.png).
- [ ] Set the description to “Turn GitHub issues into pull requests with local
  AI coding agents, parallel worktrees and human-controlled merges.”
- [ ] Add topics `go`, `cli`, `ai-agents`, `coding-agent`, `github-automation`,
  `developer-tools`, `git-worktree`, `workflow-automation`, `human-in-the-loop`.

## At the switch

1. During the agreed maintenance window, install the verified release for
   the next start. Confirm the configured executable path and checksum match
   the tested binary. Keep workers stopped while the owner switches to Public.
2. Before restarting workers, verify branch rules, public fork approval,
   read-only PR permissions, private vulnerability reporting, secret scanning
   and push protection. Enable available protections.
3. Check anonymous access to the project, releases, Actions and documentation.
   Verify the reporting link from a non-maintainer account.
4. Repeat the untrusted input checks with fake agents. Keep workers stopped
   on any failure. Restart only the verified build with one slot initially.
5. Review the first launches, costs and logs. If a credential is exposed,
   revoke it immediately. Making a repository private cannot recall clones.

## Public announcement after 0.0.10

- [ ] Verify 0.0.10 is published and its downloads and checksums work.
- [ ] Compare the released dashboard with the README preview. Replace the
  prototype with a sanitized screenshot and remove the preview caption only
  once the feature ships.
- [ ] Recheck the website, first-run guide and release links. Distinguish
  shipped features from planned workflows and risk scoring concepts.
- [ ] Publish the owner-approved announcement linking to the public repository,
  release and first-run guide.

## Optional follow-up

Publish a walkthrough, a sample repository and an FAQ. Consider Discussions
and build provenance attestations.
