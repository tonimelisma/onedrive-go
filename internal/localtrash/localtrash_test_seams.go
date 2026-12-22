package localtrash

// WithRecordWriteFailingForTest returns a Trash over the same directory
// whose entry records cannot be written: each write fails with err. A reservation then
// fails as one does whose entry folder is removed while its record is being
// written, when err matches os.ErrNotExist.
func (t *Trash) WithRecordWriteFailingForTest(err error) *Trash {
	failing := *t
	failing.writeRecord = func(string, []byte) error { return err }

	return &failing
}
