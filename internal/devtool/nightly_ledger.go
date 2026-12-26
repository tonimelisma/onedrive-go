package devtool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The nightly claims are the comments of one GitHub issue, the ledger, read
// and written over REST alone, because a Claude Code cloud session pushes only
// its own branch and is refused GraphQL. Each comment is one record: an
// increment claims failing keys, releases them, or fixed them. GitHub numbers
// comments in the order it stores them and dates each one, so every reader
// folds the same records in the same order into the same claims, and of two
// increments that claim one key at once the first comment stored holds it: the
// other reads its own record back without effect. Nothing is edited or
// deleted: a claim ends by a later record, by its lease, or by a run that
// tested its fix.
const (
	// nightlyLedgerLabel marks the ledger. The lowest-numbered open issue
	// that carries it is the ledger.
	nightlyLedgerLabel = "nightly-ledger"
	nightlyLedgerTitle = "Nightly claims"
	nightlyLedgerBody  = "The comments of this issue record which increment fixes which nightly failure (R-6.10.23). " +
		"`go run ./cmd/devtool nightly` writes and reads them; a comment of any other form is ignored. " +
		"Closing this issue drops every claim, and the next claim opens another one.\n"

	// nightlyRecordFence and nightlyRecordFenceEnd enclose a comment's record.
	nightlyRecordFence    = "```json"
	nightlyRecordFenceEnd = "```"

	// nightlyClaimLease is how long a claim blocks other increments without
	// being renewed. A nightly check by the holder renews each claim whose
	// key fails in the run it reads; the holder's pre-pr and pre-merge stages
	// renew every claim it holds.
	nightlyClaimLease = 24 * time.Hour
)

// nightlyEvent is what a record says happened to its keys.
type nightlyEvent string

const (
	nightlyEventClaim   nightlyEvent = "claim"
	nightlyEventRelease nightlyEvent = "release"
	nightlyEventFix     nightlyEvent = "fix"
)

// nightlyRecord is one comment of the ledger. It is public, so it names the
// branch that holds the claims and never the machine.
type nightlyRecord struct {
	Event nightlyEvent `json:"event"`
	Keys  []string     `json:"keys"`
	Owner string       `json:"owner"`
	// RunCreated is when the run a claim was read from was created. A renewal
	// reads no run and leaves it out.
	RunCreated time.Time `json:"run_created,omitzero"`
	// FixCommit is the merge commit of a fix.
	FixCommit string `json:"fix_commit,omitempty"`
}

// nightlyClaim is who holds a key: an increment that is fixing it, or, with
// FixCommit set, one whose fix merged.
type nightlyClaim struct {
	Owner     string
	FixCommit string
	// At is when GitHub stored the record that set the claim.
	At time.Time
}

// openTo reports whether owner may claim the key at a given time, having read
// it failing in a run created at runCreated. A key being fixed is its
// holder's, and anyone's once the lease is over. A fixed key is claimable only
// when it fails in a run created after the fix was recorded: a scheduled run
// tests the main of its creation, so such a run held the fix.
func (c *nightlyClaim) openTo(owner string, runCreated time.Time, at time.Time) bool {
	if c.FixCommit != "" {
		return runCreated.After(c.At)
	}

	return c.Owner == owner || at.Sub(c.At) >= nightlyClaimLease
}

// nightlyLedger is what the ledger says now.
type nightlyLedger struct {
	// issue is the ledger's number, zero when no issue is the ledger.
	issue  int
	claims map[string]nightlyClaim
}

// openTo is nightlyClaim.openTo of key, which anyone may claim while no
// record holds it.
func (l *nightlyLedger) openTo(key string, owner string, runCreated time.Time, at time.Time) bool {
	claim, held := l.claims[key]

	return !held || claim.openTo(owner, runCreated, at)
}

