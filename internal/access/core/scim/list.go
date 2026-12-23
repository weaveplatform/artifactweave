package scim

import "strings"

// ListRequest is a SCIM list query as the caller sent it (research 45 SR-13).
type ListRequest struct {
	Filter     string   // the filter parameter; "" matches every resource
	StartIndex *int     // 1-based; nil when absent
	Count      *int     // nil when absent
	Excluded   []string // excludedAttributes, one attribute name per element
}

// ListResult is one window of a list and the count of every match.
type ListResult struct {
	Resources    []Resource
	TotalResults int
	StartIndex   int
	ItemsPerPage int
}

// window returns the 1-based start and the size of the window r asks for.
// A start below 1 is 1 and a negative count is 0, as RFC 7644 section 3.4.2.4
// reads them; an absent count is DefaultCount and one above MaxCount is
// MaxCount, the numbers the service provider configuration publishes.
func (r ListRequest) window() (start, size int) {
	start, size = 1, DefaultCount
	if r.StartIndex != nil && *r.StartIndex > 1 {
		start = *r.StartIndex
	}
	if r.Count != nil {
		size = min(max(*r.Count, 0), MaxCount)
	}
	return start, size
}

// excludes reports whether the request's excludedAttributes name attr, the
// one attribute of each resource type a client may leave out, without regard
// to case.
func excludes(excluded []string, attr string) bool {
	for _, name := range excluded {
		if strings.EqualFold(strings.TrimSpace(name), attr) {
			return true
		}
	}
	return false
}

// collector gathers one window of a list as its matches arrive in order,
// holding the window and never the whole list: totalResults is owed for
// every match (RFC 7644 section 3.4.2), so the walk goes to the end.
type collector struct {
	start, size int
	out         ListResult
}

func newCollector(q ListRequest) *collector {
	start, size := q.window()
	return &collector{start: start, size: size, out: ListResult{StartIndex: start, Resources: []Resource{}}}
}

// add counts one match. shown builds the resource as it is returned, and is
// called only for a match inside the window.
func (c *collector) add(shown func() Resource) {
	c.out.TotalResults++
	if c.out.TotalResults >= c.start && len(c.out.Resources) < c.size {
		c.out.Resources = append(c.out.Resources, shown())
	}
}

func (c *collector) result() ListResult {
	c.out.ItemsPerPage = len(c.out.Resources)
	return c.out
}
