# DKIM key rotation

Decided with the operator on 2026-12-12 (#80): rotation is scheduled, and a workspace can also start
one at once through the API.

Every sending domain has two DKIM selectors, `s1` and `s2`. The workspace's DNS delegates both, with
CNAMEs to the platform zone, where Corbie publishes each selector's public key as a TXT record.
`domains.dkim_active_selector` names the selector that signs; the other is the standby. Because the
workspace's records are delegations, a rotation never asks the workspace to change its DNS.

## The sequence

1. **Request.** The scheduler's `dkim-rotation` scan requests a rotation for every verified sending
   domain whose active key is older than `scheduler.dkim_rotation.interval_days` (default 180). A
   workspace can request one with `POST /v1/tenants/{slug}/domains/{domain_id}/dkim-rotation`. The
   API refuses with `409 dkim_rotation_not_allowed` unless the domain is verified, has no rotation in
   progress, and last rotated at least 7 days ago. Either way, `dkim_rotation_requested_at` is set.
2. **New standby key.** The same scan queues a `domain_dkim_rotate` job per requested domain. The
   job is leased and deduplicated, so two scheduler replicas never write a domain's keys at once.
   It generates an RSA-2048 key for the standby selector, stores both selectors' keys in OpenBao (the
   active key unchanged), publishes both TXT records, and sets `dkim_rotation_published_at`. A
   failure before that point repeats in the next job; the standby key signs nothing, so replacing it
   again is harmless. A provisioning job that read the keys before the write may publish the old
   standby record after it; the provisioning scan republishes from the stored keys every 5 minutes,
   well inside the 48 hours below.
3. **Verify.** DNS verification checks both selectors against the stored keys. Until the new standby
   key verifies, the domain stays verified on its active key alone, for at most 48 hours: a standby
   that still fails after that is a broken record, and suspends the domain as it would without a
   rotation.
4. **Switch.** Once the standby verifies, verification makes it the active selector, sets
   `dkim_rotated_at`, and clears the rotation. The old key stays published as the new standby, so
   mail already signed with it still verifies. Signers pick up the new selector when their cached
   domain row expires.

## Why 7 days between rotations

Mail is signed at acceptance and delivered for up to 24 hours. The next rotation replaces the
standby key, which is the key the previous rotation retired, so rotations are at least
`MinDKIMRotationIntervalDays` (7) apart. That outlasts every task signed with the old key and every
signer's cached selector. The scheduled interval is never set below it.
