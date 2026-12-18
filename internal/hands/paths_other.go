//go:build !windows

package hands

// unusable refuses names that can be no file; only Windows has them.
func unusable(string) error { return nil }
