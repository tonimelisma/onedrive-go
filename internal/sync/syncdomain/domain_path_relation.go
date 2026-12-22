package syncdomain

import "strings"

// PathAtOrBelow reports whether p is dir or lies below it. Both are
// slash-separated and relative to the sync root. An empty dir holds only
// itself: in a plan it is the place of an item that has none, never the root.
func PathAtOrBelow(p, dir string) bool {
	return p == dir || IsAncestorPath(dir, p)
}

// IsAncestorPath reports whether child lies below parent.
func IsAncestorPath(parent, child string) bool {
	return child != parent && strings.HasPrefix(child, parent+"/")
}

// PathInScope reports whether a scope bounded by boundary covers p. Unlike a
// folder of a plan, a boundary may be the sync root itself, spelled "" or ".",
// and then covers everything: matching nothing would let every path under an
// unreadable root read as deleted.
func PathInScope(p, boundary string) bool {
	return boundary == "" || boundary == "." || PathAtOrBelow(p, boundary)
}
