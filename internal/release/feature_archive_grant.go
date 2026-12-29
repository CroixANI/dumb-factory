package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
)

type AgentRole string

const (
	RoleFeatureArchive AgentRole = "feature-archive"
	RoleImplementation AgentRole = "implementation"
	RoleReview         AgentRole = "review"
	RoleConflictRepair AgentRole = "conflict-repair"
)

var (
	ErrFeatureArchiveRole    = errors.New("feature archive authorization is limited to the archive role")
	ErrFeatureArchiveChanges = errors.New("feature archive requires explicit --change names that match the active set")
	ErrFeatureArchiveNoGrant = errors.New("feature archive decision does not authorize a new launch")
)

const fingerprintPrefix = "sha256:"

type featureArchiveFingerprint struct {
	Repository  string   `json:"repository"`
	Feature     int      `json:"feature"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	Type        bool     `json:"type_feature"`
	State       string   `json:"state"`
	StateReason string   `json:"state_reason"`
	Milestone   bool     `json:"milestone"`
	Children    []string `json:"closed_children"`
	Referenced  []string `json:"referenced"`
	Changes     []string `json:"changes"`
}

func (r FeatureArchiveRequest) Fingerprint() string {
	f := r.Feature
	data, err := json.Marshal(featureArchiveFingerprint{
		Repository:  strings.ToLower(r.Repository),
		Feature:     f.Number,
		Title:       f.Title,
		Body:        f.Body,
		Type:        f.HasLabel(featureLabel),
		State:       f.State,
		StateReason: f.StateReason,
		Milestone:   f.Milestone != nil,
		Children:    sortedCopy(r.Children),
		Referenced:  sortedCopy(r.Referenced),
		Changes:     sortedCopy(r.Changes),
	})
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return fingerprintPrefix + hex.EncodeToString(sum[:])
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	slices.Sort(out)
	return out
}

type FeatureArchiveGrant struct {
	Repository      string
	Viewer          string
	Feature         int
	Fingerprint     string
	Branch          string
	Changes         []string
	ExplicitChanges bool
	SourceCommit    string
	request         FeatureArchiveRequest
}

func issueFeatureArchiveGrant(access github.FeatureArchiveAccess, request FeatureArchiveRequest, decision FeatureArchiveDecision, explicit []string) (FeatureArchiveGrant, error) {
	if !decision.Kind.NeedsGrant() || request.NoWork() {
		return FeatureArchiveGrant{}, fmt.Errorf("%w: %s", ErrFeatureArchiveNoGrant, decision.Kind)
	}
	if !strings.EqualFold(access.Repository, request.Repository) {
		return FeatureArchiveGrant{}, fmt.Errorf("%w: access verified for %s, request targets %s", github.ErrFeatureArchiveAuthority, access.Repository, request.Repository)
	}
	names, valid := explicitChangeNames(explicit)
	changes := sortedCopy(request.Changes)
	if !valid || (access.RequiresExplicitChanges() || len(names) > 0) && !slices.Equal(names, changes) {
		return FeatureArchiveGrant{}, fmt.Errorf("%w: resolved active changes for feature #%d: %s",
			ErrFeatureArchiveChanges, request.Feature.Number, strings.Join(changes, ", "))
	}
	return FeatureArchiveGrant{
		Repository:      request.Repository,
		Viewer:          access.Viewer,
		Feature:         request.Feature.Number,
		Fingerprint:     request.Fingerprint(),
		Branch:          github.FeatureArchiveBranchName(request.Feature.Number),
		Changes:         changes,
		ExplicitChanges: len(names) > 0,
		SourceCommit:    request.MainCommit,
		request:         request,
	}, nil
}

func explicitChangeNames(explicit []string) ([]string, bool) {
	names := make([]string, 0, len(explicit))
	for _, name := range explicit {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, false
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names), true
}

type featureArchiveAuthorityOps struct {
	access       func(ctx context.Context) (github.FeatureArchiveAccess, error)
	pullRequests func(ctx context.Context, feature int) ([]github.FeatureArchivePR, error)
	branchHead   func(ctx context.Context, branch string) (string, error)
	createPR     func(ctx context.Context, request github.CreatePRRequest) (string, error)
}

type FeatureArchiveAuthority struct {
	resolver *FeatureArchiveResolver
	records  *FeatureArchiveRecords
	tele     *delivery.Telemetry
	ops      featureArchiveAuthorityOps
}

func NewFeatureArchiveAuthority(opts FeatureArchiveOptions, records *FeatureArchiveRecords) *FeatureArchiveAuthority {
	client := opts.Client
	if client == nil {
		client = github.NewClient(nil)
	}
	owner, repo := opts.Owner, opts.Repo
	return &FeatureArchiveAuthority{
		resolver: NewFeatureArchiveResolver(opts),
		records:  records,
		tele:     opts.Telemetry,
		ops: featureArchiveAuthorityOps{
			access: func(ctx context.Context) (github.FeatureArchiveAccess, error) {
				return client.FeatureArchiveAccess(ctx, owner, repo)
			},
			pullRequests: func(ctx context.Context, feature int) ([]github.FeatureArchivePR, error) {
				return client.FeatureArchivePRs(ctx, owner, repo, feature)
			},
			branchHead: func(ctx context.Context, branch string) (string, error) {
				return client.BranchHead(ctx, owner, repo, branch)
			},
			createPR: client.CreatePR,
		},
	}
}

type FeatureArchivePlan struct {
	Access   github.FeatureArchiveAccess
	Request  FeatureArchiveRequest
	Decision FeatureArchiveDecision
	Grant    *FeatureArchiveGrant
}

func (a *FeatureArchiveAuthority) Prepare(ctx context.Context, number int, explicit []string) (FeatureArchivePlan, error) {
	access, err := a.verifyAccess(ctx)
	if err != nil {
		return FeatureArchivePlan{}, err
	}
	request, err := a.resolver.Resolve(ctx, number)
	if err != nil {
		return FeatureArchivePlan{}, err
	}
	decision, err := a.decide(ctx, request)
	if err != nil {
		return FeatureArchivePlan{}, err
	}
	plan := FeatureArchivePlan{Access: access, Request: request, Decision: decision}
	if !decision.Kind.NeedsGrant() {
		return plan, nil
	}
	grant, err := issueFeatureArchiveGrant(access, request, decision, explicit)
	if err != nil {
		return plan, err
	}
	plan.Grant = &grant
	return plan, nil
}

func (a *FeatureArchiveAuthority) Recheck(ctx context.Context, grant FeatureArchiveGrant, role AgentRole) error {
	if role != RoleFeatureArchive {
		return fmt.Errorf("%w: %q requested it", ErrFeatureArchiveRole, role)
	}
	if grant.Feature <= 0 || grant.request.Feature.Number != grant.Feature || grant.Fingerprint == "" {
		return fmt.Errorf("%w: invalid grant", ErrFeatureArchiveNoGrant)
	}
	access, err := a.verifyAccess(ctx)
	if err != nil {
		return err
	}
	if !strings.EqualFold(access.Repository, grant.Repository) || !strings.EqualFold(access.Viewer, grant.Viewer) {
		return fmt.Errorf("%w: authority changed since the request", github.ErrFeatureArchiveAuthority)
	}
	if access.RequiresExplicitChanges() && !grant.ExplicitChanges {
		return fmt.Errorf("%w: %s is now %s", ErrFeatureArchiveChanges, access.Repository, access.Visibility)
	}
	fresh, err := a.resolver.Recheck(ctx, grant.request)
	if err != nil {
		return err
	}
	if fresh.Fingerprint() != grant.Fingerprint {
		return fmt.Errorf("%w: feature #%d fingerprint", ErrFeatureRequestChanged, grant.Feature)
	}
	decision, err := a.decide(ctx, fresh)
	if err != nil {
		return err
	}
	if !decision.Kind.NeedsGrant() {
		return fmt.Errorf("%w: feature #%d now needs %s: %s", ErrFeatureRequestChanged, grant.Feature, decision.Kind, decision.Reason)
	}
	return nil
}

func (a *FeatureArchiveAuthority) RecordIntent(grant FeatureArchiveGrant, head string) (FeatureArchiveRecord, error) {
	if a.records == nil {
		return FeatureArchiveRecord{}, errNoFeatureArchiveRecords
	}
	record := FeatureArchiveRecord{
		Version:      featureArchiveRecordVersion,
		Repository:   grant.Repository,
		Feature:      grant.Feature,
		Fingerprint:  grant.Fingerprint,
		Branch:       grant.Branch,
		ExpectedHead: strings.ToLower(strings.TrimSpace(head)),
		SourceCommit: grant.SourceCommit,
		Changes:      sortedCopy(grant.Changes),
	}
	if err := a.records.Save(record); err != nil {
		return FeatureArchiveRecord{}, err
	}
	return record, nil
}

func (a *FeatureArchiveAuthority) RecordPublished(record FeatureArchiveRecord, pr github.FeatureArchivePR) (FeatureArchiveRecord, error) {
	if a.records == nil {
		return FeatureArchiveRecord{}, errNoFeatureArchiveRecords
	}
	if pr.State != github.PRStateOpen || pr.Branch != record.Branch || pr.HeadSHA != record.ExpectedHead || pr.Number <= 0 || pr.URL == "" {
		return FeatureArchiveRecord{}, fmt.Errorf("%w: PR #%d does not match the recorded branch and head", ErrFeatureArchiveRecord, pr.Number)
	}
	record.PRURL, record.PRNumber = pr.URL, pr.Number
	if err := a.records.Save(record); err != nil {
		return FeatureArchiveRecord{}, err
	}
	return record, nil
}

func (a *FeatureArchiveAuthority) verifyAccess(ctx context.Context) (github.FeatureArchiveAccess, error) {
	access, err := a.ops.access(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return github.FeatureArchiveAccess{}, ctxErr
		}
		if errors.Is(err, github.ErrFeatureArchiveAuthority) {
			return github.FeatureArchiveAccess{}, err
		}
		return github.FeatureArchiveAccess{}, fmt.Errorf("%w: %w", github.ErrFeatureArchiveAuthority, err)
	}
	return access, nil
}

func (a *FeatureArchiveAuthority) decide(ctx context.Context, request FeatureArchiveRequest) (FeatureArchiveDecision, error) {
	if a.records == nil {
		return FeatureArchiveDecision{}, errNoFeatureArchiveRecords
	}
	number := request.Feature.Number
	record, err := a.records.Load(number)
	if err != nil {
		return FeatureArchiveDecision{}, err
	}
	prs, err := a.ops.pullRequests(ctx, number)
	if err != nil {
		return FeatureArchiveDecision{}, evidenceError(ctx, "list feature archive PRs", err)
	}
	head, err := a.ops.branchHead(ctx, github.FeatureArchiveBranchName(number))
	if err != nil {
		return FeatureArchiveDecision{}, evidenceError(ctx, "read feature archive branch", err)
	}
	return DecideFeatureArchive(FeatureArchiveEvidence{Request: request, Record: record, PullRequests: prs, BranchHead: head}), nil
}
