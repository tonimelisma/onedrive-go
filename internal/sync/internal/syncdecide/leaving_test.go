package syncdecide

import (
	"cmp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// leaving is what the decision about p says of the item at entry on side.
func (p *play) leaving(side Side, entry string) Leaving {
	p.t.Helper()
	d, err := p.sync.workOut()
	require.NoError(p.t, err)
	work := OpenWork(d, syncdomain.SyncBidirectional)
	if side == Here {
		return work.LeavingHere(entry)
	}

	return work.LeavingOneDrive(p.w.sides[OneDrive].find(entry).id)
}

// Validates: R-2.4.19, R-2.4.23, R-6.2.5
//
// Whether an item gives up its name is what the decision about it says, with all that
// can keep it there.
func TestWork_WhetherAnItemLeavesItsName(t *testing.T) {
	t.Parallel()

	const here, there = "here d", "onedrive d"
	for _, c := range []struct {
		name, start string
		steps       []string
		// alone is something here that sync leaves alone, dark a folder here that
		// cannot be read, hold that nobody confirmed a delete, and at the side and
		// path asked about.
		alone, dark, at string
		hold            bool
		want            Leaving
	}{
		{name: "nothing changed", at: here, want: Stays},
		{name: "nothing is there", at: "here x", want: Stays},
		{name: "new here", steps: []string{"here: mkdir x"}, at: "here x", want: Stays},
		{name: "renamed there", steps: []string{"onedrive: mv d e"}, at: here, want: Leaves},
		{name: "renamed there, with a new file here", steps: []string{"onedrive: mv d e", "here: put d/n =n"}, at: here, want: Leaves},
		{name: "renamed here", steps: []string{"here: mv d e"}, at: there, want: Leaves},
		{name: "respelled there", steps: []string{"onedrive: mv d D"}, at: here, want: Stays},
		{name: "deleted there", steps: []string{"onedrive: rm d"}, at: here, want: Leaves},
		{name: "deleted here", steps: []string{"here: rm d"}, at: there, want: Leaves},
		{name: "deleted there, with a new file here", steps: []string{"onedrive: rm d", "here: put d/n =n"}, at: here, want: Stays},
		{name: "deleted here, with an edit there", steps: []string{"here: rm d", "onedrive: put d/a =n"}, at: there, want: Stays},
		{name: "deleted there, with what sync leaves alone here", steps: []string{"here: put d/n =n", "onedrive: rm d"}, alone: "d/n", at: here, want: Stays},
		{name: "deleted there, with that in a folder in it", steps: []string{"here: put d/in/n =n", "onedrive: rm d"}, alone: "d/in/n", at: here, want: Stays},
		{name: "renamed there to a name that something left alone has", steps: []string{"here: put e =n", "onedrive: mv d e"}, alone: "e", at: here, want: Stays},
		{name: "renamed there to the name of one that stays", steps: []string{"here: put e =n", "onedrive: mv k e; mv d k"}, alone: "e", at: here, want: Stays},
		{name: "renamed there into a folder that cannot be read here", steps: []string{"onedrive: mv d k/d"}, dark: "k", at: here, want: Unseen},
		{name: "a folder that cannot be read, renamed there", steps: []string{"onedrive: mv d e"}, dark: "d", at: here, want: Unseen},
		{name: "renamed there to the name of one that goes where nobody can read", start: "d/a m/b k/c", steps: []string{"onedrive: mv m k/m; mv d m"}, dark: "k", at: here, want: Unseen},
		{name: "a swap there", steps: []string{"onedrive: mv d t; mv k d; mv t k"}, at: here, want: Leaves},
		{name: "deleted there and held", start: "d/a", steps: []string{"onedrive: rm d"}, hold: true, at: here, want: Unconfirmed},
		{name: "deleted here and held", start: "d/a", steps: []string{"here: rm d"}, hold: true, at: there, want: Unconfirmed},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := newPlay(t, 1, cmp.Or(c.start, "d/a d/in/b k/c"))
			for _, step := range c.steps {
				p.step(step)
			}
			disk := p.w.sides[Here]
			if c.alone != "" {
				disk.alone[disk.find(c.alone).id] = true
			}
			if c.dark != "" {
				disk.dark[disk.find(c.dark).id] = true
			}
			p.sync.confirm = !c.hold
			word, entry, _ := strings.Cut(c.at, " ")

			require.Equal(t, c.want, p.leaving(map[string]Side{"here": Here, "onedrive": OneDrive}[word], entry))
		})
	}
}

