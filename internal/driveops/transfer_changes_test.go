package driveops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// contentSender is an uploader that reads the content in parts and notes what
// happened when.
type contentSender struct {
	tmCreatingUploader
	happened []string
}

func (s *contentSender) send(content io.ReaderAt, size int64) (*graph.Item, error) {
	part := make([]byte, 4)
	for off := int64(0); off < size; off += int64(len(part)) {
		part = part[:min(4, size-off)]
		if _, err := content.ReadAt(part, off); err != nil {
			return nil, fmt.Errorf("read the content: %w", err)
		}
		s.happened = append(s.happened, "sent")
	}

	return &graph.Item{ID: "f", Size: size, QuickXorHash: tmHashBytes([]byte("ten bytes."))}, nil
}

func (s *contentSender) UploadCreating(
	_ context.Context, _ driveid.ID, _, _ string,
	content io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc, _ graph.CreatedFunc,
) (*graph.Item, error) {
	s.happened = append(s.happened, "created")

	return s.send(content, size)
}

func (s *contentSender) UploadToItem(
	_ context.Context, _ driveid.ID, _, _ string, content io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc,
) (*graph.Item, error) {
	return s.send(content, size)
}

// Validates: R-2.8.6
//
// An upload says before each request whether that one can change OneDrive: the
// one that creates the file and the one with the last byte do, the content
// between them does not. An answer that is an error ends the upload there.
func TestUpload_SaysWhenItChangesOneDrive(t *testing.T) {
	t.Parallel()

	errEnd := errors.New("no longer wanted")
	for _, c := range []struct {
		name     string
		isNew    bool
		endAt    int
		happened []string
	}{
		{"a new file", true, 0, []string{"changes", "created", "not yet", "sent", "not yet", "sent", "changes", "sent"}},
		{"new content", false, 0, []string{"not yet", "sent", "not yet", "sent", "changes", "sent"}},
		{"ended before its last byte", false, 3, []string{"not yet", "sent", "not yet", "sent", "changes"}},
		{"ended before it is created", true, 1, []string{"changes"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			ul := &contentSender{}
			told := 0
			opts := UploadOpts{OnCreated: func(string) error { return nil }, Changes: func(changes bool) error {
				what := "not yet"
				if changes {
					what = "changes"
				}
				ul.happened = append(ul.happened, what)
				told++
				if told == c.endAt {
					return errEnd
				}

				return nil
			}}
			tm := newTestTM(&tmMockDownloader{}, ul, nil)
			path := writeCreateTestFile(t, []byte("ten bytes."))
			var err error
			if c.isNew {
				_, err = tm.UploadFile(t.Context(), driveid.New("d1"), "parent", "new.txt", path, opts)
			} else {
				_, err = tm.UploadFileToItem(t.Context(), driveid.New("d1"), "f", path, opts)
			}
			if c.endAt == 0 {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, errEnd)
			}
			assert.Equal(t, c.happened, ul.happened)
		})
	}
}
