package testutil

import (
	"regexp"
	"slices"
	"strings"
)

// maskedIdentifier is the one word an identifier no role names becomes.
const maskedIdentifier = "masked"

// graphShareTokenPrefix starts the token Graph's /shares route takes for a
// sharing link (internal/graph's encodeSharingURL).
const graphShareTokenPrefix = "u!"

// An identifier is masked in two ways. By its position, wherever the
// product's output puts one, whatever its shape: a shared item's ID
// (internal/driveid) in text and with its colons as underscores in a state
// database's file name (internal/config), the path segments of a Graph URL
// and of a route printed without a scheme, as a request's debug record and a
// transport error name one (internal/graph's routes), a JSON field and a log
// attribute whose key names an identifier, the drive of a throttle scope key
// (internal/sync's throttle:target:drive:<id>, and drive:<id> alone as a
// throttle target), stat's "ID:" line, drive list's "shared by" label, the
// ID column of recycle-bin list's table and the argument of recycle-bin
// restore in a command line (internal/cli). And by its shape, wherever it
// stands in free text, an error's included (maskIdentifierShapes): a
// Personal item ID, a Business item ID, a Business drive ID, which also
// masks a child mount ID through its item ID, and an address. A bare Personal drive ID
// outside those positions is left alone: its shape, 16 hex digits, is that of
// any hex or decimal word of that length, such as a file name a test makes.
// So is, outside them, a Personal item ID whose drive part has lost more than
// four leading zeros, which leaves it shorter than the shape's 12 hex digits.
// Each reads one line, or one line of a text printed quoted, whose quotes a
// JSON document or a failed assertion escapes with backslashes. The patterns
// run only on text that holds their marker, and URLs, routes, log attributes
// and shapes, which a --debug log is full of, are found by scans linear in the
// length of the text.
var (
	selectorPattern         = regexp.MustCompile(`shared:([^:\s"'=,;()\[\]{}<>]+):([A-Za-z0-9!%_~+-]+):([A-Za-z0-9!%_~+-]+)`)
	fileNameSelectorPattern = regexp.MustCompile(
		`state_shared_([A-Za-z0-9]+(?:-[A-Za-z0-9]+)*-account|[a-z0-9]{12})_([A-Za-z0-9!%~+_-]+)`)
	statIDLinePattern    = regexp.MustCompile(`^[ \t]*ID:[ \t]+([^\s"\\]+)`)
	sharedByPattern      = regexp.MustCompile(`shared by ([^()"\\]*[^()"\\ ])`)
	throttleDrivePattern = regexp.MustCompile(`(?:^|[\s="':])drive:([A-Za-z0-9!%_~+-]+)`)
	restoreArgPattern    = regexp.MustCompile(`recycle-bin restore ([^\s\]"'\\]+)`)
	// recycleBinHeaderPattern is the header of recycle-bin list's table,
	// whose last column is the item ID (internal/cli's printRecycleBinTable).
	recycleBinHeaderPattern = regexp.MustCompile(`\bNAME +SIZE +TYPE +MODIFIED +ID\b`)
	// jsonFieldPattern finds a JSON field with a string value: its key and the
	// quote that opens the value, with the backslashes that escape it.
	jsonFieldPattern = regexp.MustCompile(`"([^"\\]+)\\*" *: *(\\*")`)
)

// recycleBinRowFields is the fewest words a row of recycle-bin list's table
// has.
const recycleBinRowFields = 5

// The shapes Graph gives the identifiers of both account kinds.
const (
	// businessDriveIDPrefix starts a Business drive ID, before its base64url
	// part; a route spells it encodedBusinessDriveIDPrefix (url.PathEscape).
	businessDriveIDPrefix        = "b!"
	encodedBusinessDriveIDPrefix = "b" + percentEncodedBang
	// personalItemIDSeparator joins a Personal item ID's drive part, the
	// drive ID in hex, to its item part; a route spells it percentEncodedBang.
	personalItemIDSeparator = "!"
	// percentEscapeLength is the length of a percent-encoded byte, %2F.
	percentEscapeLength = len("%00")
	// businessItemIDPrefix starts a Business item ID, before its
	// businessItemIDTailLength base32 characters.
	businessItemIDPrefix     = "01"
	businessItemIDTailLength = 32
	// addressSeparator joins an address's local part to its domain; a URL
	// spells it percentEncodedAt. minAddressTopLevelLength is the fewest
	// letters an address's last domain label has.
	addressSeparator         = "@"
	minAddressTopLevelLength = 2
)

