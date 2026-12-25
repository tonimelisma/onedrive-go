package testutil

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// DriveRoles names the live test accounts and fixtures by role: drive-1 for
// the primary drive, drive-2 for the secondary one, drive-1-account for its
// account ID, and the role each IdentityRole gives a value known about an
// account or a fixture. CI's logs and artifacts are public, so everything a
// live job prints or uploads goes through Redact (testutil/redact), which
// writes the role in the value's place.
type DriveRoles struct {
	// values are the spellings Redact replaces, longest first, and
	// valuesByStart the same ones by their first minLearnedLength bytes: a run
	// can record thousands of names, and a debug log has as many lines.
	values        []learnedValue
	valuesByStart map[string][]learnedValue
	// roleWords are every role Redact writes, which the identifier mask
	// leaves in place, and longestRole the length of the longest of them and
	// of maskedIdentifier.
	roleWords   map[string]bool
	longestRole int
	// unlearnedRoles are the roles of the values too short to learn.
	unlearnedRoles []string
}

// learnedValue is one spelling of a known value, its ASCII letters in lower
// case, with the role written in its place. A name counts only as a whole
// word.
type learnedValue struct {
	spelling string
	role     string
	isName   bool
}

// IdentityRole is a value the suite holds about a test account or a live
// fixture, with the role Redact writes in its place. A name (a display name,
// a fixture's folder name) is replaced only as a whole word, so a short name
// cannot cut into a test's own names; any other value wherever it stands.
// Upper and lower case are the same.
type IdentityRole struct {
	Value  string
	Role   string
	IsName bool
}

const (
	driveRolePrefix    = "drive-"
	driveAccountSuffix = "-account"
	percentEncodedAt   = "%40"
	percentEncodedBang = "%21"

	// graphDriveIDLength is the length driveid.New pads a Personal drive ID
	// to; Graph sends some without their leading zeros.
	graphDriveIDLength = 16
	// minUnpaddedDriveIDLength keeps an unpadded spelling long enough that it
	// cannot match unrelated text.
	minUnpaddedDriveIDLength = 12
	// minLearnedLength is the fewest characters a value must have to be
	// learned, and a cut value's rest to be replaced: a shorter one would
	// replace ordinary words of the tests' own output.
	minLearnedLength = 4
)

// NewSuiteRoles names driveIDs, in order, drive-1, drive-2 and so on, each
// one's account ID by that role followed by -account, and every value of
// identities by its role. A value keeps the first role it is given, so a
// fixture's value that is a configured drive or its account keeps the drive's
// role. A value shorter than minLearnedLength characters is not learned;
// UnlearnedRoles lists its role.
func NewSuiteRoles(driveIDs []string, identities []IdentityRole) DriveRoles {
	roles := DriveRoles{roleWords: map[string]bool{}, longestRole: len(maskedIdentifier)}
	taken := map[string]bool{}
	for i, driveID := range driveIDs {
		role := driveRolePrefix + strconv.Itoa(i+1)
		roles.learn(IdentityRole{Value: driveID, Role: role}, taken)
		roles.learn(IdentityRole{Value: accountIDOfDrive(driveID), Role: role + driveAccountSuffix}, taken)
	}
	for _, identity := range identities {
		roles.learn(identity, taken)
	}
	slices.SortStableFunc(roles.values, func(a, b learnedValue) int {
		return cmp.Compare(len(b.spelling), len(a.spelling))
	})
	roles.valuesByStart = map[string][]learnedValue{}
	for _, value := range roles.values {
		start := value.spelling[:minLearnedLength]
		roles.valuesByStart[start] = append(roles.valuesByStart[start], value)
	}

	return roles
}

// learn adds the spellings of identity's value that taken does not hold yet.
func (r *DriveRoles) learn(identity IdentityRole, taken map[string]bool) {
	if identity.Value == "" || identity.Role == "" {
		return
	}
	if utf8.RuneCountInString(identity.Value) < minLearnedLength {
		r.unlearnedRoles = append(r.unlearnedRoles, identity.Role)
		return
	}
	r.roleWords[identity.Role] = true
	r.longestRole = max(r.longestRole, len(identity.Role))
	for _, spelling := range spellingsOf(identity.Value) {
		if !taken[spelling] {
			taken[spelling] = true
			r.values = append(r.values, learnedValue{spelling: spelling, role: identity.Role, isName: identity.IsName})
		}
	}
}

