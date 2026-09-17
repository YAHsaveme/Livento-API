package domain

// AuthorizedShopConnection is internal OAuth output, never a browser request.
type AuthorizedShopConnection struct {
	Tokens   StoredConnectionTokens
	Name     string
	Metadata map[string]any
}
