//go:build !unix

package main

// raiseFileLimit is a no-op on platforms without RLIMIT_NOFILE.
func raiseFileLimit() (uint64, error) { return 0, nil }
