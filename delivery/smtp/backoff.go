package smtp

import (
	"strings"
	"time"

	"corbie.sh/delivery"
)

// FailureBackoff returns the least delay before retrying a deferred result: its own retry hint,
// raised for replies that signal a busy or policy-limiting server.
func FailureBackoff(result DeliveryResult) time.Duration {
	backoff := result.RetryAfter
	if result.SMTPCode == 421 {
		backoff = delivery.MaxDuration(backoff, 15*time.Minute)
	}
	if strings.HasPrefix(result.EnhancedCode, "4.7.") {
		backoff = delivery.MaxDuration(backoff, 30*time.Minute)
	}
	if result.SMTPCode >= 450 && result.SMTPCode <= 452 {
		backoff = delivery.MaxDuration(backoff, 5*time.Minute)
	}
	return backoff
}
