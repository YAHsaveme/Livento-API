package http

import (
	"errors"
	"net/mail"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	errInvalidEmail = errors.New("invalid email address")
	errWeakPassword = errors.New("password must contain 12-128 characters and at least three character classes")
)

func normalizeEmail(value string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(value))
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > 254 {
		return "", errInvalidEmail
	}
	return email, nil
}

func validatePassword(password string) error {
	length := utf8.RuneCountInString(password)
	if length < 12 || length > 128 {
		return errWeakPassword
	}

	classes := 0
	var lower, upper, digit, symbol bool
	for _, character := range password {
		lower = lower || unicode.IsLower(character)
		upper = upper || unicode.IsUpper(character)
		digit = digit || unicode.IsDigit(character)
		symbol = symbol || (!unicode.IsLetter(character) && !unicode.IsDigit(character))
	}
	for _, present := range []bool{lower, upper, digit, symbol} {
		if present {
			classes++
		}
	}
	if classes < 3 {
		return errWeakPassword
	}
	return nil
}
