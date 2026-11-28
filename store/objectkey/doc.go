// Package objectkey owns the path-safety rules for archive object keys: a
// key is bucket-relative, uses / separators, has no empty, ., or .. segment,
// contains no control characters, ends in .eml, and is at most MaxBytes. Both
// the routing-script validator (mx.archive:s3) and the s3-egress worker apply
// the same rules, so a key accepted at routing time is a key the worker
// writes.
package objectkey
