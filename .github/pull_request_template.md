<!-- The title is a conventional commit: type(scope): summary, imperative, 72 characters or fewer. -->

## What and why

<!-- What this changes and why. Link the issue it was agreed in: "Closes #123". -->

## Checks

- [ ] Tests state the new behavior, or a bug fix starts with a test that failed without it.
- [ ] Documentation changed in the same pull request, if behavior did.
- [ ] `make check` passes. Also ran: <!-- make test-integration, make check-deploy, … -->
- [ ] No secrets, tokens, or message content in code, tests, or logs.
- [ ] If this adds a migration: it is safe for existing rows and a rolling deployment, and says
      here if it removes or rewrites data.
