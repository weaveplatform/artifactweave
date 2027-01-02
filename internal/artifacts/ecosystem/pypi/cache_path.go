package pypi

import (
	"net/url"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// pythonHosted serves pypi.org's files, below packages/.
const pythonHosted = "files.pythonhosted.org"

// CachePaths are the paths a remote's patterns judge the file at rawURL, its
// upstream URL, by. The first is where 7.184.0 caches it: the URL's path,
// without packages/ for one of pypi.org's files. A second, which the excludes
// alone judge, is pypi.org's whole path: a pattern written for it has refused
// here and must not stop without a word. There are none when the URL gives
// no item path.
func CachePaths(rawURL string) []string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil
	}
	whole := strings.Trim(u.Path, "/")
	if _, _, _, err := kernel.SplitItemPath(whole); err != nil || strings.ContainsAny(whole, "\r\n") {
		return nil
	}
	if strings.EqualFold(u.Hostname(), pythonHosted) {
		if cached, ok := strings.CutPrefix(whole, "packages/"); ok {
			return []string{cached, whole}
		}
	}
	return []string{whole}
}
