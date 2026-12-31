// Package webhooks delivers signed events to HTTP endpoints of external systems, such as
// a CRM or a billing service.
//
// Data flow: the store calls Dispatcher.Publish when something happens. Publish puts the
// event into the queue of every endpoint that subscribed to it and returns at once. One
// goroutine per endpoint signs, sends and retries, so events keep their order and a dead
// endpoint does not delay the others.
//
// Boundaries: queues are in memory and lost on restart; internal/api stores the endpoints
// through Export and Restore. Admins choose the URLs, so the package must not let them reach the internal network of the panel (SSRF):
// addresses are checked when an endpoint is added and again for every connection. See
// spec/features/billing-and-integrations.md.
package webhooks
