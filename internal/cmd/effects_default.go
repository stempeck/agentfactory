//go:build !afinert

package cmd

import "syscall"

const inertBuild = false

func deliverSignal(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

func noteRefusalEffect(argv []string, signals string) {}
