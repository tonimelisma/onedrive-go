package humanunit

import (
	"fmt"
	"strings"
)

// Count words a count: n of noun, singular for one and plural otherwise
// ("1 file", "0 files", "2 retries").
func Count[N ~int | ~int64](n N, noun string) string {
	return fmt.Sprintf("%d %s", n, Noun(n, noun))
}

// Noun is noun as it reads after the count n, for a sentence that puts words
// between the two. The plural of a regular noun adds s, or turns a final y
// after a consonant into ies.
func Noun[N ~int | ~int64](n N, noun string) string {
	if n == 1 {
		return noun
	}
	stem, endsInY := strings.CutSuffix(noun, "y")
	if endsInY && stem != "" && !strings.ContainsRune("aeiou", rune(stem[len(stem)-1])) {
		return stem + "ies"
	}

	return noun + "s"
}