// graphIdentifierSegments are the Graph routes whose next path segment is
// an identifier: a drive, an item, a share token, a site or a user.
func graphIdentifierSegments() []string {
	return []string{"drives", "items", "shares", "sites", "users"}
}

// maskSegment masks every identifier at those positions to
// maskedIdentifier unless it is already a role. Names and paths are not at
// them: a JSON "name", "path" or "display_name" is left as it is (a test's
// shared root is named by its own folder) unless it starts as one of the
// routes of graphIdentifierSegments does, and so is the path part of a
// path-addressed Graph URL.
func (l *LineRedactor) maskSegment(text string) string {
	mask := func(value string) string {
		if value == "" || l.Roles.isRoleValue(value) {
			return value
		}
		return maskedIdentifier
	}

	if strings.Contains(text, "shared:") {
		text = selectorPattern.ReplaceAllStringFunc(text, func(match string) string {
			parts := selectorPattern.FindStringSubmatch(match)
			return "shared:" + mask(parts[1]) + ":" + mask(parts[2]) + ":" + mask(parts[3])
		})
	}
	if strings.Contains(text, "state_shared_") {
		text = fileNameSelectorPattern.ReplaceAllStringFunc(text, func(match string) string {
			parts := fileNameSelectorPattern.FindStringSubmatch(match)
			return "state_shared_" + mask(parts[1]) + "_" + maskedIdentifier
		})
	}
	text = maskURLs(text, mask)
	text = maskJSONFields(text, mask)
	text = maskLogAttributes(text, mask)
	for _, position := range []struct {
		marker  string
		pattern *regexp.Regexp
	}{
		{marker: "ID:", pattern: statIDLinePattern},
		{marker: "shared by ", pattern: sharedByPattern},
		{marker: "drive:", pattern: throttleDrivePattern},
		{marker: "recycle-bin restore ", pattern: restoreArgPattern},
	} {
		if strings.Contains(text, position.marker) {
			text = maskGroups(text, position.pattern, mask)
		}
	}
	text = l.maskRecycleBinRow(text, mask)

	return maskIdentifierShapes(text, mask, l.Roles.longestRole)
}

// maskIdentifierShapes masks every word of an ID's shape wherever it stands.
// A word neither starts nor ends next to another letter or digit
// (isASCIIAlnum), and a percent-encoded byte before it ends the word before
// it (startsWord), so a shape inside a longer word is left alone. Each ! may
// be percent-encoded, as a route spells it.
//
//   - A Business drive ID: b! and its base64url part.
//   - A Personal item ID: its drive part, 12 to 16 hex digits (Graph drops a
//     drive ID's leading zeros at times), or a role Redact wrote for a
//     known drive there; then !; then its item part, which may hold a role
//     Redact wrote inside it.
//   - A Business item ID: 01 and 32 letters or digits (base32 as Graph sends
//     it).
//   - An address: a local part, @ (or its percent-encoded spelling), and a
//     domain of dot-joined labels whose last is letters alone, two or more:
//     a sharer outside the configured accounts, whose address shared
//     discovery prints in a folder's display name (internal/cli's
//     deriveSharedDisplayName), and any other. A configured account's
//     address is a role by now, so no role is of this shape.
//
// A child mount ID, <parent>|binding:<item ID>, is masked through its item
// ID. A word of such a shape that is no identifier is masked too, which
// costs a failure message nothing it needs.
func maskIdentifierShapes(text string, mask func(string) string, longestRole int) string {
	for _, separator := range []string{addressSeparator, percentEncodedAt} {
		if strings.Contains(text, separator) {
			text = maskAddresses(text, separator, mask)
		}
	}
	for _, prefix := range []string{businessDriveIDPrefix, encodedBusinessDriveIDPrefix} {
		if strings.Contains(text, prefix) {
			text = maskBusinessDriveIDs(text, prefix, mask)
		}
	}
	for _, separator := range []string{personalItemIDSeparator, percentEncodedBang} {
		if strings.Contains(text, separator) {
			text = maskPersonalItemIDs(text, separator, mask, longestRole)
		}
	}
	if strings.Contains(text, businessItemIDPrefix) {
		text = maskBusinessItemIDs(text, mask)
	}

	return text
}

