package api

// Connection is the serve-layer view of an external integration's auth state (e.g.
// "readai", "gdoc"): whether a usable credential is held, whether a connect is in
// flight, and the last connect error if one failed. It is the read model the
// connections UI consumes and the unit the connect flow reports on (§10).
type Connection struct {
	Provider   string // the connector/provider key ("readai", "gdoc", …)
	Connected  bool   // a refresh token is held (persisted or freshly minted)
	Connecting bool   // a connect is in progress (consent/exchange underway)
	Error      string // the last connect's failure reason, if it failed ("" otherwise)
}
