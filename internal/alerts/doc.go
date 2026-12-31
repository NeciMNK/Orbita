// Package alerts turns measurements of the nodes into alerts and delivers them
// (spec/features/advanced-parity-features.md, section 3).
//
// Data flow: the caller feeds Engine with the load, the reachability and the speed tests of
// all nodes. The engine applies thresholds and hold times and hands each resulting Alert to a
// Router, which sends it to the admins and, according to the configured routes, to client
// groups and single users.
//
// Every rule here exists to avoid false alarms: a load must last for the hold time, and a slow
// speed test is repeated before anybody is told.
//
// Boundaries: the package does no polling and knows neither the node protocol, users nor
// Telegram. It reaches them through the small interfaces in router.go. The configuration is
// stored by internal/api; the progress of hold times is kept in memory, and after a restart
// a lasting problem is reported once more.
package alerts
