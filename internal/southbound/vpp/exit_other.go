//go:build !linux

package vpp

import "errors"

func watchVPPExit(uint32) (func() bool, func(), error) {
	return nil, nil, errors.New("pidfd requires Linux")
}
