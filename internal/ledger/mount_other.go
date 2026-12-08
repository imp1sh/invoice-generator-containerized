//go:build !linux

package ledger

// checkMount has no mount table to inspect on this platform.
func checkMount(string) (string, error) { return "", nil }
