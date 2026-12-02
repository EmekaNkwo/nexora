//go:build unix

package main

import (
	"fmt"
	"syscall"
)

// fallbackOpenFiles is tried when the hard limit itself cannot be applied,
// which macOS does for an unlimited hard limit.
const fallbackOpenFiles = 10240

// raiseFileLimit lifts the soft open-file limit to the hard limit so a large
// fleet (one socket per device) does not hit EMFILE. It returns the limit in
// force afterwards.
func raiseFileLimit() (uint64, error) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return 0, fmt.Errorf("getrlimit: %w", err)
	}
	if lim.Cur >= lim.Max {
		return uint64(lim.Cur), nil
	}
	want := lim
	want.Cur = lim.Max
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &want); err != nil {
		want.Cur = fallbackOpenFiles
		if want.Cur > lim.Max {
			return uint64(lim.Cur), fmt.Errorf("setrlimit: %w", err)
		}
		if err2 := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &want); err2 != nil {
			return uint64(lim.Cur), fmt.Errorf("setrlimit: %w", err2)
		}
	}
	return uint64(want.Cur), nil
}
