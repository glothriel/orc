package worker

import "orc/internal/core"

// Capabilities reports what the wrapper of a gateway sandbox says its driver's
// sandbox can do.
func Capabilities(sb core.Sandbox) (sleep, image, caches, releaseCaches bool) {
	c := capsOf(sb)
	return c.sleep, c.image, c.caches, c.releaseCaches
}
