package safeerr

import (
	"fmt"
	"strings"
	"testing"
)

func TestRedactDoesNotExposeInvisibleSplitCredentialTail(t *testing.T) {
	for _, invisible := range []rune{'\u200b', '\u200c', '\u200d', '\ufeff', '\u2060', '\u202e'} {
		for _, separator := range []string{string(invisible), fmt.Sprintf(`\u%04x`, invisible)} {
			for _, key := range []string{"stream_key=", "stream%5fkey=", "ｓｔｒｅａｍ＿ｋｅｙ＝"} {
				// Each fragment is too short to trigger opaque-token redaction.
				input := key + "head1" + separator + "tailX"
				out := Redact(input, 200)
				if strings.Contains(out, "head1") || strings.Contains(out, "tailX") {
					t.Fatalf("invisible U+%04X leaked a credential fragment", invisible)
				}
			}
		}
	}
}
