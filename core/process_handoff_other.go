//go:build !darwin || !cgo

package gateway

import "os/exec"

func prepareHandoff(*exec.Cmd)                                  {}
func (*Manager) rememberProcess(*managedProcess) error          { return nil }
func (*Manager) adoptProcess(deploymentRelease) *managedProcess { return nil }
