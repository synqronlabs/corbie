package cli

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
