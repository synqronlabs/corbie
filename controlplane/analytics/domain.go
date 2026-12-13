// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"errors"
	"fmt"
	"time"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/dnsname"
)

// DomainInput is the domain-lifecycle operation's request.
type DomainInput struct {
	Start           time.Time
	End             time.Time
	ObservationEnd  time.Time
	RecipientDomain string
	// HasRecipientDomain reports whether the caller set the optional filter, even to an empty
	// value, which is invalid rather than absent.
	HasRecipientDomain bool
	Limit              int
}

// DomainLifecycle is bounded recipient-domain lifecycle analytics over a task-origin cohort.
type DomainLifecycle struct {
	Start             time.Time
	End               time.Time
	ObservationEnd    time.Time
	QueriedAt         time.Time
	Limit             int32
	TotalCreatedTasks int64
	OtherCreatedTasks int64
	Items             []DomainLifecycleItem
	FailureStatuses   []DomainFailureStatus
}

// DomainLifecycle returns lifecycle rates and successful-delivery latency for a task-origin cohort,
// grouped by the first envelope recipient domain recorded on task-created facts. Suppressed tasks
// are excluded from delivery-success denominators and included in terminal-observation coverage.
func (s *Service) DomainLifecycle(ctx context.Context, t tenant.Tenant, in DomainInput) (DomainLifecycle, error) {
	interval, err := validateInterval(in.Start, in.End)
	if err != nil {
		return DomainLifecycle{}, err
	}
	observationEnd, err := validateObservationEnd(in.ObservationEnd, interval)
	if err != nil {
		return DomainLifecycle{}, err
	}
	if in.Limit < 1 || in.Limit > 20 {
		return DomainLifecycle{}, errInvalidLimit
	}
	recipientDomain := ""
	if in.HasRecipientDomain {
		recipientDomain, err = normalizeRecipientDomain(in.RecipientDomain)
		if err != nil {
			return DomainLifecycle{}, err
		}
	}
	release, err := s.acquire()
	if err != nil {
		return DomainLifecycle{}, err
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, s.lifecycleTimeout)
	defer cancel()

	result, err := s.analytics.DomainLifecycle(queryCtx, t.ID, DomainQuery{
		Window: interval.Window, ObservationEnd: observationEnd,
		RecipientDomain: recipientDomain, Limit: in.Limit,
	})
	if err != nil {
		return DomainLifecycle{}, s.queryFailed(ctx, "query mail analytics domain lifecycle", t.ID, err)
	}
	return domainLifecycleResult(interval, observationEnd, in.Limit, s.now().UTC(), result)
}

// domainLifecycleResult validates the query's counts and derives the omitted created total.
func domainLifecycleResult(interval Interval, observationEnd time.Time, limit int, queriedAt time.Time, result DomainLifecycleResult) (DomainLifecycle, error) {
	items, representedCreated, err := domainItems(result, limit)
	if err != nil {
		return DomainLifecycle{}, err
	}
	if err := validateDomainStatuses(result.FailureStatuses); err != nil {
		return DomainLifecycle{}, err
	}
	return DomainLifecycle{
		Start: interval.Start, End: interval.End, ObservationEnd: observationEnd, QueriedAt: queriedAt,
		Limit:             int32(limit), // #nosec G115 -- the limit is validated between 1 and 20.
		TotalCreatedTasks: result.TotalCreated,
		OtherCreatedTasks: result.TotalCreated - representedCreated,
		Items:             items, FailureStatuses: result.FailureStatuses,
	}, nil
}

// domainItems checks the ranked items and returns them with the created tasks they represent.
func domainItems(result DomainLifecycleResult, limit int) ([]DomainLifecycleItem, int64, error) {
	items := make([]DomainLifecycleItem, 0, len(result.Items))
	var representedCreated int64
	for _, item := range result.Items {
		if item.Created < 0 || item.Succeeded < 0 || item.Failed < 0 || item.Expired < 0 ||
			item.Suppressed < 0 || item.Retried < 0 || item.Terminal < 0 {
			return nil, 0, fmt.Errorf("%w: the domain lifecycle returned a negative task count", ErrRepresentation)
		}
		created, err := addCounts(representedCreated, item.Created)
		if err != nil {
			return nil, 0, err
		}
		representedCreated = created
		items = append(items, item)
	}
	if len(items) > limit || representedCreated > result.TotalCreated {
		return nil, 0, fmt.Errorf("%w: the domain lifecycle exceeds the requested limit or total", ErrRepresentation)
	}
	return items, representedCreated, nil
}

// validateDomainStatuses checks the bounded terminal failure statuses.
func validateDomainStatuses(statuses []DomainFailureStatus) error {
	if len(statuses) > 20 {
		return fmt.Errorf("%w: the domain lifecycle failure statuses exceed their limit", ErrRepresentation)
	}
	for _, status := range statuses {
		if status.Count < 0 || status.SMTPStatusCode > 599 {
			return fmt.Errorf("%w: the domain lifecycle returned an invalid failure status", ErrRepresentation)
		}
	}
	return nil
}

// normalizeRecipientDomain lowercases a recipient domain filter and drops its trailing dot.
func normalizeRecipientDomain(value string) (string, error) {
	name, err := dnsname.Normalize("recipient_domain", value)
	if err != nil {
		var invalid *dnsname.Error
		if errors.As(err, &invalid) {
			return "", fmt.Errorf("%w: %s", ErrInvalidRecipientDomain, invalid.Detail)
		}
		return "", err
	}
	return name, nil
}
