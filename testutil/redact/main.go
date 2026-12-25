// Command redact is the last program anything a live CI job prints or uploads
// passes through: the repository's logs and artifacts are public, and the job
// works on real test accounts. It names every known drive, account, fixture
// and recorded name by its role and masks every other identifier
// (testutil.DriveRoles.Redact).
//
//	<command> 2>&1 | redact    redacts what the command prints, a line at a time
//	redact -dir <folder>       redacts every file and file name in the folder
//
// scripts/ci-live-shell.sh runs the live jobs' steps through it. When it
// cannot read the values it prints nothing of its input and fails; it still
// reads the input to its end, so the command before it finishes its work,
// saving a rotated token included.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/testutil"
)

const redactedFilePerms = 0o600

func main() {
	folder := flag.String("dir", "", "redact the files in this folder instead of the standard input")
	flag.Parse()

	if err := run(testutil.FindModuleRoot("."), *folder, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "::error::redact: %s\n", err)
		os.Exit(1)
	}
}

func run(moduleRoot, folder string, in io.Reader, out io.Writer) error {
	values, err := testutil.LoadLiveValues(moduleRoot)
	if folder != "" {
		if err != nil {
			return fmt.Errorf("the folder is not redacted: %w", err)
		}

		return redactFolder(values, folder)
	}
	if err == nil {
		err = redactLines(values, in, out)
	}
	if err == nil {
		err = reportUnlearned(values, out)
	}
	if err != nil {
		_, drainErr := io.Copy(io.Discard, in)

		return errors.Join(fmt.Errorf("the output from here on is not printed: %w", err), drainErr)
	}

	return nil
}

// reportUnlearned says by role which values are too short to be replaced.
func reportUnlearned(values *testutil.LiveValues, out io.Writer) error {
	roles, err := values.Roles()
	if err != nil {
		return fmt.Errorf("load the names: %w", err)
	}
	unlearned := slices.Compact(slices.Sorted(slices.Values(roles.UnlearnedRoles())))
	if len(unlearned) == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(out, "redact: too short to be replaced: %s\n", strings.Join(unlearned, ", ")); err != nil {
		return fmt.Errorf("write a line: %w", err)
	}

	return nil
}

// redactLines writes each line of in to out as soon as it is whole. The names
// recorded before a line was printed are read before it is redacted.
func redactLines(values *testutil.LiveValues, in io.Reader, out io.Writer) error {
	reader := bufio.NewReader(in)
	var redactor testutil.LineRedactor
	for atEnd := false; !atEnd; {
		line, err := reader.ReadString('\n')
		atEnd = errors.Is(err, io.EOF)
		if err != nil && !atEnd {
			return fmt.Errorf("read a line: %w", err)
		}
		if line != "" {
			roles, err := values.Roles()
			if err != nil {
				return fmt.Errorf("load the names: %w", err)
			}
			redactor.Roles = roles
			text, newline := strings.CutSuffix(line, "\n")
			text = redactor.Redact(text)
			if newline {
				text += "\n"
			}
			if _, err := io.WriteString(out, text); err != nil {
				return fmt.Errorf("write a line: %w", err)
			}
		}
	}

	return nil
}

// redactFolder rewrites every file in folder and renames every file and
// folder in it whose name holds a value. A folder that is not there holds
// nothing to redact. Its errors name no file, whose name may be the value.
func redactFolder(values *testutil.LiveValues, folder string) error {
	entries, err := localpath.ReadDir(folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("a folder cannot be listed")
	}
	roles, err := values.Roles()
	if err != nil {
		return fmt.Errorf("load the names: %w", err)
	}
	for _, entry := range entries {
		path := filepath.Join(folder, entry.Name())
		switch {
		case entry.IsDir():
			err = redactFolder(values, path)
		case entry.Type().IsRegular():
			err = redactFile(values, path)
		default:
			err = errors.New("the folder holds something that is neither a file nor a folder")
		}
		if err != nil {
			return err
		}
		if name := roles.Redact(entry.Name()); name != entry.Name() {
			if err := renameNew(path, filepath.Join(folder, name)); err != nil {
				return err
			}
		}
	}

	return nil
}

// renameNew renames path to a name nothing has yet.
func renameNew(path, to string) error {
	if _, err := localpath.Lstat(to); !errors.Is(err, os.ErrNotExist) {
		return errors.New("two files have the same name once it is redacted")
	}
	if localpath.Rename(path, to) != nil {
		return errors.New("a file cannot be renamed")
	}

	return nil
}

func redactFile(values *testutil.LiveValues, path string) error {
	in, err := localpath.Open(path)
	if err != nil {
		return errors.New("a file cannot be read")
	}
	redacted := path + ".redacting"
	out, err := localpath.OpenFile(redacted, os.O_WRONLY|os.O_CREATE|os.O_EXCL, redactedFilePerms)
	if err != nil {
		return errors.Join(errors.New("a file cannot be rewritten"), closed(in))
	}
	if err := errors.Join(redactLines(values, in, out), closed(in), closed(out)); err != nil {
		return err
	}
	if localpath.Rename(redacted, path) != nil {
		return errors.New("a file cannot be replaced")
	}

	return nil
}

func closed(file *os.File) error {
	if file.Close() != nil {
		return errors.New("a file cannot be closed")
	}

	return nil
}
