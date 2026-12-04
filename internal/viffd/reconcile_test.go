package viffd

import (
	"errors"
)

// deafHandle is a task that a cancel does not reach, counting the times it is asked.
type deafHandle struct{ *idleHandle }

func (h deafHandle) Cancel(string, string) error {
	h.got("unheard")
	return errors.New("the runner did not answer")
}
