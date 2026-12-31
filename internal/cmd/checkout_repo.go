package cmd

import "strings"

// githubRepoFromRemote accepts only the three GitHub origin shapes of RL-10; any other host, or a
// URL carrying userinfo, is "" so a credential is never echoed.
func githubRepoFromRemote(origin string) string {
	for _, prefix := range []string{"git@github.com:", "https://github.com/", "ssh://git@github.com/"} {
		rest, ok := strings.CutPrefix(origin, prefix)
		if !ok {
			continue
		}
		owner, name, ok := strings.Cut(strings.TrimSuffix(rest, ".git"), "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return ""
		}
		return owner + "/" + name
	}
	return ""
}
