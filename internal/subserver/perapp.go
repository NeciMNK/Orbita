package subserver

// This file sends the per-app split tunneling of Android clients. The list travels in a
// response header, and reverse proxies refuse responses whose headers exceed their buffer.
// An oversized list must therefore never cost the user the whole subscription.

import (
	"net/http"
	"strings"
)

// PerAppMode tells which apps use the tunnel.
type PerAppMode string

// Per-app modes. The empty value equals PerAppOff.
const (
	PerAppOff     PerAppMode = "off"
	PerAppExclude PerAppMode = "exclude" // listed apps bypass the tunnel
	PerAppInclude PerAppMode = "include" // only listed apps use the tunnel
)

const (
	// headerBudget bounds all headers of a response together. nginx, for example, buffers
	// them in a single memory page of 4 KiB by default and answers 502 if they do not fit.
	headerBudget = 3584

	headerPerAppEnable = "Per-App-Proxy-Enable"
	headerPerAppMode   = "Per-App-Proxy-Mode"
	headerPerAppList   = "Per-App-Proxy-List"
	// headerPerAppStatus tells an admin who inspects the response that the list was cut.
	headerPerAppStatus = "X-Orbita-Per-App"
)

// headerSize returns the size of the headers on the wire.
func headerSize(header http.Header) int {
	size := 0
	for name, values := range header {
		for _, v := range values {
			size += len(name) + len(v) + 4 // ": " and the line break
		}
	}
	return size
}

// setPerAppHeaders adds the list as far as it fits. It must be called after all other
// headers are set.
//
// The two modes fail in opposite directions. An app missing from an exclude list uses the
// tunnel, which is harmless, so the list is cut after the last app that fits. An app missing
// from an include list would leave the tunnel without the user noticing, so such a list is
// sent completely or not at all.
func setPerAppHeaders(header http.Header, settings Settings, userAgent string) {
	if len(settings.PerAppPackages) == 0 {
		return // without a list the choice of the user in the app stays untouched
	}
	mode := ""
	switch settings.PerAppMode {
	case PerAppExclude:
		mode = "bypass"
	case PerAppInclude:
		mode = "on"
		if strings.HasPrefix(strings.ToLower(userAgent), "incy/") {
			mode = "proxy" // the only value on which the apps disagree
		}
	default:
		return
	}
	// Reserve room for the fixed lines, the status and what net/http adds, such as Date.
	const reserved = 256
	room := headerBudget - headerSize(header) - reserved
	list := strings.Join(settings.PerAppPackages, ",")
	if len(list) > room {
		cut := -1
		if room > 0 && settings.PerAppMode == PerAppExclude {
			cut = strings.LastIndexByte(list[:room+1], ',') // list is longer, so this is in range
		}
		if cut <= 0 {
			header.Set(headerPerAppStatus, "omitted")
			return
		}
		list = list[:cut]
		header.Set(headerPerAppStatus, "truncated")
	}
	header.Set(headerPerAppEnable, "1")
	header.Set(headerPerAppMode, mode)
	header.Set(headerPerAppList, list)
}
