package webhook

import (
	"fmt"
	"strconv"
	"strings"
)

// parseSize parses a byte size: plain bytes ("1024"), KiB ("256KiB") or MiB
// ("1MiB"). The size must be positive.
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "KiB"):
		mult, s = 1<<10, strings.TrimSuffix(s, "KiB")
	case strings.HasSuffix(s, "MiB"):
		mult, s = 1<<20, strings.TrimSuffix(s, "MiB")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 || n > (1<<40)/mult {
		return 0, fmt.Errorf("invalid size: want a positive number of bytes, KiB or MiB (1024, 256KiB, 1MiB)")
	}
	return n * mult, nil
}
