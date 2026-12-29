package postgres

import "database/sql"

// Pool exists only while this package is being tested.
func (s *Store) Pool() *sql.DB { return s.pool }
