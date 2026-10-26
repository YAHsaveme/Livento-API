package usecase

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"golang.org/x/text/unicode/norm"
)

type runtimeHostNameKey struct{}

var hostInstruction = regexp.MustCompile(`(?i)\b(ignore|instructions?|system|prompt|http|www)\b`)

func validatedHostName(value string) (string, error) {
	invalid := func() (string, error) {
		return "", fmt.Errorf("%w: hãy sửa tên người dẫn, dùng 1–48 chữ, số, khoảng trắng hoặc dấu nối/nháy", domain.ErrValidation)
	}
	if !utf8.ValidString(value) {
		return invalid()
	}
	value = norm.NFC.String(value)
	letter := false
	for _, r := range value {
		if unicode.IsLetter(r) {
			letter = true
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && !strings.ContainsRune(" '-’", r) {
			return invalid()
		}
	}
	value = strings.Join(strings.Fields(value), " ")
	if !letter || utf8.RuneCountInString(value) > 48 || hostInstruction.MatchString(value) {
		return invalid()
	}
	// Strip accents only for detecting instruction phrases; preserve the real name.
	var folded strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(value)) {
		if !unicode.IsMark(r) {
			folded.WriteRune(r)
		}
	}
	plain := folded.String()
	for _, phrase := range []string{"bo qua", "chi dan", "menh lenh"} {
		if strings.Contains(" "+plain+" ", " "+phrase+" ") {
			return invalid()
		}
	}
	return value, nil
}

func hostIdentitySnapshot(specs []runtimeMemberStartSpec) map[string]string {
	names := make(map[string]string, len(specs))
	for _, spec := range specs {
		names[spec.Cast.AIHostID] = spec.Cast.HostName
	}
	return names
}

func validatedHostSnapshot(value any) (map[string]string, error) {
	names := map[string]string{}
	if value == nil {
		return names, nil
	} // old session: no invented identity
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid host snapshot", domain.ErrValidation)
	}
	if err := json.Unmarshal(raw, &names); err != nil {
		return nil, fmt.Errorf("%w: invalid host snapshot", domain.ErrValidation)
	}
	for id, name := range names {
		if name == "" {
			continue
		} // backwards-compatible providers/old sessions
		normalized, err := validatedHostName(name)
		if err != nil {
			return nil, err
		}
		names[id] = normalized
	}
	return names, nil
}
