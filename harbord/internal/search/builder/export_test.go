package builder

// SetExactRows changes the limit under which Estimate counts rows exactly and returns a function that restores it.
func SetExactRows(n int64) func() {
	old := exactRows
	exactRows = n
	return func() { exactRows = old }
}
