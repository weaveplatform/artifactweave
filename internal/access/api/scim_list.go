package api

// SCIMListRequest is a SCIM list query: filter, startIndex, count and
// excludedAttributes as the caller sent them.
type SCIMListRequest struct {
	Filter     string
	StartIndex *int
	Count      *int
	Excluded   []string
}

// SCIMPatchOp is one operation of a SCIM PATCH request.
type SCIMPatchOp struct {
	Op    string
	Path  string
	Value any
}
