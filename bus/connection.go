package bus

import (
	"time"
)

// ConnectionConfig contains all supported NATS connection settings.
type ConnectionConfig struct {
	URL           string
	Environment   string
	Timeout       time.Duration
	CredsFile     string
	InboxPrefix   string
	TLSCAFile     string
	TLSServerName string
	Username      string
	Password      string
}