// Validates: R-2.4.19, R-2.4.23, R-2.8.6
//
// While a transfer runs, the names it takes or reads and what it transfers are in use:
// here, on OneDrive before any listing told of the new file, and in a folder that goes.
// An item that stays, or waits for the user, does so all the same.
func TestWork_ARunningTransferKeepsItsNames(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		steps []string
		run   Step // Item is that at the path of, when that is set
		of    string
		at    string
		want  Leaving
	}{
		{name: "a new file comes down", run: Step{Side: Here, Kind: Make, To: Place{Name: "x"}}, at: "here x", want: InTransfer},
		{name: "a new file comes down elsewhere", run: Step{Side: Here, Kind: Make, To: Place{Name: "y"}}, at: "here x", want: Stays},
		{name: "a new file comes down, another folder", run: Step{Side: Here, Kind: Make, To: Place{Name: "x"}}, at: "here d/x", want: Stays},
		{name: "a new file goes up", run: Step{Side: OneDrive, Kind: Make, To: Place{Name: "x"}}, at: "onedrive x", want: InTransfer},
		{name: "a new file goes up elsewhere", run: Step{Side: OneDrive, Kind: Make, To: Place{Name: "y"}}, at: "onedrive x", want: Stays},
		{name: "what is sent is read here", run: Step{Side: OneDrive, Kind: Write, Source: Held{Place: Place{Name: "x"}}}, at: "here x", want: InTransfer},
		{name: "it is renamed there", steps: []string{"onedrive: mv f g"}, run: Step{Side: Here, Kind: Write}, of: "f", at: "here f", want: InTransfer},
		{name: "it is renamed here", steps: []string{"here: mv f g"}, run: Step{Side: Here, Kind: Write}, of: "g", at: "onedrive f", want: InTransfer},
		{name: "it is in a folder that goes", steps: []string{"onedrive: rm d"}, run: Step{Side: OneDrive, Kind: Write}, of: "d/a", at: "here d", want: InTransfer},
		{name: "another one is transferred", steps: []string{"onedrive: mv f g; put d/a =n"}, run: Step{Side: Here, Kind: Write}, of: "d/a", at: "here f", want: Leaves},
		{name: "it stays", steps: []string{"onedrive: put f =n"}, run: Step{Side: Here, Kind: Write}, of: "f", at: "here f", want: Stays},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := newPlay(t, 1, "d/a f")
			for _, step := range c.steps {
				p.step(step)
			}
			d, err := p.sync.workOut()
			require.NoError(t, err)
			work := OpenWork(d, syncdomain.SyncBidirectional)
			c.run.Item = 1000
			if c.of != "" {
				item, _ := work.StandsHere(c.of)
				require.NotNil(t, item)
				c.run.Item = item.Key
				c.run.To, c.run.Source.Place = Place{Parent: Root, Name: "elsewhere"}, Place{Parent: Root, Name: "elsewhere"}
			}
			work.Transfers([]*Step{&c.run})

			side, at, _ := strings.Cut(c.at, " ")
			switch found := p.w.sides[OneDrive].find(at); {
			case side == Here.String():
				require.Equal(t, c.want, work.LeavingHere(at))
			case found != nil:
				require.Equal(t, c.want, work.LeavingOneDrive(found.id))
			default:
				require.Equal(t, c.want, work.LeavingPlaceOneDrive("", at))
			}
		})
	}
}

// Validates: R-2.4.19, R-2.4.23
//
// What the decision says beforehand of each name is what the sync does then.
func TestWork_WhatLeavesIsGoneFromItsNameOnceSynced(t *testing.T) {
	t.Parallel()

	for _, c := range ruleCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w := newFakeWorld(1)
			if c.world != nil {
				c.world(w)
			}
			p := newPlayOn(t, w, c.start)
			for _, step := range c.steps {
				p.step(step)
			}
			d, err := p.sync.workOut()
			require.NoError(t, err)
			work := OpenWork(d, syncdomain.SyncBidirectional)
			type at struct{ parent, name, path string }
			said := map[Side]map[string]Leaving{Here: {}, OneDrive: {}}
			was := map[string]at{}
			for side, says := range said {
				s := p.w.sides[side]
				for id, thing := range s.things {
					if s.alone[id] || s.isDark(id) {
						continue
					}
					was[id] = at{thing.parent, thing.name, s.pathOf(id)}
					if says[id] = work.LeavingHere(s.pathOf(id)); side == OneDrive {
						says[id] = work.LeavingOneDrive(id)
					}
				}
			}
			p.settle()

			for side, says := range said {
				for id, says := range says {
					now := p.w.sides[side].things[id]
					stayed := now != nil && now.parent == was[id].parent && nameKeyOf(now.name) == nameKeyOf(was[id].name)
					require.Equal(t, map[bool]Leaving{true: Stays, false: Leaves}[stayed], says, "%d %s", side, was[id].path)
				}
			}
		})
	}
}
