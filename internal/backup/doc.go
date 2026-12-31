// Package backup keeps verified snapshots of the panel state and describes how to rebuild a
// lost node.
//
// Data flow: Manager asks its Source for the current state document, writes it together with
// a SHA-256 checksum file into the backup directory, verifies what is on disk, removes the
// oldest snapshots and hands the new one to an optional OffsiteUploader. Run does this once
// per interval, the REST API on request. BuildNodeBundle combines the description of a node
// with a fresh join token.
//
// Boundaries: the package does not restore a snapshot. A snapshot is a complete state.json,
// so the operator stops the panel and copies it into place. It contains credentials of users
// and hosts, but neither the key of the cluster CA nor those of TLS certificates, which are
// separate files. The checksum detects damage, not a forger who can write to the directory.
// See spec/features/persistence-proxy-and-backups.md and advanced-parity-features.md.
package backup
