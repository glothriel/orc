// Package memory provides in-memory fakes of the stores from internal/core.
// Every value is deep-copied (JSON) on the way in and out, so callers never
// share mutable state with the store.
package memory

import (
	"encoding/json"
	"fmt"
)

func clone[T any](v T) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err != nil {
		return out, fmt.Errorf("clone: %w", err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("clone: %w", err)
	}
	return out, nil
}
