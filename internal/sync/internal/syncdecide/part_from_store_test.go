package syncdecide_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// partStores are the stores the model reads its looks from, one for each
// decision made at a time.
type partStores struct {
	mu   sync.Mutex // guards free and made
	dir  string
	free []*partStore
	made int
}

type partStore struct {
	*syncstore.SyncStore

	items []syncdecide.Key
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "syncdecide-model-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	stores := &partStores{dir: dir}
	syncdecide.ReadPart = stores.readPart
	code := m.Run()
	for _, store := range stores.free {
		if err := store.Close(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

func (s *partStores) take(ctx context.Context) (*partStore, error) {
	s.mu.Lock()
	if last := len(s.free) - 1; last >= 0 {
		store := s.free[last]
		s.free = s.free[:last]
		s.mu.Unlock()

		return store, nil
	}
	s.made++
	path := filepath.Join(s.dir, fmt.Sprintf("%d.db", s.made))
	s.mu.Unlock()
	store, err := syncstore.OpenSyncStoreForTest(ctx, path, slog.New(slog.DiscardHandler), true, nil, syncstore.Hooks{SkipFsync: true})
	if err != nil {
		return nil, fmt.Errorf("open the store of the model: %w", err)
	}

	return &partStore{SyncStore: store}, nil
}

// readPart is what the store reads for a look when it holds known and what
// look shows: the items as it kept them, and the entries it chose.
func (s *partStores) readPart(known *syncdecide.Known, look *syncdecide.Look) (syncdecide.Known, *syncdecide.Look, error) {
	ctx := context.Background()
	store, err := s.take(ctx)
	if err != nil {
		return syncdecide.Known{}, nil, err
	}
	part, seen, err := store.readPart(ctx, known, look)
	if err != nil {
		return part, nil, fmt.Errorf("read a part of the model's drive: %w", err)
	}
	s.mu.Lock()
	s.free = append(s.free, store)
	s.mu.Unlock()

	return part, seen, nil
}

func (s *partStore) readPart(
	ctx context.Context, known *syncdecide.Known, look *syncdecide.Look,
) (part syncdecide.Known, seen *syncdecide.Look, err error) {
	options := &syncstore.LookOptions{Began: look[syncdecide.OneDrive].Began, Answers: look[syncdecide.OneDrive].Answers, Protected: map[string]syncstore.ProtectedPath{}}
	refs, err := s.putHere(ctx, look[syncdecide.Here].Entries, options)
	if err != nil {
		return part, nil, err
	}
	err = s.putOneDrive(ctx, look[syncdecide.OneDrive].Entries, options)
	if err != nil {
		return part, nil, err
	}
	err = s.putItems(ctx, known)
	if err != nil {
		return part, nil, err
	}
	part, seen, err = s.ReadLook(ctx, options)
	if err != nil {
		return part, nil, fmt.Errorf("read the look: %w", err)
	}
	// The sequence of a store that had other drives before is ahead.
	part.NextKey = known.NextKey
	for i := range seen[syncdecide.Here].Entries {
		e := &seen[syncdecide.Here].Entries[i]
		e.Ref = refs[e.Ref]
	}
	for i := range seen[syncdecide.OneDrive].Entries {
		e := &seen[syncdecide.OneDrive].Entries[i]
		e.Ref = strings.TrimPrefix(e.Ref, "shared:")
	}
	for side := range seen {
		seen[side] = theirs(&look[side], &seen[side])
	}

	return part, seen, nil
}

// theirs is the model's listing with the entries alone that the store chose:
// the model has facts no store keeps, and says itself what is left alone.
func theirs(all, chosen *syncdecide.Listing) syncdecide.Listing {
	took := map[string]bool{}
	for i := range chosen.Entries {
		took[chosen.Entries[i].Ref] = true
	}
	listing := *all
	listing.Entries = nil
	now := all.Now() // the store lays the answers over its listing as well
	for i := range now {
		if took[now[i].Ref] {
			listing.Entries = append(listing.Entries, now[i])
		}
	}

	return listing
}

// putHere stores what is here, and returns the entries' Refs by their paths.
func (s *partStore) putHere(
	ctx context.Context, entries []syncdecide.Entry, options *syncstore.LookOptions,
) (refs map[string]string, err error) {
	byRef, refs := map[string]*syncdecide.Entry{}, map[string]string{}
	for i := range entries {
		byRef[entries[i].Ref] = &entries[i]
	}
	rows := make([]syncdomain.LocalStateRow, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		path := e.Name
		for up := byRef[e.Parent]; up != nil; up = byRef[up.Parent] {
			path = up.Name + "/" + path
		}
		refs[path] = e.Ref
		if e.LeftAlone {
			options.Protected[path] = syncstore.ProtectedPath{There: true, Stays: e.Stays}
		}
		f := &e.Facts
		rows = append(rows, syncdomain.LocalStateRow{
			Path: path, ItemType: e.Type, Hash: f.Hash, Size: f.Size, Mtime: f.ModTime, Ctime: f.ChangeTime,
			LocalDevice: f.Identity.Device, LocalInode: f.Identity.Inode, LocalBirthTime: f.Identity.BirthTime, LocalHasIdentity: f.HasIdentity,
			LocalMountTop: f.Identity.MountTop, LeadsBack: e.LeadsBack,
		})
	}
	if err := s.ReplaceLocalStateForTest(ctx, rows); err != nil {
		return nil, fmt.Errorf("store what is here: %w", err)
	}

	return refs, nil
}

// putOneDrive stores what is on OneDrive. The records of the shared folders, and
// not the store, say where the shortcuts are.
func (s *partStore) putOneDrive(ctx context.Context, entries []syncdecide.Entry, options *syncstore.LookOptions) error {
	items := make([]syncdomain.ObservedItem, 0, len(entries))
	for i := range entries {
		e, f := &entries[i], &entries[i].Facts
		if e.Shared {
			options.Shortcuts = append(options.Shortcuts, syncstore.LookShortcut{ID: e.Ref, In: e.Parent, Name: e.Name})

			continue
		}
		items = append(items, syncdomain.ObservedItem{
			ItemID: e.Ref, ParentID: e.Parent, Name: e.Name, ItemType: e.Type, LeftAlone: e.LeftAlone,
			Hash: f.Hash, Size: f.Size, SizeUnknown: f.SizeUnknown, Mtime: f.ModTime, ETag: f.ETag,
		})
	}
	if _, err := s.CommitObservationWindow(ctx, &syncstore.ObservationWindow{
		Items: items, Covers: syncdomain.ExtentWhole, DriveID: driveid.New("0123456789abcdef"),
	}); err != nil {
		return fmt.Errorf("store what is on OneDrive: %w", err)
	}

	return nil
}

func (s *partStore) putItems(ctx context.Context, known *syncdecide.Known) error {
	all := &syncdecide.Decision{Removed: s.items}
	s.items = nil
	for i := range known.Items {
		all.Items = append(all.Items, &known.Items[i])
		s.items = append(s.items, known.Items[i].Key)
	}
	if err := s.SaveDecision(ctx, all, nil); err != nil {
		return fmt.Errorf("store the items: %w", err)
	}

	return nil
}
