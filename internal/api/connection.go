package api

// Connection is the serve-layer view of an external integration's auth state (e.g.
// "readai", "gdoc"): whether a usable credential is currently held. It is the read model
// the connections UI consumes and the unit the connect flow reports on (§10).
type Connection struct {
	Provider  string // the connector/provider key ("readai", "gdoc", …)
	Connected bool   // a refresh token is held (persisted or freshly minted)
}
