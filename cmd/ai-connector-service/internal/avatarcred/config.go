package avatarcred

import (
	"errors"
	"fmt"
	"strings"
)

// LoadKeys reads the two keys from the environment. It is called only when LIVENTO_BYOK_AVATAR_ENABLED is on: with the
// flag off nothing here runs and no key is ever read.
//
//	AVATAR_CRED_MASTER_KEY      base64 of 32 bytes (S1 only), AVATAR_CRED_MASTER_KEY_ID (default "k1")
//	AVATAR_CRED_MASTER_KEY_PREV optional previous master key (decrypt only, rotation), AVATAR_CRED_MASTER_KEY_PREV_ID
//	AVATAR_CRED_TRANSIT_KEY     base64 of 32 bytes (S1 and S2), AVATAR_CRED_TRANSIT_KEY_ID (default "t1")
//
// Errors name the variable, never its value.
func LoadKeys(getenv func(string) string) (*Vault, *Transit, error) {
	get := func(name string) string { return strings.TrimSpace(getenv(name)) }
	idOr := func(name, fallback string) string {
		if v := get(name); v != "" {
			return v
		}
		return fallback
	}
	if get("AVATAR_CRED_MASTER_KEY") == "" {
		return nil, nil, errors.New("AVATAR_CRED_MASTER_KEY is required when LIVENTO_BYOK_AVATAR_ENABLED is on")
	}
	if get("AVATAR_CRED_TRANSIT_KEY") == "" {
		return nil, nil, errors.New("AVATAR_CRED_TRANSIT_KEY is required when LIVENTO_BYOK_AVATAR_ENABLED is on")
	}
	master, err := ParseKey(idOr("AVATAR_CRED_MASTER_KEY_ID", "k1"), get("AVATAR_CRED_MASTER_KEY"))
	if err != nil {
		return nil, nil, fmt.Errorf("AVATAR_CRED_MASTER_KEY: %w", err)
	}
	var previous *Key
	if get("AVATAR_CRED_MASTER_KEY_PREV") != "" {
		p, err := ParseKey(idOr("AVATAR_CRED_MASTER_KEY_PREV_ID", "k0"), get("AVATAR_CRED_MASTER_KEY_PREV"))
		if err != nil {
			return nil, nil, fmt.Errorf("AVATAR_CRED_MASTER_KEY_PREV: %w", err)
		}
		previous = &p
	}
	transitKey, err := ParseKey(idOr("AVATAR_CRED_TRANSIT_KEY_ID", "t1"), get("AVATAR_CRED_TRANSIT_KEY"))
	if err != nil {
		return nil, nil, fmt.Errorf("AVATAR_CRED_TRANSIT_KEY: %w", err)
	}
	if string(master.Bytes) == string(transitKey.Bytes) {
		return nil, nil, errors.New("AVATAR_CRED_MASTER_KEY and AVATAR_CRED_TRANSIT_KEY must be different keys")
	}
	vault, err := NewVault(master, previous)
	if err != nil {
		return nil, nil, errors.New("AVATAR_CRED_MASTER_KEY_PREV_ID must differ from AVATAR_CRED_MASTER_KEY_ID")
	}
	transit, err := NewTransit(transitKey)
	if err != nil {
		return nil, nil, fmt.Errorf("AVATAR_CRED_TRANSIT_KEY: %w", err)
	}
	return vault, transit, nil
}
