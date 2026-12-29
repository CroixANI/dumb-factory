package release

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
)

var (
	ErrFeatureArchiveHandoff     = errors.New("feature archive needs a maintainer")
	ErrFeatureArchiveUnconfirmed = errors.New("feature archive PR cannot be confirmed")
)

type FeatureArchiveRunner func(ctx context.Context, assignment delivery.FeatureArchiveAssignment) (delivery.FeatureArchivePublication, error)

type FeatureArchiveResult struct {
	Kind    FeatureArchiveDecisionKind
	PRURL   string
	Head    string
	Reason  string
	Changes []string
}

func (a *FeatureArchiveAuthority) Deliver(ctx context.Context, number int, explicit []string, run FeatureArchiveRunner) (FeatureArchiveResult, error) {
	plan, err := a.Prepare(ctx, number, explicit)
	if err != nil {
		return FeatureArchiveResult{}, err
	}
	decision := plan.Decision
	result := FeatureArchiveResult{Kind: decision.Kind, PRURL: decision.PRURL, Reason: decision.Reason, Changes: slices.Clone(plan.Request.Changes)}
	switch decision.Kind {
	case FeatureArchiveNoWork:
		return result, nil
	case FeatureArchiveHandoff:
		return result, fmt.Errorf("%w: %s", ErrFeatureArchiveHandoff, decision.Reason)
	}
	tr := a.tele.BeginFeatureArchive(number, result.Changes)
	result, err = a.deliver(tr.Context(ctx), plan, result, run)
	tr.FinishFeature(delivery.FeatureArchivePublication{URL: result.PRURL, Head: result.Head}, err)
	return result, err
}

func (a *FeatureArchiveAuthority) deliver(ctx context.Context, plan FeatureArchivePlan, result FeatureArchiveResult, run FeatureArchiveRunner) (FeatureArchiveResult, error) {
	decision := plan.Decision
	if decision.Kind == FeatureArchiveReuse {
		head, err := a.bindReusedPR(ctx, plan.Request.Feature.Number, decision.PRURL)
		result.Head = head
		return result, err
	}
	if plan.Grant == nil {
		return result, fmt.Errorf("%w: %s", ErrFeatureArchiveNoGrant, decision.Kind)
	}
	grant := *plan.Grant
	result.Changes = slices.Clone(grant.Changes)
	switch decision.Kind {
	case FeatureArchiveLaunch:
		return a.launch(ctx, grant, result, run)
	case FeatureArchivePublish:
		return a.publishRecorded(ctx, grant, result)
	}
	return result, fmt.Errorf("%w: %s", ErrFeatureArchiveNoGrant, decision.Kind)
}

func (a *FeatureArchiveAuthority) launch(ctx context.Context, grant FeatureArchiveGrant, result FeatureArchiveResult, run FeatureArchiveRunner) (FeatureArchiveResult, error) {
	if run == nil {
		return result, errors.New("feature archive requires a delivery runner")
	}
	var intent *FeatureArchiveRecord
	published, err := run(ctx, delivery.FeatureArchiveAssignment{
		Feature: grant.Feature,
		Changes: slices.Clone(grant.Changes),
		Authorize: func(ctx context.Context) error {
			return a.Recheck(ctx, grant, RoleFeatureArchive)
		},
		BeforePublish: func(ctx context.Context, head string) error {
			if err := a.Recheck(ctx, grant, RoleFeatureArchive); err != nil {
				return err
			}
			record, err := a.RecordIntent(grant, head)
			if err != nil {
				return err
			}
			intent = &record
			return nil
		},
	})
	if err != nil {
		return result, err
	}
	if intent == nil {
		return result, fmt.Errorf("%w: %s was published without a recorded intent", ErrFeatureArchiveUnconfirmed, published.URL)
	}
	if published.Number <= 0 || !strings.EqualFold(published.Head, intent.ExpectedHead) {
		return result, fmt.Errorf("%w: %s does not match the recorded head", ErrFeatureArchiveUnconfirmed, published.URL)
	}
	record, err := a.confirmPublished(ctx, *intent, published.Number)
	if err != nil {
		return result, err
	}
	result.Kind, result.PRURL, result.Head, result.Reason = FeatureArchivePublish, record.PRURL, record.ExpectedHead, ""
	return result, nil
}

func (a *FeatureArchiveAuthority) publishRecorded(ctx context.Context, grant FeatureArchiveGrant, result FeatureArchiveResult) (FeatureArchiveResult, error) {
	if a.ops.createPR == nil {
		return result, errors.New("feature archive recovery requires a pull request publisher")
	}
	if err := a.Recheck(ctx, grant, RoleFeatureArchive); err != nil {
		return result, err
	}
	record, err := a.records.Load(grant.Feature)
	if err != nil {
		return result, err
	}
	if record == nil || record.Fingerprint != grant.Fingerprint || record.PRNumber != 0 {
		return result, fmt.Errorf("%w: the recorded intent changed", ErrFeatureArchiveUnconfirmed)
	}
	title := "spec: archive OpenSpec changes for Feature #" + strconv.Itoa(grant.Feature)
	_, createErr := a.ops.createPR(ctx, github.CreatePRRequest{
		Repo: grant.Repository, Head: record.Branch, Base: "main", Title: title, Body: "Archives the OpenSpec changes of Feature #" + strconv.Itoa(grant.Feature) + ".",
	})
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	confirmed, err := a.confirmPublished(ctx, *record, 0)
	if err != nil {
		if createErr != nil {
			return result, fmt.Errorf("create feature archive PR: %w", createErr)
		}
		return result, err
	}
	result.Kind, result.PRURL, result.Head, result.Reason = FeatureArchivePublish, confirmed.PRURL, confirmed.ExpectedHead, "the recorded head was pushed without a PR"
	return result, nil
}

func (a *FeatureArchiveAuthority) bindReusedPR(ctx context.Context, number int, url string) (string, error) {
	record, err := a.records.Load(number)
	if err != nil || record == nil {
		return "", err
	}
	if record.PRNumber != 0 {
		return record.ExpectedHead, nil
	}
	confirmed, err := a.confirmPublished(ctx, *record, 0)
	if err != nil {
		return "", err
	}
	if confirmed.PRURL != url {
		return "", fmt.Errorf("%w: reused %s but confirmed %s", ErrFeatureArchiveUnconfirmed, url, confirmed.PRURL)
	}
	return confirmed.ExpectedHead, nil
}

func (a *FeatureArchiveAuthority) confirmPublished(ctx context.Context, record FeatureArchiveRecord, number int) (FeatureArchiveRecord, error) {
	prs, err := a.ops.pullRequests(ctx, record.Feature)
	if err != nil {
		return FeatureArchiveRecord{}, evidenceError(ctx, "read back feature archive PRs", err)
	}
	var match []github.FeatureArchivePR
	for _, pr := range prs {
		if pr.State == github.PRStateOpen && pr.Branch == record.Branch && strings.EqualFold(pr.HeadSHA, record.ExpectedHead) &&
			(number == 0 || pr.Number == number) {
			match = append(match, pr)
		}
	}
	if len(match) != 1 {
		return FeatureArchiveRecord{}, fmt.Errorf("%w: %d open PRs match branch %s at %s", ErrFeatureArchiveUnconfirmed, len(match), record.Branch, record.ExpectedHead)
	}
	return a.RecordPublished(record, match[0])
}