// maskAddresses masks every address whose @, or its percent-encoded
// spelling separator, joins a local part before it to a domain after it
// (addressDomainEnd).
func maskAddresses(text, separator string, mask func(string) string) string {
	var edits []spanEdit
	editedTo := 0
	for searchFrom := 0; ; {
		found := strings.Index(text[searchFrom:], separator)
		if found < 0 {
			break
		}
		separatorAt := searchFrom + found
		searchFrom = separatorAt + len(separator)
		start := separatorAt
		for start > editedTo && isAddressLocalByte(text[start-1]) {
			start--
		}
		end, isAddress := addressDomainEnd(text, separatorAt+len(separator))
		if start == separatorAt || !isAddress {
			continue
		}
		searchFrom = end
		if value := text[start:end]; mask(value) != value {
			edits = append(edits, spanEdit{start: start, end: end, text: maskedIdentifier})
			editedTo = end
		}
	}

	return applySpanEdits(text, edits)
}

// addressDomainEnd is where the domain starting at start ends, and whether
// it is one: dot-joined labels of letters, digits and hyphens, a trailing
// dot or hyphen left out (the end of a sentence), whose last label is at
// least minAddressTopLevelLength letters, so a module version such as
// tool@v1.2.3 is no address.
func addressDomainEnd(text string, start int) (int, bool) {
	end := start
	for end < len(text) && (isASCIIAlnum(text[end]) || text[end] == '.' || text[end] == '-') {
		end++
	}
	for end > start && (text[end-1] == '.' || text[end-1] == '-') {
		end--
	}
	lastDot := strings.LastIndexByte(text[start:end], '.')
	if lastDot <= 0 {
		return end, false
	}
	topLevel := text[start+lastDot+1 : end]
	if len(topLevel) < minAddressTopLevelLength {
		return end, false
	}
	for i := range len(topLevel) {
		if !isASCIILetter(topLevel[i]) {
			return end, false
		}
	}

	return end, true
}

