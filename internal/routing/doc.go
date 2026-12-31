// Package routing decides where user traffic leaves the cluster
// (spec/features/routing-and-shaping.md): cascades, fixed exits, the exit for AI
// domains, the sticky country balancer and WARP.
//
// Data flow: internal/api validates and stores the resources of this package and
// collects them in a State. Compile turns the State into the part of the Xray config
// that one node needs, which nodecontrol.Hub merges into the desired config of that
// node. AIFailover chooses the AI exit from the node health before each compilation.
//
// Boundaries: the package knows neither HTTP, storage nor the node protocol, and it
// never talks to Xray. Compile is a pure function; only AIFailover and StickyBalancer
// have state, and both are safe for concurrent use. Client-side routing is the job of
// internal/routingpreset.
package routing
