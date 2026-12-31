//go:build !linux

package cmd

func readClaudeLaunches() ([]claudeLaunch, error) {
	return nil, errSweepUnsupported
}
