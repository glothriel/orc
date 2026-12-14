package nodes

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// parseRunRef resolves the run and repo keys of a node that reads a GitHub
// workflow run: run is a URL (https://<host>/<owner>/<repo>/actions/runs/<id>)
// or a numeric id; repo is required for an id and, when given with a URL,
// must be the repository of the URL.
func parseRunRef(run, repo string) (string, int64, error) {
	run = strings.TrimSpace(run)
	if run == "" {
		return "", 0, fmt.Errorf("run must not be empty")
	}
	if id, err := strconv.ParseInt(run, 10, 64); err == nil {
		if id <= 0 {
			return "", 0, fmt.Errorf("run %q is not a GitHub workflow run id", run)
		}
		if repo == "" {
			return "", 0, fmt.Errorf("run %s is an id: repo is required", run)
		}
		return repo, id, nil
	}
	u, err := url.Parse(run)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", 0, fmt.Errorf("run %q is neither a GitHub workflow run URL nor an id", run)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 5 || parts[2] != "actions" || parts[3] != "runs" {
		return "", 0, fmt.Errorf("run %q is not a URL of the form https://<host>/<owner>/<repo>/actions/runs/<id>", run)
	}
	id, err := strconv.ParseInt(parts[4], 10, 64)
	if err != nil || id <= 0 {
		return "", 0, fmt.Errorf("run %q has no numeric GitHub workflow run id", run)
	}
	urlRepo := parts[0] + "/" + parts[1]
	if repo != "" && !strings.EqualFold(repo, urlRepo) {
		return "", 0, fmt.Errorf("run %q is in %s, not in repo %s", run, urlRepo, repo)
	}
	return urlRepo, id, nil
}
