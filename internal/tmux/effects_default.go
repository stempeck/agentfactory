//go:build !afinert

package tmux

const inertBuild = false

func (t *Tmux) effect(args ...string) (string, error) { return t.run(args...) }
