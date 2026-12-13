// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"context"

	"golang.org/x/sync/errgroup"
)

// MaxConcurrentPublishes bounds how many publishes of one SMTP transaction
// wait on JetStream acknowledgements at once.
const MaxConcurrentPublishes = 16

// PublishConcurrently runs publish for every index in [0, n) with at most
// MaxConcurrentPublishes in flight, so a transaction waits roughly one
// acknowledgement round trip instead of n. It returns the first error; after
// one, the context passed to publishes that have not finished is cancelled.
// Publishes carry deterministic message IDs, so retrying the whole set after
// a partial failure cannot duplicate work.
func PublishConcurrently(ctx context.Context, n int, publish func(ctx context.Context, index int) error) error {
	if n == 1 {
		return publish(ctx, 0)
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(MaxConcurrentPublishes)
	for index := range n {
		group.Go(func() error { return publish(groupCtx, index) })
	}
	return group.Wait()
}
