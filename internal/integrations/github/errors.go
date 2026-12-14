package github

import (
	"fmt"
	"net/http"

	"orc/internal/core"
)

// statusErr wraps core.ErrNotFound for 404 and core.ErrUnauthorized for
// 401.
func statusErr(e *StatusError) error {
	switch e.Status {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %w", e, core.ErrNotFound)
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %w", e, core.ErrUnauthorized)
	}
	return e
}
