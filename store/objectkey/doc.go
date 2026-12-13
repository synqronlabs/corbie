// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package objectkey owns the path-safety rules for archive object keys: a
// key is bucket-relative, uses / separators, has no empty, ., or .. segment,
// contains no control characters, ends in .eml, and is at most MaxBytes. Both
// the routing-script validator (corbie.archive:s3) and the s3-egress worker apply
// the same rules, so a key accepted at routing time is a key the worker
// writes.
//
// It also owns spool keys, which name accepted messages in the spool:
// SpoolKey builds one from IDs Corbie generates, and ValidateSpoolKey accepts
// only what SpoolKey returns.
package objectkey