// apply folds one record, stored at a given time, into the claims. A record
// has no effect on a key its owner may not claim, or no longer holds.
func (l *nightlyLedger) apply(record *nightlyRecord, at time.Time) {
	for _, key := range record.Keys {
		claim, held := l.claims[key]
		holds := held && claim.Owner == record.Owner && claim.FixCommit == ""
		switch record.Event {
		case nightlyEventClaim:
			if l.openTo(key, record.Owner, record.RunCreated, at) {
				l.claims[key] = nightlyClaim{Owner: record.Owner, At: at}
			}
		case nightlyEventRelease:
			if holds {
				delete(l.claims, key)
			}
		case nightlyEventFix:
			if holds {
				l.claims[key] = nightlyClaim{Owner: record.Owner, FixCommit: record.FixCommit, At: at}
			}
		}
	}
}

// heldBy lists the keys owner is fixing, sorted.
func (l *nightlyLedger) heldBy(owner string) []string {
	keys := []string{}
	for key, claim := range l.claims {
		if claim.Owner == owner && claim.FixCommit == "" {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)

	return keys
}

// nightlyLedgerComment is an issue comment as REST lists it.
type nightlyLedgerComment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	// AuthorAssociation is what the author is to the repository.
	AuthorAssociation string `json:"author_association"`
}

// record is the record of the comment's first fenced json block, and false for
// a comment that holds none, or whose author may not write to the repository:
// anyone may comment on a public issue, and only a member's comment claims.
func (c *nightlyLedgerComment) record() (nightlyRecord, bool) {
	if !slices.Contains([]string{"OWNER", "MEMBER", "COLLABORATOR"}, c.AuthorAssociation) {
		return nightlyRecord{}, false
	}
	_, rest, opened := strings.Cut(c.Body, nightlyRecordFence)
	text, _, closed := strings.Cut(rest, nightlyRecordFenceEnd)
	var record nightlyRecord
	if !opened || !closed || json.Unmarshal([]byte(text), &record) != nil || record.Owner == "" {
		return nightlyRecord{}, false
	}

	return record, true
}

// readNightlyLedger finds the ledger and folds its comments. While no issue
// is the ledger, nothing is claimed.
func readNightlyLedger(ctx context.Context, gh ghClient, repoRoot string) (nightlyLedger, error) {
	issue, err := findNightlyLedger(ctx, gh, repoRoot)
	if err != nil || issue == 0 {
		return nightlyLedger{}, err
	}
	ledger, _, err := foldNightlyLedger(ctx, gh, repoRoot, issue)

	return ledger, err
}

// findNightlyLedger is the number of the ledger, zero for none.
func findNightlyLedger(ctx context.Context, gh ghClient, repoRoot string) (int, error) {
	issues, err := listOpenLabeledIssues(ctx, gh, repoRoot, "nightly ledger", nightlyLedgerLabel)
	if err != nil || len(issues) == 0 {
		return 0, err
	}
	ledger := issues[0].Number
	for i := range issues {
		ledger = min(ledger, issues[i].Number)
	}

	return ledger, nil
}

// foldNightlyLedger reads issue's comments, which REST lists in the order
// GitHub stored them, and folds their records. The second value is the ID of
// the newest comment, zero for none.
func foldNightlyLedger(ctx context.Context, gh ghClient, repoRoot string, issue int) (nightlyLedger, int64, error) {
	ledger := nightlyLedger{issue: issue, claims: map[string]nightlyClaim{}}
	number := strconv.Itoa(issue)
	out, err := gh.output(ctx, repoRoot, "nightly ledger (GET repos/{owner}/{repo}/issues/"+number+"/comments)",
		"api", "--paginate", githubRepoPath+"/issues/"+number+"/comments?per_page=100")
	if err != nil {
		return ledger, 0, err
	}
	var pages [][]nightlyLedgerComment
	if err := decodeGHPages("nightly ledger", out, &pages); err != nil {
		return ledger, 0, err
	}
	newest := int64(0)
	comments := slices.Concat(pages...)
	for i := range comments {
		newest = comments[i].ID
		if record, ok := comments[i].record(); ok {
			ledger.apply(&record, comments[i].CreatedAt)
		}
	}

	return ledger, newest, nil
}

