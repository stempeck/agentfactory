package session

import (
	"errors"
	"fmt"

	"github.com/stempeck/agentfactory/internal/config"
)

type ForeignSessionError struct{ Session, Owner string }

func (e *ForeignSessionError) Error() string {
	return fmt.Sprintf("%s: in use by another factory (%s)", e.Session, e.Owner)
}

var ErrUnownedSession = errors.New("session records no factory root; an agent may not stop or replace it")

type RootRecordReader interface {
	GetEnvironment(name, key string) (string, error)
}

// CheckOwner applies the ownership rule to a session HasSession has just reported present.
// The name is read with tmux's "=" exact-match prefix because tmux otherwise resolves a
// session name by prefix, and a failed read is a missing record.
func CheckOwner(r RootRecordReader, name, factoryRoot, callerRole string) (unrecorded bool, err error) {
	recorded, _ := r.GetEnvironment("="+name, "AF_ROOT")
	switch {
	case recorded == "" && callerRole != "":
		return true, ErrUnownedSession
	case recorded == "":
		return true, nil
	case config.SameResolvedRoot(recorded, factoryRoot):
		return false, nil
	default:
		return false, &ForeignSessionError{Session: name, Owner: recorded}
	}
}
