package safeerr

import (
	"regexp"
	"strings"
	"testing"
)

var (
	shapeStatus = regexp.MustCompile(`^$|^[A-Z][A-Z0-9_]{0,39}$`)
	shapeHealth = regexp.MustCompile(`^$|^[a-z][a-z0-9_]{0,23}$`)
	shapeCode   = regexp.MustCompile(`^[A-Za-z0-9_:.\-]{0,80}$|^invalid$`)
	shapeURL    = regexp.MustCompile(`^$|^\[redacted\]$|^(rtmp|rtmps|http|https|s3|gs|srt)://[a-z0-9.\-]{1,253}(:[0-9]{1,5})?(/…)?$`)
	shapeFile   = regexp.MustCompile(`^(file|recording\.[a-z0-9]{2,4})$`)
)

func TestAllowlistsEmitOnlyAllowedShapes(t *testing.T) {
	k := strings.Repeat("kq9z", 8)
	for _, in := range HostileStrings() {
		check := func(name, out string, shape *regexp.Regexp) {
			// A host name and a machine code are emitted by shape; a secret that is itself a valid host
			// label or code is outside the model (hosts are public DNS names, codes are Livento constants).
			shapeOnly := name == "HostOnlyLocation" || name == "Code"
			if !shape.MatchString(out) || (!shapeOnly && strings.Contains(out, k)) {
				t.Errorf("%s(%q) = %q, not an allowed shape", name, in, out)
			}
		}
		check("StatusEnum", StatusEnum(in), shapeStatus)
		check("HealthEnum", HealthEnum(in), shapeHealth)
		check("Code", Code(in), shapeCode)
		check("HostOnlyLocation", HostOnlyLocation(in), shapeURL)
		check("SafeFilename", SafeFilename(in), shapeFile)
		if c := ClassOnly(in); c != "" && !Classes[c] {
			t.Errorf("ClassOnly(%q) = %q", in, c)
		}
		if c := ClassOfText(in); c != "" && !Classes[c] {
			t.Errorf("ClassOfText(%q) = %q", in, c)
		}
	}
}
