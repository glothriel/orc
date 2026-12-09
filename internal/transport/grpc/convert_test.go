package grpctransport

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestJobImageRoundTrip(t *testing.T) {
	for _, img := range []string{"", "default", "big"} {
		got := fromPBJob(toPBJob(core.Job{ID: "j", Image: img}))
		require.Equal(t, img, got.Image)
	}
}
