// Package fds has utilities for managing the file descriptors of a process
package fds

import "syscall"

// maxFD bounds the file descriptors checked when the limit on open files is
// unknown or very large
const maxFD = 4096

// CloseOnExecAll marks all of the process's open file descriptors other than
// stdin, stdout, and stderr as close-on-exec so that they aren't inherited by
// the processes it runs.
//
// Go opens its own files as close-on-exec but libraries that open files with
// raw syscalls don't necessarily. In particular termbox (used by gocui) opens
// /dev/tty that way, so without this every program a tool runs inherits the
// tool's terminal. If such a program then stays running in the background
// (e.g. xsel serving the clipboard after copying) it holds the terminal open
// which, for a tool in a tmux pop-up, keeps the pop-up from closing after the
// tool exits. Call this after initializing the terminal (e.g. after
// gocui.NewGui).
func CloseOnExecAll() {
	limit := uint64(maxFD)
	var rlimit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rlimit); err == nil && rlimit.Cur < limit {
		limit = rlimit.Cur
	}
	for fd := 3; fd < int(limit); fd++ {
		// Fails harmlessly with EBADF for file descriptors that aren't open
		syscall.CloseOnExec(fd)
	}
}
