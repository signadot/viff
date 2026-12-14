package runnerd

import "golang.org/x/sys/unix"

// undumpable makes this process non-dumpable: its /proc/<pid>/environ and mem, and ptrace, are
// refused to processes of the same uid without CAP_SYS_PTRACE. A task's process holds the
// runner's secrets in its memory, and the task's shell runs as the same uid, in the same pid
// namespace; without this, only the kernel's ptrace_scope would stand between them.
func undumpable() error {
	return unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)
}

// Undumpable makes the runner's own process non-dumpable, as a task's process makes itself: what
// the runner was started with (its credentials, in its environment) and what it holds in memory
// are then refused to a process of the same uid, which a task is where no sandbox gives it a pid
// namespace of its own. A program the runner starts is dumpable again from its exec.
func Undumpable() error { return undumpable() }
