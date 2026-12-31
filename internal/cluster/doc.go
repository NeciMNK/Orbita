// Package cluster decides which master leads (spec/features/home-networks-and-ha.md).
//
// Data flow: masters are added with Register and report in with Heartbeat. Evaluate,
// called periodically by Run, elects a leader from their priorities and the age of their
// heartbeats. internal/api shows the result and passes on manual transfers. Changes are
// announced through ports.Notifier.
//
// Boundaries: Coordinator is a deterministic state machine in the memory of one process.
// It does not transport heartbeats between masters and is no consensus protocol: two
// masters that cannot see each other would both elect themselves. Patroni with an etcd
// quorum decides who may write to the database (deploy/ha).
package cluster
