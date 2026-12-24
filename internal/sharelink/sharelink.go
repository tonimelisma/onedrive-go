// Package sharelink keeps OneDrive sharing links out of the logs.
package sharelink

import "regexp"

var (
	// linkPattern is a URL that says more than its host. One slash after the
	// scheme is enough: that is what is left of a link cleaned as a path.
	linkPattern = regexp.MustCompile(`(?i)\b(https?|wss?):/{1,2}(?:[^\s"'<>/?#@]*@)?([^\s"'<>/?#@]+)[/?#][^\s"'<>]+`)
	// schemelessLinkPattern is a sharing link pasted without its scheme.
	schemelessLinkPattern = regexp.MustCompile(
		`(?i)(^|[\s"'])((?:[a-z0-9-]+\.)*(?:1drv\.ms|sharepoint\.com|onedrive\.live\.com))[/?][^\s"'<>]+`)
)

// Redact returns text with every link cut down to its scheme and host. A
// sharing link opens its item for whoever holds it, so an input or an error
// that may quote one passes through here before it is logged.
func Redact(text string) string {
	text = linkPattern.ReplaceAllString(text, "${1}://${2}/[REDACTED]")

	return schemelessLinkPattern.ReplaceAllString(text, "${1}${2}/[REDACTED]")
}