// UnlearnedRoles lists, in the order given, the roles of the values
// NewSuiteRoles did not learn because they are too short; Redact leaves such
// a value as it is.
func (r DriveRoles) UnlearnedRoles() []string {
	return r.unlearnedRoles
}

// spellingsOf lists the ways a live job can spell value, ASCII letters in
// lower case, which is how Redact compares: as it is, with the characters a
// token file's or a test's name and a Key Vault secret's name replace, and a
// padded Personal drive ID without the leading zeros Graph sometimes drops;
// each of them also percent-encoded, as a URL's path and query spell it, and
// as a string of a JSON document, or of one quoted once or twice more,
// spells it.
func spellingsOf(value string) []string {
	forms := []string{
		value,
		strings.NewReplacer(":", "_", " ", "_", "/", "_").Replace(value),
		strings.NewReplacer(":", "-", "@", "-", ".", "-", "_", "-").Replace(value),
	}
	if len(value) == graphDriveIDLength && isHex(value) {
		unpadded := strings.TrimLeft(value, "0")
		for length := len(value) - 1; length >= max(len(unpadded), minUnpaddedDriveIDLength); length-- {
			forms = append(forms, value[len(value)-length:])
		}
	}

	var spellings []string
	for _, form := range forms {
		for _, cased := range []string{form, strings.ToLower(form), strings.ToUpper(form)} {
			query := url.QueryEscape(cased)
			inJSON := jsonSpelling(cased)
			inQuotedJSON := jsonSpelling(inJSON)
			for _, spelling := range []string{
				cased, strings.ReplaceAll(cased, personalItemIDSeparator, percentEncodedBang),
				url.PathEscape(cased), query, strings.ReplaceAll(query, "+", "%20"),
				inJSON, inQuotedJSON, jsonSpelling(inQuotedJSON), asciiSpelling(cased),
			} {
				spellings = append(spellings, lowerASCII(spelling))
			}
		}
	}
	slices.Sort(spellings)

	return slices.Compact(spellings)
}

// jsonSpelling is text as a JSON string holds it.
func jsonSpelling(text string) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		return text
	}

	return string(encoded[1 : len(encoded)-1])
}

// asciiSpelling is text as a JSON string that escapes every other character
// than ASCII holds it.
func asciiSpelling(text string) string {
	quoted := strconv.QuoteToASCII(text)

	return quoted[1 : len(quoted)-1]
}

// lowerASCII is text with its ASCII letters in lower case and every byte in
// its place.
func lowerASCII(text string) string {
	lowered := []byte(text)
	for i, b := range lowered {
		if b >= 'A' && b <= 'Z' {
			lowered[i] = b + ('a' - 'A')
		}
	}

	return string(lowered)
}

// replaceValues writes a known value's role in the place of each of its
// spellings in line, the longest first, and in the place of what a cut left
// of one (cutValueEdits).
func (r DriveRoles) replaceValues(line string) string {
	lowered := lowerASCII(line)
	var found []spanEdit
	for start := 0; start+minLearnedLength <= len(lowered); start++ {
		for _, value := range r.valuesByStart[lowered[start:start+minLearnedLength]] {
			end := start + len(value.spelling)
			if strings.HasPrefix(lowered[start:], value.spelling) &&
				(!value.isName || startsName(lowered, start) && endsName(lowered, end)) {
				found = append(found, spanEdit{start: start, end: end, text: value.role})
				break
			}
		}
	}
	slices.SortStableFunc(found, func(a, b spanEdit) int { return cmp.Compare(b.end-b.start, a.end-a.start) })

	var edits []spanEdit
	for _, edit := range slices.Concat(found, r.cutValueEdits(lowered)) {
		if !slices.ContainsFunc(edits, func(e spanEdit) bool { return edit.start < e.end && e.start < edit.end }) {
			edits = append(edits, edit)
		}
	}
	slices.SortFunc(edits, func(a, b spanEdit) int { return cmp.Compare(a.start, b.start) })

	return applySpanEdits(line, edits)
}

