package safeerr

import "strings"

// HostileStrings is the corpus the tests of the three services feed into EVERY provider-derived field
// to prove that only allowlisted shapes come out. It is a test aid and has no runtime use.
func HostileStrings() []string {
	k := strings.Repeat("kq9z", 8)
	return []string{
		"", " ", "key=" + k, "Bearer " + k, "rtmps://live-api-s.facebook.com:443/rtmp/" + k + "?s_bl=1&a=" + k,
		"rtmps%3A%2F%2Fh.example%2Frtmp%2F" + k, `{"stream\u005fkey":"` + k + `"}`, `\"stream_key\":\"` + k + `\"`,
		"live_now", "LIVE NOW", "LIVE_NOW\n" + k, strings.Repeat("A", 200), strings.Repeat("é", 100), "../../etc/passwd",
		"http://user:" + k + "@host.example/p?token=" + k, "javascript:alert(1)", "s3://bucket/" + k + ".mp4",
		"https://" + k + ".example/x", "ftp://h/x", "rtmp://[::1]:1935/live/" + k, "rtmps://h:99999999/x", "host:443/" + k,
		"\x00\xff\xfe" + k, "  rtmps://h.example/" + k + "  ", k + ".mp4", "x." + k, "good", "UNPUBLISHED",
	}
}
