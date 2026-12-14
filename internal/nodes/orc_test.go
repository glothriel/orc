package nodes_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/nodes"
)

func orcParts(t *testing.T, title string, attrs map[string]any) map[string]any {
	t.Helper()
	ctrl := gomock.NewController(t)
	jobs := mocks.NewMockJobDispatcher(ctrl)
	var params map[string]any
	jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
			require.NoError(t, json.Unmarshal(req.Params, &params))
			return core.JobResult{Status: core.JobOK, Port: "done", Worker: "e1"}, nil
		})
	_, err := nodes.NewAgent(fixedContract{}, title).Execute(context.Background(), execCtx(t, jobs), spec("agent", attrs))
	require.NoError(t, err)
	return params["prompt_parts"].(map[string]any)
}

func TestAgentOrcParagraph(t *testing.T) {
	t.Run("new session has it", func(t *testing.T) {
		orc := orcParts(t, "", map[string]any{"prompt": "x"})["orc"].(string)
		require.Contains(t, orc, "workflow run")
		require.NotContains(t, orc, "calls orc")
	})
	t.Run("continued session has none", func(t *testing.T) {
		require.Equal(t, "", orcParts(t, "", map[string]any{"prompt": "x", "session": "continue(impl)"})["orc"])
	})
	t.Run("title sentence", func(t *testing.T) {
		orc := orcParts(t, "Acme\nCorp", map[string]any{"prompt": "x"})["orc"].(string)
		require.True(t, strings.HasSuffix(orc, "This deployment calls orc Acme Corp."), orc)
	})
	t.Run("orc title adds nothing", func(t *testing.T) {
		require.NotContains(t, orcParts(t, "orc", map[string]any{"prompt": "x"})["orc"], "calls orc")
	})
}

var linkRe = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// mdbookID is mdBook's heading id: lowercase, letters digits - and _ kept,
// spaces to -, other punctuation dropped.
func mdbookID(h string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(h)) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z', r > 127:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func TestOrcParagraphLinks(t *testing.T) {
	text, err := os.ReadFile("orc.md")
	require.NoError(t, err)
	links := linkRe.FindAllStringSubmatch(string(text), -1)
	require.NotEmpty(t, links)
	require.LessOrEqual(t, len(links), 6)
	for _, l := range links {
		rest, ok := strings.CutPrefix(l[1], "https://glothriel.github.io/orc/")
		require.True(t, ok, "link %s is not on the docs host", l[1])
		path, anchor, _ := strings.Cut(rest, "#")
		require.True(t, strings.HasSuffix(path, ".html"), l[1])
		file := filepath.Join("..", "..", "docs", strings.TrimSuffix(path, ".html")+".md")
		fi, err := os.Lstat(file)
		require.NoError(t, err, "no docs page for %s", l[1])
		require.True(t, fi.Mode().IsRegular(), "%s is not a regular file", file)
		if anchor == "" {
			continue
		}
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		found := false
		for _, line := range strings.Split(string(src), "\n") {
			if strings.HasPrefix(line, "#") && mdbookID(strings.TrimLeft(line, "# ")) == anchor {
				found = true
			}
		}
		require.True(t, found, "no heading for %s", l[1])
	}
}