// cutMarks are what a printer writes where it cut a text: testify in a long
// value, devtool's benchmark in an excerpt.
func cutMarks() []string {
	return []string{"<... truncated>", "..."}
}

// cutValueEdits finds, right before and right after each cut mark, the
// longest start and the longest end of a known value.
func (r DriveRoles) cutValueEdits(lowered string) []spanEdit {
	var edits []spanEdit
	for _, mark := range cutMarks() {
		for from := 0; ; {
			found := strings.Index(lowered[from:], mark)
			if found < 0 {
				break
			}
			start := from + found
			from = start + len(mark)
			edits = append(edits, r.cutStart(lowered, start), r.cutEnd(lowered, from))
		}
	}

	return slices.DeleteFunc(edits, func(edit spanEdit) bool { return edit.start == edit.end })
}

// cutStart is the longest start of a known value that ends at end, or an
// empty span.
func (r DriveRoles) cutStart(lowered string, end int) spanEdit {
	longest := spanEdit{start: end, end: end}
	for _, value := range r.values {
		for length := min(end, len(value.spelling)-1); length >= minLearnedLength && length > end-longest.start; length-- {
			start := end - length
			if lowered[start:end] == value.spelling[:length] && (!value.isName || startsName(lowered, start)) {
				longest = spanEdit{start: start, end: end, text: value.role}
			}
		}
	}

	return longest
}

// cutEnd is the longest end of a known value that starts at start, or an
// empty span.
func (r DriveRoles) cutEnd(lowered string, start int) spanEdit {
	longest := spanEdit{start: start, end: start}
	for _, value := range r.values {
		for length := min(len(lowered)-start, len(value.spelling)-1); length >= minLearnedLength && length > longest.end-start; length-- {
			end := start + length
			if lowered[start:end] == value.spelling[len(value.spelling)-length:] && (!value.isName || endsName(lowered, end)) {
				longest = spanEdit{start: start, end: end, text: value.role}
			}
		}
	}

	return longest
}

// startsName and endsName report that a name standing there is not part of a
// longer word: an ASCII word character at its edge meets no other one. A
// percent-encoded byte or a quoted text's line break before it ends the word
// before it.
func startsName(text string, start int) bool {
	return start == 0 || !isASCIIWordByte(text[start]) || !isASCIIWordByte(text[start-1]) ||
		followsPercentEscape(text, start) || followsEscapedLineBreak(text, start)
}

func followsEscapedLineBreak(text string, start int) bool {
	return start > 1 && text[start-2] == '\\' && strings.IndexByte("nrt", text[start-1]) >= 0
}

func endsName(text string, end int) bool {
	return end >= len(text) || !isASCIIWordByte(text[end-1]) || !isASCIIWordByte(text[end])
}

func isASCIIWordByte(b byte) bool {
	return b == '_' || isASCIIAlnum(b)
}

func isHex(value string) bool {
	return strings.Trim(value, "0123456789abcdefABCDEF") == ""
}

// Redact replaces every spelling of a configured drive in text with its role,
// every spelling of its account ID with the role followed by -account,
// and every value of an IdentityRole with its role. Then it masks, to the
// word "masked", every identifier left where the product's output puts one
// and every one of an item or Business drive ID's shape or an address's
// wherever it stands (maskSegment): the IDs of items and drives no fixture
// holds, and the sharers no configured drive is.
func (r DriveRoles) Redact(text string) string {
	redactor := LineRedactor{Roles: r}
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = redactor.Redact(lines[i])
	}

	return strings.Join(lines, "\n")
}

// LineRedactor redacts a text one line after another, as Redact does the
// whole of it. Roles may be replaced between two lines.
type LineRedactor struct {
	Roles DriveRoles
	// inRecycleBinTable says that the lines are rows of recycle-bin list's
	// table.
	inRecycleBinTable bool
}

