package dbos

import "database/sql"

// Pool is the system database pool of a host that opened its own (tests).
func (h *Host) Pool() *sql.DB { return h.pool }
