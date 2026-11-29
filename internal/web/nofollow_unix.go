//go:build unix

package web

import "syscall"

// syscallNoFollow refuses to open a symlink as the final path element.
const syscallNoFollow = syscall.O_NOFOLLOW
