package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/retry"
)

// This file has no build tags, so what it does is tested in the untagged quick
// lane against a fake OneDrive.

const (
	// newFolderPace is between two rounds of questions about a new folder.
	newFolderPace = 250 * time.Millisecond
	// newFolderSettledRounds rounds in a row without a refusal end the watch.
	newFolderSettledRounds = 3
)

// newFolderAnswer is what OneDrive answered one question, and how long after
// the folder was made it was asked. A status of 0 is no answer.
type newFolderAnswer struct {
	at     time.Duration
	status int
	code   string // the error's code, of a refusal
}

func (a newFolderAnswer) isOK() bool {
	return a.status >= http.StatusOK && a.status < http.StatusMultipleChoices
}

func (a newFolderAnswer) String() string {
	if a.status == 0 {
		return "no answer"
	}

	return strings.TrimSpace(fmt.Sprintf("%d %s", a.status, a.code))
}

// newFolderRound asks OneDrive about a folder just made in three ways, one
// after the other: to make a folder in it, for the folder by its ID, and for
// the folder by its path.
type newFolderRound struct {
	create, byID, byPath newFolderAnswer
}

// newFolderBound is how long after its first try the product sends its last
// create into a folder that OneDrive says is not there.
func newFolderBound() time.Duration {
	policy := retry.FreshParentPolicy()
	var bound time.Duration
	for wait := range policy.MaxAttempts - 1 {
		bound += policy.Delay(wait, nil)
	}

	return bound
}

// makeFolder makes a folder in the one that parentRoute names, and returns its ID.
func (d *ownDrive) makeFolder(ctx context.Context, parentRoute, name string) (string, newFolderAnswer, error) {
	status, answer, err := d.send(ctx, http.MethodPost, d.baseURL+"/me/drive/"+parentRoute+"/children", "", map[string]any{
		"name": name, "folder": map[string]any{}, "@microsoft.graph.conflictBehavior": "fail",
	})
	made := refusalOf(status, answer)
	if err != nil || !made.isOK() {
		return "", made, err
	}
	var item ownDriveItem
	if err := json.Unmarshal(answer, &item); err != nil {
		return "", made, fmt.Errorf("decode the answer to a create: %w", err)
	}

	return item.ID, made, nil
}

// refusalOf keeps an answer's status and, of an error, its code. The message
// is left out: it may name an item.
func refusalOf(status int, answer []byte) newFolderAnswer {
	kept := newFolderAnswer{status: status}
	if !kept.isOK() {
		kept.code, _, _ = strings.Cut(graphErrorText(answer), ":")
	}

	return kept
}

// watchNewFolder asks about a folder made just now, round after round, until
// newFolderSettledRounds rounds in a row have no refusal, or a create sent at
// the bound or later has been answered.
func (d *ownDrive) watchNewFolder(ctx context.Context, itemID, path string, bound time.Duration) ([]newFolderRound, error) {
	made := time.Now()
	get := func(route string) newFolderAnswer {
		at := time.Since(made)
		status, answer, err := d.send(ctx, http.MethodGet, d.baseURL+"/me/drive/"+route, "", nil)
		kept := refusalOf(status, answer)
		if err != nil {
			kept = newFolderAnswer{}
		}
		kept.at = at

		return kept
	}
	var rounds []newFolderRound
	for settled := 0; settled < newFolderSettledRounds; {
		if len(rounds) > 0 {
			if rounds[len(rounds)-1].create.at >= bound {
				break
			}
			if err := d.pause(ctx, newFolderPace); err != nil {
				return rounds, err
			}
		}
		at := time.Since(made)
		_, create, err := d.makeFolder(ctx, itemRoute(itemID), fmt.Sprintf("child-%d", len(rounds)))
		if err != nil {
			create = newFolderAnswer{}
		}
		create.at = at
		round := newFolderRound{create: create, byID: get(itemRoute(itemID)), byPath: get("root:/" + path)}
		if ctx.Err() != nil {
			return rounds, fmt.Errorf("watch a new folder: %w", ctx.Err())
		}
		rounds = append(rounds, round)
		settled++
		if !round.create.isOK() || !round.byID.isOK() || !round.byPath.isOK() {
			settled = 0
		}
	}

	return rounds, nil
}

// newFolderTable says how the three questions were answered, a line for each:
// equal answers in a row are one entry, with the seconds they were asked at,
// and the last entry is what held to the end.
func newFolderTable(rounds []newFolderRound) string {
	line := func(name string, of func(*newFolderRound) newFolderAnswer) string {
		var text strings.Builder
		fmt.Fprintf(&text, "%-8s", name)
		for i := 0; i < len(rounds); {
			first := of(&rounds[i])
			var instants strings.Builder
			next := i
			for ; next < len(rounds) && of(&rounds[next]).String() == first.String(); next++ {
				fmt.Fprintf(&instants, " %.1f", of(&rounds[next]).at.Seconds())
			}
			if next == len(rounds) && first.isOK() {
				fmt.Fprintf(&text, " %s from %.1f on", first, first.at.Seconds())
			} else {
				fmt.Fprintf(&text, " %s at%s;", first, instants.String())
			}
			i = next
		}

		return text.String()
	}

	return strings.Join([]string{
		line("create", func(r *newFolderRound) newFolderAnswer { return r.create }),
		line("by ID", func(r *newFolderRound) newFolderAnswer { return r.byID }),
		line("by path", func(r *newFolderRound) newFolderAnswer { return r.byPath }),
	}, "\n")
}

// newFolderVerdict counts, over the rounds in which a create was told that the
// folder is not there, what the two reads right after it were told.
func newFolderVerdict(rounds []newFolderRound) string {
	var refused, idFound, idMissing, pathFound, pathMissing int
	count := func(answer newFolderAnswer, found, missing *int) {
		switch {
		case answer.isOK():
			*found++
		case answer.status == http.StatusNotFound:
			*missing++
		}
	}
	for i := range rounds {
		if rounds[i].create.status != http.StatusNotFound {
			continue
		}
		refused++
		count(rounds[i].byID, &idFound, &idMissing)
		count(rounds[i].byPath, &pathFound, &pathMissing)
	}

	return fmt.Sprintf("creates answered 404: %d; right after them the folder was found by ID %d times and not %d times, by path %d and %d",
		refused, idFound, idMissing, pathFound, pathMissing)
}

// tookACreate reports whether a folder was usable within the bound: a create in
// it succeeded.
func tookACreate(rounds []newFolderRound) bool {
	for i := range rounds {
		if rounds[i].create.isOK() {
			return true
		}
	}

	return false
}
