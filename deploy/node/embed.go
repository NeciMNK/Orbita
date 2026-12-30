// Package node embeds the node installer, so that the panel can serve the script
// that matches its own version. It contains no logic.
package node

import _ "embed"

// InstallScript is install-node.sh. It contains no secrets and is served without
// authentication, because a new server has no session.
//
//go:embed install-node.sh
var InstallScript []byte
