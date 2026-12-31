//go:build !unix

package tmuxisolation

import (
	"errors"
	"os"
)

func openLifeline(string) (*os.File, error) {
	return nil, errors.New("the private tmux server's lifeline needs a unix FIFO")
}

func serverGone(int) bool { return true }
