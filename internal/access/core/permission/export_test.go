package permission

// SetListPage overrides the page size List reads with, for a test.
func SetListPage(n int) func() {
	old := listPage
	listPage = n
	return func() { listPage = old }
}

// Admits is admits, for the test that holds it to the evaluator's matcher:
// that test imports core/authz, which an in-package test cannot.
var Admits = admits
