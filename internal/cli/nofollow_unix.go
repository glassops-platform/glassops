//go:build !windows

package cli

import "syscall"

// noFollowFlag makes open fail on a symbolic link.
const noFollowFlag = syscall.O_NOFOLLOW
