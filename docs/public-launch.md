# Public launch checklist

Target the visibility change after 0.0.10. This checklist does not schedule
product features. The repository owner controls GitHub settings and publication.

## Required before publication

- [ ] Verify the released binary contains public approval checks. Test an
  unlabelled issue, a forged grant, a changed issue, a fork PR and a revoked
  approval with fake agents. No paid process should start. Check the positive
  path with one approved test issue.
- [ ] Confirm author and committer use noreply for new commits, including
  squash merges in GitHub. Retain the existing history as agreed.
- [ ] Repeat the redacted scan across all branches, tags, PR refs, commit
  metadata, issues, comments, reviews, Actions attempts, artifacts and release
  assets. Record omissions privately. Resolve new findings before switching.
- [ ] Verify Apache-2.0, OpenSpec notices and provenance of bundled assets.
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

## Recommended before launch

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

1. The owner changes visibility after all required checks pass.
2. Before restarting workers, verify branch rules, public fork approval,
   read-only PR permissions, private vulnerability reporting, secret scanning
   and push protection. Enable available protections.
3. Check anonymous access to the project, releases, Actions and documentation.
   Verify the reporting link from a non-maintainer account.
4. Repeat the untrusted input checks with fake agents. Keep workers stopped
   on any failure. Restart only the verified build with one slot initially.
5. Review the first launches, costs and logs. If a credential is exposed,
   revoke it immediately. Making a repository private cannot recall clones.

## Optional follow-up

Publish a walkthrough, a sample repository and an FAQ. Consider Discussions
and build provenance attestations.
