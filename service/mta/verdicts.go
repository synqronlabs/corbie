// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"fmt"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/rspamd"
)

type verdictScanner interface {
	Scan(ctx context.Context, rawMIME rawMessageSource, req rspamd.ScanRequest) (mailfacts.Verdicts, error)
}

type rspamdVerdictScanner struct {
	client *rspamd.Client
}

func newVerdictScanner(client *rspamd.Client) verdictScanner {
	if client == nil {
		return nil
	}
	return rspamdVerdictScanner{client: client}
}

// Scan implements the Scan control-plane operation for the calling tenant.
func (s rspamdVerdictScanner) Scan(ctx context.Context, rawMIME rawMessageSource, req rspamd.ScanRequest) (mailfacts.Verdicts, error) {
	messageReader, err := rawMIME.Open()
	if err != nil {
		wrappedErr := fmt.Errorf("open message source: %w", err)
		return mailfacts.Verdicts{Error: wrappedErr.Error()}, wrappedErr
	}
	verdict, err := s.client.ScanReader(ctx, messageReader, req)
	if closeErr := messageReader.Close(); closeErr != nil && err == nil {
		err = fmt.Errorf("close message source: %w", closeErr)
	}
	if err != nil {
		return mailfacts.Verdicts{Error: err.Error()}, err
	}

	env := mailfacts.Verdicts{
		Action:        verdict.Action,
		Score:         verdict.Score,
		RequiredScore: verdict.RequiredScore,
		IsSpam:        verdict.IsSpam(),
		HasMalware:    verdict.HasMalware(),
		MalwareNames:  append([]string(nil), verdict.MalwareNames()...),
		IsSkipped:     verdict.IsSkipped,
	}
	return env, nil
}
