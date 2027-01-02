package virtual

import (
	"context"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// Graph is a virtual repository with everything below it, each
// configuration read once, for a caller that decides many paths through it,
// such as a file list: Members with Options.Path would read the members and
// compile every pattern again for each path. It is a Repos over what it
// read, so Members lists the same members without another read.
type Graph struct {
	Configs
	root  string
	nodes map[string]graphNode
}

// graphNode is a virtual repository of a Graph: its patterns, the virtual
// repositories it lists and its other members.
type graphNode struct {
	patterns repo.RepoPatterns
	nested   []string
	members  map[string]bool
}

// ReadGraph reads the graph of the virtual repository v. A key no
// repository has is skipped, as Members skips it; the error is rs's for a
// member it could not read.
func ReadGraph(ctx context.Context, rs Repos, v repo.Config) (*Graph, error) {
	g := &Graph{Configs: Configs{v.Key: v}, root: v.Key, nodes: map[string]graphNode{}}
	asked := map[string]bool{v.Key: true}
	virtuals := []repo.Config{v}
	err := traverse(ctx, rs, v, traversal{
		// Before the read, so that a key several virtual repositories list
		// costs one, whether or not a repository has it.
		skip: func(_ []repo.Config, key string) bool {
			was := asked[key]
			asked[key] = true
			return was
		},
		visit: func(_ []repo.Config, m repo.Config) (bool, error) {
			g.Configs[m.Key] = m
			if m.Class == repo.Virtual {
				virtuals = append(virtuals, m)
			}
			return true, nil
		},
	})
	if err != nil {
		return nil, err
	}
	for _, c := range virtuals {
		n := graphNode{patterns: repo.PatternsOf(c), members: map[string]bool{}}
		for _, key := range c.Repositories {
			switch m, ok := g.Configs[key]; {
			case !ok:
			case m.Class == repo.Virtual:
				n.nested = append(n.nested, key)
			default:
				n.members[key] = true
			}
		}
		g.nodes[c.Key] = n
	}
	return g, nil
}

// Serves reports whether a route leads to the member key through virtual
// repositories whose patterns accepts says yes to, the graph's own included:
// for a path, whether Members with Options.Path finds the member, once the
// virtual repository's own patterns, which Members leaves to its caller,
// accept it. One that says no hides only what no other route reaches. Each
// virtual repository is asked at most once.
func (g *Graph) Serves(key string, accepts func(repo.RepoPatterns) bool) bool {
	queue := []string{g.root}
	for i := 0; i < len(queue); i++ {
		n := g.nodes[queue[i]]
		if !accepts(n.patterns) {
			continue
		}
		if n.members[key] {
			return true
		}
		for _, v := range n.nested {
			if !slices.Contains(queue, v) {
				queue = append(queue, v)
			}
		}
	}
	return false
}
