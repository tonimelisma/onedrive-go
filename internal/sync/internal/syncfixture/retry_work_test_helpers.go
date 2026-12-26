package syncfixture

import "hash/fnv"

// ItemAt is the item a test's store or plan has at path: the same number for
// the same path, wherever the test names it.
func ItemAt(path string) int64 {
	h := fnv.New32a()
	h.Write([]byte(path)) // a hash never fails to write

	return int64(h.Sum32()) + 1
}