// isAddressLocalByte reports a byte of an address's local part as the
// product prints one: letters, digits, dot, underscore, plus and hyphen.
func isAddressLocalByte(b byte) bool {
	return isASCIIAlnum(b) || b == '.' || b == '_' || b == '+' || b == '-'
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// startsWord reports whether a word starts at start: at the start of text,
// after a byte that is no letter or digit, or right after a percent-encoded
// byte (%2F, %3A), which ends the word before it.
func startsWord(text string, start int) bool {
	return start == 0 || !isASCIIAlnum(text[start-1]) || followsPercentEscape(text, start)
}

func followsPercentEscape(text string, start int) bool {
	return start >= percentEscapeLength && text[start-percentEscapeLength] == '%' && isHex(text[start-2:start])
}

// maskBusinessDriveIDs masks every prefix, b! or its encoded spelling, that
// starts a word, with the base64url run after it.
func maskBusinessDriveIDs(text, prefix string, mask func(string) string) string {
	var edits []spanEdit
	for searchFrom := 0; ; {
		found := strings.Index(text[searchFrom:], prefix)
		if found < 0 {
			break
		}
		start := searchFrom + found
		end := start + len(prefix)
		for end < len(text) && isBase64URLByte(text[end]) {
			end++
		}
		if end == start+len(prefix) || !startsWord(text, start) {
			// The run may end in the b of the next prefix.
			searchFrom = start + len(prefix)
			continue
		}
		searchFrom = end
		if value := text[start:end]; mask(value) != value {
			edits = append(edits, spanEdit{start: start, end: end, text: maskedIdentifier})
		}
	}

	return applySpanEdits(text, edits)
}

// maskPersonalItemIDs masks every Personal item ID whose parts separator, !
// or its encoded spelling, joins: an item part after it and a drive part
// before it (personalDrivePartStart).
func maskPersonalItemIDs(text, separator string, mask func(string) string, longestRole int) string {
	var edits []spanEdit
	editedTo := 0
	for searchFrom := 0; ; {
		found := strings.Index(text[searchFrom:], separator)
		if found < 0 {
			break
		}
		separatorAt := searchFrom + found
		itemStart := separatorAt + len(separator)
		end := itemStart
		for end < len(text) && (isASCIIAlnum(text[end]) || text[end] == '-') {
			end++
		}
		searchFrom = end
		if end == itemStart {
			continue
		}
		start, isItemID := personalDrivePartStart(text, editedTo, separatorAt, longestRole, mask)
		if !isItemID {
			continue
		}
		if value := text[start:end]; mask(value) != value {
			edits = append(edits, spanEdit{start: start, end: end, text: maskedIdentifier})
			editedTo = end
		}
	}

	return applySpanEdits(text, edits)
}

// personalDrivePartStart is where the drive part of a Personal item ID whose
// separator is at separator starts, looking no further back than floor: the
// word before the separator (startsWord) when it is 12 to 16 hex digits,
// else the longest hyphen-joined tail of the run before it that is a role (a
// value mask keeps), which is no longer than longestRole. It reports false
// when there is neither.
func personalDrivePartStart(text string, floor, separator, longestRole int, mask func(string) string) (int, bool) {
	runStart := separator
	for runStart > floor && !startsWord(text, runStart) {
		runStart--
	}
	hexLength := separator - runStart
	if hexLength >= minUnpaddedDriveIDLength && hexLength <= graphDriveIDLength && isHex(text[runStart:separator]) {
		return runStart, true
	}

	for runStart > floor && (text[runStart-1] == '-' || !startsWord(text, runStart)) {
		runStart--
	}
	for start := max(runStart, separator-longestRole); start < separator; start++ {
		if start > runStart && text[start-1] != '-' {
			continue
		}
		if part := text[start:separator]; mask(part) == part {
			return start, true
		}
	}

	return 0, false
}

// maskBusinessItemIDs masks every word that is 01 and
// businessItemIDTailLength letters or digits.
func maskBusinessItemIDs(text string, mask func(string) string) string {
	var edits []spanEdit
	idLength := len(businessItemIDPrefix) + businessItemIDTailLength
	for searchFrom := 0; ; {
		found := strings.Index(text[searchFrom:], businessItemIDPrefix)
		if found < 0 {
			break
		}
		start := searchFrom + found
		end := start
		for end < len(text) && isASCIIAlnum(text[end]) {
			end++
		}
		searchFrom = end
		if end-start != idLength || !startsWord(text, start) {
			continue
		}
		if value := text[start:end]; mask(value) != value {
			edits = append(edits, spanEdit{start: start, end: end, text: maskedIdentifier})
		}
	}

	return applySpanEdits(text, edits)
}

func isASCIIAlnum(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isBase64URLByte(b byte) bool {
	return isASCIIAlnum(b) || b == '-' || b == '_'
}

// maskGroups masks, in each match of pattern in text, the first of its
// groups that matched.
func maskGroups(text string, pattern *regexp.Regexp, mask func(string) string) string {
	var edits []spanEdit
	for _, match := range pattern.FindAllStringSubmatchIndex(text, -1) {
		for group := 2; group+1 < len(match); group += 2 {
			start, end := match[group], match[group+1]
			if start < 0 {
				continue
			}
			if value := text[start:end]; mask(value) != value {
				edits = append(edits, spanEdit{start: start, end: end, text: maskedIdentifier})
			}
			break
		}
	}

	return applySpanEdits(text, edits)
}

// maskRecycleBinRow masks the last word of a row of recycle-bin list's table:
// the item ID. The rows run from the header to the first line with fewer
// words than a row.
func (l *LineRedactor) maskRecycleBinRow(text string, mask func(string) string) string {
	if strings.Contains(text, "MODIFIED") && recycleBinHeaderPattern.MatchString(text) {
		l.inRecycleBinTable = true
		return text
	}
	l.inRecycleBinTable = l.inRecycleBinTable && len(strings.Fields(text)) >= recycleBinRowFields
	if !l.inRecycleBinTable {
		return text
	}
	row := strings.TrimRight(text, " \t\r\"\\")
	start := strings.LastIndexAny(row, " \t") + 1

	return row[:start] + mask(row[start:]) + text[len(row):]
}

// spanEdit is a span of text a scan replaces.
type spanEdit struct {
	start, end int
	text       string
}

// applySpanEdits replaces each span of edits, in order and not overlapping.
func applySpanEdits(text string, edits []spanEdit) string {
	if len(edits) == 0 {
		return text
	}

	var edited strings.Builder
	last := 0
	for _, edit := range edits {
		edited.WriteString(text[last:edit.start])
		edited.WriteString(edit.text)
		last = edit.end
	}
	edited.WriteString(text[last:])

	return edited.String()
}

// maskURLs masks the identifier segments of every http or https URL in text,
// and of every Graph route printed without a scheme: a / that opens a word
// (at the start of the text, or after a space, =, : or a quote) followed by
// one of graphIdentifierSegments.
func maskURLs(text string, mask func(string) string) string {
	var edits []spanEdit
	for searchFrom := 0; ; {
		found := strings.IndexByte(text[searchFrom:], '/')
		if found < 0 {
			break
		}
		slash := searchFrom + found
		start, pathStart, isURL := urlAt(text, slash)
		if !isURL {
			searchFrom = slash + 1
			continue
		}
		end := pathStart
		for end < len(text) && !strings.ContainsRune(" \t\r\n\"'<>\\", rune(text[end])) {
			end++
		}
		searchFrom = end
		if masked := maskURL(text[start:end], pathStart-start, mask); masked != text[start:end] {
			edits = append(edits, spanEdit{start: start, end: end, text: masked})
		}
	}

	return applySpanEdits(text, edits)
}

// urlAt is where the URL or route whose first / is at slash starts, and where
// its path, which maskURL reads, starts: an http or https URL at its scheme,
// its path after ://, and a route at the /. It reports false for any other /.
func urlAt(text string, slash int) (start, pathStart int, isURL bool) {
	if strings.HasPrefix(text[slash:], "//") && strings.HasSuffix(text[:slash], ":") {
		for _, scheme := range []string{"https:", "http:"} {
			if strings.HasSuffix(text[:slash], scheme) {
				return slash - len(scheme), slash + len("//"), true
			}
		}

		return 0, 0, false
	}

	if slash > 0 && strings.IndexByte(" \t\r\n=:\"'", text[slash-1]) < 0 {
		return 0, 0, false
	}
	isRoute := slices.ContainsFunc(graphIdentifierSegments(), func(segment string) bool {
		return strings.HasPrefix(text[slash+1:], segment+"/")
	})

	return slash, slash, isRoute
}

// maskURL masks the segment after each Graph identifier route of a URL whose
// path starts at pathStart, and leaves the path a path-addressed URL names
// (/root:/folder/file: or /items/<id>:/name:) as it is.
func maskURL(rawURL string, pathStart int, mask func(string) string) string {
	var edits []spanEdit
	for i := pathStart; i < len(rawURL); i++ {
		switch {
		case rawURL[i] == ':' && i+1 < len(rawURL) && rawURL[i+1] == '/':
			// A path address runs to its closing colon.
			if closing := strings.IndexByte(rawURL[i+1:], ':'); closing >= 0 {
				i += closing + 1
			} else {
				i = len(rawURL)
			}
		case rawURL[i] == '/':
			routeEnd := strings.IndexByte(rawURL[i+1:], '/')
			if routeEnd < 0 || !slices.Contains(graphIdentifierSegments(), rawURL[i+1:i+1+routeEnd]) {
				continue
			}
			segmentStart := i + 1 + routeEnd + 1
			segmentEnd := segmentStart
			for segmentEnd < len(rawURL) && !strings.ContainsRune("/?#:", rune(rawURL[segmentEnd])) {
				segmentEnd++
			}
			if segment := rawURL[segmentStart:segmentEnd]; segment != "root" && mask(segment) != segment {
				edits = append(edits, spanEdit{start: segmentStart, end: segmentEnd, text: maskedIdentifier})
			}
			i = segmentEnd - 1
		}
	}

	return applySpanEdits(rawURL, edits)
}

// maskJSONFields masks the string value of every JSON field whose key names
// an identifier (isIdentifierKey).
func maskJSONFields(text string, mask func(string) string) string {
	if !strings.Contains(text, `":`) && !strings.Contains(text, `" :`) {
		return text
	}
	var edits []spanEdit
	editedTo := 0
	for _, field := range jsonFieldPattern.FindAllStringSubmatchIndex(text, -1) {
		if field[0] < editedTo || !isIdentifierKey(text[field[2]:field[3]]) {
			continue
		}
		start, end := field[5], quotedEnd(text, field[5], field[5]-field[4]-1)
		if value := text[start:end]; mask(value) != value {
			edits = append(edits, spanEdit{start: start, end: end, text: maskedIdentifier})
			editedTo = end
		}
	}

	return applySpanEdits(text, edits)
}

// quotedEnd is where the string whose first byte is at start ends: at the
// quote that as many backslashes escape as the one that opened it, those
// backslashes left out, for a quote inside the string has more, or at the end
// of the text for a string cut off before it.
func quotedEnd(text string, start, backslashes int) int {
	for i := start; i < len(text); i++ {
		if text[i] != '"' {
			continue
		}
		before := i
		for before > start && text[before-1] == '\\' {
			before--
		}
		if i-before == backslashes {
			return before
		}
	}

	return len(text)
}

// maskLogAttributes masks the value of every key=value attribute of a log
// line, at the start of the text or after a space, a quote or a bracket,
// whose key names an identifier (isIdentifierKey).
func maskLogAttributes(text string, mask func(string) string) string {
	var edits []spanEdit
	for searchFrom := 0; ; {
		found := strings.IndexByte(text[searchFrom:], '=')
		if found < 0 {
			break
		}
		equals := searchFrom + found
		searchFrom = equals + 1
		keyStart := equals
		for keyStart > 0 && isLogKeyByte(text[keyStart-1]) {
			keyStart--
		}
		atAttribute := keyStart == 0 || strings.IndexByte(" \t\r\"'([{", text[keyStart-1]) >= 0
		if keyStart == equals || !atAttribute || !isIdentifierKey(text[keyStart:equals]) {
			continue
		}

		start, end := logValueSpan(text, equals+1)
		if value := text[start:end]; mask(value) != value {
			edits = append(edits, spanEdit{start: start, end: end, text: maskedIdentifier})
		}
		searchFrom = max(end, searchFrom)
	}

	return applySpanEdits(text, edits)
}

// logValueSpan is where the value of the attribute whose "=" ends before from
// starts and ends: a quoted one, quotes left out, at its closing quote, any
// other at the next space or quote.
func logValueSpan(text string, from int) (start, end int) {
	start = from
	for start < len(text) && text[start] == '\\' {
		start++
	}
	if start < len(text) && text[start] == '"' {
		return start + 1, quotedEnd(text, start+1, start-from)
	}
	end = start
	for end < len(text) && strings.IndexByte(" \t\r\"\\", text[end]) < 0 {
		end++
	}

	return start, end
}

func isLogKeyByte(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

// identifierKeys are the JSON and log keys, besides those of a telling
// suffix, whose value names a drive, an item, an account or its owner: the
// ones the CLI's --json output and the --debug log use for them.
func identifierKeys() []string {
	return append([]string{"id", "email", "etag", "remote_drive"}, ownerNameKeys()...)
}

// ownerNameKeys are the keys whose value is the name of whom an item, a drive
// or a site belongs to.
func ownerNameKeys() []string {
	return []string{"owner_name", "shared_by_name", "org_name", "site_name", "library_name"}
}

// isIdentifierKey reports one of identifierKeys and any other key that ends as
// an identifier's does. A Graph request ID names no drive, item or account,
// and a run ID is the suite's own, so both stay readable.
func isIdentifierKey(key string) bool {
	if key == "run_id" || strings.HasSuffix(key, "request_id") {
		return false
	}

	return strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "_email") || strings.HasSuffix(key, "_etag") ||
		slices.Contains(identifierKeys(), key)
}
