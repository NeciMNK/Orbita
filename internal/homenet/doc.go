// Package homenet gives selected users access to private networks behind a cluster node
// (spec/features/home-networks-and-ha.md).
//
// Data flow: internal/api validates and stores HomeNetwork and AccessRule resources with
// the Normalize methods of this package. CompileAccessRules turns them into Xray
// outbounds and routing rules for one gateway node, which nodecontrol.Hub merges into the
// desired config of that node. RenderFiles returns the configuration of tunnels that run
// outside of Xray.
//
// Boundaries: the package knows neither HTTP, storage nor the node protocol, has no
// state and starts no tunnels. Access is denied unless a rule allows it: every function
// here fails closed.
package homenet