// append stores record as the ledger's next comment and returns the ledger
// read back, which says what the record did: another increment's record may
// have been stored first, or another issue may be the ledger by now.
func (l *nightlyLedger) append(ctx context.Context, gh ghClient, repoRoot string, record *nightlyRecord) (nightlyLedger, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return nightlyLedger{}, fmt.Errorf("encode nightly record: %w", err)
	}
	number := strconv.Itoa(l.issue)
	// Stored once: a 5xx can come after GitHub stored the comment.
	out, err := gh.outputOnce(ctx, repoRoot, "nightly ledger record (POST repos/{owner}/{repo}/issues/"+number+"/comments)",
		"api", "-X", "POST", githubRepoPath+"/issues/"+number+"/comments",
		"-f", "body="+nightlyRecordFence+"\n"+string(data)+"\n"+nightlyRecordFenceEnd+"\n")
	if err != nil {
		return nightlyLedger{}, err
	}
	var stored nightlyLedgerComment
	if decodeErr := json.Unmarshal(out, &stored); decodeErr != nil || stored.ID <= 0 {
		return nightlyLedger{}, fmt.Errorf("decode nightly record on issue #%s: %q", number, strings.TrimSpace(string(out)))
	}
	now, err := findNightlyLedger(ctx, gh, repoRoot)
	if err != nil {
		return nightlyLedger{}, err
	}
	if now != l.issue {
		return nightlyLedger{}, fmt.Errorf("nightly: issue #%s, which has the record, no longer keeps the claims; run it again", number)
	}
	after, newest, err := foldNightlyLedger(ctx, gh, repoRoot, l.issue)
	if err != nil {
		return nightlyLedger{}, err
	}
	if newest < stored.ID {
		return nightlyLedger{}, fmt.Errorf("nightly: GitHub does not list record %d on issue #%s yet; run it again", stored.ID, number)
	}

	return after, nil
}

// openNightlyLedger opens the ledger for an increment that has a claim to
// record and found none, and returns the ledger's number. Two increments may
// each open one at once: both then list the open ledgers, which hold every
// issue numbered before the lister's own, so both take the lowest-numbered,
// and the one whose issue is not it closes its own.
func openNightlyLedger(ctx context.Context, gh ghClient, repoRoot string, stdout io.Writer) (int, error) {
	// Opened once: a 5xx can come after GitHub opened it.
	out, err := gh.outputOnce(ctx, repoRoot, "nightly ledger create (POST repos/{owner}/{repo}/issues)",
		"api", "-X", "POST", githubRepoPath+"/issues",
		"-f", "title="+nightlyLedgerTitle, "-f", "body="+nightlyLedgerBody, "-f", "labels[]="+nightlyLedgerLabel)
	if err != nil {
		return 0, err
	}
	var opened struct {
		Number int `json:"number"`
	}
	if decodeErr := json.Unmarshal(out, &opened); decodeErr != nil || opened.Number <= 0 {
		return 0, fmt.Errorf("decode the opened nightly ledger: %q", strings.TrimSpace(string(out)))
	}
	ledger, err := findNightlyLedger(ctx, gh, repoRoot)
	if err != nil {
		return 0, err
	}
	if ledger == 0 || ledger > opened.Number {
		return 0, fmt.Errorf("nightly: GitHub does not list issue #%d, opened to keep the claims, under the label %s yet; run it again",
			opened.Number, nightlyLedgerLabel)
	}
	if ledger == opened.Number {
		return ledger, writeStatus(stdout, fmt.Sprintf("nightly: opened issue #%d, which keeps the nightly claims\n", ledger))
	}
	number := strconv.Itoa(opened.Number)
	if _, err := gh.output(ctx, repoRoot, "nightly ledger close (PATCH repos/{owner}/{repo}/issues/"+number+")",
		"api", "-X", "PATCH", githubRepoPath+"/issues/"+number, "-f", "state=closed", "-f", "state_reason=not_planned"); err != nil {
		return 0, err
	}

	return ledger, writeStatus(stdout, fmt.Sprintf(
		"nightly: issue #%d, opened at the same time, keeps the nightly claims; closed #%d\n", ledger, opened.Number))
}
