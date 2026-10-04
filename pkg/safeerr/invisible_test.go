package safeerr

import (
	"fmt"
	"strings"
	"testing"
)

func TestRedactDoesNotExposeInvisibleSplitCredentialTail(t *testing.T) {
	for _, invisible := range []rune{'\u200b', '\u200c', '\u200d', '\ufeff', '\u2060', '\u202e'} {
		for _, separator := range []string{string(invisible), fmt.Sprintf(`\u%04x`, invisible)} {
			// Fullwidth key/equals delays recognition until normalization; each
			// value fragment is too short to be caught as an opaque token.
			input := "ｓｔｒｅａｍ＿ｋｅｙ＝head1" + separator + "tailX"
			out := Redact(input, 200)
			if strings.Contains(out, "head1") || strings.Contains(out, "tailX") {
				t.Fatalf("invisible U+%04X leaked a credential fragment", invisible)
			}
		}
	}
}
