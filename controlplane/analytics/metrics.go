// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

// Metrics is the fixed aggregate metric catalog the overview reports. Every field is a count or a
// byte total over the analytics interval; UsageUnits sums the usage units on egress-task-created
// ledger facts. Acceptance scan units are accounted for separately and are not part of this total.
type Metrics struct {
	AcceptedSubmission  int64
	AcceptedMTA         int64
	EgressTasks         int64
	DataBytes           int64
	UsageUnits          int64
	Succeeded           int64
	Failed              int64
	Expired             int64
	Suppressed          int64
	SMTPSuccessful      int64
	SMTPTemporary       int64
	SMTPPermanent       int64
	FeedbackDSN         int64
	FeedbackARF         int64
	FeedbackUnsubscribe int64
	FeedbackTraining    int64
	SuppressionsApplied int64
}

// rawMetrics is the scanner target for one metric row. ClickHouse counts are unsigned.
type rawMetrics struct {
	acceptedSubmission  uint64
	acceptedMTA         uint64
	egressTasks         uint64
	dataBytes           uint64
	usageUnits          uint64
	succeeded           uint64
	failed              uint64
	expired             uint64
	suppressed          uint64
	smtpSuccessful      uint64
	smtpTemporary       uint64
	smtpPermanent       uint64
	feedbackDSN         uint64
	feedbackARF         uint64
	feedbackUnsubscribe uint64
	feedbackTraining    uint64
	suppressionsApplied uint64
}

// targets returns the row's scan destinations in SELECT order.
func (m *rawMetrics) targets() []any {
	return []any{
		&m.acceptedSubmission, &m.acceptedMTA,
		&m.egressTasks, &m.dataBytes, &m.usageUnits,
		&m.succeeded, &m.failed, &m.expired, &m.suppressed,
		&m.smtpSuccessful, &m.smtpTemporary, &m.smtpPermanent,
		&m.feedbackDSN, &m.feedbackARF, &m.feedbackUnsubscribe, &m.feedbackTraining,
		&m.suppressionsApplied,
	}
}

// metrics converts the row into the API's signed counts.
func (m *rawMetrics) metrics() (Metrics, error) {
	values := []struct {
		name  string
		value uint64
	}{
		{"accepted submission message count", m.acceptedSubmission}, {"accepted MTA message count", m.acceptedMTA},
		{"egress task count", m.egressTasks}, {"data bytes", m.dataBytes}, {"usage units", m.usageUnits},
		{"succeeded task count", m.succeeded}, {"failed task count", m.failed},
		{"expired task count", m.expired}, {"suppressed task count", m.suppressed},
		{"successful SMTP response count", m.smtpSuccessful}, {"temporary SMTP response count", m.smtpTemporary},
		{"permanent SMTP response count", m.smtpPermanent}, {"DSN feedback count", m.feedbackDSN},
		{"ARF feedback count", m.feedbackARF}, {"unsubscribe feedback count", m.feedbackUnsubscribe},
		{"training feedback count", m.feedbackTraining}, {"suppression-applied count", m.suppressionsApplied},
	}
	converted := make([]int64, len(values))
	for i, value := range values {
		count, err := int64Count(value.name, value.value)
		if err != nil {
			return Metrics{}, err
		}
		converted[i] = count
	}
	return Metrics{
		AcceptedSubmission: converted[0], AcceptedMTA: converted[1], EgressTasks: converted[2],
		DataBytes: converted[3], UsageUnits: converted[4], Succeeded: converted[5], Failed: converted[6],
		Expired: converted[7], Suppressed: converted[8], SMTPSuccessful: converted[9],
		SMTPTemporary: converted[10], SMTPPermanent: converted[11], FeedbackDSN: converted[12],
		FeedbackARF: converted[13], FeedbackUnsubscribe: converted[14], FeedbackTraining: converted[15],
		SuppressionsApplied: converted[16],
	}, nil
}