// escapedLineBreakPattern finds the escapes that part the lines and columns
// of a text printed quoted, in a JSON document or a failed assertion, however
// often it was quoted.
var escapedLineBreakPattern = regexp.MustCompile(`\\+[nrt]`)

// Redact redacts one line, given without its newline. A quoted text's lines
// are masked one by one as well.
func (l *LineRedactor) Redact(line string) string {
	line = l.Roles.replaceValues(line)

	var redacted strings.Builder
	last := 0
	for _, lineBreak := range escapedLineBreakPattern.FindAllStringIndex(line, -1) {
		redacted.WriteString(l.maskSegment(line[last:lineBreak[0]]))
		redacted.WriteString(line[lineBreak[0]:lineBreak[1]])
		last = lineBreak[1]
	}
	redacted.WriteString(l.maskSegment(line[last:]))

	return redacted.String()
}

// isRoleValue reports a value that names nothing but roles: a role, the mask
// word, or a canonical drive ID built of them ("shared:drive-1-account:masked:masked").
func (r DriveRoles) isRoleValue(value string) bool {
	if r.roleWords[value] || value == maskedIdentifier {
		return true
	}
	if !strings.Contains(value, ":") {
		return false
	}

	for _, part := range strings.Split(value, ":") {
		switch {
		case part == maskedIdentifier, r.roleWords[part]:
		case part == "personal", part == "business", part == "sharepoint", part == "shared":
		default:
			return false
		}
	}

	return true
}

// accountFirstNameSuffix ends the role of an account's first name, after
// the account's role (drive-1-account-first-name).
const accountFirstNameSuffix = "-first-name"

// AccountNameIdentities names an account's display name by accountRole
// followed by -name, and the first name shared discovery labels a folder the
// account shares with ("<first name>'s <folder>", internal/cli's
// deriveSharedDisplayName) by accountRole followed by -first-name. Both are
// names: one shorter than minLearnedLength is reported, not learned.
func AccountNameIdentities(displayName, accountRole string) []IdentityRole {
	identities := []IdentityRole{{Value: displayName, Role: accountRole + "-name", IsName: true}}
	if first := sharerFirstName(displayName); first != displayName {
		identities = append(identities, IdentityRole{Value: first, Role: accountRole + accountFirstNameSuffix, IsName: true})
	}

	return identities
}

// sharerFirstName is the first name shared discovery takes from a sharer's
// display name: the text before its first space, or the whole name
// (internal/cli's extractFirstName, which a source test holds this to).
func sharerFirstName(displayName string) string {
	if i := strings.Index(displayName, " "); i > 0 {
		return displayName[:i]
	}

	return displayName
}

// FixtureIdentities lists the values of fixtures by role: each shared-folder
// selector, its drive, item and account; each shared link and the share
// token Graph URLs spell it as; each shortcut's parent drive, sharer, name
// and sentinel, a sentinel both shortcuts share as shortcut-sentinel; the
// standalone shared folder's name.
func FixtureIdentities(fixtures *LiveFixtures) []IdentityRole {
	identities := selectorIdentities(fixtures.WritableSharedFolderSelector, "writable-shared-folder")
	identities = append(identities, selectorIdentities(fixtures.ReadOnlySharedFolderSelector, "read-only-shared-folder")...)
	identities = append(identities, linkIdentities(fixtures.SharedFileLink, "shared-file-link")...)
	identities = append(identities, linkIdentities(fixtures.SharedFolderLink, "shared-folder-link")...)

	for _, shortcut := range []struct {
		role, parentDrive, sharerEmail, name, sentinelPath string
	}{
		{
			role: "writable-shortcut", parentDrive: fixtures.WritableShortcutParentDrive,
			sharerEmail: fixtures.WritableShortcutSharerEmail, name: fixtures.WritableShortcutName,
			sentinelPath: fixtures.WritableShortcutSentinelPath,
		},
		{
			role: "read-only-shortcut", parentDrive: fixtures.ReadOnlyShortcutParentDrive,
			sharerEmail: fixtures.ReadOnlyShortcutSharerEmail, name: fixtures.ReadOnlyShortcutName,
			sentinelPath: fixtures.ReadOnlyShortcutSentinelPath,
		},
	} {
		sentinelRole := shortcut.role + "-sentinel"
		if fixtures.WritableShortcutSentinelPath == fixtures.ReadOnlyShortcutSentinelPath {
			sentinelRole = "shortcut-sentinel"
		}
		identities = append(identities,
			IdentityRole{Value: shortcut.parentDrive, Role: shortcut.role + "-parent"},
			IdentityRole{Value: accountIDOfDrive(shortcut.parentDrive), Role: shortcut.role + "-parent" + driveAccountSuffix},
			IdentityRole{Value: shortcut.sharerEmail, Role: shortcut.role + "-sharer"},
			IdentityRole{Value: shortcut.name, Role: shortcut.role, IsName: true},
			IdentityRole{Value: shortcut.sentinelPath, Role: sentinelRole, IsName: true},
		)
	}

	return append(identities,
		IdentityRole{Value: fixtures.StandaloneSharedFolderName, Role: "standalone-shared-folder", IsName: true})
}

