#!/usr/bin/env bash
# Follows the services that carry a message through the local stack.
set -euo pipefail
exec kubectl -n corbie logs -f \
  deployment/controlplane deployment/mta deployment/submission deployment/edge \
  deployment/outcomes deployment/archive deployment/ledgerwriter deployment/feedback
