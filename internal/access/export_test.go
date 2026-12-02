package access

// SetTokenPage overrides the page size the Tokens binding's List reads
// with, for a test.
func SetTokenPage(n int) func() {
	old := tokenPage
	tokenPage = n
	return func() { tokenPage = old }
}
