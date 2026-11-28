// Package bus wraps NATS JetStream with Protobuf encoding/decoding
// helpers and a lean publisher/subscriber abstraction used by all services.
package bus

import (
	"time"
)

// DefaultDuplicateWindow is the JetStream de-duplication horizon used for
// hot-path SMTP work. It matches the maximum SMTP egress task lifetime, so an
// ambiguous ingress publish can be retried without producing duplicate work
// while the original task may still be deliverable.
const DefaultDuplicateWindow = 24 * time.Hour
