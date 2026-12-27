//go:build unix

package synctree

import "os"

// WithUnreadableRootMarkForTest returns a Root over the same folder whose bind token
// cannot be read, as on a failing disk: the read fails with err.
func (r *Root) WithUnreadableRootMarkForTest(err error) *Root {
	ops := r.ops
	ops.getRootMark = func(*os.File) (string, error) { return "", err }

	return &Root{dir: r.dir, ops: ops}
}
