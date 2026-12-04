package main

import (
	"strings"
	"unicode"
)

// safeTerminalText replaces control and format characters in text that a
// receiver advertised over mDNS or /info. Any device on the network can choose
// its name, and terminal escape sequences or bidirectional overrides in it
// would otherwise reach the user's terminal unfiltered. (Port of upstream
// ef16f58.)
func safeTerminalText(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, value)
}
