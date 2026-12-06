package main

import "strings"

// appendServiceReport renders only the lines returned by the helper.
func appendServiceReport(b *strings.Builder, lines []string) {
	b.WriteString("\n======== служба ========\n")
	if len(lines) == 0 {
		b.WriteString("(лог службы недоступен или пуст)\n")
	}
	for _, line := range lines {
		b.WriteString(line + "\n")
	}
}
