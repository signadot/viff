//go:build !linux

package runnerd

// undumpable does nothing where there is no procfs and no prctl.
func undumpable() error { return nil }

// Undumpable does nothing where there is no procfs and no prctl: what the runner was started
// with stays readable to a process of the same user (`ps -E`), which a task is under
// `-sandbox none`.
func Undumpable() error { return nil }
