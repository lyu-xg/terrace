//go:build !linux

package main

import (
	"errors"
	"net"
)

func secureOperator(l net.Listener, path, uids string) (net.Listener, error) {
	if path != "" || l != nil {
		return nil, errors.New("operator listener requires Linux SO_PEERCRED")
	}
	return nil, nil
}
