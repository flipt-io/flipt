// Package reviewtest is a throwaway check of the PR reviewer. Do not merge.
package reviewtest

// Last returns the last element of values, or an empty string if there are none.
func Last(values []string) string {
	return values[len(values)]
}
