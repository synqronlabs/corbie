package cli

import "time"

// serviceOTLPEndpoint receives a service command's telemetry when neither OTEL_EXPORTER_OTLP_ENDPOINT
// nor a signal-specific endpoint is set: the address mxRaven's cmd/* exported to.
const serviceOTLPEndpoint = "localhost:4317"

// serviceShutdownTimeout bounds what a service command waits for after its context ends: flushing
// telemetry and stopping a probe server.
const serviceShutdownTimeout = 5 * time.Second

// Core returns the subcommands of the core binary. Each service task adds its command here as it
// lands (core/ARCHITECTURE.md, "Services"); the cloud binary includes all of them.
func Core() []Command {
	return []Command{
		feedbackCommand(),
		ledgerWriterCommand(),
		migrateCommand(),
		natscalloutCommand(),
		versionCommand(),
	}
}
