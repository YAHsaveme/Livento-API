def sub(p, old, new):
    s = open(p, encoding='utf-8').read()
    assert old in s, p
    open(p, 'w', encoding='utf-8', newline='').write(s.replace(old, new, 1))

r = 'pkg/httpserver/router.go'
sub(r, 'func NewBaseRouterWithRateLimitStore(cfg config.HTTPServerConfig, logger *slog.Logger, store middleware.RateLimitStore) *chi.Mux {',
    '//\n// extra middlewares are installed after the base chain and before /metrics is registered: chi panics\n// if Use is called once a route exists, so callers cannot add them to the returned mux.\nfunc NewBaseRouterWithRateLimitStore(cfg config.HTTPServerConfig, logger *slog.Logger, store middleware.RateLimitStore, extra ...func(http.Handler) http.Handler) *chi.Mux {')
sub(r, '	r.Handle("/metrics"', '	r.Use(extra...)\n\n	r.Handle("/metrics"')
sub('pkg/middleware/workspace_membership.go', 'func withWorkspaceLookup(',
    '// WorkspaceLookupFunc installs a custom membership lookup (tests and non-Postgres callers).\nfunc WorkspaceLookupFunc(f func(context.Context, string, string) (string, error)) func(http.Handler) http.Handler {\n	return withWorkspaceLookup(f)\n}\n\nfunc withWorkspaceLookup(')
sub('cmd/customer-service/main.go', 'NewBaseRouterWithRateLimitStore(httpConfig, logger, rateLimitStore)\n	router.Use(middleware.CurrentWorkspaceMembership(db))\n',
    'NewBaseRouterWithRateLimitStore(httpConfig, logger, rateLimitStore, middleware.CurrentWorkspaceMembership(db))\n')
sub('cmd/moderation-service/main.go', 'NewBaseRouterWithRateLimitStore(httpCfg, logger, rateLimitStore)\n	r.Use(middleware.CurrentWorkspaceMembership(dbPool))\n',
    'NewBaseRouterWithRateLimitStore(httpCfg, logger, rateLimitStore, middleware.CurrentWorkspaceMembership(dbPool))\n')
