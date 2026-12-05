//go:build windows

package cli

// noFollowFlag is 0 on Windows, which has no such open flag. The same-file check after the open
// covers a link swapped in.
const noFollowFlag = 0
