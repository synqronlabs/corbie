// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"fmt"
	"time"

	"uuid"

	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// DomainLifecycleItem contains the lifecycle facts for one recipient domain.
type DomainLifecycleItem struct {
	RecipientDomain   string
	Created           int64
	Succeeded         int64
	Failed            int64
	Expired           int64
	Suppressed        int64
	Retried           int64
	Terminal          int64
	SuccessfulLatency LatencyStatistic
}

// DomainFailureStatus is one bounded terminal failure status count.
type DomainFailureStatus struct {
	Channel               string
	EnhancedStatusCode    string
	SMTPStatusCode        uint16
	ApplicationStatusCode uint32
	Count                 int64
}

// DomainLifecycleResult contains the bounded recipient-domain lifecycle facts and the cohort's
// complete created total.
type DomainLifecycleResult struct {
	TotalCreated    int64
	Items           []DomainLifecycleItem
	FailureStatuses []DomainFailureStatus
}

// DomainQuery is one tenant-scoped domain-lifecycle query.
type DomainQuery struct {
	Window          Window
	ObservationEnd  time.Time
	RecipientDomain string
	Limit           int
}

// DomainLifecycle reports per-recipient-domain delivery outcomes over a lifecycle window. A
// selected recipient domain also returns its terminal failure statuses.
func (s *Store) DomainLifecycle(ctx context.Context, tenantID uuid.UUID, q DomainQuery) (DomainLifecycleResult, error) {
	if err := s.validateQuery(tenantID, q.Window.Start, q.Window.End); err != nil {
		return DomainLifecycleResult{}, err
	}
	if err := validateLifecycleRange(q.Window.Start, q.Window.End, q.ObservationEnd); err != nil {
		return DomainLifecycleResult{}, err
	}
	if q.Limit < 1 || q.Limit > 20 {
		return DomainLifecycleResult{}, fmt.Errorf("domain lifecycle limit must be between 1 and 20")
	}
	result, err := s.domainLifecycleItems(ctx, tenantID, q)
	if err != nil {
		return DomainLifecycleResult{}, err
	}
	if q.RecipientDomain == "" {
		return result, nil
	}
	result.FailureStatuses, err = s.domainFailureStatuses(ctx, tenantID, q)
	return result, err
}

func (s *Store) domainLifecycleItems(ctx context.Context, tenantID uuid.UUID, q DomainQuery) (DomainLifecycleResult, error) {
	var result DomainLifecycleResult
	args := []any{tenantID, q.Window.Start.UTC(), q.Window.End.UTC(), q.Window.Start.UTC(), q.ObservationEnd.UTC()}
	if q.RecipientDomain != "" {
		args = append(args, q.RecipientDomain)
	}
	args = append(args, q.Limit)
	err := s.queryRows(ctx, "tenant mail analytics domain lifecycle", domainLifecycleSQL(s.database, q.RecipientDomain != ""), args,
		func(rows chdriver.Rows) error {
			for rows.Next() {
				item, total, err := scanDomainLifecycle(rows)
				if err != nil {
					return err
				}
				result.Items = append(result.Items, item)
				result.TotalCreated = total
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics domain lifecycle: %w", err)
			}
			return nil
		})
	if err != nil {
		return DomainLifecycleResult{}, err
	}
	return result, nil
}

// scanDomainLifecycle scans one domain row and converts its unsigned counts.
func scanDomainLifecycle(rows chdriver.Rows) (DomainLifecycleItem, int64, error) {
	var item DomainLifecycleItem
	var created, succeeded, failed, expired, suppressed, retried, terminal, sampleCount, total uint64
	var quantiles []float64
	if err := rows.Scan(&item.RecipientDomain, &created, &succeeded, &failed, &expired, &suppressed, &retried, &terminal, &sampleCount, &quantiles, &total); err != nil {
		return DomainLifecycleItem{}, 0, fmt.Errorf("scan tenant mail analytics domain lifecycle row: %w", err)
	}
	counts := []struct {
		name  string
		value uint64
	}{
		{"created", created}, {"succeeded", succeeded}, {"failed", failed}, {"expired", expired},
		{"suppressed", suppressed}, {"retried", retried}, {"terminal", terminal},
		{"samples", sampleCount}, {"total", total},
	}
	converted := make([]int64, len(counts))
	for i, count := range counts {
		value, err := int64Count("domain lifecycle "+count.name, count.value)
		if err != nil {
			return DomainLifecycleItem{}, 0, err
		}
		converted[i] = value
	}
	latency, err := latencyStatistic(converted[7], quantiles)
	if err != nil {
		return DomainLifecycleItem{}, 0, fmt.Errorf("convert domain %q successful latency: %w", item.RecipientDomain, err)
	}
	item.Created, item.Succeeded, item.Failed, item.Expired = converted[0], converted[1], converted[2], converted[3]
	item.Suppressed, item.Retried, item.Terminal, item.SuccessfulLatency = converted[4], converted[5], converted[6], latency
	return item, converted[8], nil
}

func (s *Store) domainFailureStatuses(ctx context.Context, tenantID uuid.UUID, q DomainQuery) ([]DomainFailureStatus, error) {
	var values []DomainFailureStatus
	err := s.queryRows(ctx, "tenant mail analytics domain failure statuses", domainFailureStatusesSQL(s.database),
		[]any{tenantID, q.Window.Start.UTC(), q.Window.End.UTC(), q.Window.Start.UTC(), q.ObservationEnd.UTC(), q.RecipientDomain, 20},
		func(rows chdriver.Rows) error {
			for rows.Next() {
				var value DomainFailureStatus
				var count uint64
				if err := rows.Scan(&value.Channel, &value.SMTPStatusCode, &value.EnhancedStatusCode, &value.ApplicationStatusCode, &count); err != nil {
					return fmt.Errorf("scan tenant mail analytics domain failure status row: %w", err)
				}
				converted, err := int64Count("domain failure status count", count)
				if err != nil {
					return err
				}
				value.Count = converted
				values = append(values, value)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate tenant mail analytics domain failure statuses: %w", err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return values, nil
}
