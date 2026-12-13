# Security policy

## Reporting a vulnerability

Report vulnerabilities through GitHub's private vulnerability reporting: open this repository's
**Security** tab and choose **Report a vulnerability**. The report and the discussion that follows
stay private between you and the maintainers until an advisory is published.

Do not report a vulnerability in a public issue, pull request, or discussion.

A useful report says:

- what is affected: the component, the version or commit, and the configuration if it matters;
- how to reproduce it, as a minimal sequence of steps or requests;
- what an attacker gains, for example reading another workspace's data, sending as a domain they
  do not own, or running code outside the routing-script sandbox.

## What to expect

The maintainers acknowledge the report in the advisory, confirm whether it is a vulnerability, and
keep you informed while a fix is prepared. When the fix is released, the advisory is published with
credit to you unless you ask to stay anonymous. Please keep the details private until then.

## Supported versions

Corbie is pre-release. Security fixes go into the latest release only.

## Scope

This policy covers the code in this repository. Workspace isolation is a security boundary: any way
for one workspace to read, change, or act on another workspace's resources is in scope, as are
escapes from the routing-script sandbox, authentication or token flaws, and ways to send mail as a
domain without verifying it.

Reports that need an attacker who already controls the operator's infrastructure (the database,
OpenBao, the NATS servers, or the cluster) are usually out of scope, unless Corbie makes that
control easier to gain.
