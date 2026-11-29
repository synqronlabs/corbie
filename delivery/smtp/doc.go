// Package smtp is the delivery core shared by the services that send a task to a remote SMTP
// server: edge, from a bound IP straight to the recipient's MX, and relay, through a smarthost.
// It validates a task and its deadline, maps it to a raven envelope, sends it over pooled
// connections within per-destination throttles, and classifies the result into a status and a
// DeliveryReason. Choosing which IP sends, warmup, and what happens after a result belong to the
// service that calls it.
package smtp
