package subserver

import (
	"slices"
	"strings"
	"unicode"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// clientRule assigns a format to the clients whose User-Agent contains a word
// that starts with prefix, or equals it if exact is set.
type clientRule struct {
	prefix string
	exact  bool
	format protocol.SubFormat
}

// clientRules are tried in order. Specific names come first because clients imitate
// each other: Hiddify, for example, also mentions ClashMeta and v2ray in its
// User-Agent. Short names need an exact match, or "happ" would match "happy".
var clientRules = []clientRule{
	{"hiddify", false, protocol.SubFormatSingBox},
	{"shadowrocket", false, protocol.SubFormatURI},
	{"streisand", false, protocol.SubFormatURI},
	{"happ", true, protocol.SubFormatXray},
	{"incy", true, protocol.SubFormatXray},
	{"v2raytun", false, protocol.SubFormatXray},
	{"v2rayn", false, protocol.SubFormatXray}, // also v2rayNG
	{"sfa", true, protocol.SubFormatSingBox},
	{"sfi", true, protocol.SubFormatSingBox},
	{"sfm", true, protocol.SubFormatSingBox},
	{"flclash", false, protocol.SubFormatClash},
	{"clash", false, protocol.SubFormatClash},
	{"mihomo", false, protocol.SubFormatClash},
	{"sing-box", false, protocol.SubFormatSingBox},
}

// parseFormat returns the format named by a ?format= value.
func parseFormat(name string) (protocol.SubFormat, bool) {
	format := protocol.SubFormat(strings.ToLower(name))
	switch format {
	case protocol.SubFormatXray, protocol.SubFormatSingBox, protocol.SubFormatClash, protocol.SubFormatURI:
		return format, true
	}
	return "", false
}

// matchClient returns the format for a known client application.
func matchClient(userAgent string) (protocol.SubFormat, bool) {
	words := strings.FieldsFunc(strings.ToLower(userAgent), func(r rune) bool {
		return r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, rule := range clientRules {
		if slices.ContainsFunc(words, func(word string) bool {
			return word == rule.prefix || !rule.exact && strings.HasPrefix(word, rule.prefix)
		}) {
			return rule.format, true
		}
	}
	return "", false
}

// DetectFormat selects the subscription format. A valid formatOverride (the
// ?format= parameter) wins over the User-Agent. Unknown clients get the URI list,
// which practically every client can import.
func DetectFormat(userAgent, formatOverride string) protocol.SubFormat {
	if format, ok := parseFormat(formatOverride); ok {
		return format
	}
	if format, ok := matchClient(userAgent); ok {
		return format
	}
	return protocol.SubFormatURI
}