// selectorIdentities names a shared selector role, and its remote drive,
// remote item and recipient role-drive, role-item and role-account.
func selectorIdentities(selector, role string) []IdentityRole {
	identities := []IdentityRole{{Value: selector, Role: role}}
	item, err := driveid.NewCanonicalID(selector)
	if err != nil || !item.IsShared() {
		return identities
	}

	return append(identities,
		IdentityRole{Value: item.SourceDriveID(), Role: role + "-drive"},
		IdentityRole{Value: item.SourceItemID(), Role: role + "-item"},
		IdentityRole{Value: item.AccountID(), Role: role + driveAccountSuffix},
	)
}

// linkIdentities names a sharing link and the share token Graph's /shares
// route spells it as ("u!" and the link in unpadded base64url, as
// internal/graph encodes it).
func linkIdentities(link, role string) []IdentityRole {
	if link == "" {
		return nil
	}

	normalized := link
	if parsed, err := url.Parse(link); err == nil {
		normalized = parsed.String()
	}

	return []IdentityRole{
		{Value: link, Role: role},
		{Value: graphShareTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(normalized)), Role: role},
	}
}

// AccountFinding is one line of a tracked file that spells a test account.
type AccountFinding struct {
	File string
	Line int
	// Account is the account's role, such as drive-1-account: a finding
	// never carries the address or the ID.
	Account string
}

// String names the file, the line and the account's role.
func (f AccountFinding) String() string {
	return f.File + ":" + strconv.Itoa(f.Line) + " spells " + f.Account
}

// FindTestAccounts lists every line of the files, relative to root, that
// holds the ID or the address of one of accounts (LiveTestConfig.TestAccounts)
// as written, in any case, or percent-encoded. A binary file is read like any
// other, its line being the count of newlines before the value; a tracked file
// the checkout lacks is skipped.
func FindTestAccounts(root string, files []string, accounts []IdentityRole) ([]AccountFinding, error) {
	type account struct {
		role      string
		spellings []string
	}
	var sought []account
	for _, identity := range accounts {
		value := strings.ToLower(strings.TrimSpace(identity.Value))
		if value == "" {
			continue
		}
		encoded := strings.ReplaceAll(value, "@", strings.ToLower(percentEncodedAt))
		sought = append(sought, account{role: identity.Role, spellings: []string{value, encoded}})
	}

	var findings []AccountFinding
	for _, file := range files {
		data, err := localpath.ReadFile(filepath.Join(root, file))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		for number, line := range strings.Split(strings.ToLower(string(data)), "\n") {
			for _, candidate := range sought {
				for _, spelling := range candidate.spellings {
					if strings.Contains(line, spelling) {
						findings = append(findings, AccountFinding{File: file, Line: number + 1, Account: candidate.role})
						break
					}
				}
			}
		}
	}

	return findings, nil
}
