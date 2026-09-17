package tiktokshop

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"sort"
	"strings"
)

// SignRequest signs JSON API requests. body must be the exact bytes sent on the wire.
// This is not the signature algorithm for incoming webhook notifications.
func SignRequest(path string, query url.Values, body []byte, secret string) string {
	keys := make([]string, 0, len(query))
	for key := range query {
		if key != "sign" && key != "access_token" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var input strings.Builder
	input.WriteString(secret)
	input.WriteString(path)
	for _, key := range keys {
		input.WriteString(key)
		input.WriteString(query.Get(key))
	}
	input.Write(body)
	input.WriteString(secret)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(input.String()))
	return hex.EncodeToString(mac.Sum(nil))
}
